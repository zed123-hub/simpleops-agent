package kbsync

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path"
	"strings"
	"syscall"

	git "github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/zed123-hub/simpleops-agent/internal/secretref"
)

// 本文件是和 Git 仓库打交道的部分：检查地址、查分支最新提交（ls-remote）、浅克隆、列出目录下的文件。
// 用纯 Go 的 go-git，不用装 git；只用 HTTPS（或 HTTP）+ 只读令牌，不支持 SSH 私钥。

// defaultUsername 是没填用户名时用的 HTTPS 用户名：GitLab 的令牌要求“随便一个非空用户名 + 令牌当密码”，
// GitHub、Gitea 也都接受 oauth2。
const defaultUsername = "oauth2"

// CheckRepoURL 检查仓库地址：只收 http(s)，不能把账号密码写在地址里（令牌要放进凭据）。
func CheckRepoURL(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return "", fmt.Errorf("%w：仓库地址要写成 https://git.example.com/组/仓库.git", ErrInvalid)
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", fmt.Errorf("%w：只支持 https:// 或 http:// 地址（不支持 SSH，令牌放进凭据）", ErrInvalid)
	}
	if u.User != nil {
		return "", fmt.Errorf("%w：地址里不能带账号或令牌，请把令牌放进“凭据”再选它", ErrInvalid)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("%w：仓库地址不能带 ? 或 # 后面的部分", ErrInvalid)
	}
	return raw, nil
}

// CleanRepoPath 整理仓库里的目录：去掉首尾斜杠，不能有 .. 。
func CleanRepoPath(p string) (string, error) {
	p = strings.Trim(strings.TrimSpace(strings.ReplaceAll(p, "\\", "/")), "/")
	if p == "" {
		return "", nil
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w：仓库目录写成 docs/design 这样，不能有 . 或 ..", ErrInvalid)
		}
	}
	return p, nil
}

// auth 按来源的凭据生成 HTTPS 认证；公开仓库（没选凭据）返回 nil。令牌只在内存里用，不打印、不写日志。
func auth(src *Source) (transport.AuthMethod, error) {
	if src.CredentialRef == "" {
		return nil, nil
	}
	token, err := secretref.Resolve(src.CredentialRef)
	if err != nil {
		return nil, fmt.Errorf("读取令牌失败：%v", err)
	}
	user := strings.TrimSpace(src.Username)
	if user == "" {
		user = defaultUsername
	}
	return &githttp.BasicAuth{Username: user, Password: token}, nil
}

// remoteHead 查分支的最新提交（相当于 git ls-remote），不下载内容。
func remoteHead(ctx context.Context, src *Source) (string, error) {
	am, err := auth(src)
	if err != nil {
		return "", err
	}
	remote := git.NewRemote(memory.NewStorage(), &config.RemoteConfig{Name: "origin", URLs: []string{src.RepoURL}})
	refs, err := remote.ListContext(ctx, &git.ListOptions{Auth: am})
	if err != nil {
		return "", explain(err)
	}
	want := plumbing.NewBranchReferenceName(src.Branch)
	for _, ref := range refs {
		if ref.Name() == want {
			return ref.Hash().String(), nil
		}
	}
	return "", fmt.Errorf("仓库里没有分支 %s", src.Branch)
}

// snapshot 是浅克隆下来的一次提交，用完要 Close（删掉临时目录）。
type snapshot struct {
	dir    string
	commit string
	tree   *object.Tree // 绑定目录对应的子树
}

func (s *snapshot) Close() {
	if s != nil && s.dir != "" {
		_ = os.RemoveAll(s.dir)
	}
}

// fetch 浅克隆分支最新一次提交（只要这一次提交，不检出工作区），定位到绑定的目录。
// 克隆放在 workDir 下的临时目录（数据目录里，不放 /tmp：有的系统 /tmp 在内存里）。
func fetch(ctx context.Context, src *Source, workDir string) (*snapshot, error) {
	am, err := auth(src)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(workDir, 0o700); err != nil {
		return nil, fmt.Errorf("建临时目录失败：%v", err)
	}
	dir, err := os.MkdirTemp(workDir, "clone-*")
	if err != nil {
		return nil, fmt.Errorf("建临时目录失败：%v", err)
	}
	snap := &snapshot{dir: dir}
	repo, err := git.PlainCloneContext(ctx, dir, true, &git.CloneOptions{
		URL:           src.RepoURL,
		Auth:          am,
		ReferenceName: plumbing.NewBranchReferenceName(src.Branch),
		SingleBranch:  true,
		Depth:         1,
		NoCheckout:    true,
		Tags:          git.NoTags,
	})
	if err != nil {
		snap.Close()
		return nil, explain(err)
	}
	head, err := repo.Head()
	if err != nil {
		snap.Close()
		return nil, fmt.Errorf("读不到分支 %s 的最新提交：%v", src.Branch, err)
	}
	commit, err := repo.CommitObject(head.Hash())
	if err != nil {
		snap.Close()
		return nil, fmt.Errorf("读提交失败：%v", err)
	}
	tree, err := commit.Tree()
	if err != nil {
		snap.Close()
		return nil, fmt.Errorf("读目录失败：%v", err)
	}
	if src.Path != "" {
		sub, err := tree.Tree(src.Path)
		if err != nil {
			snap.Close()
			if errors.Is(err, object.ErrDirectoryNotFound) || errors.Is(err, plumbing.ErrObjectNotFound) {
				return nil, fmt.Errorf("分支 %s 里没有目录 %s", src.Branch, src.Path)
			}
			return nil, fmt.Errorf("读目录 %s 失败：%v", src.Path, err)
		}
		tree = sub
	}
	snap.commit, snap.tree = head.Hash().String(), tree
	return snap, nil
}

// repoFile 是绑定目录下的一个文件。
type repoFile struct {
	Path    string // 相对于绑定目录
	BlobSHA string
	Size    int64
	Symlink bool
	file    *object.File
}

// read 读出文件内容。
func (f repoFile) read() ([]byte, error) {
	r, err := f.file.Reader()
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

// files 列出绑定目录下的全部文件（子模块不算）。
func (s *snapshot) files() ([]repoFile, error) {
	var out []repoFile
	err := s.tree.Files().ForEach(func(f *object.File) error {
		out = append(out, repoFile{
			Path: path.Clean(f.Name), BlobSHA: f.Hash.String(), Size: f.Size,
			Symlink: f.Mode == filemode.Symlink, file: f,
		})
		return nil
	})
	return out, err
}

// explain 把 go-git 的错误换成看得懂的说法。不带地址里的账号（地址本来就不许带），也不带令牌。
func explain(err error) error {
	switch {
	case errors.Is(err, transport.ErrAuthenticationRequired):
		return errors.New("仓库要求登录：请选一个有读权限的令牌（凭据），公开仓库才能不填")
	case errors.Is(err, transport.ErrAuthorizationFailed):
		return errors.New("令牌没有读这个仓库的权限，或者令牌已过期")
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return errors.New("找不到这个仓库：检查地址；私有仓库没给令牌时也会这样报")
	case errors.Is(err, transport.ErrEmptyRemoteRepository):
		return errors.New("仓库是空的（还没有任何提交）")
	case errors.Is(err, plumbing.ErrReferenceNotFound), errors.Is(err, git.NoMatchingRefSpecError{}):
		return errors.New("仓库里没有这个分支")
	case errors.Is(err, context.DeadlineExceeded):
		return errors.New("连接仓库超时")
	}
	// 网络层的错误：不带原始的请求地址（里面有完整网址，DNS 错误还带解析服务器的 IP），只说是哪一类问题。
	var dnsErr *net.DNSError
	var unknownCA x509.UnknownAuthorityError
	var badHost x509.HostnameError
	var badCert x509.CertificateInvalidError
	switch {
	case errors.As(err, &dnsErr):
		return errors.New("找不到仓库服务器：主机名解析不了，检查地址")
	case errors.Is(err, syscall.ECONNREFUSED):
		return errors.New("连不上仓库服务器（拒绝连接）：检查地址和端口")
	case errors.As(err, &unknownCA), errors.As(err, &badHost), errors.As(err, &badCert):
		return errors.New("仓库服务器的 HTTPS 证书校验不通过（自签名证书要先加进服务器的系统证书）")
	case strings.Contains(err.Error(), "pkt-len"), strings.Contains(err.Error(), "pkt-line"):
		return errors.New("这个地址不是 Git 仓库（服务器返回的不是 Git 数据）：检查地址，一般是网页上“克隆”里的 HTTPS 地址")
	}
	var uerr *url.Error
	if errors.As(err, &uerr) {
		if uerr.Timeout() {
			return errors.New("连接仓库超时")
		}
		return fmt.Errorf("连接仓库失败：%v", uerr.Err)
	}
	return fmt.Errorf("连接仓库失败：%v", err)
}

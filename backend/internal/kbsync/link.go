package kbsync

import (
	"net/url"
	"path"
	"strings"
)

// 本文件生成“在 Git 中打开”的链接：文档详情里点它看仓库里的原件（固定到同步时的提交，以后仓库再改也能对上）。
// 链接只在 SimpleOps 页面里显示，不进通知（通知不带内部系统的真实地址，见 notify/links.go）。

// detectPlatform 按地址猜代码托管平台。
func detectPlatform(repoURL string) string {
	u, err := url.Parse(repoURL)
	if err != nil {
		return PlatformGitLab
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case host == "github.com" || strings.HasSuffix(host, ".github.com") || strings.Contains(host, "github"):
		return PlatformGitHub
	case strings.Contains(host, "gitea") || strings.Contains(host, "codeberg") || strings.Contains(host, "forgejo"):
		return PlatformGitea
	}
	// 企业自建大多是 GitLab；认不出来的按 GitLab 的格式生成，不对时在来源设置里选平台或选“不生成链接”。
	return PlatformGitLab
}

// EffectivePlatform 返回实际用的平台（没选时按地址猜）。
func (s Source) EffectivePlatform() string {
	if s.Platform == PlatformAuto {
		return detectPlatform(s.RepoURL)
	}
	return s.Platform
}

// WebLink 返回仓库文件在网页上的地址，固定到 commit。relPath 是相对于绑定目录的路径；平台选了“不生成”时返回空。
func (s Source) WebLink(commit, relPath string) string {
	platform := s.EffectivePlatform()
	if platform == PlatformNone || commit == "" {
		return ""
	}
	base := strings.TrimSuffix(strings.TrimRight(s.RepoURL, "/"), ".git")
	full := relPath
	if s.Path != "" {
		full = path.Join(s.Path, relPath)
	}
	segs := strings.Split(full, "/")
	for i, seg := range segs {
		segs[i] = url.PathEscape(seg)
	}
	escaped := strings.Join(segs, "/")
	switch platform {
	case PlatformGitHub:
		return base + "/blob/" + commit + "/" + escaped
	case PlatformGitea:
		return base + "/src/commit/" + commit + "/" + escaped
	default:
		return base + "/-/blob/" + commit + "/" + escaped
	}
}

// Package credstore 是“只写”的凭据保管处：项目管理者在网页上把私钥、令牌、密码交给 Agent。
//
// 规则：
//   - 只能写入、覆盖、删除，不能读出。接口只返回名字、大小和更新时间，永远不返回内容；
//   - 每个凭据是数据目录下 credentials/ 里的一个文件，权限 600，只有运行 Agent 的账号能读；
//   - 资源登记里用 file: 引用它，例如 "file:/var/lib/simpleops-agent/credentials/vm-01_ed25519"。
//
// 也可以不经过网页，由管理员直接把文件放到服务器上（例如 /etc/simpleops-agent/credentials/），两种方式等价。
package credstore

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// maxSize 是单个凭据的最大字节数。私钥、令牌都远小于这个值。
const maxSize = 64 * 1024

// namePattern 规定凭据名的写法：字母或数字开头，只含字母、数字、. _ -，不能带路径。
var namePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

// ErrNotFound 表示凭据不存在。
var ErrNotFound = errors.New("凭据不存在")

// Info 是凭据的公开信息（没有内容）。
type Info struct {
	Name      string    `json:"name"`
	Ref       string    `json:"ref"` // 填进资源登记的引用
	Size      int64     `json:"size"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Store 管理一个目录里的凭据文件。
type Store struct {
	dir string
}

// New 创建凭据保管处。dir 不存在时在第一次写入时创建。
func New(dir string) *Store {
	abs, err := filepath.Abs(dir)
	if err == nil {
		dir = abs // 引用里要写绝对路径，否则换个工作目录就找不到
	}
	return &Store{dir: dir}
}

// Ref 返回某个凭据在资源登记里的引用写法。
func (s *Store) Ref(name string) string {
	return "file:" + filepath.Join(s.dir, name)
}

// Put 写入或覆盖一个凭据，返回它的引用。value 首尾的空白会被去掉（引用读取时也会去掉）。
func (s *Store) Put(name string, value string) (Info, error) {
	if err := checkName(name); err != nil {
		return Info{}, err
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return Info{}, errors.New("凭据内容不能为空")
	}
	if len(value) > maxSize {
		return Info{}, fmt.Errorf("凭据内容太大（超过 %d KB）", maxSize/1024)
	}
	if err := os.MkdirAll(s.dir, 0o700); err != nil {
		return Info{}, fmt.Errorf("创建凭据目录失败：%w", err)
	}

	// 先写临时文件再改名，避免写到一半时被读到不完整的内容。
	tmp, err := os.CreateTemp(s.dir, ".tmp-*")
	if err != nil {
		return Info{}, fmt.Errorf("保存凭据失败：%w", err)
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return Info{}, fmt.Errorf("保存凭据失败：%w", err)
	}
	// 私钥文件末尾需要换行，统一补上一个；读取时会被去掉，不影响令牌和密码。
	if _, err := tmp.WriteString(value + "\n"); err != nil {
		tmp.Close()
		return Info{}, fmt.Errorf("保存凭据失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return Info{}, fmt.Errorf("保存凭据失败：%w", err)
	}
	if err := os.Rename(tmp.Name(), filepath.Join(s.dir, name)); err != nil {
		return Info{}, fmt.Errorf("保存凭据失败：%w", err)
	}
	return s.info(name)
}

// Exists 表示这个名字的凭据已经存在（生成钥匙时不覆盖已有的凭据）。
func (s *Store) Exists(name string) bool {
	if checkName(name) != nil {
		return false
	}
	_, err := os.Stat(filepath.Join(s.dir, name))
	return err == nil
}

// List 列出所有凭据（只有名字、大小、时间），按名字排序。
func (s *Store) List() ([]Info, error) {
	entries, err := os.ReadDir(s.dir)
	if errors.Is(err, os.ErrNotExist) {
		return []Info{}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("读取凭据目录失败：%w", err)
	}
	list := []Info{}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !namePattern.MatchString(entry.Name()) {
			continue // 跳过临时文件和其它不认识的文件
		}
		info, err := s.info(entry.Name())
		if err == nil {
			list = append(list, info)
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })
	return list, nil
}

// Delete 删除一个凭据。资源登记里还在引用它时，下次使用会报“读取凭据文件失败”。
func (s *Store) Delete(name string) error {
	if err := checkName(name); err != nil {
		return err
	}
	err := os.Remove(filepath.Join(s.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	return err
}

// info 读取一个凭据文件的公开信息。
func (s *Store) info(name string) (Info, error) {
	stat, err := os.Stat(filepath.Join(s.dir, name))
	if errors.Is(err, os.ErrNotExist) {
		return Info{}, ErrNotFound
	}
	if err != nil {
		return Info{}, err
	}
	return Info{Name: name, Ref: s.Ref(name), Size: stat.Size(), UpdatedAt: stat.ModTime()}, nil
}

// checkName 检查凭据名，防止用 ../ 之类的名字写到目录外面。
func checkName(name string) error {
	if !namePattern.MatchString(name) {
		return errors.New("凭据名只能用字母、数字和 . _ -，以字母或数字开头，最长 64 个字符")
	}
	return nil
}

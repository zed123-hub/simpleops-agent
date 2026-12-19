package inventory

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// 本文件让项目管理者在网页上修改资源登记（新增、修改、删除主机 / 中间件 / MCP 服务 / 环境 / 项目）。
//
// 每次修改都走同一条路：
//
//	复制当前登记 → 在副本上改 → 完整校验 → 备份旧文件 → 写新文件（先写临时文件再改名）→ 换上新登记 → 通知其它模块
//
// 校验不通过就什么都不改，并把所有问题一次性返回给页面。

// 资源种类（Change.Kind）。
const (
	KindProject     = "project"
	KindEnvironment = "environment"
	KindHost        = "host"
	KindMiddleware  = "middleware"
	KindMCPServer   = "mcp_server"
	KindAlertSource = "alert_source"
)

// 修改方式（Change.Op）。
const (
	OpAdd    = "add"
	OpUpdate = "update"
	OpDelete = "delete"
)

// maxBackups 是最多保留的备份份数，超出时删除最旧的。
const maxBackups = 20

// Change 描述一次修改。
type Change struct {
	Op   string `json:"op"`   // add / update / delete
	Kind string `json:"kind"` // project / environment / host / middleware / mcp_server / alert_source
	// ProjectID、Environment 指明资源所在位置：
	//   project 不需要；environment 需要 ProjectID；host / middleware / mcp_server / alert_source 两个都需要。
	ProjectID   string `json:"project_id"`
	Environment string `json:"environment"`
	// ID 是要修改或删除的资源 ID（add 时不用填）。
	ID string `json:"id"`
	// Item 是资源的完整 JSON（add / update 时必填），格式和登记文件里的一样。
	Item json.RawMessage `json:"item"`
}

// ValidationError 表示修改后的登记没有通过校验，Problems 是全部问题。
type ValidationError struct {
	Problems []string
}

func (e *ValidationError) Error() string {
	return "资源登记校验失败：" + strings.Join(e.Problems, "；")
}

// Editor 负责修改资源登记并保存到文件。
type Editor struct {
	mu       sync.Mutex // 同一时间只处理一个修改，避免两个人同时改互相覆盖
	inv      *Inventory
	path     string
	onChange func() // 登记换上新内容后调用，例如关闭旧的 MCP 连接
	// SingleProject：一套 SimpleOps Agent 只管一个项目——不能新增项目、不能删掉最后一个、项目 ID 不能改
	// （改名字和描述可以）。要管别的项目就另装一套。知识库平台的“项目和库”不限（一个平台可以给几套 Agent 用）。
	SingleProject bool
}

// NewEditor 创建编辑器。path 是登记文件路径，onChange 可以为 nil。
func NewEditor(inv *Inventory, path string, onChange func()) *Editor {
	return &Editor{inv: inv, path: path, onChange: onChange}
}

// Path 返回登记文件路径。
func (e *Editor) Path() string { return e.path }

// Writable 检查登记文件能否被修改，不能时返回原因（页面据此提示“只能查看”）。
func (e *Editor) Writable() error {
	dir := filepath.Dir(e.path)
	probe, err := os.CreateTemp(dir, ".write-test-*")
	if err != nil {
		return fmt.Errorf("目录 %s 不可写：%w", dir, err)
	}
	probe.Close()
	os.Remove(probe.Name())
	if info, err := os.Stat(e.path); err == nil && info.Mode().Perm()&0o200 == 0 {
		return fmt.Errorf("文件 %s 是只读的", e.path)
	}
	return nil
}

// Document 返回当前登记的完整 JSON（格式化好的），给页面的“高级：编辑完整 JSON”使用。
// 登记里只有凭据引用，没有明文凭据，可以直接返回。
func (e *Editor) Document() ([]byte, error) {
	return encodeFile(*e.inv.current())
}

// ReplaceAll 用一份完整的登记 JSON 替换现有登记。
// 返回这次保存里 stdio MCP 服务的变化（调用方据此记操作日志，见 stdio_changes.go）。
func (e *Editor) ReplaceAll(raw []byte) ([]StdioMCPChange, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	var file File
	if err := decodeStrict(raw, &file); err != nil {
		return nil, &ValidationError{Problems: []string{"JSON 格式错误：" + err.Error()}}
	}
	return e.save(file)
}

// Apply 执行一次修改。返回值同 ReplaceAll。
func (e *Editor) Apply(change Change) ([]StdioMCPChange, error) {
	e.mu.Lock()
	defer e.mu.Unlock()

	file, err := cloneFile(*e.inv.current())
	if err != nil {
		return nil, err
	}
	if err := applyChange(&file, change); err != nil {
		return nil, &ValidationError{Problems: []string{err.Error()}}
	}
	return e.save(file)
}

// save 校验、备份、写文件，然后换上新登记，返回 stdio MCP 服务的变化。调用方必须持有 e.mu
// （所以前后两份登记之间不会夹进别人的修改，变化算得准）。
func (e *Editor) save(file File) ([]StdioMCPChange, error) {
	old := *e.inv.current()
	if problems := validate(file); len(problems) > 0 {
		return nil, &ValidationError{Problems: problems}
	}
	if e.SingleProject {
		if problem := checkSingleProject(old, file); problem != "" {
			return nil, &ValidationError{Problems: []string{problem}}
		}
	}
	raw, err := encodeFile(file)
	if err != nil {
		return nil, err
	}
	if err := e.backup(); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(e.path, raw, 0o640); err != nil {
		return nil, err
	}
	e.inv.file.Store(&file)
	if e.onChange != nil {
		e.onChange()
	}
	return diffStdioMCP(old, file), nil
}

// 一套 Agent 只管一个项目时拒绝修改的原因。
const (
	msgSecondProject = "一套 SimpleOps Agent 只管一个项目：要管别的项目，请另装一套（可以共用同一个数据库服务和知识库平台）"
	msgNoProject     = "项目不能删：一套 SimpleOps Agent 管一个项目，至少要留一个"
)

// checkSingleProject 检查新登记是否守住“一个项目”：不能出现原来没有的项目 ID，至少留一个。
// 原来就有几个项目的老登记（以前的版本允许多个）可以删到一个，不能再加。
func checkSingleProject(old, next File) string {
	if len(next.Projects) == 0 {
		return msgNoProject
	}
	known := map[string]bool{}
	for _, p := range old.Projects {
		known[p.ID] = true
	}
	for _, p := range next.Projects {
		if !known[p.ID] {
			if len(old.Projects) == 1 && len(next.Projects) == 1 {
				return fmt.Sprintf("项目 ID 建好后不能改（会话、任务、操作日志都用它指向项目）：现在是 %s。名字和描述可以改", old.Projects[0].ID)
			}
			return msgSecondProject
		}
	}
	if len(old.Projects) <= 1 && len(next.Projects) > 1 {
		return msgSecondProject
	}
	return ""
}

// backup 把当前文件复制到同目录的 inventory-backups/ 下，并只保留最近 maxBackups 份。
func (e *Editor) backup() error {
	current, err := os.ReadFile(e.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil // 第一次保存，没有可备份的
	}
	if err != nil {
		return fmt.Errorf("读取旧的登记文件失败：%w", err)
	}
	dir := filepath.Join(filepath.Dir(e.path), "inventory-backups")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("创建备份目录失败：%w", err)
	}
	// 文件名精确到微秒；同一微秒内连续修改时往后顺延 1 微秒，保证每次修改都有自己的备份、按名字排序仍是时间顺序。
	t := time.Now()
	name := ""
	for {
		name = "inventory-" + t.Format("20060102-150405.000000") + ".json"
		if _, err := os.Stat(filepath.Join(dir, name)); errors.Is(err, os.ErrNotExist) {
			break
		}
		t = t.Add(time.Microsecond)
	}
	if err := os.WriteFile(filepath.Join(dir, name), current, 0o640); err != nil {
		return fmt.Errorf("备份登记文件失败：%w", err)
	}

	entries, err := filepath.Glob(filepath.Join(dir, "inventory-*.json"))
	if err != nil {
		return nil
	}
	sort.Strings(entries) // 文件名里是时间，按名字排序就是按时间排序
	for len(entries) > maxBackups {
		os.Remove(entries[0])
		entries = entries[1:]
	}
	return nil
}

// applyChange 在 file 上执行修改（file 是副本，失败了直接丢弃）。
func applyChange(file *File, change Change) error {
	if change.Op != OpAdd && change.Op != OpUpdate && change.Op != OpDelete {
		return fmt.Errorf("op 只能是 add、update 或 delete")
	}
	if change.Op != OpDelete && len(bytes.TrimSpace(change.Item)) == 0 {
		return fmt.Errorf("缺少 item（资源的 JSON）")
	}
	if change.Op != OpAdd && change.ID == "" {
		return fmt.Errorf("缺少 id（要修改或删除哪个资源）")
	}

	switch change.Kind {
	case KindProject:
		return editList(&file.Projects, change, func(p Project) string { return p.ID })
	case KindEnvironment:
		project, err := findProject(file, change.ProjectID)
		if err != nil {
			return err
		}
		return editList(&project.Environments, change, func(env Environment) string { return env.ID })
	case KindHost, KindMiddleware, KindMCPServer, KindAlertSource:
		env, err := findEnvironment(file, change.ProjectID, change.Environment)
		if err != nil {
			return err
		}
		switch change.Kind {
		case KindHost:
			return editList(&env.Hosts, change, func(h Host) string { return h.ID })
		case KindMiddleware:
			return editList(&env.Middlewares, change, func(m Middleware) string { return m.ID })
		case KindAlertSource:
			return editList(&env.AlertSources, change, func(a AlertSource) string { return a.ID })
		default:
			return editList(&env.MCPServers, change, func(s MCPServer) string { return s.ID })
		}
	default:
		return fmt.Errorf("kind 只能是 project、environment、host、middleware、mcp_server 或 alert_source")
	}
}

// editList 对一个资源列表做增、改、删。idOf 取出资源的 ID。
//
// 修改时不允许改 ID：会话、证据都用 ID 指向资源，改 ID 等于换了一个资源，请先删除再新增。
func editList[T any](list *[]T, change Change, idOf func(T) string) error {
	index := -1
	for i, item := range *list {
		if idOf(item) == change.ID {
			index = i
			break
		}
	}

	if change.Op == OpDelete {
		if index < 0 {
			return fmt.Errorf("没有找到 %s %q", kindName(change.Kind), change.ID)
		}
		*list = append((*list)[:index], (*list)[index+1:]...)
		return nil
	}

	var item T
	if err := decodeStrict(change.Item, &item); err != nil {
		return fmt.Errorf("%s 的 JSON 有误：%w", kindName(change.Kind), err)
	}
	newID := idOf(item)

	if change.Op == OpAdd {
		for _, existing := range *list {
			if idOf(existing) == newID {
				return fmt.Errorf("%s ID %q 已存在，请换一个 ID，或者改用“编辑”", kindName(change.Kind), newID)
			}
		}
		*list = append(*list, item)
		return nil
	}

	// OpUpdate
	if index < 0 {
		return fmt.Errorf("没有找到 %s %q", kindName(change.Kind), change.ID)
	}
	if newID != change.ID {
		return fmt.Errorf("修改时不能改 ID（%q → %q），请删除后重新新增", change.ID, newID)
	}
	(*list)[index] = item
	return nil
}

// findProject 在 file 里找项目，返回可修改的指针。
func findProject(file *File, projectID string) (*Project, error) {
	for i := range file.Projects {
		if file.Projects[i].ID == projectID {
			return &file.Projects[i], nil
		}
	}
	return nil, fmt.Errorf("没有找到项目 %q", projectID)
}

// findEnvironment 在 file 里找环境，返回可修改的指针。
func findEnvironment(file *File, projectID, envID string) (*Environment, error) {
	project, err := findProject(file, projectID)
	if err != nil {
		return nil, err
	}
	for i := range project.Environments {
		if project.Environments[i].ID == envID {
			return &project.Environments[i], nil
		}
	}
	return nil, fmt.Errorf("项目 %q 里没有环境 %q", projectID, envID)
}

// kindName 把资源种类翻译成中文，用在提示里。
func kindName(kind string) string {
	switch kind {
	case KindProject:
		return "项目"
	case KindEnvironment:
		return "环境"
	case KindHost:
		return "主机"
	case KindMiddleware:
		return "中间件"
	case KindMCPServer:
		return "MCP 服务"
	case KindAlertSource:
		return "告警来源"
	}
	return kind
}

// decodeStrict 解析 JSON，遇到不认识的字段就报错（和加载登记文件时的规则一致）。
func decodeStrict(raw []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	if decoder.More() {
		return fmt.Errorf("JSON 后面还有多余的内容")
	}
	return nil
}

// cloneFile 深拷贝一份登记（经 JSON 转一圈，简单可靠）。
func cloneFile(file File) (File, error) {
	raw, err := json.Marshal(file)
	if err != nil {
		return File{}, err
	}
	var copied File
	err = json.Unmarshal(raw, &copied)
	return copied, err
}

// encodeFile 把登记格式化成易读的 JSON（两个空格缩进，中文不转义）。
func encodeFile(file File) ([]byte, error) {
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(file); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// writeFileAtomic 先写到同目录的临时文件，再改名覆盖目标文件。
// 这样即使写到一半断电，原文件也是完整的。
func writeFileAtomic(path string, data []byte, perm os.FileMode) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".inventory-*.tmp")
	if err != nil {
		return fmt.Errorf("写登记文件失败：%w", err)
	}
	defer os.Remove(tmp.Name()) // 改名成功后这个文件已不存在，删除会静默失败
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("写登记文件失败：%w", err)
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return fmt.Errorf("写登记文件失败：%w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("写登记文件失败：%w", err)
	}
	if err := os.Chmod(tmp.Name(), perm); err != nil {
		return fmt.Errorf("设置登记文件权限失败：%w", err)
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return fmt.Errorf("保存登记文件失败：%w", err)
	}
	return nil
}

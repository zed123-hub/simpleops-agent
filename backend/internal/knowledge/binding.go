package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 这套 Agent 和知识库平台怎么对上（用户 12-14 定）：
//   - 知识库平台发一个令牌给这套 Agent（可以限定只允许哪些项目）；
//   - Agent 的“设定 › 知识库”里选对应知识库平台的哪个项目（不选 = 自动：同 ID 的项目，或者令牌只能看到一个项目时用它）；
//   - 侧栏“知识库”页里，管理员给每个 Agent 环境选查哪个环境库（不选 = 同 ID 的环境库，没有就只查通用库）。
//     项目通用库总是一起查。
// Agent 的项目 ID、环境 ID 不必和知识库平台的一样。检索、发布复盘和开发资料、来源预览都按这里换算。
// 这套对应只给自家知识库用；别人的知识库在资源管理里按环境登记 MCP，不进这里。

// NoLibrary 表示这个环境不查环境库，只查项目通用库。
const NoLibrary = "-"

// Target 是一个 Agent 环境在知识库平台上对应的项目和环境库。
type Target struct {
	Project string `json:"project"`          // 知识库平台的项目 ID
	Library string `json:"library"`          // 环境库 ID；空 = 只查通用库
	Chosen  bool   `json:"chosen,omitempty"` // 管理员选过（不是按同 ID 自动对上的）
	// Problem 说明对不上的地方（例如知识库平台没有这个项目），页面上提示。
	Problem string `json:"problem,omitempty"`
}

// findProject 在项目列表里找一个项目。
func findProject(list []KBProject, id string) *KBProject {
	for i := range list {
		if list[i].ID == id {
			return &list[i]
		}
	}
	return nil
}

func (p *KBProject) hasEnvironment(id string) bool {
	for _, e := range p.Environments {
		if e.ID == id {
			return true
		}
	}
	return false
}

// Target 换算 Agent 的项目环境 → 知识库平台的项目和环境库。连不上知识库平台时按同 ID 算（检索时平台会报具体原因）。
func (p *Platform) Target(ctx context.Context, scope inventory.Scope) Target {
	v, _, _, err := p.read(ctx)
	if err != nil {
		return Target{Project: scope.ProjectID, Library: scope.Environment}
	}
	info, infoErr := p.Info(ctx)
	var projects []KBProject
	if infoErr == nil {
		projects = info.Projects
	}
	return resolveTarget(v, projects, infoErr == nil, scope)
}

// resolveTarget 是 Target 的计算部分（单独拿出来好测）。known 表示 projects 是从知识库平台读到的。
func resolveTarget(v saved, projects []KBProject, known bool, scope inventory.Scope) Target {
	t := Target{Project: v.Project}
	if t.Project == "" {
		switch {
		case !known || findProject(projects, scope.ProjectID) != nil:
			t.Project = scope.ProjectID
		case len(projects) == 1:
			t.Project = projects[0].ID
		default:
			t.Project = scope.ProjectID
			t.Problem = fmt.Sprintf("知识库平台上没有项目 %q，请在“设定 › 知识库”里选对应哪个项目", scope.ProjectID)
		}
	}
	project := findProject(projects, t.Project)
	if known && project == nil && t.Problem == "" {
		t.Problem = fmt.Sprintf("令牌看不到知识库项目 %q（项目删了，或者令牌没允许这个项目）", t.Project)
	}
	if scope.Environment == "" {
		return t
	}
	chosen, ok := v.Libraries[scope.Environment]
	switch {
	case ok && chosen == NoLibrary:
		t.Chosen = true
	case ok && chosen != "":
		t.Library, t.Chosen = chosen, true
		if known && project != nil && !project.hasEnvironment(chosen) {
			t.Problem = fmt.Sprintf("选的环境库 %q 在知识库平台上已经没有了，现在只查通用库", chosen)
			t.Library = ""
		}
	case !known || (project != nil && project.hasEnvironment(scope.Environment)):
		t.Library = scope.Environment
	}
	return t
}

// SetLibrary 给一个 Agent 环境选环境库：library 为空表示恢复默认（同 ID），NoLibrary 表示只查通用库。
func (p *Platform) SetLibrary(ctx context.Context, environment, library, by string) error {
	environment, library = strings.TrimSpace(environment), strings.TrimSpace(library)
	if environment == "" {
		return fmt.Errorf("%w：要说明是哪个环境", ErrInvalid)
	}
	v, _, found, err := p.read(ctx)
	if err != nil {
		return err
	}
	if !found || v.URL == "" {
		return ErrNotConfigured
	}
	if library != "" && library != NoLibrary {
		info, err := p.Info(ctx)
		if err != nil {
			return err
		}
		target := resolveTarget(v, info.Projects, true, inventory.Scope{})
		project := findProject(info.Projects, target.Project)
		if project == nil || !project.hasEnvironment(library) {
			return fmt.Errorf("%w：知识库项目 %q 里没有环境库 %q", ErrInvalid, target.Project, library)
		}
	}
	if v.Libraries == nil {
		v.Libraries = map[string]string{}
	}
	if library == "" {
		delete(v.Libraries, environment)
	} else {
		v.Libraries[environment] = library
	}
	return p.write(ctx, v, by)
}

// write 存设置（只改对应关系时用：地址和令牌不变，不用重连）。
func (p *Platform) write(ctx context.Context, v saved, by string) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	r := settingRow{Name: settingsRow, Value: raw, UpdatedBy: by, UpdatedAt: time.Now().UTC()}
	return p.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "name"}},
		DoUpdates: clause.AssignmentColumns([]string{"value", "updated_by", "updated_at"}),
	}).Create(&r).Error
}

// Binding 是侧栏“知识库”页要的：知识库平台的项目、每个 Agent 环境对应的环境库。
type Binding struct {
	Configured bool              `json:"configured"`
	PublicURL  string            `json:"public_url,omitempty"`
	Error      string            `json:"error,omitempty"`
	Project    *KBProject        `json:"project,omitempty"` // 对应的知识库项目（找不到时为空）
	Targets    map[string]Target `json:"targets"`           // Agent 环境 ID → 对应的项目和环境库
}

// Binding 按 Agent 的全部环境算出对应关系。
func (p *Platform) Binding(ctx context.Context, scopes []inventory.ScopeSummary) (*Binding, error) {
	b := &Binding{Targets: map[string]Target{}}
	if !p.Configured(ctx) {
		return b, nil
	}
	b.Configured = true
	v, _, _, err := p.read(ctx)
	if err != nil {
		return nil, err
	}
	info, infoErr := p.Info(ctx)
	var projects []KBProject
	if infoErr != nil {
		b.Error = infoErr.Error()
	} else {
		projects, b.PublicURL = info.Projects, info.PublicURL
	}
	for _, s := range scopes {
		t := resolveTarget(v, projects, infoErr == nil, s.Scope)
		b.Targets[s.Environment] = t
		if b.Project == nil {
			b.Project = findProject(projects, t.Project)
		}
	}
	return b, nil
}

// MapLibrary 把 Agent 的“哪个库”（项目 + 环境，环境空是通用库）换成知识库平台的。
// 环境库对不上（这个环境只查通用库）时 env 返回空、ok 为 false。
func (p *Platform) MapLibrary(ctx context.Context, projectID, environment string) (project, env string, ok bool) {
	t := p.Target(ctx, inventory.Scope{ProjectID: projectID, Environment: environment})
	if environment == "" {
		return t.Project, "", true
	}
	return t.Project, t.Library, t.Library != ""
}

// ErrNoEnvLibrary 表示这个 Agent 环境没有对应的环境库（只查通用库），写不进环境库。
var ErrNoEnvLibrary = errors.New("这个环境在知识库平台上没有对应的环境库（只查通用库）：管理员在侧栏“知识库”页里给它选一个")

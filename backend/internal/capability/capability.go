// Package capability 是“设定”页面里的工具开关：哪些内置工具、MCP 接入、MCP 工具在某个项目环境里停用。
//
// 开关只能收紧，不能放宽：
//
//   - 内置工具本来就只读（只读命令有白名单），停用后模型连这个工具都看不到；
//   - MCP 工具的上限是资源登记里 allowed_tools 逐个列出的那些，这里只能从中再关掉一部分，
//     不能打开没登记的工具，也不能把只读接入变成可操作。
//
// 数据库里只记“停用”：一行记录表示某一项被停用，没有记录就是启用。
// 这样新登记的 MCP 接入、新加的内置工具默认就能用，不需要先去资源管理里打开。
package capability

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// 开关的种类（Disabled.Kind）。
const (
	KindBuiltinTool = "builtin_tool" // 内置工具，Target 是工具名，例如 run_readonly_command
	KindMCPServer   = "mcp_server"   // 整个 MCP 接入，Target 是接入 ID，例如 grafana-mcp
	KindMCPTool     = "mcp_tool"     // MCP 接入里的一个工具，Target 是“接入ID/工具名”
	KindFeature     = "feature"      // 环境级的功能开关，Target 见下面的 Feature* 常量
)

// 环境级的功能开关（KindFeature 的 Target），默认开，停用后记一行。
const (
	// FeatureInvestigationSkills 是“使用调查技能”：调查和任务按签名匹配调查技能（设计文档“调查经验沉淀与复用”）。
	// 现在先留开关，匹配本身以后做；评测可以用它做开 / 关对比。
	FeatureInvestigationSkills = "investigation_skills"
)

// Disabled 是一条“已停用”记录。
type Disabled struct {
	ID          uint   `gorm:"primaryKey"`
	ProjectID   string `gorm:"uniqueIndex:idx_capability_item;not null"`
	Environment string `gorm:"uniqueIndex:idx_capability_item;not null"`
	Kind        string `gorm:"uniqueIndex:idx_capability_item;not null"`
	Target      string `gorm:"uniqueIndex:idx_capability_item;not null"`
	// DisabledBy 是在页面上停用它的人（页面上填的操作人，可以为空），方便以后查是谁关的。
	DisabledBy string
	CreatedAt  time.Time
}

// TableName 指定表名。
func (Disabled) TableName() string { return "capability_disabled" }

// MCPToolTarget 拼出 MCP 工具开关的 Target：“接入ID/工具名”。
func MCPToolTarget(serverID, tool string) string { return serverID + "/" + tool }

// Set 是一个项目环境里全部“已停用”的项，每轮对话开始时查一次，工具据此决定装哪些。
// 零值（或 nil）表示全部启用。
type Set struct {
	items map[string]bool // key 是 Kind + "\x00" + Target
}

func setKey(kind, target string) string { return kind + "\x00" + target }

// BuiltinDisabled 报告内置工具是否被停用。
func (s *Set) BuiltinDisabled(name string) bool {
	return s != nil && s.items[setKey(KindBuiltinTool, name)]
}

// ServerDisabled 报告整个 MCP 接入是否被停用。
func (s *Set) ServerDisabled(serverID string) bool {
	return s != nil && s.items[setKey(KindMCPServer, serverID)]
}

// MCPToolDisabled 报告 MCP 接入里的某个工具是否被停用（接入整体停用也算）。
func (s *Set) MCPToolDisabled(serverID, tool string) bool {
	return s.ServerDisabled(serverID) || (s != nil && s.items[setKey(KindMCPTool, MCPToolTarget(serverID, tool))])
}

// FeatureDisabled 报告环境级的功能开关是否被关掉（默认开）。
func (s *Set) FeatureDisabled(name string) bool {
	return s != nil && s.items[setKey(KindFeature, name)]
}

// Service 读写开关。
type Service struct {
	db        *gorm.DB
	inventory *inventory.Inventory
	// VendorDocsOn 返回“设定 › 联网资料”是否打开（为 nil 当作没打开）。没打开时工具清单里不列查外部官方资料。
	VendorDocsOn func() bool
}

// NewService 创建开关服务。
func NewService(db *gorm.DB, inv *inventory.Inventory) *Service {
	return &Service{db: db, inventory: inv}
}

// Load 读出一个项目环境里全部已停用的项。
func (s *Service) Load(ctx context.Context, scope inventory.Scope) (*Set, error) {
	var rows []Disabled
	err := s.db.WithContext(ctx).
		Where("project_id = ? AND environment = ?", scope.ProjectID, scope.Environment).
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取工具开关失败: %w", err)
	}
	set := &Set{items: map[string]bool{}}
	for _, r := range rows {
		set.items[setKey(r.Kind, r.Target)] = true
	}
	return set, nil
}

// Change 是页面上的一次开关操作。
type Change struct {
	Kind     string `json:"kind"`
	Target   string `json:"target"`
	Enabled  bool   `json:"enabled"`
	Operator string `json:"operator"`
}

// ErrInvalid 表示开关操作不合法（例如想打开一个没登记的 MCP 工具）。
var ErrInvalid = errors.New("开关操作不合法")

// Apply 执行一次开关操作。只能操作内置工具和资源登记里已有的 MCP 接入、allowed_tools 里的工具。
func (s *Service) Apply(ctx context.Context, scope inventory.Scope, c Change) error {
	if err := s.validate(scope, c); err != nil {
		return err
	}
	where := Disabled{ProjectID: scope.ProjectID, Environment: scope.Environment, Kind: c.Kind, Target: c.Target}
	db := s.db.WithContext(ctx)
	if c.Enabled {
		// 启用 = 删掉“已停用”记录。
		return db.Where(&where).Delete(&Disabled{}).Error
	}
	row := where
	row.DisabledBy = strings.TrimSpace(c.Operator)
	// 已经停用过的再点一次停用，不报错，也不重复记。
	return db.Where(&where).FirstOrCreate(&row).Error
}

// validate 检查开关指向的东西确实存在，并且允许被关掉。
func (s *Service) validate(scope inventory.Scope, c Change) error {
	env, err := s.inventory.Environment(scope)
	if err != nil {
		return err
	}
	switch c.Kind {
	case KindBuiltinTool:
		info, ok := builtinByName(c.Target)
		if !ok {
			return fmt.Errorf("%w：没有叫 %q 的内置工具", ErrInvalid, c.Target)
		}
		if info.Locked {
			return fmt.Errorf("%w：%s 是基础工具（%s），不能停用", ErrInvalid, info.Label, info.LockedReason)
		}
		return nil
	case KindMCPServer:
		if findServer(env, c.Target) == nil {
			return fmt.Errorf("%w：资源登记里没有 MCP 接入 %q", ErrInvalid, c.Target)
		}
		return nil
	case KindMCPTool:
		serverID, tool, ok := strings.Cut(c.Target, "/")
		server := findServer(env, serverID)
		if !ok || server == nil {
			return fmt.Errorf("%w：资源登记里没有 MCP 接入 %q", ErrInvalid, serverID)
		}
		for _, allowed := range server.AllowedTools {
			if allowed == tool {
				return nil
			}
		}
		// 不在 allowed_tools 里的工具本来就不能调用；这里既不能打开它，也没必要关它。
		return fmt.Errorf("%w：%s 的 allowed_tools 里没有 %q，要增加工具请在资源登记里修改", ErrInvalid, serverID, tool)
	case KindFeature:
		if c.Target != FeatureInvestigationSkills {
			return fmt.Errorf("%w：没有叫 %q 的功能开关", ErrInvalid, c.Target)
		}
		return nil
	default:
		return fmt.Errorf("%w：不认识的开关种类 %q", ErrInvalid, c.Kind)
	}
}

func findServer(env *inventory.Environment, id string) *inventory.MCPServer {
	for i := range env.MCPServers {
		if env.MCPServers[i].ID == id {
			return &env.MCPServers[i]
		}
	}
	return nil
}

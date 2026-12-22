// Package toolhabit 让 Agent 自己学会“什么问题开头该带哪些工具”（docs/design/29-按需带工具说明.md，rc.12）。
//
// 接的 MCP 工具多时，每次调用模型只带一部分工具的完整说明，其余列成目录、要用时再加载（agent/tools/catalog.go）。
// 开头带对了，模型第一步就能查；带错了也不要紧，目录一直在，最多多花一步去加载。
//
// 开头带哪些靠“用出来”，不靠人写配置：每个项目接的工具、用法都不一样，不能指望项目方写说明。
// 每次回答结束（Learn），记下这类问题调用了哪些 MCP 工具、答复引用了哪些工具查到的结果；
// 下次同类问题开头（Pick）就带上引用得多的。
//
//   - 同类问题：故障自动调查按告警名、任务按任务；都没有记录时用这个环境里全部回答的记录兜底（网页对话也只用它）。
//   - 只算“答复引用了”的：查了但答复没用上的不加分。程序直接列出结果的阶段性答复（每条都带编号）不算引用。
//   - 会忘：分数按 30 天减半衰减；开头带上了、却一次都没调用，乘 0.7。环境里换了工具、问题变了，旧习惯慢慢淡掉。
//   - 只记工具名和次数，不记查询参数和结果，不会把环境里的数据存进来。
//
// 这只决定“开头带哪些工具的完整说明”，不放宽也不收紧任何权限：工具能不能用照旧由资源登记和工具开关决定。
package toolhabit

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// KeyAll 是“这个环境里的全部回答”。
const KeyAll = "*"

// AlertKey 是某个告警名的故障调查。
func AlertKey(alertName string) string { return "alert:" + strings.TrimSpace(alertName) }

// TaskKey 是某个任务的运行。
func TaskKey(taskID uint) string { return fmt.Sprintf("task:%d", taskID) }

const (
	// halfLife 是分数减半的时间。
	halfLife = 30 * 24 * time.Hour
	// unusedFactor 是开头带上了、却一次都没调用时分数乘的系数。
	unusedFactor = 0.7
	// minSpecific 是同类问题的分数至少多少才带上（被引用过一次、半个月以内的都够）。
	minSpecific = 0.5
	// minGeneral 是环境里全部回答的分数至少多少才拿来兜底（要被引用过好几次，偶尔用一次的不算常用）。
	minGeneral = 2.0
	// forgetAfter 是多久没更新、分数又已经很低的记录删掉。
	forgetAfter = 180 * 24 * time.Hour
)

// Habit 是“某个环境里某类问题用某个工具”的记录。
type Habit struct {
	ID          uint       `gorm:"primaryKey"`
	ProjectID   string     `gorm:"not null"`
	Environment string     `gorm:"not null"`
	Key         string     `gorm:"not null"` // KeyAll、AlertKey(...)、TaskKey(...)
	Tool        string     `gorm:"not null"` // 交给模型的工具名，例如 mcp_k8s__pods_get
	Score       float64    `gorm:"not null"` // updated_at 那一刻的分数，读的时候按经过的时间衰减（decayed）
	Cited       int        `gorm:"not null"` // 答复引用过几次（累计）
	Calls       int        `gorm:"not null"` // 调用过几次（累计）
	CitedAt     *time.Time // 最近一次被引用
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

// TableName 指定表名。
func (Habit) TableName() string { return "tool_habits" }

// decayed 返回现在的分数。
func (h Habit) decayed(now time.Time) float64 {
	age := now.Sub(h.UpdatedAt)
	if age <= 0 {
		return h.Score
	}
	return h.Score * math.Pow(0.5, float64(age)/float64(halfLife))
}

// Store 读写 tool_habits。
type Store struct {
	db  *gorm.DB
	now func() time.Time
}

// New 创建 Store。
func New(db *gorm.DB) *Store { return &Store{db: db, now: time.Now} }

// Pick 从 candidates（本轮可用的 MCP 工具名）里挑开头要带完整说明的工具，最多 limit 个：
// 先按 keys（同类问题）挑分数够的；keys 为空（网页对话）或同类的不够时，再用这个环境里全部回答的记录补，
// 补的最多 limit/2 个。返回的 ToolUse.Why 写着为什么带它，记进答复的来源给人看。
func (s *Store) Pick(ctx context.Context, scope inventory.Scope, keys, candidates []string, limit int) ([]evidence.ToolUse, error) {
	if s == nil || limit <= 0 || len(candidates) == 0 {
		return nil, nil
	}
	var rows []Habit
	err := s.db.WithContext(ctx).
		Where("project_id = ? AND environment = ? AND key IN ? AND tool IN ?", scope.ProjectID, scope.Environment,
			append(cleanKeys(keys), KeyAll), candidates).
		Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("读取工具使用记录失败: %w", err)
	}
	now := s.now()
	type total struct {
		tool  string
		score float64
		cited int
	}
	specific, general := map[string]*total{}, map[string]*total{}
	for _, h := range rows {
		m := specific
		if h.Key == KeyAll {
			m = general
		}
		t := m[h.Tool]
		if t == nil {
			t = &total{tool: h.Tool}
			m[h.Tool] = t
		}
		t.score += h.decayed(now)
		t.cited += h.Cited
	}
	rank := func(m map[string]*total, min float64) []*total {
		var out []*total
		for _, t := range m {
			if t.score >= min {
				out = append(out, t)
			}
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].score != out[j].score {
				return out[i].score > out[j].score
			}
			return out[i].tool < out[j].tool
		})
		return out
	}

	var picks []evidence.ToolUse
	taken := map[string]bool{}
	what := sameKindLabel(keys)
	for _, t := range rank(specific, minSpecific) {
		if len(picks) >= limit {
			break
		}
		taken[t.tool] = true
		picks = append(picks, evidence.ToolUse{Name: t.tool, How: evidence.ToolFromLearned,
			Why: fmt.Sprintf("%s引用过 %d 次", what, t.cited)})
	}
	fill := min(limit/2, limit-len(picks))
	for _, t := range rank(general, minGeneral) {
		if fill <= 0 {
			break
		}
		if taken[t.tool] {
			continue
		}
		fill--
		picks = append(picks, evidence.ToolUse{Name: t.tool, How: evidence.ToolFromLearned,
			Why: fmt.Sprintf("这个环境里的答复常用（引用过 %d 次）", t.cited)})
	}
	return picks, nil
}

// sameKindLabel 是“同类问题”给人看的说法。
func sameKindLabel(keys []string) string {
	for _, k := range keys {
		switch {
		case strings.HasPrefix(k, "alert:"):
			return "同类告警以前的调查"
		case strings.HasPrefix(k, "task:"):
			return "这个任务以前的运行"
		}
	}
	return "同类问题以前的答复"
}

// Outcome 是一次回答用了哪些工具。都是交给模型的工具名，只放 MCP 工具（内置工具一直都带着，不用学）。
type Outcome struct {
	Called    []string // 调用过的
	Cited     []string // 答复引用了它查到的结果的（是 Called 的一部分）
	Preloaded []string // 按学到的记录开头带上的（没调用的要减分）
}

// Learn 把一次回答的结果记进 keys（同类问题）和 KeyAll（这个环境里全部回答）。
func (s *Store) Learn(ctx context.Context, scope inventory.Scope, keys []string, o Outcome) error {
	if s == nil || (len(o.Called) == 0 && len(o.Preloaded) == 0) {
		return nil
	}
	now := s.now()
	cited, called := set(o.Cited), set(o.Called)
	tools := uniq(append(append(append([]string{}, o.Called...), o.Cited...), o.Preloaded...))
	keys = append(cleanKeys(keys), KeyAll)
	return s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var rows []Habit
		if err := tx.Where("project_id = ? AND environment = ? AND key IN ? AND tool IN ?",
			scope.ProjectID, scope.Environment, keys, tools).Find(&rows).Error; err != nil {
			return err
		}
		existing := map[string]Habit{}
		for _, h := range rows {
			existing[h.Key+"\x00"+h.Tool] = h
		}
		var save []Habit
		for _, key := range keys {
			for _, tool := range tools {
				h, ok := existing[key+"\x00"+tool]
				if !ok {
					if !called[tool] { // 没调用过、也没有旧记录：没什么可记的
						continue
					}
					h = Habit{ProjectID: scope.ProjectID, Environment: scope.Environment, Key: key, Tool: tool, CreatedAt: now}
				}
				h.Score = h.decayed(now)
				switch {
				case cited[tool]:
					h.Score++
					h.Cited++
					h.Calls++
					h.CitedAt = &now
				case called[tool]:
					h.Calls++
				default: // 开头带上了、却一次都没调用
					h.Score *= unusedFactor
				}
				h.UpdatedAt = now
				h.ID = 0 // 按唯一索引（环境、类、工具）更新或新建，不按主键
				save = append(save, h)
			}
		}
		if len(save) > 0 {
			// 两个回答同时结束、都要新建同一条记录时，后写的覆盖先写的（少算一次没关系，不报错）
			err := tx.Clauses(clause.OnConflict{
				Columns:   []clause.Column{{Name: "project_id"}, {Name: "environment"}, {Name: "key"}, {Name: "tool"}},
				DoUpdates: clause.AssignmentColumns([]string{"score", "cited", "calls", "cited_at", "updated_at"}),
			}).Create(&save).Error
			if err != nil {
				return err
			}
		}
		// 顺手忘掉很久没更新、分数已经很低的记录
		return tx.Where("project_id = ? AND environment = ? AND updated_at < ? AND score < ?",
			scope.ProjectID, scope.Environment, now.Add(-forgetAfter), 0.5).Delete(&Habit{}).Error
	})
}

// cleanKeys 去掉空的、重复的和 KeyAll（KeyAll 由调用的地方自己加）。
func cleanKeys(keys []string) []string {
	var out []string
	seen := map[string]bool{KeyAll: true}
	for _, k := range keys {
		k = strings.TrimSpace(k)
		if k == "" || strings.HasSuffix(k, ":") || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, k)
	}
	return out
}

func set(items []string) map[string]bool {
	m := make(map[string]bool, len(items))
	for _, it := range items {
		m[it] = true
	}
	return m
}

func uniq(items []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, it := range items {
		if it != "" && !seen[it] {
			seen[it] = true
			out = append(out, it)
		}
	}
	return out
}

// keysKey 是放在 context 里的“同类问题”的键。
type keysKey struct{}

// WithKeys 把这次回答属于哪类问题放进 context（故障调查、任务在调用对话服务之前放），对话服务结束时据此记录。
func WithKeys(ctx context.Context, keys ...string) context.Context {
	return context.WithValue(ctx, keysKey{}, append(KeysFrom(ctx), keys...))
}

// KeysFrom 取出 context 里的“同类问题”，没有时为空（网页对话）。
func KeysFrom(ctx context.Context) []string {
	keys, _ := ctx.Value(keysKey{}).([]string)
	return append([]string(nil), keys...)
}

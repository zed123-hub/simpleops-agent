package task

import (
	"context"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// SkillMatcher 按“同类问题的签名”和环境找该用的调查技能（设计文档“调查经验沉淀与复用”一节）：
// 每种故障一个调查技能，按告警名、对象类型、环境匹配，人审核后才生效；没有匹配的技能时走通用调查。
//
// 现在只留这个口子，返回空；以后做技能经验时换成真正的实现，内置任务“新故障自动调查”以后也走这里。
// 真正的实现要先看环境的“使用调查技能”开关（capability.FeatureInvestigationSkills，默认开），关了就返回空，
// 评测时用这个开关做有无技能的对比。
type SkillMatcher interface {
	// Match 返回要固定加载的技能 ID。signature 例如 task:12、alert:DemoHostMemoryHigh@host。
	Match(ctx context.Context, signature string, scope inventory.Scope) []uint
}

// NoMatcher 不匹配任何技能，是现在的默认实现。
type NoMatcher struct{}

// Match 总是返回空。
func (NoMatcher) Match(context.Context, string, inventory.Scope) []uint { return nil }

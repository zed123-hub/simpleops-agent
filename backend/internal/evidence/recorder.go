package evidence

import (
	"fmt"
	"sync"
	"time"
)

// Recorder 记录一轮对话里产生的所有证据，并负责编号。
//
// 每轮对话新建一个 Recorder，用完即丢。
// 大模型可能一次要求同时调用多个工具，工具会并发执行，所以这里要加锁。
type Recorder struct {
	mu     sync.Mutex
	items  []Evidence
	skills []SkillUse
	now    func() time.Time // 方便测试时固定时间
}

// NewRecorder 创建一个空的证据记录器。
func NewRecorder() *Recorder {
	return &Recorder{now: time.Now}
}

// Add 登记一条证据，自动分配编号和查询时间（如果没填），返回带编号的证据。
func (r *Recorder) Add(item Evidence) Evidence {
	r.mu.Lock()
	defer r.mu.Unlock()

	item.ID = fmt.Sprintf("E%d", len(r.items)+1)
	if item.QueriedAt.IsZero() {
		item.QueriedAt = r.now()
	}
	r.items = append(r.items, item)
	return item
}

// All 返回目前为止的全部证据（副本，调用方修改不会影响记录器）。
func (r *Recorder) All() []Evidence {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Evidence(nil), r.items...)
}

// UseSkill 记下本轮用到的一个技能。同一个技能只记一次（先记的那次说明它是怎么来的）。
func (r *Recorder) UseSkill(skill SkillUse) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, s := range r.skills {
		if s.ID == skill.ID {
			return
		}
	}
	r.skills = append(r.skills, skill)
}

// Skills 返回本轮用到的技能（副本）。
func (r *Recorder) Skills() []SkillUse {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]SkillUse(nil), r.skills...)
}

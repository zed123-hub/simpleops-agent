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
//
// 同一段资料（知识库的同一版同一段、附件的同几行）本轮已经有了，就不再新编一个号，返回已有的那条：
// 以前两次检索命中同一段，来源里会出现两个编号指着同一段话。
// 已有的那条是从前几轮带过来的（沿用），这次又真的查到了，就改成本轮查到的（不再标“沿用”，时间换成这次的）。
func (r *Recorder) Add(item Evidence) Evidence {
	r.mu.Lock()
	defer r.mu.Unlock()

	if key := item.sameSourceKey(); key != "" {
		for i := range r.items {
			if r.items[i].sameSourceKey() != key {
				continue
			}
			if r.items[i].carried() && !item.carried() {
				r.items[i].Reused, r.items[i].Auto = false, false
				r.items[i].QueriedAt = item.QueriedAt
				if r.items[i].QueriedAt.IsZero() {
					r.items[i].QueriedAt = r.now()
				}
			}
			return r.items[i]
		}
	}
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

// sameSourceKey 是判断“是不是同一段资料”的键：知识库按来源、文档、版本、段落；附件按附件和行号。
// 只有查询成功的资料才合并；指标、命令这类每次查的结果都可能不同，返回空（不合并）。
func (e Evidence) sameSourceKey() string {
	if e.Status != StatusOK {
		return ""
	}
	switch {
	case e.Knowledge != nil:
		k := e.Knowledge
		return fmt.Sprintf("kb:%s:%s:%d:%d:%d", k.Source, k.ExternalID, k.DocumentID, k.VersionNo, k.ChunkSeq)
	case e.Attachment != nil:
		a := e.Attachment
		return fmt.Sprintf("att:%d:%d-%d", a.ID, a.StartLine, a.EndLine)
	}
	return ""
}

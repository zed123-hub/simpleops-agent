// Package skill 是“技能”：运维人员写好的某类问题的排查步骤，Agent 遇到符合的问题时按步骤查。
//
// 一个技能有名字、适用场景（一两句话，Agent 靠它判断要不要用）和正文（Markdown 写的步骤）。
//
// 技能在哪些对话里生效，按三层决定（前一层关掉的，后一层打不开）：
//
//  1. 全局开关：设定页面里停用的技能，任何对话都不用；
//  2. 文件夹默认：给会话文件夹设的默认技能，文件夹里的会话都固定加载（新建的会话自然继承）；
//  3. 单个会话：在会话里可以再“指定”某个技能（固定加载），或“排除”某个技能（文件夹默认的也不用）。
//
// 固定加载的技能，全文直接写进系统提示词。其余启用、又没被排除的技能，只把名字和适用场景告诉 Agent，
// 由它按问题自己挑，用 load_skill 工具取回全文（自动匹配）。故障的调查会话没有文件夹，同样适用第 1、3 层和自动匹配。
//
// 本轮实际用到的技能会记下来，和来源一起显示在答复下面。
// 技能只是思路：它不能放宽只读规则，也不能替代真实查询，答复里的事实仍然必须来自工具。
package skill

import "time"

// Skill 是一个技能。
type Skill struct {
	ID uint `gorm:"primaryKey" json:"id"`
	// Name 是技能名，全局唯一。Agent 用名字加载技能，页面上也按名字显示。
	Name string `gorm:"uniqueIndex;not null" json:"name"`
	// Description 是适用场景，例如“Pod 反复重启、CrashLoopBackOff、OOMKilled”。自动匹配全靠它，要写具体。
	Description string `gorm:"not null" json:"description"`
	// Content 是排查步骤，Markdown。
	Content string `gorm:"type:text;not null" json:"content"`
	// Enabled 是全局开关。停用后任何对话都不会用到它（文件夹默认、会话指定也不行）。
	Enabled bool `gorm:"not null" json:"enabled"`
	// UpdatedBy 是最后修改它的人（页面上填的操作人，可以为空）。
	UpdatedBy string `json:"updated_by"`
	// Version 是版本号：名字、适用场景或正文每保存一次 +1，旧内容存进 skill_versions。
	// 答复和任务运行记录里记下用的是第几版，以后能比较“改了技能之后是不是查得更快”。
	Version int `gorm:"not null;default:1" json:"version"`
	// Kind、Match、EnvScope、Status 是“调查技能”预留的字段（按告警名、对象类型、环境匹配，设计文档
	// “调查经验沉淀与复用”一节），这一版只存不用：Kind 默认 general，Status 默认 active。
	Kind      string    `gorm:"not null;default:general" json:"kind"`
	Match     *string   `json:"-"`
	EnvScope  *string   `json:"-"`
	Status    string    `gorm:"not null;default:active" json:"-"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// Version 是技能被替换下来的一个旧版本（保存新内容前存的快照）。
type Version struct {
	SkillID     uint      `gorm:"primaryKey" json:"skill_id"`
	Version     int       `gorm:"primaryKey" json:"version"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Content     string    `json:"content"`
	UpdatedBy   string    `json:"updated_by"`
	SavedAt     time.Time `json:"saved_at"`
}

// TableName 指定表名。
func (Version) TableName() string { return "skill_versions" }

// FolderSkill 表示“某个文件夹默认加载某个技能”。
type FolderSkill struct {
	FolderID uint `gorm:"primaryKey"`
	SkillID  uint `gorm:"primaryKey"`
}

// 会话对某个技能的设置（ConversationSkill.Mode）。没有记录就是“跟随文件夹和自动匹配”。
const (
	ModeInclude = "include" // 指定：固定加载
	ModeExclude = "exclude" // 排除：这个会话里不用（文件夹默认的也不用，也不参与自动匹配）
	ModeInherit = "inherit" // 跟随：删除会话上的设置，只在接口参数里出现，不存库
)

// ConversationSkill 是某个会话对某个技能的设置。
type ConversationSkill struct {
	ConversationID uint   `gorm:"primaryKey"`
	SkillID        uint   `gorm:"primaryKey"`
	Mode           string `gorm:"not null"`
}

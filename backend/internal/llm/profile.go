package llm

import "time"

// profileRow 是数据库里保存的一个模型配置（表 model_profiles）。可以有多个，其中一个是默认模型。
type profileRow struct {
	ID uint `gorm:"primaryKey"`
	// Name 是自定义名称，可以留空（页面显示“厂商 · 版本”）。同一个模型配了两个 key 时用它区分。
	Name        string
	Provider    string         `gorm:"not null"`
	BaseURL     string         `gorm:"not null"`
	Model       string         `gorm:"not null"`
	ExtraFields map[string]any `gorm:"serializer:json;type:text"`
	// API 是用哪种接口：空 = Chat Completions（默认），responses = OpenAI 的 Responses 接口（见 responses.go）。
	API string `gorm:"column:api;not null;default:''"`
	// APIKeyCipher 是加密后的 API Key（见 crypto.go）。为空表示不需要 key 或 KeyFromConfig 为 true。
	APIKeyCipher string `gorm:"type:text"`
	// KeyFromConfig 为 true 表示沿用配置文件里 api_key_ref 指向的 key（用 set-model-key.sh 换 key 后重启生效）。
	KeyFromConfig bool
	// IsDefault 为 true 的是默认模型：没选模型的会话、告警自动调查都用它。始终只有一个。
	IsDefault bool
	// IsQuery 为 true 的是查询模型：查的过程用它，写结论用默认模型或会话选的模型（迁移 0031）。最多一个，可以没有。
	IsQuery bool `gorm:"column:is_query;not null;default:false"`
	// ContextWindow 是模型服务的上下文长度（token），0 表示不知道。本地模型测试时自动查到，也可以手填（迁移 0019）。
	ContextWindow int `gorm:"column:context_window;not null;default:0"`
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// TableName 指定表名。
func (profileRow) TableName() string { return "model_profiles" }

// Request 是页面提交的模型配置（新增、修改、测试、获取模型列表共用）。
type Request struct {
	// ProfileID 是正在编辑的模型（测试连接、获取模型列表时用来沿用它的 key），0 表示新增。
	ProfileID uint   `json:"profile_id"`
	Name      string `json:"name"`
	Provider  string `json:"provider"`
	BaseURL   string `json:"base_url"` // 留空用厂商默认地址
	Model     string `json:"model"`
	// APIKey 留空表示沿用已保存的 key —— 只沿用“接口地址相同”的模型的 key，见 reusableKey。
	APIKey string `json:"api_key"`
	// ExtraFields 为 null 时用厂商默认值（例如 DeepSeek 关闭思考模式）。
	ExtraFields map[string]any `json:"extra_fields"`
	// API 是用哪种接口：空或 chat = Chat Completions，responses = OpenAI 的 Responses 接口。
	API string `json:"api"`
	// MakeDefault 为 true 时新增的模型直接设为默认（第一个模型总是默认）。
	MakeDefault bool `json:"make_default"`
	// ContextWindow 是手填的上下文长度（token），0 表示不知道。本地模型测试时能查到实际值的，以查到的为准。
	ContextWindow int `json:"context_window"`
}

// ProfileView 是返回给页面的一个模型配置。永远不包含 API Key 本身。
type ProfileView struct {
	ID            uint           `json:"id"`
	Name          string         `json:"name"`
	DisplayName   string         `json:"display_name"` // 自定义名称，或“厂商 · 版本”
	Provider      string         `json:"provider"`
	ProviderName  string         `json:"provider_name"`
	BaseURL       string         `json:"base_url"`
	Model         string         `json:"model"`
	ExtraFields   map[string]any `json:"extra_fields,omitempty"`
	API           string         `json:"api"` // 空 = Chat Completions，responses = OpenAI Responses 接口
	APIKeySet     bool           `json:"api_key_set"`
	KeyFromConfig bool           `json:"key_from_config"` // key 来自配置文件（set-model-key.sh）
	IsDefault     bool           `json:"is_default"`
	IsQuery       bool           `json:"is_query"` // 查询模型（见 profileRow.IsQuery）
	// ContextWindow 是模型服务的上下文长度（token），0 表示不知道；Local 表示是本地开源模型。
	ContextWindow int  `json:"context_window"`
	Local         bool `json:"local"`
	// Error 不为空表示这个模型现在用不了（例如密钥文件换过、key 解不开），需要编辑后重新填 key。
	Error     string    `json:"error,omitempty"`
	UpdatedAt time.Time `json:"updated_at"`
}

// TestResult 是“测试连接”的结果。
type TestResult struct {
	OK        bool   `json:"ok"`
	LatencyMS int64  `json:"latency_ms"`
	Reply     string `json:"reply,omitempty"`
	Error     string `json:"error,omitempty"`
	// Adjusted 不为空表示碰到了已知的兼容限制、已自动改了参数才通过（见 compat.go），内容是给人看的说明。
	Adjusted string `json:"adjusted,omitempty"`
	// ExtraFields 和 API 是自动调整后的完整设置，页面拿它更新“附加参数”和“接口”，保存时一并提交。
	ExtraFields map[string]any `json:"extra_fields,omitempty"`
	API         string         `json:"api,omitempty"`
	// Runtime 是从本地模型服务自己的接口查到的信息（上下文长度、模型能力），只有本地模型、查到了才有。
	Runtime *RuntimeInfo `json:"runtime,omitempty"`
	// Warnings 是能用但要注意的地方（例如上下文长度偏小），页面上用提醒样式显示。
	Warnings []string `json:"warnings,omitempty"`
	// ContextWindow 是保存时会记下的上下文长度（查到的，或手填的）。
	ContextWindow int `json:"context_window,omitempty"`
}

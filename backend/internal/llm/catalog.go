// Package llm 管理“用哪些大模型”：模型厂商目录、网页上配置的多个模型（各自的 key 加密保存）、增删改不用重启。
//
// 模型从哪里来：
//
//  1. 网页“设定 › 模型”里配置的模型（数据库 model_profiles 表，API Key 加密），可以配多个，其中一个是默认模型；
//     每个会话可以在输入框下面选自己的模型，没选的用默认模型。
//  2. 第一次启动时表是空的：导入配置文件 config.yaml 的 model 部分作为第一个模型
//     （key 仍从配置文件读，换 key 用 set-model-key.sh）；读不到 key 就先空着，等人在网页上添加。
//
// 所有厂商都通过“兼容 OpenAI 的接口”调用，区别只是接口地址、模型名和少量特有参数，
// 所以新增一个厂商只需要在下面的 catalog 里加一项。
package llm

// ModelOption 是厂商目录里推荐的一个模型版本。
type ModelOption struct {
	ID    string `json:"id"`    // 调用接口时填的模型名，例如 deepseek-flash
	Label string `json:"label"` // 页面显示的名字，例如 DeepSeek V4.1 Flash
	Note  string `json:"note,omitempty"`
}

// Provider 是一个模型厂商。
type Provider struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	BaseURL string `json:"base_url"` // 默认接口地址；custom 为空，需要用户填写
	// NeedsKey 为 false 时可以不填 key（例如本机 Ollama、内置演示模型）。
	NeedsKey bool `json:"needs_key"`
	// KeyURL 是申请 API Key 的页面，方便用户去拿 key。
	KeyURL string `json:"key_url,omitempty"`
	// Models 是内置的几个常用版本，只在取不到模型列表时兜底（页面上以厂商或公开模型目录为准，见 model_list.go），
	// 所以厂商出了新模型不用来改这里。
	Models []ModelOption `json:"models"`
	// ExtraFields 是这家厂商默认附加的请求参数，见 config.ModelConfig.ExtraFields。
	ExtraFields map[string]any `json:"extra_fields,omitempty"`
	Note        string         `json:"note,omitempty"`
	// Local 为 true 表示“本地开源模型”：模型跑在自己的机器上（Ollama、vLLM 等），数据不出内网。
	// 这类服务的差别比云端厂商大（上下文长度要自己设、工具调用要在启动参数里打开），所以：
	// 测试连接时会去读服务自己的接口，查上下文长度和模型能力（local.go）；报错时补一句按这种服务怎么改；
	// 调用超时放宽（第一次调用要把模型加载进内存）；模型把工具调用写在正文里时也能识别（localcompat.go）。
	Local bool `json:"local,omitempty"`
}

// 特殊的厂商 ID。
const (
	ProviderDemo   = "demo"   // 内置演示模型，不调用任何外部服务
	ProviderCustom = "custom" // 其它兼容 OpenAI 接口的服务，地址和模型名都由用户填写
)

// catalog 是内置的厂商目录（常用版本整理于 2026-12，只在取不到模型列表时用）。
var catalog = []Provider{
	{
		ID: "deepseek", Name: "DeepSeek（深度求索）", BaseURL: "https://api.deepseek.com", NeedsKey: true,
		KeyURL: "https://platform.deepseek.com/api_keys",
		Models: []ModelOption{
			{ID: "deepseek-flash", Label: "DeepSeek V4.1 Flash", Note: "速度快、价格低，日常问答推荐"},
			{ID: "deepseek-v4-pro", Label: "DeepSeek V4 Pro", Note: "推理更强，适合复杂排查"},
		},
		// DeepSeek 默认开启“思考模式”，带工具调用时要求回传思考内容；我们的多轮历史不保存思考内容，所以关掉。
		ExtraFields: map[string]any{"thinking": map[string]any{"type": "disabled"}},
	},
	{
		ID: "qwen", Name: "通义千问（阿里云百炼）", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", NeedsKey: true,
		KeyURL: "https://bailian.console.aliyun.com/",
		Models: []ModelOption{
			{ID: "qwen3.8-flash", Label: "Qwen3.8 Flash", Note: "快速、低成本"},
			{ID: "qwen3.7-plus", Label: "Qwen3.7 Plus", Note: "效果、速度、成本均衡"},
			{ID: "qwen4-max", Label: "Qwen4 Max", Note: "复杂推理"},
		},
	},
	{
		ID: "moonshot", Name: "Kimi（月之暗面）", BaseURL: "https://api.moonshot.cn/v1", NeedsKey: true,
		KeyURL: "https://platform.moonshot.cn/console/api-keys",
		Models: []ModelOption{
			{ID: "kimi-k3", Label: "Kimi K3"},
			{ID: "kimi-k3.1-pro", Label: "Kimi K3.1 Pro"},
			{ID: "kimi-k3.1-pro-highspeed", Label: "Kimi K3.1 Pro 高速版"},
		},
	},
	{
		ID: "zhipu", Name: "智谱 GLM（BigModel）", BaseURL: "https://open.bigmodel.cn/api/paas/v4", NeedsKey: true,
		KeyURL: "https://open.bigmodel.cn/usercenter/apikeys",
		Models: []ModelOption{
			{ID: "glm-5.3-flash", Label: "GLM-5.3 Flash", Note: "速度快、价格低，日常问答推荐"},
			{ID: "glm-5.4", Label: "GLM-5.4", Note: "推理更强，适合复杂排查"}, // 2026-12-02 开放 API，型号名见 docs.bigmodel.cn
			{ID: "glm-5.3", Label: "GLM-5.3"},
		},
	},
	{
		ID: "openai", Name: "OpenAI", BaseURL: "https://api.openai.com/v1", NeedsKey: true,
		KeyURL: "https://platform.openai.com/api-keys",
		Models: []ModelOption{
			{ID: "gpt-6-luna", Label: "GPT-6 Luna", Note: "低成本"},
			{ID: "gpt-6.2-sol", Label: "GPT-6.2 Sol", Note: "均衡"},
			{ID: "gpt-6.2-astra", Label: "GPT-6.2 Astra", Note: "最强"},
		},
		Note: "Agent 使用 Chat Completions 接口，个别新模型可能只支持 Responses 接口，保存前请先“测试连接”。",
	},
	// —— 本地开源模型（2026-12 按各项目官方文档整理）。地址都是服务装在 SimpleOps 同一台机器时的默认地址；
	// 装在别的机器上时把 127.0.0.1 换成那台机器的地址，并让服务监听局域网地址。
	{
		ID: "ollama", Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1", NeedsKey: false, Local: true,
		Models: []ModelOption{
			{ID: "qwen3:8b", Label: "Qwen3 8B", Note: "入门：约 6GB 显存或内存"},
			{ID: "qwen3:14b", Label: "Qwen3 14B", Note: "约 10GB 显存"},
			{ID: "qwen3.8:27b", Label: "Qwen3.8 27B", Note: "24GB 显卡"},
			{ID: "qwen4:35b-a3b", Label: "Qwen4 35B-A3B", Note: "MoE，约 22GB 显存，32k 上下文"},
		},
		Note: "模型名填 ollama list 里的名字，要选带 tools 标签的模型。Ollama 在显存小于 24GB 的机器上默认上下文只有 4096，" +
			"Agent 不够用：启动前设 OLLAMA_CONTEXT_LENGTH=32768。SimpleOps 不在同一台机器时，Ollama 要设 OLLAMA_HOST=0.0.0.0。",
	},
	{
		ID: "vllm", Name: "vLLM", BaseURL: "http://127.0.0.1:8000/v1", NeedsKey: false, Local: true,
		Models: []ModelOption{},
		Note: "模型名填启动时的模型（或 --served-model-name）。启动时要加 --enable-auto-tool-choice 和 --tool-call-parser（按模型选，" +
			"Qwen 系列一般是 hermes），否则带工具调用会报错。启动时设了 --api-key 才需要填 key。",
	},
	{
		ID: "lmstudio", Name: "LM Studio", BaseURL: "http://127.0.0.1:1234/v1", NeedsKey: false, Local: true,
		Models: []ModelOption{},
		Note: "在 LM Studio 的“开发者”页启动服务并加载模型，模型名点“获取模型列表”。加载时把上下文长度设到 32768 左右；" +
			"SimpleOps 不在同一台机器时要打开“在局域网中提供服务”。",
	},
	{
		ID: "llamacpp", Name: "llama.cpp（llama-server）", BaseURL: "http://127.0.0.1:8080/v1", NeedsKey: false, Local: true,
		Models: []ModelOption{},
		Note:   "启动时加 --jinja（工具调用要用）和 -c 32768（上下文长度）。llama-server 只跑一个模型，模型名可以随便填。",
	},
	{
		ID: "xinference", Name: "Xinference", BaseURL: "http://127.0.0.1:9997/v1", NeedsKey: false, Local: true,
		Models: []ModelOption{},
		Note:   "模型名填启动模型时的 Model UID。要选支持工具调用的模型（例如 Qwen 系列）。",
	},
	{
		ID: ProviderCustom, Name: "其它（兼容 OpenAI 接口）", NeedsKey: true, Models: []ModelOption{},
		Note: "填写服务的接口地址（通常以 /v1 结尾）和模型名。",
	},
	{
		ID: ProviderDemo, Name: "内置演示模型", NeedsKey: false,
		Models: []ModelOption{{ID: "demo", Label: "演示模型（非真实大模型）", Note: "按关键词调用工具，只用于联调"}},
	},
}

// Providers 返回厂商目录（副本，调用方可以随意修改）。
func Providers() []Provider {
	list := make([]Provider, len(catalog))
	copy(list, catalog)
	return list
}

// FindProvider 按 ID 找厂商。
func FindProvider(id string) (Provider, bool) {
	for _, p := range catalog {
		if p.ID == id {
			return p, true
		}
	}
	return Provider{}, false
}

// providerByBaseURL 根据接口地址猜是哪家厂商（配置文件里只写了 openai_compatible 时用），猜不到就是 custom。
func providerByBaseURL(baseURL string) Provider {
	for _, p := range catalog {
		if p.BaseURL != "" && normalizeBaseURL(p.BaseURL) == normalizeBaseURL(baseURL) {
			return p
		}
	}
	p, _ := FindProvider(ProviderCustom)
	return p
}

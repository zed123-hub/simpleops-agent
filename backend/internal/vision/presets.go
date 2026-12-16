package vision

import "strings"

// Preset 是“图片理解模型”厂商下拉框的一项。
type Preset struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	NeedKey bool   `json:"need_key"`
	Note    string `json:"note"`
	// Local 表示本地开源模型（图片不出内网），页面上单独分一组。
	Local bool `json:"local,omitempty"`
	// rawBase64：图片只填 base64、不带 data: 前缀（智谱文档的写法）。
	rawBase64 bool
	// extra 是请求里额外的字段：关掉思考模式（识别图片不需要长篇推理，开着又慢又贵）。
	extra map[string]any
}

// Providers 是图片理解模型厂商（2026-12 按各家官方文档核实：都是 OpenAI 兼容的 image_url 写法）。
var Providers = []Preset{
	{ID: "deepseek", Name: "DeepSeek", BaseURL: "https://api.deepseek.com", Model: "deepseek-flash", NeedKey: true,
		Note:  "推荐。和对话模型可以用同一个 key；每张图最多算约 1024 个 token",
		extra: map[string]any{"thinking": map[string]any{"type": "disabled"}}},
	{ID: "bailian", Name: "阿里云百炼", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", Model: "qwen3-vl-plus", NeedKey: true,
		Note:  "也可以改成控制台里更新的千问视觉模型；和百炼的向量模型同一个 key",
		extra: map[string]any{"enable_thinking": false}},
	{ID: "zhipu", Name: "智谱", BaseURL: "https://open.bigmodel.cn/api/paas/v4", Model: "glm-4.6v", NeedKey: true,
		Note:      "免费的 GLM-4.6V-Flash 把模型改成 glm-4.6v-flash；和智谱的向量模型同一个 key",
		rawBase64: true, extra: map[string]any{"thinking": map[string]any{"type": "disabled"}}},
	// 本地开源模型（图片不出内网）。模型要能看图（Ollama 里带 vision 标签），识别图片不需要长篇推理，选不带思考的版本更快。
	{ID: "ollama", Name: "Ollama", BaseURL: "http://127.0.0.1:11434/v1", Model: "qwen3-vl:8b", Local: true,
		Note: "先执行 ollama pull qwen3-vl:8b；需要约 8GB 显存或内存（演示虚拟机放不下）"},
	{ID: "vllm", Name: "vLLM", BaseURL: "http://127.0.0.1:8000/v1", Model: "Qwen/Qwen3-VL-8B-Instruct", Local: true,
		Note: "模型名填启动时的模型（或 --served-model-name）"},
	{ID: "lmstudio", Name: "LM Studio", BaseURL: "http://127.0.0.1:1234/v1", Local: true,
		Note: "加载一个能看图的模型（模型列表里类型是 vlm），模型名照抄 LM Studio 里的名字"},
	{ID: "llamacpp", Name: "llama.cpp（llama-server）", BaseURL: "http://127.0.0.1:8080/v1", Local: true,
		Note: "启动时除了模型还要用 --mmproj 指定视觉投影文件，否则不能看图"},
	{ID: "custom", Name: "其他（OpenAI 兼容接口）",
		Note: "接口要兼容 OpenAI 的 /chat/completions，并支持 image_url 图片"},
}

// PresetByID 按 ID 找厂商预设，找不到时当作“其他”。
func PresetByID(id string) Preset {
	for _, p := range Providers {
		if p.ID == id {
			return p
		}
	}
	return Providers[len(Providers)-1]
}

// Config 按厂商的写法生成调用配置（是否只填 base64、要不要关思考模式）。
func (p Preset) Config(baseURL, model, key string) Config {
	return Config{BaseURL: baseURL, Model: model, APIKey: key, RawBase64: p.rawBase64, Extra: p.extra}
}

// VendorName 是“图片会发送给 X”里的 X：预设厂商用名字，其他用接口的域名。
func VendorName(provider, baseURL string) string {
	p := PresetByID(provider)
	switch {
	case p.Local:
		return "本地的 " + p.Name + "（" + HostOf(baseURL) + "）" // 写明是哪台机器，图片不出内网
	case p.ID != "custom":
		return p.Name
	}
	return HostOf(baseURL)
}

// HostOf 取接口地址里的主机名（和端口）。
func HostOf(url string) string {
	rest := url
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		rest = rest[:i]
	}
	return rest
}

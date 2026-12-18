package llm

// 本地开源模型（Ollama、vLLM、LM Studio、llama.cpp、Xinference）的额外检查和报错说明。
//
// 它们都提供兼容 OpenAI 的接口，调用方式和云端厂商一样；区别在于服务是用户自己启动的，
// 最常见的问题都出在启动参数上，而且有的问题不会报错：
//
//   - 上下文长度：Agent 每次提问光说明和工具定义就有四五千 token，再加上对话和查到的资料，至少要 8k，建议 32k。
//     Ollama 在显存小于 24GB 的机器上默认只有 4096，超出的部分会被悄悄截掉，模型看不全说明，答得驴唇不对马嘴。
//     所以测试连接时去读服务自己的接口查上下文长度（probeRuntime），太小就不让保存，并说明怎么改；
//     查到的长度保存在模型配置里，对话时据此缩小“最近原话”和“工具结果”的预算（见 agent.ModelChoice.ContextWindow）。
//   - 工具调用：vLLM 要加 --enable-auto-tool-choice，llama.cpp 要加 --jinja，Ollama 要选带 tools 标签的模型。
//     这些报错原文看不出该改哪里，explainError 按报错内容补一句。
//
// 查不到（服务不提供这类接口、接口变了）不算失败，只是少一条提示；页面上可以手动填上下文长度。

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// 上下文长度的门槛（token）。
const (
	// minContextWindow 以下不让保存：光是 Agent 的说明和工具定义就放不下。
	minContextWindow = 8192
	// smallContextWindow 以下能用，但对话一长、查的资料一多就要频繁压缩，提示调大。
	smallContextWindow = 16384
	// recommendedContextWindow 是建议值。
	recommendedContextWindow = 32768
)

// localCallTimeout 是本地模型“等第一段输出”的最短上限：第一次调用要把模型加载进内存，
// 用 CPU 读完几万字的日志、查询结果（预处理）也要好几分钟。开始输出以后按 stream_idle_timeout_seconds 判断，不限总时长。
const localCallTimeout = 15 * time.Minute

// localPingTimeout 是本地模型“测试连接”的超时（同样要算上加载模型的时间）。
const localPingTimeout = 2 * time.Minute

// RuntimeInfo 是从本地模型服务自己的接口查到的信息（测试连接时返回给页面）。
type RuntimeInfo struct {
	// ContextLength 是服务实际给这个模型的上下文长度（token），0 表示没查到。
	ContextLength int `json:"context_length,omitempty"`
	// MaxContextLength 是模型本身最多支持多长（Ollama、LM Studio 能查到），用来提示“还能调大到多少”。
	MaxContextLength int `json:"max_context_length,omitempty"`
	// Capabilities 是服务报告的模型能力（Ollama：completion / tools / vision / thinking / embedding）。
	Capabilities []string `json:"capabilities,omitempty"`
}

// probeRuntime 去读本地模型服务自己的接口，查上下文长度和模型能力。不是本地模型、或者查不到时返回 nil。
// 调用前模型已经测试通过（已经加载进内存），所以查“正在运行的模型”能拿到实际值。
func probeRuntime(ctx context.Context, a *active) *RuntimeInfo {
	if !a.provider.Local {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	root := runtimeRoot(a.baseURL)
	var info RuntimeInfo
	switch a.provider.ID {
	case "ollama":
		probeOllama(ctx, root, a, &info)
	case "vllm":
		// GET /v1/models：每个模型带 max_model_len（启动参数 --max-model-len，没设时是模型自带的长度）。
		var body struct {
			Data []struct {
				ID          string `json:"id"`
				MaxModelLen int    `json:"max_model_len"`
			} `json:"data"`
		}
		if getJSON(ctx, a.baseURL+"/models", a.apiKey, &body) == nil {
			for _, m := range body.Data {
				if m.ID == a.modelID || len(body.Data) == 1 {
					info.ContextLength = m.MaxModelLen
				}
			}
		}
	case "llamacpp":
		// GET /props：n_ctx 是启动参数 -c 的值（新版本在 default_generation_settings 里，老版本在最外层）。
		var body struct {
			NCtx     int `json:"n_ctx"`
			Defaults struct {
				NCtx int `json:"n_ctx"`
			} `json:"default_generation_settings"`
		}
		if getJSON(ctx, root+"/props", a.apiKey, &body) == nil {
			info.ContextLength = max(body.NCtx, body.Defaults.NCtx)
		}
	case "lmstudio":
		// GET /api/v0/models/{模型}：loaded_context_length 是加载时设的长度，max_context_length 是模型最多支持的。
		var body struct {
			Type             string   `json:"type"`
			LoadedContext    int      `json:"loaded_context_length"`
			MaxContextLength int      `json:"max_context_length"`
			Capabilities     []string `json:"capabilities"`
		}
		if getJSON(ctx, root+"/api/v0/models/"+url.PathEscape(a.modelID), a.apiKey, &body) == nil {
			info.ContextLength, info.MaxContextLength = body.LoadedContext, body.MaxContextLength
			info.Capabilities = body.Capabilities
		}
	}
	if info.ContextLength == 0 && info.MaxContextLength == 0 && len(info.Capabilities) == 0 {
		return nil
	}
	return &info
}

// probeOllama 读 Ollama 的原生接口：
//   - POST /api/show：capabilities（有没有 tools）、model_info 里的“<架构>.context_length”（模型最多支持多长）、
//     serving_context_length（明确配置过时的实际长度）、parameters 里的 num_ctx（Modelfile 里写的）；
//   - GET /api/ps：正在运行的模型的 context_length（实际分配的长度，最准）。
func probeOllama(ctx context.Context, root string, a *active, info *RuntimeInfo) {
	var show struct {
		Capabilities []string       `json:"capabilities"`
		ModelInfo    map[string]any `json:"model_info"`
		Parameters   string         `json:"parameters"`
		Serving      int            `json:"serving_context_length"`
	}
	body, _ := json.Marshal(map[string]string{"model": a.modelID})
	if postJSONTo(ctx, root+"/api/show", a.apiKey, body, &show) == nil {
		info.Capabilities = show.Capabilities
		for k, v := range show.ModelInfo {
			if strings.HasSuffix(k, ".context_length") {
				if n, ok := v.(float64); ok {
					info.MaxContextLength = int(n)
				}
			}
		}
		info.ContextLength = show.Serving
		if n := paramNumCtx(show.Parameters); n > 0 && info.ContextLength == 0 {
			info.ContextLength = n
		}
	}
	var ps struct {
		Models []struct {
			Name          string `json:"name"`
			Model         string `json:"model"`
			ContextLength int    `json:"context_length"`
		} `json:"models"`
	}
	if getJSON(ctx, root+"/api/ps", a.apiKey, &ps) == nil {
		for _, m := range ps.Models {
			if (sameOllamaModel(m.Name, a.modelID) || sameOllamaModel(m.Model, a.modelID)) && m.ContextLength > 0 {
				info.ContextLength = m.ContextLength
			}
		}
	}
}

// sameOllamaModel 判断两个 Ollama 模型名是否是同一个（没写标签就是 :latest）。
func sameOllamaModel(a, b string) bool {
	norm := func(s string) string {
		s = strings.TrimSpace(s)
		if !strings.Contains(s, ":") {
			s += ":latest"
		}
		return s
	}
	return a != "" && norm(a) == norm(b)
}

// paramNumCtx 从 Ollama 的 parameters 文本（每行“名字 值”）里取 num_ctx。
func paramNumCtx(params string) int {
	for _, line := range strings.Split(params, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "num_ctx" {
			n, _ := strconv.Atoi(fields[1])
			return n
		}
	}
	return 0
}

// runtimeRoot 去掉接口地址末尾的 /v1，得到服务的根地址（原生接口在根地址下）。
func runtimeRoot(baseURL string) string {
	return strings.TrimSuffix(normalizeBaseURL(baseURL), "/v1")
}

// checkRuntime 根据查到的信息给出结论：太小（< 8k）、Ollama 报告不支持工具调用时返回错误，不让保存；偏小返回提醒。
// manual 是页面上手填的上下文长度（0 表示没填）。
func checkRuntime(p Provider, info *RuntimeInfo, manual int) (warnings []string, err error) {
	if p.ID == "ollama" && (info == nil || info.ContextLength == 0) && manual == 0 {
		warnings = append(warnings, "没查到 Ollama 给这个模型的上下文长度。Ollama 在显存小于 24GB 的机器上默认只有 4096，"+
			"Agent 不够用；请确认启动时设了 OLLAMA_CONTEXT_LENGTH=32768，或在“高级”里手动填上下文长度。")
	}
	if info == nil {
		return warnings, nil
	}
	if len(info.Capabilities) > 0 && p.ID == "ollama" && !contains(info.Capabilities, "tools") {
		return nil, fmt.Errorf("Ollama 报告这个模型不支持工具调用（能力：%s），Agent 用不了。请换一个带 tools 标签的模型，例如 qwen3:8b",
			strings.Join(info.Capabilities, "、"))
	}
	n := info.ContextLength
	switch {
	case n > 0 && n < minContextWindow:
		return nil, fmt.Errorf("这个模型服务的上下文长度只有 %d token，Agent 每次提问光说明和工具定义就要四五千 token，放不下（超出的部分会被悄悄截掉）。%s",
			n, contextAdvice(p.ID, info.MaxContextLength))
	case n > 0 && n < smallContextWindow:
		warnings = append(warnings, fmt.Sprintf("上下文长度 %d token 偏小：能用，但对话一长、查的资料一多就要频繁压缩。%s",
			n, contextAdvice(p.ID, info.MaxContextLength)))
	}
	return warnings, nil
}

// contextAdvice 说明这种服务怎么调大上下文长度。maxLen 是模型本身最多支持的长度（0 表示不知道）。
func contextAdvice(providerID string, maxLen int) string {
	want := recommendedContextWindow
	if maxLen > 0 && maxLen < want {
		want = maxLen
	}
	var how string
	switch providerID {
	case "ollama":
		how = fmt.Sprintf("Ollama：启动服务前设环境变量 OLLAMA_CONTEXT_LENGTH=%d（systemd 装的在 ollama.service 里加 Environment），重启 Ollama 后再测试", want)
	case "vllm":
		how = fmt.Sprintf("vLLM：启动参数 --max-model-len %d", want)
	case "llamacpp":
		how = fmt.Sprintf("llama-server：启动参数 -c %d", want)
	case "lmstudio":
		how = fmt.Sprintf("LM Studio：卸载模型后重新加载，加载设置里把上下文长度设为 %d", want)
	default:
		how = fmt.Sprintf("请在模型服务里把上下文长度调到 %d 左右", want)
	}
	return "建议调到 " + strconv.Itoa(want) + "。" + how + "（内存或显存占用会增加）。"
}

// explainError 在报错原文后面补一句“该改哪里”。不认识的报错原样返回。
func explainError(p Provider, baseURL, msg string) string {
	lower := strings.ToLower(msg)
	hint := ""
	switch {
	case strings.Contains(lower, "does not support tools"):
		hint = "这个模型在 Ollama 里不支持工具调用，Agent 用不了。请换一个带 tools 标签的模型，例如 qwen3:8b"
	case strings.Contains(lower, "enable-auto-tool-choice") || strings.Contains(lower, "tool-call-parser"):
		hint = "vLLM 启动时要加 --enable-auto-tool-choice 和 --tool-call-parser（按模型选，Qwen 系列一般是 hermes），重启后再测试"
	case strings.Contains(lower, "jinja"):
		hint = "llama-server 启动时要加 --jinja 才支持工具调用，重启后再测试"
	case strings.Contains(lower, "try pulling it first") || (p.ID == "ollama" && strings.Contains(lower, "not found")):
		hint = "模型还没下载：在运行 Ollama 的机器上先执行 ollama pull <模型名>，或点“获取模型列表”看已下载的名字"
	case strings.Contains(lower, "maximum context length") || strings.Contains(lower, "context size") ||
		strings.Contains(lower, "context length") || strings.Contains(lower, "context window"):
		hint = "提问的内容超过了模型服务的上下文长度。" + contextAdvice(p.ID, 0)
	case p.Local && (strings.Contains(lower, "connection refused") || strings.Contains(lower, "no such host") ||
		strings.Contains(lower, "i/o timeout") || strings.Contains(lower, "no route to host")):
		hint = "连不上模型服务：确认服务已经启动、端口没写错"
		if host := hostOf(baseURL); host == "127.0.0.1" || host == "localhost" || host == "::1" {
			hint += "。注意 127.0.0.1 指的是 SimpleOps 所在的这台服务器；模型服务装在别的机器上时，要填那台机器的地址，" +
				"并让服务监听局域网地址（Ollama 设 OLLAMA_HOST=0.0.0.0，LM Studio 打开“在局域网中提供服务”，vLLM / llama-server 加 --host 0.0.0.0）"
		}
	case strings.Contains(lower, "tool") || strings.Contains(lower, "function"):
		hint = "测试会带上工具定义，因为 Agent 每次提问都要用工具；如果这个模型不支持工具调用，就不能用在 Agent 里"
	}
	if hint == "" {
		return msg
	}
	return msg + "（" + hint + "）"
}

// hostOf 取地址里的主机名（不含端口）。
func hostOf(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

// getJSON / postJSONTo 是查本地服务信息用的小工具：只接受 200，响应最多读 4MB。
func getJSON(ctx context.Context, rawURL, key string, out any) error {
	return doJSON(ctx, http.MethodGet, rawURL, key, nil, out)
}

func postJSONTo(ctx context.Context, rawURL, key string, body []byte, out any) error {
	return doJSON(ctx, http.MethodPost, rawURL, key, body, out)
}

func doJSON(ctx context.Context, method, rawURL, key string, body []byte, out any) error {
	var reader io.Reader
	if body != nil {
		reader = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, rawURL, reader)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 4<<20)).Decode(out)
}

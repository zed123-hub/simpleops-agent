package llm

// 换模型不用改代码：各家“兼容 OpenAI”的接口大体一样，但个别模型有自己的限制。
// 例如 OpenAI 的 gpt-6 系列默认开推理，而它在 /v1/chat/completions 里不支持“推理 + 工具调用”同时用，
// 不处理就直接 400；其中 gpt-6-luna 可以关掉推理（reasoning_effort=none），gpt-6.2 系列连 none 也不接受，
// 只能改走 Responses 接口（responses.go）。Agent 必须用工具，所以这类模型一配上就用不了。
//
// 这里的做法是：把“已知的兼容限制”和“解决办法”列成一张表（knownFixes），
// 模型报错时按报错内容找对应的办法，改好参数（extra_fields）或接口（api）后重试；
// 改完又报了另一个已知的错，就接着按新报错再找办法（同一种设置不会试第二次，最多试 maxFixAttempts 次）。
// 只有重试成功了才保存到这个模型的配置里，以后就一直用改好的设置。两个地方会用到：
//
//   - 测试连接 / 保存模型时（ping）：测试会带上一个占位工具，和真实对话一样，问题在保存前就能暴露并自动修好；
//   - 对话中（adaptiveModel）：已经保存的老配置第一次碰到限制时自动修好并写回数据库，不用人去改。
//
// 只收录“厂商报错里明确说了怎么改”的限制，只动 extra_fields 和 api，不碰 key、地址和模型名。
// 遇到新的限制时，在 knownFixes 里加一条即可（写清楚报错原文出处），其它代码不用动。

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"strings"
	"sync"
	"time"

	"github.com/cloudwego/eino/components/model"
	"github.com/cloudwego/eino/schema"
)

// maxFixAttempts 是一次自动适配最多重试几次（每次都是一次真实的模型调用）。
const maxFixAttempts = 4

// compatFix 是一条已知的兼容限制和它的解决办法。
type compatFix struct {
	// Note 是给人看的说明，会显示在测试结果和服务日志里。
	Note string
	// match 判断报错是不是这个限制、这个办法对当前设置还有没有用。lowerErr 已经转成小写。
	match func(lowerErr string, a *active) bool
	// apply 在一份副本上改设置（extraFields 已经复制过，可以直接改）。
	apply func(a *active)
}

// knownFixes 是已知的兼容限制。报错同时满足几条时按顺序都会试，先成功的为准。
// 报错原文出处：2026-12-08 用户和部署脚本实测 OpenAI 接口（gpt-6-luna、gpt-6.2-sol）。
var knownFixes = []compatFix{
	{
		// "Function tools with reasoning_effort are not supported for gpt-6-luna in /v1/chat/completions.
		//  To use function tools, use /v1/responses or set reasoning_effort to 'none'."
		// 优先关推理：仍走 Chat Completions，各家通用、最稳。
		Note: "已关闭推理模式（reasoning_effort=none）：这个模型在 Chat Completions 接口里不支持推理和工具调用同时用",
		match: func(e string, a *active) bool {
			return a.api == "" && strings.Contains(e, "set reasoning_effort to 'none'") && a.extraFields["reasoning_effort"] != "none"
		},
		apply: func(a *active) { a.extraFields["reasoning_effort"] = "none" },
	},
	{
		// 同上一条的报错；关推理不行时（见下一条），改走它推荐的 /v1/responses。
		Note: "已改用 OpenAI 的 Responses 接口：这个模型在 Chat Completions 接口里不能同时用推理和工具调用",
		match: func(e string, a *active) bool {
			return a.api != APIResponses && strings.Contains(e, "/v1/responses")
		},
		apply: func(a *active) {
			a.api = APIResponses
			if a.extraFields["reasoning_effort"] == "none" {
				delete(a.extraFields, "reasoning_effort") // 那是 Chat Completions 下的变通办法，Responses 里不需要
			}
		},
	},
	{
		// "Unsupported value: 'reasoning_effort' does not support 'none' with this model.
		//  Supported values are: 'low', 'medium', 'high', and 'xhigh'."（gpt-6.2-sol）
		Note: "已去掉 reasoning_effort=none：这个模型不接受关闭推理",
		match: func(e string, a *active) bool {
			return strings.Contains(e, "reasoning_effort") && strings.Contains(e, "does not support 'none'") &&
				a.extraFields["reasoning_effort"] == "none"
		},
		apply: func(a *active) { delete(a.extraFields, "reasoning_effort") },
	},
}

// clone 复制一份可以修改的设置（客户端置空，由调用方重建）。
func (a *active) clone() *active {
	c := *a
	c.model = nil
	c.extraFields = make(map[string]any, len(a.extraFields)+1)
	for k, v := range a.extraFields {
		c.extraFields[k] = v
	}
	return &c
}

// settingKey 用来判断某种设置是否已经试过。
func (a *active) settingKey() string {
	extra, _ := json.Marshal(a.extraFields) // map 按键排序输出，同样的内容得到同样的字符串
	return a.api + "|" + string(extra)
}

// tryFixes 从报错 cause 出发，按 knownFixes 逐步调整设置并用 attempt 真实调用，直到成功或没有办法可试。
// 成功时返回调整后的设置（客户端已建好）和用到的办法；失败时返回最后一次的报错。start 本身不会被修改。
func (s *Service) tryFixes(ctx context.Context, start *active, cause error, attempt func(*active) error) (*active, []compatFix, error) {
	type state struct {
		a       *active
		err     error
		applied []compatFix
	}
	queue := []state{{a: start, err: cause}}
	seen := map[string]bool{start.settingKey(): true}
	lastErr, tries := cause, 0
	for len(queue) > 0 && tries < maxFixAttempts {
		cur := queue[0]
		queue = queue[1:]
		lower := strings.ToLower(cur.err.Error())
		for _, fix := range knownFixes {
			if tries >= maxFixAttempts || ctx.Err() != nil {
				break
			}
			if !fix.match(lower, cur.a) {
				continue
			}
			next := cur.a.clone()
			fix.apply(next)
			if seen[next.settingKey()] {
				continue
			}
			seen[next.settingKey()] = true
			built, err := s.build(ctx, next)
			if err != nil {
				continue
			}
			next.model = built
			tries++
			applied := append(append([]compatFix(nil), cur.applied...), fix)
			if err := attempt(next); err != nil {
				lastErr = err
				queue = append(queue, state{a: next, err: err, applied: applied})
				continue
			}
			return next, applied, nil
		}
	}
	return nil, nil, lastErr
}

// commitFix 把对话中自动调整成功的设置保存下来：写回数据库、替换内存里的配置。
// id 为 0 表示配置文件兜底的模型：只改内存，不写数据库（重启后会再自动修一次）。
// current 是调整前读到的那一份；期间有人在页面上改了这个模型，就以页面为准，不覆盖。
func (s *Service) commitFix(ctx context.Context, id uint, current, next *active, fixes []compatFix) {
	if id != 0 {
		next.updatedAt = time.Now()
		// 用结构体 + Select 更新，ExtraFields 才会按 json 序列化写入。
		err := s.db.WithContext(ctx).Model(&profileRow{ID: id}).Select("ExtraFields", "API", "UpdatedAt").
			Updates(&profileRow{ExtraFields: next.extraFields, API: next.api, UpdatedAt: next.updatedAt}).Error
		if err != nil {
			log.Printf("模型“%s”自动调整后保存失败（这次对话仍按新设置继续）：%v", next.view().DisplayName, err)
		}
	}
	s.mu.Lock()
	if id == 0 {
		if s.fallback == current {
			s.fallback = next
		}
	} else {
		for i, a := range s.profiles {
			if a == current {
				s.profiles[i] = next
			}
		}
	}
	s.mu.Unlock()
	log.Printf("模型“%s”遇到已知的兼容限制，已自动调整并保存：%s", next.view().DisplayName, describeNotes(fixes))
}

// current 返回对话中这个模型现在的设置（id 为 0 是配置文件兜底）。
func (s *Service) currentOf(id uint) *active {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if id == 0 {
		return s.fallback
	}
	return s.find(id)
}

// adaptiveModel 包在真正的模型客户端外面：调用报错时看看是不是已知的兼容限制（tryFixes），
// 是就换上修好的客户端重试，成功后保存（commitFix）。Pick 每次都新建一个，所以只在一次对话（一个 Agent）内使用。
//
// Agent 是通过调用参数 model.WithTools 传工具的（不是 WithTools 方法），重试时原样带上 opts 即可。
type adaptiveModel struct {
	svc *Service
	id  uint

	mu    sync.Mutex
	inner model.ToolCallingChatModel
	// bound 是通过 WithTools 方法绑定的工具。换客户端后要重新绑定。
	bound []*schema.ToolInfo
}

// current 取当前用的客户端。
func (m *adaptiveModel) current() model.ToolCallingChatModel {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.inner
}

// recover 在调用报错后尝试自动修好：call 用给定的客户端把这次调用重做一遍。成功时换上新客户端并保存设置。
func (m *adaptiveModel) recover(ctx context.Context, cause error, call func(model.ToolCallingChatModel) error) bool {
	current := m.svc.currentOf(m.id)
	if current == nil || !current.usable() {
		return false
	}
	var used model.ToolCallingChatModel
	next, fixes, err := m.svc.tryFixes(ctx, current, cause, func(trial *active) error {
		client := trial.model
		if m.bound != nil {
			bound, err := client.WithTools(m.bound)
			if err != nil {
				return err
			}
			client = bound
		}
		used = client
		return call(client)
	})
	if err != nil {
		return false
	}
	m.svc.commitFix(ctx, m.id, current, next, fixes)
	m.mu.Lock()
	m.inner = used
	m.mu.Unlock()
	return true
}

// Generate 实现 model.BaseChatModel：限流、过载时等一会儿重试（retry.go），已知的兼容限制自动适配再试。
func (m *adaptiveModel) Generate(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.Message, error) {
	out, err := m.current().Generate(ctx, input, opts...)
	if err != nil && ctx.Err() == nil && transientReason(err) != "" {
		err = retryTransient(ctx, err, func() error {
			var e error
			out, e = m.current().Generate(ctx, input, opts...)
			return e
		})
	}
	if err == nil || ctx.Err() != nil {
		return out, err
	}
	var fixed *schema.Message
	if m.recover(ctx, err, func(c model.ToolCallingChatModel) error {
		var e error
		fixed, e = c.Generate(ctx, input, opts...)
		return e
	}) {
		return fixed, nil
	}
	return out, err
}

// Stream 实现 model.BaseChatModel。只有建立流时的报错（HTTP 400、429 就是这种）才能重试，输出到一半出错不重试。
func (m *adaptiveModel) Stream(ctx context.Context, input []*schema.Message, opts ...model.Option) (*schema.StreamReader[*schema.Message], error) {
	out, err := m.current().Stream(ctx, input, opts...)
	if err != nil && ctx.Err() == nil && transientReason(err) != "" {
		err = retryTransient(ctx, err, func() error {
			var e error
			out, e = m.current().Stream(ctx, input, opts...)
			return e
		})
	}
	if err == nil || ctx.Err() != nil {
		return out, err
	}
	var fixed *schema.StreamReader[*schema.Message]
	if m.recover(ctx, err, func(c model.ToolCallingChatModel) error {
		var e error
		fixed, e = c.Stream(ctx, input, opts...)
		return e
	}) {
		return fixed, nil
	}
	return out, err
}

// WithTools 实现 model.ToolCallingChatModel：返回绑定了工具的新包装。
func (m *adaptiveModel) WithTools(tools []*schema.ToolInfo) (model.ToolCallingChatModel, error) {
	bound, err := m.current().WithTools(tools)
	if err != nil {
		return nil, err
	}
	return &adaptiveModel{svc: m.svc, id: m.id, inner: bound, bound: tools}, nil
}

// pingTool 是测试连接时带上的占位工具。Agent 每次提问都带着工具，测试也带上，
// 才能提前发现“这个模型带工具就报错”一类的问题（只回一句话的测试发现不了）。
var pingTool = &schema.ToolInfo{
	Name: "connection_check",
	Desc: "连接测试用的占位工具，不需要调用。",
	ParamsOneOf: schema.NewParamsOneOfByParams(map[string]*schema.ParameterInfo{
		"note": {Type: schema.String, Desc: "不需要填写"},
	}),
}

// describeNotes 把用到的办法拼成一句话（服务日志用）。
func describeNotes(fixes []compatFix) string {
	notes := make([]string, 0, len(fixes))
	for _, f := range fixes {
		notes = append(notes, f.Note)
	}
	return strings.Join(notes, "；")
}

// describeFixes 是测试结果里给页面看的说明。
func describeFixes(fixes []compatFix) string {
	return fmt.Sprintf("%s。保存时会一并保存这些设置。", describeNotes(fixes))
}

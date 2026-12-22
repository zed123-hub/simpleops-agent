package agent

import (
	"context"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// 本文件把一轮回答失败的原因说成人话。
//
// 模型服务、Eino 报的错是给程序员看的英文（NodeRunError、context deadline exceeded……），直接放到页面上，
// 看的人不知道是 Key 错了、超时了还是网络断了。这里换成“什么原因 + 下一步怎么办”，原文收在“详情”里，需要时再展开。

// errorDetailMark 隔开给人看的原因和原文。错误最后存成一段文字（messages.error、故障、任务的运行记录），
// 页面（ErrorText.vue）和通知按它分开：页面把原文收进“详情”，通知只写原因。
const errorDetailMark = "\n详情："

// maxErrorDetail 是原文最多留多少字。
const maxErrorDetail = 800

// ExplainedError 是说成人话的错误。Unwrap 返回原来的错误，errors.Is 照样能判断。
type ExplainedError struct {
	Reason string // 什么原因，例如“模型的 API Key 不对或已经失效”
	Advice string // 下一步怎么办，可以为空
	Cause  error  // 原来的错误，可以为 nil
}

func (e *ExplainedError) Unwrap() error { return e.Cause }

// Error 返回“原因。怎么办。\n详情：原文”。
func (e *ExplainedError) Error() string {
	text := e.Reason
	if e.Advice != "" {
		text += "。" + e.Advice
	}
	if e.Cause == nil {
		return text
	}
	return text + errorDetailMark + truncateRunes(strings.Join(strings.Fields(e.Cause.Error()), " "), maxErrorDetail)
}

// ErrorSummary 去掉错误文字里的“详情”，只留给人看的原因。通知、时间线这类放不下原文的地方用。
func ErrorSummary(text string) string {
	summary, _, _ := strings.Cut(text, errorDetailMark)
	return summary
}

// explainRule 是一条对照：HTTP 状态码或者原文里的关键字（小写）对上了，就用这个原因和建议。
type explainRule struct {
	status         []int
	words          []string
	reason, advice string
}

// explainRules 按顺序匹配，先写具体的：额度用完、内容太长常常和 429、400 一起报。
var explainRules = []explainRule{
	{status: []int{402}, words: []string{"insufficient balance", "insufficient_quota", "insufficient quota", "exceeded your current quota", "余额不足", "欠费", "arrearage"},
		reason: "模型账户的余额不足，或者额度用完了", advice: "给账户充值，或者换一个模型再试"},
	{words: []string{"maximum context length", "context_length_exceeded", "context length", "context window", "context size", "too many tokens"},
		reason: "内容超过了模型一次能读的长度", advice: "开一个新对话再问，或者换一个上下文更长的模型"},
	{status: []int{401}, words: []string{"invalid api key", "invalid_api_key", "incorrect api key", "authentication"},
		reason: "模型的 API Key 不对，或者已经失效", advice: "请管理员到“设定 › 模型”重新填写 Key"},
	{status: []int{403},
		reason: "模型服务拒绝了请求，没有权限", advice: "请管理员确认这个 Key 开通了所选的模型，也允许从 SimpleOps 所在的服务器访问"},
	{status: []int{404}, words: []string{"model not found", "model_not_found", "model does not exist"},
		reason: "模型服务里找不到所选的模型", advice: "请管理员到“设定 › 模型”核对模型名和地址"},
	{status: []int{429}, words: []string{"rate limit", "too many requests"},
		reason: "模型服务限流了，请求太频繁", advice: "过几分钟再试，或者换一个模型"},
	{status: []int{500, 502, 503, 504, 529}, words: []string{"overloaded", "service unavailable", "bad gateway", "gateway timeout"},
		reason: "模型服务暂时出错或者太忙", advice: "过几分钟再试，或者换一个模型"},
	{status: []int{400, 422},
		reason: "模型服务不接受这次请求", advice: "换一个模型再试；一直这样的话，把详情发给管理员"},
	{words: []string{"模型长时间没有"},
		reason: "模型长时间没有输出，已经断开", advice: "可以再问一次；经常这样的话，换一个模型，或者到“设定 › 模型”测试连接"},
	{words: []string{"no such host", "server misbehaving"},
		reason: "找不到模型服务的地址，域名解析失败", advice: "请管理员检查“设定 › 模型”里的地址，以及服务器能不能上网"},
	{words: []string{"x509", "certificate"},
		reason: "模型服务的证书校验不通过", advice: "请管理员检查模型地址、服务器时间，以及公司网络有没有替换证书"},
	{words: []string{"connection refused", "no route to host", "network is unreachable", "i/o timeout", "handshake timeout"},
		reason: "连不上模型服务", advice: "请管理员确认模型服务在运行、地址和端口没写错、服务器能访问它"},
	{words: []string{"unexpected eof", "connection reset", "broken pipe", "stream error", "goaway"},
		reason: "和模型服务的连接断了", advice: "可以再问一次"},
	{words: []string{"context deadline exceeded", "client.timeout"},
		reason: "等得太久，超时了", advice: "可以再问一次；经常这样的话，到“设定 › 模型”测试连接"},
	{words: []string{"读取模型输出失败"},
		reason: "读取模型的输出时出错", advice: "可以再问一次"},
}

// statusInError 取出报错里的 HTTP 状态码，例如“error, status code: 401”“HTTP 502”。
var statusInError = regexp.MustCompile(`(?i)(?:status code:?|http)\s*(\d{3})\b`)

// explain 把运行一轮时的错误换成说得清的原因。已经是人话的（ExplainedError、本来就是中文的说明）原样返回。
func explain(err error) error {
	var done *ExplainedError
	if err == nil || errors.As(err, &done) || errors.Is(err, context.Canceled) {
		return err
	}
	raw := err.Error()
	lower := strings.ToLower(raw)
	status := 0
	if m := statusInError.FindStringSubmatch(raw); m != nil {
		status, _ = strconv.Atoi(m[1])
	}
	for _, rule := range explainRules {
		if rule.matches(status, lower) {
			return &ExplainedError{Reason: rule.reason, Advice: rule.advice, Cause: err}
		}
	}
	if !strings.Contains(raw, "NodeRunError") && strings.ContainsFunc(raw, func(r rune) bool { return unicode.Is(unicode.Han, r) }) {
		return err
	}
	return &ExplainedError{Reason: "程序运行出错，这次没有答完", Advice: "可以再问一次；反复出现的话，把详情发给管理员", Cause: err}
}

func (r explainRule) matches(status int, lower string) bool {
	for _, s := range r.status {
		if s == status {
			return true
		}
	}
	for _, w := range r.words {
		if strings.Contains(lower, w) {
			return true
		}
	}
	return false
}

// errorReason 只取原因，写进“模型没能整理出答复（……）”这样的句子里。
func errorReason(err error) string {
	var e *ExplainedError
	if errors.As(explain(err), &e) {
		return e.Reason
	}
	return truncateRunes(strings.Join(strings.Fields(err.Error()), " "), 120)
}

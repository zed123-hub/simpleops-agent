// Package alerting 把各种监控系统发来的告警，统一转换成 Agent 内部的 Alert 结构。
//
// 不同项目用的告警系统不一样（Prometheus Alertmanager、Grafana、CloudWatch、Zabbix……），
// 所以告警接收做成“可插拔”的：
//
//	监控系统 ──webhook──▶ /api/v1/alerts/{项目}/{环境}/{告警来源ID}
//	                         │  按资源登记里这个告警来源的 type 选适配器
//	                         ▼
//	               Adapter.Parse(请求体) → []Alert（统一结构）
//	                         ▼
//	               故障（incident）：建记录、自动调查、通知负责人
//
// 新接一种告警系统，只需要实现 Adapter 接口并在 adapters 里注册一行，
// 后面的故障记录、调查、通知都不用改。目前内置：
//   - alertmanager：Prometheus Alertmanager 的 webhook（version 4）；
//   - grafana：Grafana 统一告警的 webhook 联络点（格式和 Alertmanager 兼容，多几个字段）；
//   - generic：通用 JSON，任何能发 HTTP 请求的系统（脚本、Zabbix 的 webhook 媒介等）按约定格式发送。
//
// 扩展方向（还没做）：CloudWatch（经 SNS 推送，需要处理订阅确认）、Zabbix 原生格式、
// 定时拉取（没有 webhook 的系统）、解析告警邮件。见 docs/design/09-告警接入与故障.md。
package alerting

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// 告警状态。
const (
	StatusFiring   = "firing"   // 正在发生
	StatusResolved = "resolved" // 已恢复
)

// 告警级别（统一成三档，原始级别保留在 Labels 里）。
const (
	SeverityCritical = "critical"
	SeverityWarning  = "warning"
	SeverityInfo     = "info"
)

// Alert 是统一后的一条告警。
type Alert struct {
	// Fingerprint 唯一标识“同一个告警”：同一告警反复发送、恢复时，指纹相同。
	// 来源自带指纹时用来源的，否则由名称和标签计算。
	Fingerprint string `json:"fingerprint"`
	// Name 是告警名，例如 DemoHostCPUHigh。
	Name string `json:"name"`
	// Status 是 firing（正在发生）或 resolved（已恢复）。
	Status string `json:"status"`
	// Severity 是 critical / warning / info。
	Severity string `json:"severity"`
	// Summary 是一句话说明，Description 是详细说明（都来自告警系统，可能为空）。
	Summary     string `json:"summary"`
	Description string `json:"description"`
	// Target 是出问题的对象，例如主机 instance、服务名。
	Target string `json:"target"`
	// Labels / Annotations 是告警系统给的原始标签和注解，调查时交给 Agent 参考。
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	StartsAt    time.Time         `json:"starts_at"`
	EndsAt      *time.Time        `json:"ends_at,omitempty"`
	// URL 是在告警系统里查看这条告警的地址（例如 Prometheus 的规则表达式页面）。
	URL string `json:"url,omitempty"`
	// GroupKey 是告警系统自己的分组键（Alertmanager / Grafana 的 groupKey，通用 JSON 的 group_key）：
	// 同一次推送里分组键相同的告警，告警系统认为是一组。告警归并时分组键相同也算同一对象。
	GroupKey string `json:"group_key,omitempty"`
}

// Adapter 把某种告警系统的 webhook 请求体解析成统一的 Alert。
type Adapter interface {
	// Type 是资源登记里 alert_sources[].type 填的名字。
	Type() string
	// Parse 解析一次 webhook 请求。一次请求里可能有多条告警。
	Parse(body []byte) ([]Alert, error)
}

// adapters 是内置的适配器。新增一种告警系统时在这里加一行。
var adapters = map[string]Adapter{
	"alertmanager": alertmanagerAdapter{},
	"grafana":      grafanaAdapter{},
	"generic":      genericAdapter{},
}

// ErrUnknownType 表示资源登记里填了没有适配器的告警来源类型。
var ErrUnknownType = errors.New("不支持的告警来源类型")

// Parse 用 sourceType 对应的适配器解析请求体，并补齐、规范化字段。
func Parse(sourceType string, body []byte) ([]Alert, error) {
	adapter, ok := adapters[sourceType]
	if !ok {
		return nil, fmt.Errorf("%w：%s（可选：%s）", ErrUnknownType, sourceType, strings.Join(Types(), "、"))
	}
	alerts, err := adapter.Parse(body)
	if err != nil {
		return nil, fmt.Errorf("解析 %s 告警失败：%w", sourceType, err)
	}
	for i := range alerts {
		normalize(&alerts[i])
	}
	return alerts, nil
}

// Types 返回支持的告警来源类型，按名字排序。
func Types() []string {
	names := make([]string, 0, len(adapters))
	for name := range adapters {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// normalize 统一状态和级别的写法，补上缺失的字段。
func normalize(a *Alert) {
	a.Name = strings.TrimSpace(a.Name)
	if a.Name == "" {
		a.Name = "未命名告警"
	}
	switch strings.ToLower(strings.TrimSpace(a.Status)) {
	case "resolved", "ok", "normal", "recovered":
		a.Status = StatusResolved
	default:
		a.Status = StatusFiring
	}
	a.Severity = normalizeSeverity(a.Severity)
	if a.Target == "" {
		a.Target = firstLabel(a.Labels, "instance", "host", "hostname", "service", "pod", "job")
	}
	if a.StartsAt.IsZero() {
		a.StartsAt = time.Now()
	}
	if a.Fingerprint == "" {
		a.Fingerprint = fingerprint(a.Name, a.Labels, a.Target)
	}
}

// normalizeSeverity 把各家的级别写法归成 critical / warning / info。
func normalizeSeverity(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "critical", "crit", "fatal", "disaster", "high", "p0", "p1", "sev0", "sev1", "emergency", "emerg", "page", "严重", "紧急", "致命":
		return SeverityCritical
	case "info", "information", "informational", "low", "notice", "ok", "提示":
		return SeverityInfo
	default: // warning、error、average、medium、p2、空 等都算 warning
		return SeverityWarning
	}
}

// firstLabel 返回第一个非空的标签值。
func firstLabel(labels map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(labels[k]); v != "" {
			return v
		}
	}
	return ""
}

// fingerprint 由告警名、标签和对象算出稳定的指纹（标签按名字排序后参与计算）。
func fingerprint(name string, labels map[string]string, target string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	fmt.Fprintf(h, "%s\x00%s\x00", name, target)
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\x00", k, labels[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

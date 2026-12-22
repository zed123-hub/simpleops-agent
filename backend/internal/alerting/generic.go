package alerting

import (
	"bytes"
	"encoding/json"
	"errors"
	"time"
)

// genericAdapter 解析通用 JSON 格式。任何能发 HTTP 请求的系统都可以按这个格式发告警，
// 例如自己写的巡检脚本、Zabbix 的 webhook 媒介脚本、CI 流水线。
//
// 请求体可以是一条告警，也可以是 {"alerts": [多条]}：
//
//	{
//	  "name": "订单接口超时",              必填，告警名
//	  "status": "firing",                firing（默认）或 resolved
//	  "severity": "critical",            critical / warning（默认）/ info，也认 high、disaster、P0、P1、emergency 等写法
//	  "summary": "一句话说明",
//	  "description": "详细说明",
//	  "target": "vm-01",                 出问题的对象（主机、服务）
//	  "labels": {"service": "order"},    任意标签
//	  "starts_at": "2026-12-08T10:00:00+09:00",
//	  "ends_at": "…",                    恢复时间（resolved 时）
//	  "url": "https://…",                在原系统里查看的地址
//	  "id": "order-timeout-vm01",        可选：同一个 id 视为同一条告警（不填按名称和标签计算）
//	  "group_key": "order-release-42"    可选：分组键相同的告警归到同一条故障（告警归并）
//	}
type genericAdapter struct{}

func (genericAdapter) Type() string { return "generic" }

type genericAlert struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Status      string            `json:"status"`
	Severity    string            `json:"severity"`
	Summary     string            `json:"summary"`
	Description string            `json:"description"`
	Target      string            `json:"target"`
	Labels      map[string]string `json:"labels"`
	StartsAt    *time.Time        `json:"starts_at"`
	EndsAt      *time.Time        `json:"ends_at"`
	URL         string            `json:"url"`
	GroupKey    string            `json:"group_key"`
}

func (genericAdapter) Parse(body []byte) ([]Alert, error) {
	var many struct {
		Alerts []genericAlert `json:"alerts"`
	}
	trimmed := bytes.TrimSpace(body)
	if len(trimmed) == 0 {
		return nil, errors.New("请求体为空")
	}
	if err := json.Unmarshal(trimmed, &many); err != nil {
		return nil, err
	}
	if len(many.Alerts) == 0 { // 不是 {"alerts": [...]}，按单条解析
		var one genericAlert
		if err := json.Unmarshal(trimmed, &one); err != nil {
			return nil, err
		}
		many.Alerts = []genericAlert{one}
	}

	alerts := make([]Alert, 0, len(many.Alerts))
	for _, g := range many.Alerts {
		if g.Name == "" {
			return nil, errors.New("每条告警都要有 name")
		}
		a := Alert{
			Fingerprint: g.ID,
			Name:        g.Name,
			Status:      g.Status,
			Severity:    g.Severity,
			Summary:     g.Summary,
			Description: g.Description,
			Target:      g.Target,
			Labels:      g.Labels,
			URL:         g.URL,
			EndsAt:      g.EndsAt,
			GroupKey:    g.GroupKey,
		}
		if g.StartsAt != nil {
			a.StartsAt = *g.StartsAt
		}
		alerts = append(alerts, a)
	}
	return alerts, nil
}

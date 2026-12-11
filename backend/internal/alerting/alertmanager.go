package alerting

import (
	"encoding/json"
	"errors"
	"time"
)

// alertmanagerAdapter 解析 Prometheus Alertmanager 的 webhook（payload version 4）。
//
// Alertmanager 的配置示例（receivers 里加一个 webhook，令牌放在文件里）：
//
//   - name: simpleops-agent
//     webhook_configs:
//   - url: http://<Agent 地址>:18800/api/v1/alerts/demo/dev/alertmanager
//     send_resolved: true
//     http_config:
//     authorization:
//     credentials_file: /etc/alertmanager/secrets/simpleops_webhook_token
type alertmanagerAdapter struct{}

func (alertmanagerAdapter) Type() string { return "alertmanager" }

// amPayload 是 Alertmanager webhook 的请求体（只列出用到的字段）。
type amPayload struct {
	Version      string            `json:"version"`
	Status       string            `json:"status"`
	ExternalURL  string            `json:"externalURL"`
	CommonLabels map[string]string `json:"commonLabels"`
	GroupKey     string            `json:"groupKey"`
	Alerts       []amAlert         `json:"alerts"`
}

type amAlert struct {
	Status       string            `json:"status"`
	Labels       map[string]string `json:"labels"`
	Annotations  map[string]string `json:"annotations"`
	StartsAt     time.Time         `json:"startsAt"`
	EndsAt       time.Time         `json:"endsAt"`
	GeneratorURL string            `json:"generatorURL"`
	Fingerprint  string            `json:"fingerprint"`
}

func (alertmanagerAdapter) Parse(body []byte) ([]Alert, error) {
	var p amPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	if len(p.Alerts) == 0 {
		return nil, errors.New("请求里没有 alerts")
	}
	alerts := make([]Alert, 0, len(p.Alerts))
	for _, a := range p.Alerts {
		out := fromAlertmanager(a)
		out.GroupKey = p.GroupKey
		alerts = append(alerts, out)
	}
	return alerts, nil
}

// fromAlertmanager 转换一条 Alertmanager 格式的告警（Grafana 适配器也复用它）。
func fromAlertmanager(a amAlert) Alert {
	out := Alert{
		Fingerprint: a.Fingerprint,
		Name:        a.Labels["alertname"],
		Status:      a.Status,
		Severity:    a.Labels["severity"],
		Summary:     firstLabel(a.Annotations, "summary", "title"),
		Description: firstLabel(a.Annotations, "description", "message"),
		Labels:      a.Labels,
		Annotations: a.Annotations,
		StartsAt:    a.StartsAt,
		URL:         a.GeneratorURL,
	}
	// Alertmanager 对还没恢复的告警把 endsAt 填成 0001-01-01，只有恢复了才有意义
	if out.Status == StatusResolved && !a.EndsAt.IsZero() && a.EndsAt.Year() > 1 {
		ends := a.EndsAt
		out.EndsAt = &ends
	}
	return out
}

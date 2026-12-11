package alerting

import (
	"encoding/json"
	"errors"
)

// grafanaAdapter 解析 Grafana 统一告警（Unified Alerting）webhook 联络点发来的请求。
//
// 格式和 Alertmanager 兼容，另外每条告警多了 valueString（触发时的数值）、
// dashboardURL / panelURL（对应的看板和面板）等字段，这里把它们放进注解，调查时可以参考。
//
// Grafana 里的配置：Alerting → Contact points → 新建，类型选 Webhook，
// URL 填 http://<Agent 地址>:18800/api/v1/alerts/<项目>/<环境>/<告警来源ID>，
// Optional settings 里 Authorization Header 的 Scheme 填 Bearer，Credentials 填交给 Agent 的令牌。
type grafanaAdapter struct{}

func (grafanaAdapter) Type() string { return "grafana" }

type grafanaPayload struct {
	Title    string         `json:"title"`
	GroupKey string         `json:"groupKey"`
	Alerts   []grafanaAlert `json:"alerts"`
}

type grafanaAlert struct {
	amAlert
	ValueString  string `json:"valueString"`
	DashboardURL string `json:"dashboardURL"`
	PanelURL     string `json:"panelURL"`
	SilenceURL   string `json:"silenceURL"`
}

func (grafanaAdapter) Parse(body []byte) ([]Alert, error) {
	var p grafanaPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, err
	}
	if len(p.Alerts) == 0 {
		return nil, errors.New("请求里没有 alerts")
	}
	alerts := make([]Alert, 0, len(p.Alerts))
	for _, ga := range p.Alerts {
		a := fromAlertmanager(ga.amAlert)
		a.GroupKey = p.GroupKey
		extra := map[string]string{"value": ga.ValueString, "dashboard_url": ga.DashboardURL, "panel_url": ga.PanelURL}
		for k, v := range extra {
			if v == "" {
				continue
			}
			if a.Annotations == nil {
				a.Annotations = map[string]string{}
			}
			a.Annotations[k] = v
		}
		if a.URL == "" {
			a.URL = firstLabel(extra, "panel_url", "dashboard_url")
		}
		alerts = append(alerts, a)
	}
	return alerts, nil
}

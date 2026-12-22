package alerting

import (
	"errors"
	"testing"
)

// Alertmanager 的真实格式（version 4），一条正在发生、一条已恢复。
const alertmanagerBody = `{
  "version": "4", "status": "firing", "receiver": "simpleops-agent",
  "externalURL": "http://192.0.2.10:9193",
  "alerts": [
    {"status": "firing",
     "labels": {"alertname": "DemoHostCPUHigh", "instance": "localhost:9100", "severity": "warning"},
     "annotations": {"summary": "主机 CPU 使用率超过 90%", "description": "CPU 96.2%"},
     "startsAt": "2026-12-08T01:00:00Z", "endsAt": "0001-01-01T00:00:00Z",
     "generatorURL": "http://192.0.2.10:9190/graph?g0.expr=x", "fingerprint": "a1b2c3"},
    {"status": "resolved",
     "labels": {"alertname": "DemoAppPortDown", "instance": "http://192.0.2.10:30080/healthz", "severity": "critical"},
     "annotations": {"summary": "应用 storefront 的端口无法访问"},
     "startsAt": "2026-12-08T00:50:00Z", "endsAt": "2026-12-08T00:55:00Z", "fingerprint": "d4e5f6"}
  ]}`

func TestParseAlertmanager(t *testing.T) {
	alerts, err := Parse("alertmanager", []byte(alertmanagerBody))
	if err != nil {
		t.Fatal(err)
	}
	if len(alerts) != 2 {
		t.Fatalf("应解析出 2 条，得到 %d", len(alerts))
	}
	cpu, port := alerts[0], alerts[1]
	if cpu.Name != "DemoHostCPUHigh" || cpu.Status != StatusFiring || cpu.Severity != SeverityWarning ||
		cpu.Target != "localhost:9100" || cpu.Fingerprint != "a1b2c3" || cpu.Summary != "主机 CPU 使用率超过 90%" {
		t.Errorf("CPU 告警解析不对：%+v", cpu)
	}
	if cpu.EndsAt != nil {
		t.Errorf("正在发生的告警不应有结束时间：%v", cpu.EndsAt)
	}
	if port.Status != StatusResolved || port.Severity != SeverityCritical || port.EndsAt == nil {
		t.Errorf("恢复的告警解析不对：%+v", port)
	}
}

func TestParseGrafana(t *testing.T) {
	body := `{"receiver": "simpleops", "status": "firing", "title": "[FIRING:1] 磁盘",
	  "alerts": [{"status": "firing", "labels": {"alertname": "磁盘快满了", "grafana_folder": "主机", "host": "vm-01"},
	    "annotations": {"summary": "/ 使用率 93%"}, "startsAt": "2026-12-08T01:00:00Z",
	    "fingerprint": "g1", "valueString": "[ var='A' value=93.1 ]", "panelURL": "http://grafana/d/x?viewPanel=2"}]}`
	alerts, err := Parse("grafana", []byte(body))
	if err != nil {
		t.Fatal(err)
	}
	a := alerts[0]
	if a.Name != "磁盘快满了" || a.Target != "vm-01" || a.Annotations["value"] == "" || a.URL != "http://grafana/d/x?viewPanel=2" {
		t.Errorf("Grafana 告警解析不对：%+v", a)
	}
	if a.Severity != SeverityWarning { // 没写级别时按 warning
		t.Errorf("默认级别应为 warning，得到 %s", a.Severity)
	}
}

func TestParseGenericSingleAndMany(t *testing.T) {
	one, err := Parse("generic", []byte(`{"name": "订单接口超时", "severity": "high", "target": "order-api", "id": "order-timeout"}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(one) != 1 || one[0].Severity != SeverityCritical || one[0].Fingerprint != "order-timeout" || one[0].Status != StatusFiring {
		t.Errorf("单条通用告警解析不对：%+v", one)
	}

	many, err := Parse("generic", []byte(`{"alerts": [
	  {"name": "A", "status": "resolved", "labels": {"host": "vm-02"}},
	  {"name": "A", "labels": {"host": "vm-02"}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if len(many) != 2 || many[0].Status != StatusResolved || many[0].Target != "vm-02" {
		t.Errorf("多条通用告警解析不对：%+v", many)
	}
	if many[0].Fingerprint == "" || many[0].Fingerprint != many[1].Fingerprint {
		t.Errorf("同名同标签的告警应得到相同指纹：%q %q", many[0].Fingerprint, many[1].Fingerprint)
	}

	if _, err := Parse("generic", []byte(`{"severity": "warning"}`)); err == nil {
		t.Error("没有 name 的通用告警应该报错")
	}
}

func TestParseUnknownTypeAndBadBody(t *testing.T) {
	if _, err := Parse("zabbix", []byte(`{}`)); !errors.Is(err, ErrUnknownType) {
		t.Errorf("未知类型应返回 ErrUnknownType，得到 %v", err)
	}
	if _, err := Parse("alertmanager", []byte(`not json`)); err == nil {
		t.Error("坏的请求体应该报错")
	}
	if _, err := Parse("alertmanager", []byte(`{"alerts": []}`)); err == nil {
		t.Error("没有告警的请求应该报错")
	}
}

// 常见的最高级写法都算严重；error 和认不出的算警告。
func TestSeverityWords(t *testing.T) {
	for want, words := range map[string][]string{
		SeverityCritical: {"critical", "P0", "p1", "SEV0", "sev1", "Emergency", "emerg", "high", "disaster", " 致命 "},
		SeverityWarning:  {"", "warning", "error", "average", "P2", "没见过的"},
		SeverityInfo:     {"info", "notice", "low"},
	} {
		for _, w := range words {
			if got := normalizeSeverity(w); got != want {
				t.Errorf("%q 应算 %s，得到 %s", w, want, got)
			}
		}
	}
}

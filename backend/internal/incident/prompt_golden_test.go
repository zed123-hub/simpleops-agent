package incident

import (
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/prompts/prompttest"
)

// 提示词快照：告警自动调查时交给 Agent 的问题（新故障、多条告警、升级、复发、手动重新调查）。
func TestInvestigationQuestionGolden(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Tokyo")
	first := time.Date(2026, 12, 9, 1, 20, 0, 0, time.UTC)
	inc := &Incident{ID: 7, AlertName: "DemoHostDiskHigh", Title: "web-01 磁盘使用率超过 90%", Severity: "critical", SourceID: "alertmanager-push",
		Description: "/var 93%", Target: "instance=10.0.0.1:9100", FirstSeenAt: first, FiredCount: 3,
		Labels: map[string]string{"severity": "critical", "instance": "10.0.0.1:9100"}}
	one := []RelatedAlert{{AlertName: "DemoHostDiskHigh", Title: "web-01 磁盘使用率超过 90%", Severity: "critical", SourceID: "alertmanager-push", FirstSeenAt: first}}
	many := append(append([]RelatedAlert{}, one...), RelatedAlert{AlertName: "DemoNodeDown", Title: "node exporter 掉线", Severity: "warning",
		Target: "instance=10.0.0.1:9100", SourceID: "alertmanager-push", FirstSeenAt: first.Add(2 * time.Minute), AlertStatus: "resolved",
		Description: "抓取失败", Labels: map[string]string{"job": "node"}})
	bare := &Incident{ID: 8, AlertName: "Ping", Title: "Ping", Severity: "info", SourceID: "s", FirstSeenAt: first}

	prompttest.Golden(t, "investigation-new", buildQuestion(inc, one, investigationRun{Round: 1}, loc))
	prompttest.Golden(t, "investigation-grouped", buildQuestion(inc, many, investigationRun{Round: 1}, loc))
	prompttest.Golden(t, "investigation-bare", buildQuestion(bare, nil, investigationRun{}, loc))
	prompttest.Golden(t, "investigation-escalated", buildQuestion(inc, many, investigationRun{Round: 2, Reason: ReasonEscalated}, loc))
	prompttest.Golden(t, "investigation-refire", buildQuestion(inc, one, investigationRun{Round: 3, Reason: ReasonRefire}, loc))
	prompttest.Golden(t, "investigation-manual", buildQuestion(inc, one, investigationRun{Round: 2, Reason: ReasonManual}, loc))
}

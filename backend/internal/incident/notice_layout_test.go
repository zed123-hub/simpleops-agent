package incident

import (
	"strings"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/notify"
)

// “调查完成”的排版：群聊标题不带环境、概要行有环境/告警/对象/开始时间，阶段性提示挪到概要行和邮件结论上面。
func TestInvestigatedLayout(t *testing.T) {
	loc := time.FixedZone("JST", 9*3600)
	n := Notice{
		Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, ProjectName: "演示项目", EnvironmentName: "开发环境", Location: loc,
		Incident: Incident{ID: 12, Title: "worker-1 内存高", AlertName: "HostMemoryHigh", Severity: "warning", SourceID: "am",
			Target: "worker-1", FirstSeenAt: time.Date(2026, 12, 20, 5, 22, 0, 0, time.UTC), Investigation: InvestigationDone,
			Summary: "> 本轮查询已达到token 上限（30000），下面是根据已经查到的结果给出的**阶段性答复**，可能不完整。需要的话可以接着追问。\n\n" +
				"**结论**：内存被 cache 占满 [E1]。\n\n| 进程 | 内存 |\n|---|---|\n| java | 3.1G |"},
		Round: 2, Reason: ReasonManual,
	}
	m := buildMessage(notify.EventInvestigated, n)
	if m.Title != "[SimpleOps 故障 #12 · 重新调查][警告] worker-1 内存高" {
		t.Errorf("群聊标题：%s", m.Title)
	}
	want := "演示项目 / 开发环境 · 告警 HostMemoryHigh（警告） · 对象 worker-1 · 开始 12-20 14:22 · 第 2 次调查（有人点了重新调查）\n" +
		"到达 token 上限（30000），下面是阶段性结论"
	if m.Meta != want {
		t.Errorf("概要行：%q", m.Meta)
	}
	if m.Ref != "故障 #12" || strings.Contains(m.Body, "本轮查询") || strings.Contains(m.Body, "[E1]") {
		t.Errorf("正文去掉阶段性提示和 [E1]：%+v", m)
	}
	if !strings.HasSuffix(m.Email.Subject, "（演示项目 / 开发环境）") || !strings.Contains(m.Email.HTML, "到达 token 上限（30000），下面是阶段性结论") ||
		!strings.Contains(m.Email.HTML, "<table cellpadding=\"5\"") {
		t.Errorf("邮件标题带环境、结论上面有阶段性提示、表格画成表格：%s\n%s", m.Email.Subject, m.Email.HTML)
	}
}

package evidence

import (
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestRecorderNumbersEvidenceInOrder(t *testing.T) {
	r := NewRecorder()
	first := r.Add(Evidence{Title: "第一条"})
	second := r.Add(Evidence{Title: "第二条"})
	if first.ID != "E1" || second.ID != "E2" {
		t.Fatalf("编号应为 E1、E2，得到 %s、%s", first.ID, second.ID)
	}
	if first.QueriedAt.IsZero() {
		t.Fatal("没填查询时间时应自动补上")
	}
}

func TestRecorderIsSafeForConcurrentTools(t *testing.T) {
	r := NewRecorder()
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); r.Add(Evidence{}) }()
	}
	wg.Wait()

	ids := map[string]bool{}
	for _, item := range r.All() {
		if ids[item.ID] {
			t.Fatalf("编号 %s 重复", item.ID)
		}
		ids[item.ID] = true
	}
	if len(ids) != 50 {
		t.Fatalf("应有 50 条证据，得到 %d", len(ids))
	}
}

func TestReportUnknownWhenNoEvidence(t *testing.T) {
	report := BuildReport(nil, "CPU 很正常")
	if !report.Unknown || !strings.Contains(report.Note, "未知") {
		t.Fatalf("没有证据时来源应为未知，得到 %+v", report)
	}
	if !strings.Contains(report.Markdown(time.UTC), "未知") {
		t.Fatal("Markdown 来源也应显示未知")
	}
}

func TestReportFlagsCitationsThatDoNotExist(t *testing.T) {
	items := []Evidence{{ID: "E1", Title: "CPU", Status: StatusOK}}
	report := BuildReport(items, "CPU 为 **12%** [E1]，内存 80% [E9]。")
	if report.Unknown {
		t.Fatal("有证据时不应整体标为未知")
	}
	if len(report.UnknownCitations) != 1 || report.UnknownCitations[0] != "E9" {
		t.Fatalf("应标出不存在的 E9，得到 %v", report.UnknownCitations)
	}
}

func TestGrafanaExploreLinkCarriesQueryAndTimeRange(t *testing.T) {
	from := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	to := from.Add(24 * time.Hour)
	link, err := GrafanaExploreLink("http://grafana:3000/", 1, "prom-uid", `up{job="node"}`, from, to)
	if err != nil {
		t.Fatal(err)
	}

	parsed, _ := url.Parse(link)
	if parsed.Path != "/explore" {
		t.Fatalf("应指向 /explore，得到 %s", parsed.Path)
	}
	var panes map[string]struct {
		Queries []struct{ Expr string }
		Range   struct{ From, To string }
	}
	if err := json.Unmarshal([]byte(parsed.Query().Get("panes")), &panes); err != nil {
		t.Fatalf("panes 参数应是 JSON: %v", err)
	}
	pane := panes["simpleops"]
	if pane.Queries[0].Expr != `up{job="node"}` {
		t.Fatalf("链接里的 PromQL 不对: %s", pane.Queries[0].Expr)
	}
	wantFrom, wantTo := strconv.FormatInt(from.UnixMilli(), 10), strconv.FormatInt(to.UnixMilli(), 10)
	if pane.Range.From != wantFrom || pane.Range.To != wantTo {
		t.Fatalf("时间段应为毫秒时间戳，得到 %s ~ %s", pane.Range.From, pane.Range.To)
	}
}

// Cited 按第一次出现的顺序列出答复引用了、本轮也存在的编号；沿用之前的证据没被引用时不算本轮用到了数据。
func TestBuildReportCitedAndCarriedEvidence(t *testing.T) {
	items := []Evidence{
		{ID: "E1", Kind: KindKnowledge, Status: StatusOK, Reused: true},
		{ID: "E2", Kind: KindKnowledge, Status: StatusOK, Auto: true}, // 早先的自动检索，同样处理
		{ID: "E3", Kind: KindCommand, Status: StatusOK},
	}
	report := BuildReport(items, "磁盘 91% [E3]，处理步骤见手册 [E2][E3]，另见 [E9]。")
	if strings.Join(report.Cited, ",") != "E3,E2" || report.Unknown {
		t.Fatalf("Cited 应为 E3,E2 且不是未知：%+v", report)
	}
	if len(report.UnknownCitations) != 1 || report.UnknownCitations[0] != "E9" {
		t.Fatalf("E9 不存在，应列为未知编号：%+v", report.UnknownCitations)
	}
	if md := report.Markdown(time.UTC); strings.Contains(md, "[E1]") || !strings.Contains(md, "[E2]") {
		t.Fatalf("纯文本来源里不列沿用过来、没引用的 E1：%s", md)
	}

	// 只有带过来的证据、答复一个都没引用：答复是凭模型自己的知识写的，来源算未知。
	report = BuildReport(items[:2], "这是通用经验。")
	if !report.Unknown || !strings.Contains(report.Note, "没有引用") || len(report.Cited) != 0 {
		t.Fatalf("只有没被引用的沿用证据时应为未知：%+v", report)
	}
	// 引用了沿用的证据：算有来源。
	if report = BuildReport(items[:1], "web07 91% [E1]。"); report.Unknown || len(report.Cited) != 1 {
		t.Fatalf("引用了沿用的证据，不应是未知：%+v", report)
	}
}

package incident

import (
	"context"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/task"
)

// 本文件把故障和任务接起来：
//   - 自动调查归内置任务“新故障自动调查”管：开关、上限、每天次数，每次调查在任务页记一条运行；
//   - 新故障、恢复后又发生、已解决这三件事交给事件任务（条件符合的各运行一次）；
//   - 任务那边要刷新故障事件内容、试跑时找最近一次故障，也从这里拿（实现 task.EventSource）。

// Tasks 是故障服务要用的任务能力（task.Service 实现，app 里用 SetTasks 接上；为 nil 时照旧按配置自动调查）。
type Tasks interface {
	Emit(ctx context.Context, ev task.Event) (queued, skipped int)
	AutoInvestigation(ctx context.Context, scope inventory.Scope) (bool, string)
	InvestigationLimitReached(ctx context.Context, scope inventory.Scope) string
	BeginInvestigation(ctx context.Context, scope inventory.Scope, ev task.Event, detail string, manual bool, by string) (task.InvestigationPlan, error)
	FinishInvestigation(ctx context.Context, runID, conversationID uint, reply *chat.Message, calls int, runErr error)
}

// SetTasks 接上任务服务（任务服务也要用故障服务，所以两边建好后再互相接上）。
func (s *Service) SetTasks(t Tasks) { s.tasks = t }

// eventKindFor 是调查原因对应的事件种类（运行记录上记的）。
func eventKindFor(reason string) string {
	if reason == ReasonRefire {
		return task.EventIncidentRefire
	}
	return task.EventIncidentNew
}

// incidentEvent 把故障写成任务事件。Details 交给 Agent（事件任务的问题里），写清楚是哪条故障、哪些告警、
// 调查结论和人填的原因（有的话），都截短。
func (s *Service) incidentEvent(inc *Incident, alerts []RelatedAlert, kind string) task.Event {
	scope := inventory.Scope{ProjectID: inc.ProjectID, Environment: inc.Environment}
	loc := s.location(scope)
	var d strings.Builder
	fmt.Fprintf(&d, "- 故障：#%d「%s」\n", inc.ID, oneLine(displayTitle(*inc)))
	fmt.Fprintf(&d, "- 级别：%s；告警名：%s\n", sevName(inc.Severity), oneLine(inc.AlertName))
	if inc.Target != "" {
		fmt.Fprintf(&d, "- 对象：%s\n", oneLine(inc.Target))
	}
	status := "还在发生"
	if inc.AlertStatus == "resolved" {
		status = "指标已恢复"
	}
	fmt.Fprintf(&d, "- 首次发生：%s；共收到 %d 次；告警状态：%s\n", inc.FirstSeenAt.In(loc).Format("2006-01-02 15:04"), inc.FiredCount, status)
	if len(alerts) > 1 {
		d.WriteString("- 关联告警：\n")
		for i, a := range alerts {
			if i == 8 {
				fmt.Fprintf(&d, "    - ……还有 %d 条\n", len(alerts)-8)
				break
			}
			fmt.Fprintf(&d, "    - %s：%s（%s）\n", oneLine(a.AlertName), oneLine(cut(a.Title, 120)), alertLine(a))
		}
	}
	if inc.Description != "" {
		fmt.Fprintf(&d, "- 描述：%s\n", oneLine(cut(inc.Description, 500)))
	}
	if inc.Summary != "" {
		fmt.Fprintf(&d, "- 自动调查结论：\n\n%s\n", indentText(cut(inc.Summary, 1500)))
	}
	if inc.Status == StatusResolved {
		fmt.Fprintf(&d, "- 故障原因（%s 填写）：%s\n", operatorName(inc.ResolvedBy), oneLine(cut(inc.RootCause, 1000)))
	}
	return task.Event{
		Kind: kind, ProjectID: inc.ProjectID, Environment: inc.Environment,
		Ref:      fmt.Sprintf("incident:%d", inc.ID),
		Title:    fmt.Sprintf("故障 #%d「%s」（%s）", inc.ID, cut(oneLine(displayTitle(*inc)), 80), sevName(inc.Severity)),
		Severity: inc.Severity, AlertName: inc.AlertName, Details: d.String(),
	}
}

// emit 把故障事件交给条件符合的事件任务，排上队的在时间线上记一笔。delay 是过多久再运行（等同一批告警到齐）。
func (s *Service) emit(ctx context.Context, inc *Incident, kind string, delay time.Duration) {
	if s.tasks == nil || inc.SilenceID != nil {
		return
	}
	alerts, _ := s.alertsOf(ctx, inc.ID)
	ev := s.incidentEvent(inc, alerts, kind)
	ev.Delay = delay
	queued, skipped := s.tasks.Emit(context.WithoutCancel(ctx), ev)
	switch {
	case queued > 0 && skipped > 0:
		s.addEvent(ctx, inc.ID, EventTasksTriggered, fmt.Sprintf("触发了 %d 个事件任务（另有 %d 个没执行：上一次没跑完或到了每天上限），结果在任务页看", queued, skipped))
	case queued > 0:
		s.addEvent(ctx, inc.ID, EventTasksTriggered, fmt.Sprintf("触发了 %d 个事件任务，结果在任务页看", queued))
	case skipped > 0:
		s.addEvent(ctx, inc.ID, EventTasksTriggered, fmt.Sprintf("有 %d 个事件任务条件符合但没执行（上一次没跑完或到了每天上限）", skipped))
	}
}

// RefreshIncidentEvent 重新读一次故障，写成事件（task.EventSource）：新故障等了一会儿才运行事件任务，
// 期间归并进来的告警、调查结论也要带上。故障不存在了返回 false。
func (s *Service) RefreshIncidentEvent(ctx context.Context, ev task.Event) (task.Event, bool) {
	id, err := strconv.ParseUint(strings.TrimPrefix(ev.Ref, "incident:"), 10, 64)
	if err != nil {
		return ev, false
	}
	inc, err := s.get(ctx, uint(id))
	if err != nil {
		return ev, false
	}
	alerts, _ := s.alertsOf(ctx, inc.ID)
	return s.incidentEvent(inc, alerts, ev.Kind), true
}

// LatestIncidentEvent 找环境里最近一次符合条件的故障事件（task.EventSource），给事件任务试跑用。
func (s *Service) LatestIncidentEvent(ctx context.Context, scope inventory.Scope, kind string, match func(task.Event) bool) (task.Event, bool) {
	q := s.db.WithContext(ctx).Where("project_id = ? AND environment = ? AND merged_into IS NULL AND silence_id IS NULL",
		scope.ProjectID, scope.Environment)
	switch kind {
	case task.EventIncidentResolved:
		q = q.Where("status = ?", StatusResolved).Order("resolved_at DESC")
	case task.EventIncidentRefire:
		q = q.Where("id IN (?)", s.db.Model(&Event{}).Select("incident_id").Where("kind = ?", EventFiredAgain)).Order("last_seen_at DESC")
	default:
		q = q.Order("id DESC")
	}
	var list []Incident
	if err := q.Limit(30).Find(&list).Error; err != nil {
		log.Printf("找最近一次故障事件失败：%v", err)
		return task.Event{}, false
	}
	for i := range list {
		alerts, _ := s.alertsOf(ctx, list[i].ID)
		ev := s.incidentEvent(&list[i], alerts, kind)
		if match(ev) {
			return ev, true
		}
	}
	return task.Event{}, false
}

// oneLine 把换行换成空格（告警内容放进一行列表项里）。
func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

// cut 把文字截到 n 个字以内。
func cut(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "……"
}

// indentText 给多行文字每行前面加 4 个空格（放在列表项下面）。
func indentText(s string) string {
	return "    " + strings.ReplaceAll(strings.TrimSpace(s), "\n", "\n    ")
}

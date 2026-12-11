package incident

// 告警归并（docs/design/09“告警归并”）：一个根因只产生一条故障、只调查一次、只发一封调查结论。
//
//	新告警到达（不是已有告警的重复推送）
//	  ├─ 同一环境 window 分钟内新建、还没解决的故障里，有和它“同一对象”的告警 ──▶ 挂到那条故障下（关联告警）
//	  └─ 都没有 ──▶ 新建故障，等 wait 秒（让同一批告警到齐）再开始调查
//
// “同一对象”按新告警所属告警来源的规则判断（inventory.GroupingRule）：labels 里任何一项相同
// （instance / host / node 这类按机器比较），或告警系统的分组键相同。
// 归进来的告警不单独调查：还没开始调查的，和第一条告警一起交给同一次调查；调查已经结束的，不另发通知，
// 只有级别比原来高时按“恢复后又发生”同一套间隔规则重新调查（邮件标题写“新增告警”）。
// 归并是按规则猜的，猜错了可以在页面上拆分（Split）、合并（Merge）。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/alerting"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage"
)

// ReasonEscalated 是“归并进了级别更高的告警”引起的重新调查（investigatePayload.Reason）。
const ReasonEscalated = "escalated"

// severityRank 是级别的高低，用来挑“最严重的那条告警”。
func severityRank(sev string) int {
	switch sev {
	case alerting.SeverityCritical:
		return 3
	case alerting.SeverityWarning:
		return 2
	case alerting.SeverityInfo:
		return 1
	}
	return 0
}

// hostLabels 是按“机器”比较的标签：值里的协议、端口、路径都去掉再比。
var hostLabels = map[string]bool{"instance": true, "host": true, "hostname": true, "node": true, "nodename": true}

// hostOf 从 instance 这类标签值里取出机器名或 IP：
// "10.0.0.5:9100" → "10.0.0.5"，"http://storefront.demo:8080/healthz" → "storefront.demo"，"[::1]:9100" → "::1"。
func hostOf(v string) string {
	v = strings.ToLower(strings.TrimSpace(v))
	if i := strings.Index(v, "://"); i >= 0 {
		v = v[i+3:]
	}
	if i := strings.IndexAny(v, "/?#"); i >= 0 {
		v = v[:i]
	}
	if i := strings.LastIndex(v, "@"); i >= 0 {
		v = v[i+1:]
	}
	if host, _, err := net.SplitHostPort(v); err == nil {
		return host
	}
	return strings.Trim(v, "[]")
}

// objectKeys 返回一条告警的“对象”有哪些写法：键用来比较，值是写在时间线上的说明。
// 两条告警只要有一个键相同，就算同一对象。
func objectKeys(labels map[string]string, target, groupKey string, rule inventory.GroupingRule) map[string]string {
	keys := map[string]string{}
	usesHost := false
	for _, spec := range rule.Labels {
		names := strings.Split(spec, "+")
		if len(names) == 1 && hostLabels[names[0]] {
			usesHost = true
			if h := hostOf(labels[names[0]]); h != "" {
				keys["host:"+h] = "同一机器 " + h
			}
			continue
		}
		values := make([]string, 0, len(names))
		for _, name := range names {
			v := strings.TrimSpace(labels[name])
			if v == "" {
				values = nil
				break
			}
			values = append(values, v)
		}
		if len(values) > 0 {
			value := strings.Join(values, "/")
			keys["label:"+spec+"="+value] = fmt.Sprintf("同一 %s：%s", spec, value)
		}
	}
	// 通用 JSON 这类只填了 target 没有标签的告警：target 也当机器比较。
	if usesHost && target != "" {
		if h := hostOf(target); h != "" {
			keys["host:"+h] = "同一机器 " + h
		}
	}
	if rule.UseGroupKey && groupKey != "" {
		keys["group:"+groupKey] = "告警系统的分组键相同"
	}
	return keys
}

// findGroup 找新告警可以归进去的故障：同一环境、窗口内新建、还没解决、没被合并走，
// 而且有和新告警同一对象的告警。有多条时取最近新建的。返回故障和归进来的原因。
func (s *Service) findGroup(ctx context.Context, scope inventory.Scope, rule inventory.GroupingRule, a alerting.Alert) (*Incident, string, error) {
	mine := objectKeys(a.Labels, a.Target, a.GroupKey, rule)
	if len(mine) == 0 {
		return nil, "", nil
	}
	var candidates []Incident
	if err := s.db.WithContext(ctx).
		Where("project_id = ? AND environment = ? AND status = ? AND merged_into IS NULL AND created_at >= ?",
			scope.ProjectID, scope.Environment, StatusOpen, time.Now().Add(-rule.Window)).
		Order("created_at DESC").Limit(50).Find(&candidates).Error; err != nil {
		return nil, "", fmt.Errorf("查询可以归并的故障失败: %w", err)
	}
	for i := range candidates {
		alerts, err := s.alertsOf(ctx, candidates[i].ID)
		if err != nil {
			return nil, "", err
		}
		for _, other := range alerts {
			for key := range objectKeys(other.Labels, other.Target, other.GroupKey, rule) {
				if why, ok := mine[key]; ok {
					return &candidates[i], why, nil
				}
			}
		}
	}
	return nil, "", nil
}

// alertsOf 返回故障下的关联告警，最严重的在前，同级别按首次发生排。
func (s *Service) alertsOf(ctx context.Context, incidentID uint) ([]RelatedAlert, error) {
	list := []RelatedAlert{}
	if err := s.db.WithContext(ctx).Where("incident_id = ?", incidentID).Order("first_seen_at, id").Find(&list).Error; err != nil {
		return nil, fmt.Errorf("查询关联告警失败: %w", err)
	}
	sort.SliceStable(list, func(i, j int) bool { return severityRank(list[i].Severity) > severityRank(list[j].Severity) })
	return list, nil
}

// newRelatedAlert 把一条告警变成关联告警的记录。
func newRelatedAlert(incidentID uint, scope inventory.Scope, source inventory.AlertSource, a alerting.Alert, matchedBy string) *RelatedAlert {
	title := a.Summary
	if title == "" {
		title = a.Name
	}
	now := time.Now()
	return &RelatedAlert{
		IncidentID: incidentID, ProjectID: scope.ProjectID, Environment: scope.Environment,
		SourceID: source.ID, SourceType: source.Type, Fingerprint: a.Fingerprint, AlertName: a.Name,
		Title: truncate(title, 200), Severity: a.Severity, Target: a.Target, Description: a.Description,
		Labels: a.Labels, Annotations: a.Annotations, AlertURL: a.URL, GroupKey: a.GroupKey,
		AlertStatus: alerting.StatusFiring, FirstSeenAt: a.StartsAt, LastSeenAt: now, FiredCount: 1,
		MatchedBy: matchedBy, Active: true,
	}
}

// primaryFields 是“故障上显示的那条告警”要更新的字段（故障标题、级别、对象等跟着最严重的告警走）。
func primaryFields(a RelatedAlert) map[string]any {
	return map[string]any{
		"source_id": a.SourceID, "source_type": a.SourceType, "fingerprint": a.Fingerprint,
		"alert_name": a.AlertName, "title": a.Title, "severity": a.Severity, "target": a.Target,
		"description": a.Description, "labels": jsonText(a.Labels), "annotations": jsonText(a.Annotations),
		"alert_url": a.AlertURL,
	}
}

// jsonText 把标签写成 labels / annotations 列里存的 JSON（按列名整体更新时，Gorm 不会替 map 做序列化）。
func jsonText(m map[string]string) any {
	if m == nil {
		return nil
	}
	b, err := json.Marshal(m)
	if err != nil {
		return nil
	}
	return string(b)
}

// attach 把新告警挂到已有故障下。同一来源同一指纹的告警已经在别的未解决故障里时返回唯一约束错误
// （另一个实例刚记过），调用方按“重复推送”处理。
// sil 是这条告警命中的维护静默（照样归并，但不因为它重新调查）。
func (s *Service) attach(ctx context.Context, inc *Incident, source inventory.AlertSource, a alerting.Alert, matchedBy string, sil *Silence) error {
	scope := inventory.Scope{ProjectID: inc.ProjectID, Environment: inc.Environment}
	ra := newRelatedAlert(inc.ID, scope, source, a, matchedBy)
	escalated := severityRank(a.Severity) > severityRank(inc.Severity)
	err := s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(ra).Error; err != nil {
			return err
		}
		updates := map[string]any{
			"alert_count": gorm.Expr("alert_count + 1"), "fired_count": gorm.Expr("fired_count + 1"),
			"last_seen_at": time.Now(), "alert_status": alerting.StatusFiring, "alert_resolved_at": nil,
		}
		if escalated {
			for k, v := range primaryFields(*ra) {
				updates[k] = v
			}
		}
		if a.StartsAt.Before(inc.FirstSeenAt) {
			updates["first_seen_at"] = a.StartsAt
		}
		return tx.Model(inc).Updates(updates).Error
	})
	if err != nil {
		if storage.IsUniqueViolation(err) {
			return err
		}
		return fmt.Errorf("保存关联告警失败: %w", err)
	}

	note := fmt.Sprintf("归并进告警 %s（%s，来源 %s）：%s。%s", a.Name, sevName(a.Severity), source.Name, ra.Title, matchedBy)
	reinvestigate := false
	switch {
	case sil != nil:
		note += "。" + s.silenceNote(sil, scope)
	default:
		reinvestigate, note = s.attachNote(ctx, inc, source, a, escalated, note)
	}
	s.addEvent(ctx, inc.ID, EventAlertMerged, note)
	if reinvestigate {
		s.db.WithContext(ctx).Model(inc).Updates(map[string]any{"investigation": InvestigationPending, "investigation_error": ""})
		s.enqueue(ctx, inc.ID, ReasonEscalated, "", source.GroupingRule().Wait)
	}
	return nil
}

// attachNote 决定归并进来的告警要不要引起重新调查（级别升高、调查已经结束、隔够了时间），返回时间线说明。
func (s *Service) attachNote(ctx context.Context, inc *Incident, source inventory.AlertSource, a alerting.Alert, escalated bool, note string) (bool, string) {
	reinvestigate := false
	switch inc.Investigation {
	case InvestigationPending:
		note += "，和这条故障的其他告警一起调查"
	case InvestigationRunning:
		note += "。正在调查，这条告警没赶上这次调查，需要时调查结束后点“重新调查”"
	case InvestigationSkipped:
		note += "，不单独调查"
	default: // 调查已经结束
		switch {
		case !escalated:
			note += "。调查已经结束，不单独调查、不另发通知"
		default:
			if ok, why := s.shouldReinvestigate(ctx, inc, source); ok {
				reinvestigate = true
				note += fmt.Sprintf("。级别比原来高（%s → %s），重新调查（调查完通知负责人）", sevName(inc.Severity), sevName(a.Severity))
			} else {
				note += fmt.Sprintf("。级别比原来高（%s → %s），但没有重新调查（%s）", sevName(inc.Severity), sevName(a.Severity), why)
			}
		}
	}
	return reinvestigate, note
}

// recompute 按关联告警重新算故障上的汇总：告警条数、次数合计、首次 / 最近发生、告警状态、最严重的那条。
// 拆分、合并之后调用。
func (s *Service) recompute(ctx context.Context, tx *gorm.DB, incidentID uint) error {
	var alerts []RelatedAlert
	if err := tx.WithContext(ctx).Where("incident_id = ?", incidentID).Order("first_seen_at, id").Find(&alerts).Error; err != nil {
		return err
	}
	if len(alerts) == 0 {
		return nil
	}
	primary := alerts[0]
	fired, first, last := 0, alerts[0].FirstSeenAt, alerts[0].LastSeenAt
	firing := false
	var resolvedAt *time.Time
	for _, a := range alerts {
		fired += a.FiredCount
		if a.FirstSeenAt.Before(first) {
			first = a.FirstSeenAt
		}
		if a.LastSeenAt.After(last) {
			last = a.LastSeenAt
		}
		if a.AlertStatus != alerting.StatusResolved {
			firing = true
		} else if a.AlertResolvedAt != nil && (resolvedAt == nil || a.AlertResolvedAt.After(*resolvedAt)) {
			resolvedAt = a.AlertResolvedAt
		}
		if severityRank(a.Severity) > severityRank(primary.Severity) {
			primary = a
		}
	}
	updates := primaryFields(primary)
	updates["alert_count"], updates["fired_count"] = len(alerts), fired
	updates["first_seen_at"], updates["last_seen_at"] = first, last
	if firing {
		updates["alert_status"], updates["alert_resolved_at"] = alerting.StatusFiring, nil
	} else {
		updates["alert_status"], updates["alert_resolved_at"] = alerting.StatusResolved, resolvedAt
	}
	return tx.WithContext(ctx).Model(&Incident{ID: incidentID}).Updates(updates).Error
}

// SplitResult 是拆分的结果：原来的故障和拆出来的新故障。
type SplitResult struct {
	Incident *Incident `json:"incident"`
	Created  *Incident `json:"created"`
}

// Split 把一条关联告警从故障里拆出来，单独建一条新故障（归并猜错时用）。
// 新故障按告警来源的设置自动调查（不再等），不发“新故障”通知（是人在页面上操作的）。
func (s *Service) Split(ctx context.Context, incidentID, alertID uint, by string) (*SplitResult, error) {
	inc, err := s.get(ctx, incidentID)
	if err != nil {
		return nil, err
	}
	if inc.Status != StatusOpen {
		return nil, errors.New("已解决的故障不能拆分")
	}
	var ra RelatedAlert
	if err := s.db.WithContext(ctx).Where("id = ? AND incident_id = ?", alertID, incidentID).First(&ra).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.New("这条故障下没有这条告警")
		}
		return nil, err
	}
	var count int64
	s.db.WithContext(ctx).Model(&RelatedAlert{}).Where("incident_id = ?", incidentID).Count(&count)
	if count < 2 {
		return nil, errors.New("故障下只有这一条告警，不用拆分")
	}
	scope := inventory.Scope{ProjectID: inc.ProjectID, Environment: inc.Environment}
	source := inventory.AlertSource{ID: ra.SourceID, Type: ra.SourceType, Name: ra.SourceID}
	if found, err := s.inventory.AlertSource(scope, ra.SourceID); err == nil {
		source = *found
	}
	by = operatorName(by)

	created := &Incident{
		ProjectID: inc.ProjectID, Environment: inc.Environment,
		SourceID: ra.SourceID, SourceType: ra.SourceType, Fingerprint: ra.Fingerprint, AlertName: ra.AlertName,
		Title: ra.Title, Severity: ra.Severity, Target: ra.Target, Description: ra.Description,
		Labels: ra.Labels, Annotations: ra.Annotations, AlertURL: ra.AlertURL,
		AlertStatus: ra.AlertStatus, FirstSeenAt: ra.FirstSeenAt, LastSeenAt: ra.LastSeenAt,
		AlertResolvedAt: ra.AlertResolvedAt, FiredCount: ra.FiredCount, AlertCount: 1,
		Status: StatusOpen, Investigation: InvestigationPending,
	}
	if !source.ShouldInvestigate() {
		created.Investigation = InvestigationSkipped
	}
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(created).Error; err != nil {
			return err
		}
		if err := tx.Model(&RelatedAlert{}).Where("id = ?", ra.ID).
			Updates(map[string]any{"incident_id": created.ID, "matched_by": ""}).Error; err != nil {
			return err
		}
		return s.recompute(ctx, tx, incidentID)
	})
	if err != nil {
		return nil, fmt.Errorf("拆分失败: %w", err)
	}
	s.addEvent(ctx, incidentID, EventSplit, fmt.Sprintf("%s 把告警 %s（%s）拆成了新故障 #%d", by, ra.AlertName, ra.Title, created.ID))
	s.addEvent(ctx, created.ID, EventCreated, fmt.Sprintf("%s 从故障 #%d 拆出：告警 %s（%s，来源 %s）：%s",
		by, incidentID, ra.AlertName, sevName(ra.Severity), source.Name, ra.Title))
	if created.Investigation == InvestigationPending {
		s.enqueue(ctx, created.ID, "", "", 0)
	} else {
		s.addEvent(ctx, created.ID, EventInvestigationDone, "告警来源设置为不自动调查，可以在页面上点“开始调查”")
	}
	old, err := s.get(ctx, incidentID)
	if err != nil {
		return nil, err
	}
	fresh, err := s.get(ctx, created.ID)
	if err != nil {
		return nil, err
	}
	return &SplitResult{Incident: old, Created: fresh}, nil
}

// Merge 把几条故障合并到 targetID：它们的告警都挪到目标故障下，它们自己进历史记录（原因写“已合并到 #N”）。
// 只能合并同一项目环境里还没解决的故障。合并不发通知；需要时在目标故障上点“重新调查”。
func (s *Service) Merge(ctx context.Context, targetID uint, ids []uint, by string) (*Incident, error) {
	target, err := s.get(ctx, targetID)
	if err != nil {
		return nil, err
	}
	if target.Status != StatusOpen {
		return nil, errors.New("要保留的故障已经解决了，不能合并进去")
	}
	seen := map[uint]bool{targetID: true}
	var others []*Incident
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		inc, err := s.get(ctx, id)
		if err != nil {
			return nil, fmt.Errorf("故障 #%d：%w", id, err)
		}
		if inc.Status != StatusOpen {
			return nil, fmt.Errorf("故障 #%d 已经解决了，不能合并", id)
		}
		if inc.ProjectID != target.ProjectID || inc.Environment != target.Environment {
			return nil, fmt.Errorf("故障 #%d 不在同一个项目环境里，不能合并", id)
		}
		others = append(others, inc)
	}
	if len(others) == 0 {
		return nil, errors.New("请至少选两条故障")
	}
	if len(others) > 20 {
		return nil, errors.New("一次最多合并 20 条故障")
	}
	by = operatorName(by)
	now := time.Now()
	moved := 0
	err = s.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, inc := range others {
			res := tx.Model(&RelatedAlert{}).Where("incident_id = ?", inc.ID).
				Updates(map[string]any{"incident_id": targetID, "matched_by": fmt.Sprintf("从故障 #%d 合并", inc.ID)})
			if res.Error != nil {
				return res.Error
			}
			moved += int(res.RowsAffected)
			if err := tx.Model(inc).Updates(map[string]any{
				"status": StatusResolved, "merged_into": targetID, "root_cause": fmt.Sprintf("已合并到故障 #%d", targetID),
				"resolved_by": by, "resolved_at": now,
			}).Error; err != nil {
				return err
			}
		}
		return s.recompute(ctx, tx, targetID)
	})
	if err != nil {
		return nil, fmt.Errorf("合并失败: %w", err)
	}
	names := make([]string, 0, len(others))
	for _, inc := range others {
		names = append(names, fmt.Sprintf("#%d", inc.ID))
		s.addEvent(ctx, inc.ID, EventMerged, fmt.Sprintf("%s 把这条故障合并到了 #%d（告警挪到那条故障下，这条进历史记录）", by, targetID))
	}
	s.addEvent(ctx, targetID, EventMerged, fmt.Sprintf("%s 把故障 %s 合并进来（共 %d 条告警）。需要时点“重新调查”把它们一起查",
		by, strings.Join(names, "、"), moved))
	return s.get(ctx, targetID)
}

// operatorName 是时间线上写的操作人（没有登录名时写“网页用户”）。
func operatorName(by string) string {
	if by = strings.TrimSpace(by); by == "" {
		return "网页用户"
	}
	return by
}

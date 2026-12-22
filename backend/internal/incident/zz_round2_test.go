package incident

import (
	"context"
	"testing"
	"time"

	"github.com/zed123-hub/simpleops-agent/internal/alerting"
)

// 静默期间归并进来的严重告警，静默结束后还在报：通知一次、重查一次；再推送、恢复后又报都不重复。
func TestRound2SilencedMergedThenStillFiring(t *testing.T) {
	env := newTestEnv(t)
	env.service.cfg.RefireCooldown = 4 * time.Hour
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	env.service.Start(ctx)
	id := env.ingest(t, "am", cpuHigh(alerting.StatusFiring)).Created[0]
	env.done(t, id, 1)
	sl, err := env.service.CreateSilence(ctx, env.scope, SilenceInput{Matchers: []Matcher{{Name: "alertname", Value: "Planned"}},
		Reason: "计划内维护", DurationMinutes: 60}, "ops")
	if err != nil {
		t.Fatal(err)
	}
	for range 3 {
		env.ingest(t, "am", critical("fp-planned", "Planned"))
	}
	time.Sleep(300 * time.Millisecond)
	if len(env.escalatedNotices()) != 0 || env.asked() != 1 {
		t.Fatalf("静默期间不通知、不调查：%d %d", len(env.escalatedNotices()), env.asked())
	}
	if _, err := env.service.CancelSilence(ctx, sl.ID, "ops"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		env.ingest(t, "am", critical("fp-planned", "Planned"))
	}
	env.done(t, id, 2)
	resolved := critical("fp-planned", "Planned")
	resolved.Status = alerting.StatusResolved
	env.ingest(t, "am", resolved)
	env.ingest(t, "am", critical("fp-planned", "Planned"))
	time.Sleep(500 * time.Millisecond)
	if len(env.escalatedNotices()) != 1 || env.asked() != 2 {
		t.Errorf("应只通知一次、重查一次：通知 %d，调查 %d", len(env.escalatedNotices()), env.asked())
	}
}

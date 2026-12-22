package runsettings

import (
	"context"
	"errors"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
)

// 没保存过时用配置文件的值；保存后立即交给 chat、llm，重启（重新 New）后仍是保存的值；超出范围拒绝。
func TestSaveAppliesAndPersists(t *testing.T) {
	db := storagetest.Gorm(t)
	ctx := context.Background()
	var turns, retries int
	apply := Appliers{
		SetMaxConcurrentTurns: func(n int) { turns = n },
		SetModelRetries:       func(n int) { retries = n },
		QueueStats:            func() (int, int) { return 2, 1 },
	}
	s, err := New(ctx, db, 2, apply)
	if err != nil {
		t.Fatal(err)
	}
	if turns != 2 || retries != DefaultRetries || s.View().Custom {
		t.Fatalf("没保存过应用配置文件的值：turns=%d retries=%d view=%+v", turns, retries, s.View())
	}
	view, err := s.Save(ctx, Values{MaxConcurrentTurns: 5, ModelRetries: 1}, "admin")
	if err != nil {
		t.Fatal(err)
	}
	if turns != 5 || retries != 1 || !view.Custom || view.UpdatedBy != "admin" || view.Running != 2 || view.Waiting != 1 ||
		view.Defaults.MaxConcurrentTurns != 2 {
		t.Fatalf("保存后：turns=%d retries=%d view=%+v", turns, retries, view)
	}
	for _, bad := range []Values{{MaxConcurrentTurns: 0, ModelRetries: 1}, {MaxConcurrentTurns: 21, ModelRetries: 1},
		{MaxConcurrentTurns: 3, ModelRetries: -1}, {MaxConcurrentTurns: 3, ModelRetries: 4},
		{MaxConcurrentTurns: 3, ModelRetries: 1, MaxSubAgents: 7}, {MaxConcurrentTurns: 3, ModelRetries: 1, MaxSubAgents: -1}} {
		if _, err := s.Save(ctx, bad, "admin"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%+v 应被拒绝，得到 %v", bad, err)
		}
	}
	turns, retries = 0, 0
	again, err := New(ctx, db, 2, apply)
	if err != nil {
		t.Fatal(err)
	}
	if turns != 5 || retries != 1 || again.Current() != (Values{MaxConcurrentTurns: 5, ModelRetries: 1}) {
		t.Fatalf("重启后应沿用保存的值：turns=%d retries=%d", turns, retries)
	}
}

// 配置文件写了 0（不限）：没在页面改过之前照旧不限，页面上的默认值从 3 开始。
func TestConfigUnlimitedKeptUntilChanged(t *testing.T) {
	var turns = -1
	s, err := New(context.Background(), storagetest.Gorm(t), 0, Appliers{SetMaxConcurrentTurns: func(n int) { turns = n }})
	if err != nil {
		t.Fatal(err)
	}
	if turns != 0 || s.View().Defaults.MaxConcurrentTurns != 3 {
		t.Fatalf("turns=%d defaults=%+v", turns, s.View().Defaults)
	}
}

// 多 Agent 的三项按“零值 = 默认”存：以前存的设置（没有这三项）读出来就是允许派、同时最多 6 个（0）、要复核；
// 改了立即交给对话服务。
func TestTeamSettingsDefaultOnAndApplied(t *testing.T) {
	db := storagetest.Gorm(t)
	ctx := context.Background()
	var enabled, review bool
	maxSub := -1
	apply := Appliers{SetTeam: func(e bool, n int, r bool) { enabled, maxSub, review = e, n, r }}
	// 以前版本存的一行：只有两项
	if err := db.Create(&row{Name: rowName, Value: []byte(`{"max_concurrent_turns":4,"model_retries":2}`)}).Error; err != nil {
		t.Fatal(err)
	}
	s, err := New(ctx, db, 2, apply)
	if err != nil {
		t.Fatal(err)
	}
	if !enabled || maxSub != 0 || !review || s.Current().MaxConcurrentTurns != 4 {
		t.Fatalf("老设置应照旧生效，多 Agent 默认开：enabled=%v max=%d review=%v cur=%+v", enabled, maxSub, review, s.Current())
	}
	if _, err := s.Save(ctx, Values{MaxConcurrentTurns: 4, ModelRetries: 2, TeamOff: true, MaxSubAgents: 2, ReviewOff: true}, "admin"); err != nil {
		t.Fatal(err)
	}
	if enabled || maxSub != 2 || review {
		t.Fatalf("保存后应立即生效：enabled=%v max=%d review=%v", enabled, maxSub, review)
	}
}

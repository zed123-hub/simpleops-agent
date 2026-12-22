package app

import (
	"context"
	"errors"
	"log"
	"time"

	"github.com/cloudwego/eino/schema"
	"gorm.io/gorm"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/chat"
	"github.com/zed123-hub/simpleops-agent/internal/config"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/usage"
	"github.com/zed123-hub/simpleops-agent/internal/usermemory"
)

// usageKindMemoryConsolidate 是每晚整理个人记忆在用量表里的类型（和 chat、incident、memory 并列）。
const usageKindMemoryConsolidate = "memory_consolidate"

// newUserMemory 按配置创建个人记忆（docs/design/32）；agent.user_memory.enabled: false 时返回 nil，整个功能不开。
func newUserMemory(cfg config.UserMemoryConfig, db *gorm.DB) *usermemory.Service {
	if !cfg.On() {
		log.Printf("个人记忆没开（agent.user_memory.enabled: false）")
		return nil
	}
	return usermemory.New(db, usermemory.Config{
		DefaultOff:       cfg.DefaultOff,
		MaxPerEnv:        cfg.MaxPerEnv,
		HalfLife:         time.Duration(cfg.HalfLifeDays) * 24 * time.Hour,
		Hour:             cfg.NightlyHour,
		RunMaxTokens:     cfg.NightlyMaxTokens,
		RunMaxCalls:      cfg.NightlyMaxCalls,
		LocalMaxCalls:    cfg.LocalMaxCalls,
		LocalMaxDuration: time.Duration(cfg.LocalMaxMinutes) * time.Minute,
	})
}

// newMemoryConsolidator 创建每晚的记忆整理员：用查询模型（设定里没指定时用默认模型），
// 从全局并发名额里领号（和网页回答共用），用量记为“记忆整理”。svc 为 nil 时返回 nil。
func newMemoryConsolidator(svc *usermemory.Service, inv *inventory.Inventory, runner *agent.Runner,
	chatService *chat.Service, usageService *usage.Service) *usermemory.Consolidator {
	if svc == nil {
		return nil
	}
	c := usermemory.NewConsolidator(svc)
	c.PickModel = func(context.Context) (usermemory.Model, error) {
		choice := runner.Pick(0)
		if q := runner.PickQuery(choice); q.Model != nil {
			choice = q
		}
		if choice.Model == nil {
			return usermemory.Model{}, errors.New("没有可用的模型，请到“设定 › 模型”里新增一个")
		}
		chatModel := choice.Model
		return usermemory.Model{
			Name: choice.Name, ID: choice.ID, Provider: choice.Provider, Version: choice.Version, Local: choice.Local,
			Generate: func(ctx context.Context, in []*schema.Message) (*schema.Message, error) {
				return runner.Generate(ctx, chatModel, in)
			},
		}, nil
	}
	c.Acquire = chatService.AcquireSlot
	c.RecordUsage = func(ctx context.Context, scope inventory.Scope, m usermemory.Model, input, output, calls int) {
		err := usageService.Add(ctx, usage.Record{
			ModelID: m.ID, Provider: m.Provider, Model: m.Version, ProjectID: scope.ProjectID, Environment: scope.Environment,
			Kind: usageKindMemoryConsolidate, InputTokens: input, OutputTokens: output, Calls: calls,
		})
		if err != nil {
			log.Printf("警告：%v", err)
		}
	}
	c.Scopes = func() []inventory.Scope {
		var out []inventory.Scope
		for _, s := range inv.Scopes() {
			out = append(out, s.Scope)
		}
		return out
	}
	c.Location = func(scope inventory.Scope) *time.Location {
		loc, err := inv.Location(scope)
		if err != nil {
			return nil
		}
		return loc
	}
	c.EnvName = func(scope inventory.Scope) string {
		if env, err := inv.Environment(scope); err == nil && env.Name != "" {
			return env.Name
		}
		return scope.Environment
	}
	return c
}

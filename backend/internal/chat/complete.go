package chat

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/schema"

	"github.com/zed123-hub/simpleops-agent/internal/agent"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

// UsageKindTaskDraft 是“一句话建任务”在用量表里的类型。
const UsageKindTaskDraft = "task_draft"

// Complete 用默认模型做一次不带工具的问答，返回模型的原话（任务页“一句话建任务”把一句话填成表单用）。
// 和回答一样占用同时回答的名额；用量记在 kind 下，不属于任何会话。
func (s *Service) Complete(ctx context.Context, scope inventory.Scope, system, user, kind string) (string, error) {
	release, _, err := s.gate.acquire(ctx, nil)
	if err != nil {
		return "", err
	}
	defer release()
	choice := s.runner.Pick(0)
	if choice.Model == nil {
		return "", errors.New("没有可用的模型，先在 设定 › 模型 里添加")
	}
	out, err := s.runner.Generate(ctx, choice.Model, []*schema.Message{schema.SystemMessage(system), schema.UserMessage(user)})
	if err != nil {
		return "", fmt.Errorf("调用模型失败: %w", err)
	}
	var spent agent.Usage
	spent.Add(out)
	s.recordUsage(context.WithoutCancel(ctx), &Conversation{ProjectID: scope.ProjectID, Environment: scope.Environment}, choice, spent, kind)
	return strings.TrimSpace(out.Content), nil
}

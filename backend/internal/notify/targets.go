package notify

import (
	"context"
	"fmt"
)

// 本文件是任务用的“通知方式”（docs/design/30-任务通知与网页提醒.md）：
// “设定 › 通知”里只配置渠道，配好不代表会发；每个任务在自己的编辑页里勾选发到哪些渠道（Target），没勾就不发。
// 故障通知不走这里，仍按环境的通知规则发（service.go 的 Dispatch）。

// 一个任务最多勾几个渠道、一个邮件渠道最多几个收件人。
const (
	maxTargets          = 10
	maxTargetRecipients = 50
)

// Target 是任务勾选的一个通知方式：发到哪个渠道，邮件渠道再填收件人（群机器人、Webhook、网页提醒不用填）。
type Target struct {
	ChannelID  uint     `json:"channel_id"`
	Recipients []string `json:"recipients"`
}

// Choice 是任务编辑页里能勾的一个渠道：只有名字和种类，不含地址、密码和提示（运维也能看，不只是管理员）。
type Choice struct {
	ID       uint   `json:"id"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	KindName string `json:"kind_name"`
	Enabled  bool   `json:"enabled"`
}

// Choices 列出任务编辑页里能勾的渠道：网页提醒排最前，其余按建的先后。
func (s *Service) Choices(ctx context.Context) ([]Choice, error) {
	var rows []Channel
	if err := s.db.WithContext(ctx).Order("kind = 'inbox' DESC, id").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := make([]Choice, 0, len(rows))
	for _, r := range rows {
		out = append(out, Choice{ID: r.ID, Name: r.Name, Kind: r.Kind, KindName: KindName(r.Kind), Enabled: r.Enabled})
	}
	return out, nil
}

// DefaultTargets 是新任务默认勾的通知方式：只有网页提醒（不往外发，不打扰群聊）。网页提醒被停用时不勾任何渠道。
func (s *Service) DefaultTargets(ctx context.Context) []Target {
	var ch Channel
	if err := s.db.WithContext(ctx).Where("kind = ? AND enabled", KindInbox).Take(&ch).Error; err != nil {
		return []Target{}
	}
	return []Target{{ChannelID: ch.ID, Recipients: []string{}}}
}

// CleanTargets 检查任务勾选的通知方式：渠道要存在；同一个渠道勾了几次就合并（收件人合并）；
// 邮件渠道要填收件人，别的渠道去掉收件人。停用的渠道可以留着（启用后接着发，停用期间发送结果里会写明）。
func (s *Service) CleanTargets(ctx context.Context, in []Target) ([]Target, error) {
	out := []Target{}
	if len(in) == 0 {
		return out, nil
	}
	var channels []Channel
	if err := s.db.WithContext(ctx).Find(&channels).Error; err != nil {
		return nil, err
	}
	byID := map[uint]Channel{}
	for _, c := range channels {
		byID[c.ID] = c
	}
	index := map[uint]int{} // 渠道 → 在 out 里的位置
	for _, t := range in {
		c, ok := byID[t.ChannelID]
		if !ok {
			return nil, invalid("勾选的通知方式（渠道 #%d）不存在，可能刚被删除，请刷新", t.ChannelID)
		}
		recipients, err := cleanRecipients(t.Recipients)
		if err != nil {
			return nil, err
		}
		if c.Kind != KindEmail {
			recipients = []string{} // 群机器人、Webhook 发到它自己的群，网页提醒所有人都能看到
		}
		if i, seen := index[c.ID]; seen {
			out[i].Recipients = mergeRecipients(out[i].Recipients, recipients)
		} else {
			index[c.ID] = len(out)
			out = append(out, Target{ChannelID: c.ID, Recipients: recipients})
		}
	}
	if len(out) > maxTargets {
		return nil, invalid("一个任务最多勾 %d 个通知方式", maxTargets)
	}
	for _, t := range out {
		c := byID[t.ChannelID]
		if c.Kind == KindEmail && len(t.Recipients) == 0 {
			return nil, invalid("邮件「%s」要填收件人", c.Name)
		}
		if len(t.Recipients) > maxTargetRecipients {
			return nil, invalid("邮件「%s」最多 %d 个收件人", c.Name, maxTargetRecipients)
		}
	}
	return out, nil
}

// DispatchTo 把一条通知（任务结果）发到指定的几个渠道，返回每个渠道的结果。
// 渠道被删了、停用了也各返回一条（写明原因），让运行记录里看得出为什么没收到。
func (s *Service) DispatchTo(ctx context.Context, projectID, environment string, targets []Target, m Message) []Delivery {
	if len(targets) == 0 {
		return nil
	}
	var channels []Channel
	if err := s.db.WithContext(ctx).Find(&channels).Error; err != nil {
		return []Delivery{{Error: "读取通知渠道失败：" + err.Error()}}
	}
	byID := map[uint]Channel{}
	for _, c := range channels {
		byID[c.ID] = c
	}
	var skipped []Delivery
	var send []target
	seen := map[uint]bool{}
	for _, t := range targets {
		if seen[t.ChannelID] {
			continue
		}
		seen[t.ChannelID] = true
		c, ok := byID[t.ChannelID]
		switch {
		case !ok:
			skipped = append(skipped, Delivery{ChannelID: t.ChannelID, ChannelName: fmt.Sprintf("#%d", t.ChannelID), Error: "这个渠道已被删除"})
		case !c.Enabled:
			skipped = append(skipped, Delivery{ChannelID: c.ID, ChannelName: c.Name, Kind: c.Kind, Error: "渠道已停用（设定 › 通知），没有发送"})
		default:
			send = append(send, target{channel: c, recipients: t.Recipients})
		}
	}
	m.projectID, m.environment = projectID, environment
	return append(s.deliver(ctx, send, m), skipped...)
}

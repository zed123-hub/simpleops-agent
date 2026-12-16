package dbswitch

import (
	"context"
	"fmt"
	"log"

	"github.com/zed123-hub/simpleops-agent/internal/access"
)

// RecordResult 把最近一次更换数据库地址的结果写进操作日志（成功写进新库，没换成写进原来的库）。
// 两个程序启动时都调用：写过的不再写。
func RecordResult(ctx context.Context, svc *access.Service, start *Startup) {
	r := start.Unlogged()
	if r == nil {
		return
	}
	var summary string
	switch {
	case r.OK && r.Kind == KindBack:
		summary = fmt.Sprintf("数据库地址换回上一个：%s → %s", r.From, r.To)
	case r.OK:
		summary = fmt.Sprintf("数据库地址从 %s 换到 %s", r.From, r.To)
	default:
		summary = fmt.Sprintf("更换数据库地址没成功（%s → %s），已自动换回原来的地址", r.From, r.To)
	}
	err := svc.Record(ctx, access.Entry{
		At: r.At, Actor: r.By, Role: access.RoleAdmin, Action: "database.switch", TargetType: "database",
		TargetID: r.To, Summary: summary, IP: r.IP,
	}, map[string]any{"kind": r.Kind, "ok": r.OK, "from": r.From, "to": r.To, "reason": r.Message})
	if err != nil {
		log.Printf("写操作日志失败：%v", err)
		return
	}
	start.MarkLogged()
}

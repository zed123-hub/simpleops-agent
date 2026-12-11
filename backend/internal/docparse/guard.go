package docparse

import "context"

// 解析名额：整个进程同一时间只解析一个文件。
// 一个 50MB 的 Office 文件解析时要占几十到一两百 MB 内存，Agent 常和别的服务挤在一台内存不大的机器上，
// 所以知识库上传、聊天附件、Excel 预览都先拿名额再解析，排在后面的等前一个做完。
var slots = make(chan struct{}, 1)

// Acquire 拿解析名额，返回的函数用来归还。ctx 取消（例如用户关了页面）时放弃等待。
func Acquire(ctx context.Context) (release func(), err error) {
	select {
	case slots <- struct{}{}:
		return func() { <-slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

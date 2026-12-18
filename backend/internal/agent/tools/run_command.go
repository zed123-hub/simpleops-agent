package tools

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/cloudwego/eino/components/tool"

	"github.com/zed123-hub/simpleops-agent/internal/connector/sshexec"
	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/sensitive"
)

// 交给模型的输出长度上限（字符数）。完整输出在证据详情里保留一部分供人核对。
const (
	maxStdoutForModel = 6000
	maxStderrForModel = 2000
	maxDetailForHuman = 4000
)

// runCommandInput 是 run_readonly_command 的参数。
type runCommandInput struct {
	HostID  string `json:"host_id"`
	Command string `json:"command"`
	Title   string `json:"title,omitempty"`
	// Environment 为空是当前环境；填了别的环境就在那个环境登记的主机上执行（crossenv.go）
	Environment string `json:"environment,omitempty"`
}

// commandResult 是返回给模型的命令结果。
type commandResult struct {
	ExitCode  int    `json:"exit_code"`
	Stdout    string `json:"stdout"`
	Stderr    string `json:"stderr,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
	Duration  string `json:"duration"`
}

// newRunCommandTool 创建“执行只读命令”工具。
func newRunCommandTool(rc *runContext) (tool.BaseTool, error) {
	return inferTool(NameRunCommand, nil,
		func(ctx context.Context, in runCommandInput) (Output, error) {
			there, denied := rc.enter(ctx, in.Environment, NameRunCommand, evidence.Evidence{
				Kind: evidence.KindCommand, Title: firstNonEmpty(in.Title, "执行只读命令"), Query: in.Command})
			if denied != nil {
				return *denied, nil
			}
			return there.done(ctx, NameRunCommand, there.runCommand(ctx, in), in.HostID+": "+in.Command), nil
		})
}

// runCommand 执行命令并留下证据。
func (rc *runContext) runCommand(ctx context.Context, in runCommandInput) Output {
	item, result := rc.execCommand(ctx, in)
	if result == nil {
		return rc.record(item, nil)
	}
	return rc.record(item, commandResult{
		ExitCode:  result.ExitCode,
		Stdout:    truncate(result.Stdout, maxStdoutForModel),
		Stderr:    truncate(result.Stderr, maxStderrForModel),
		Truncated: result.Truncated,
		Duration:  result.Duration.Round(1e6).String(),
	})
}

// execCommand 在 rc 所在环境登记的主机上执行命令，返回还没登记的证据和打过码的完整输出
// （没执行成功时输出为 nil，证据里写着原因）。runCommand 和环境比对（compare_environments）共用。
func (rc *runContext) execCommand(ctx context.Context, in runCommandInput) (evidence.Evidence, *sshexec.Result) {
	item := evidence.Evidence{
		Kind:   evidence.KindCommand,
		Title:  firstNonEmpty(in.Title, "执行只读命令"),
		Target: rc.scope.ResourceRef(in.HostID),
		Query:  in.Command,
	}

	// 只能在本环境登记过的主机上执行。
	host, err := rc.deps.Inventory.Host(rc.scope, in.HostID)
	if err != nil {
		item.Status, item.Error, item.Summary = evidence.StatusError, err.Error(), "主机未登记，没有执行"
		return item, nil
	}
	item.Title = firstNonEmpty(in.Title, "在 "+host.Name+" 上执行只读命令")

	result, err := rc.deps.SSH.Run(ctx, host, in.Command)
	if err != nil {
		var policyErr *sshexec.PolicyError
		if errors.As(err, &policyErr) {
			item.Status, item.Summary = evidence.StatusDenied, "命令不符合只读规则，没有执行"
		} else {
			item.Status, item.Summary = evidence.StatusError, "命令没有执行成功"
		}
		item.Error = err.Error()
		return item, nil
	}

	// 输出里可能有密码、令牌（例如 cat 了一个配置文件），交给模型和页面之前先打码。
	var masked [2]int
	result.Stdout, masked[0] = sensitive.MaskSecrets(result.Stdout)
	result.Stderr, masked[1] = sensitive.MaskSecrets(result.Stderr)
	item.Status, item.Summary = classifyCommandResult(result)
	if n := masked[0] + masked[1]; n > 0 {
		item.Summary = fmt.Sprintf("%s（输出里有 %d 处密码、令牌等已打码）", item.Summary, n)
	}
	item.Detail = truncate(strings.TrimSpace(result.Stdout+"\n"+result.Stderr), maxDetailForHuman)
	return item, &result
}

// classifyCommandResult 根据输出判断证据状态，并写一句摘要。
//
// 注意：退出码不为 0 不一定是“失败”。例如 grep 没找到返回 1，
// systemctl status 对已停止的服务返回 3，这些都是有效的观察结果。
func classifyCommandResult(result sshexec.Result) (evidence.Status, string) {
	stdout := strings.TrimSpace(result.Stdout)
	stderr := strings.TrimSpace(result.Stderr)

	switch {
	case stdout != "":
		return evidence.StatusOK, fmt.Sprintf("退出码 %d；输出：%s", result.ExitCode, firstLines(stdout, 3))
	case stderr != "" && result.ExitCode != 0:
		return evidence.StatusError, fmt.Sprintf("退出码 %d；错误：%s", result.ExitCode, firstLines(stderr, 3))
	default:
		return evidence.StatusEmpty, fmt.Sprintf("退出码 %d；没有输出", result.ExitCode)
	}
}

// firstLines 取文本的前 n 行，用于摘要。
func firstLines(text string, n int) string {
	lines := strings.Split(text, "\n")
	if len(lines) > n {
		lines = append(lines[:n], "…")
	}
	return truncate(strings.Join(lines, " ⏎ "), 300)
}

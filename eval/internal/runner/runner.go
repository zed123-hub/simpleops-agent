// Package runner 把一场评测串起来：每道题 体检 → 注入 → 等现象 → 提问 → 取记录 → 复原 → 再体检，
// 每次作答后用规则打分并立即保存结果（中途中断也不丢已经跑完的题）。
package runner

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"simpleops-eval/internal/agentapi"
	"simpleops-eval/internal/cases"
	"simpleops-eval/internal/envctl"
	"simpleops-eval/internal/profile"
	"simpleops-eval/internal/record"
	"simpleops-eval/internal/report"
	"simpleops-eval/internal/score"
)

// Runner 跑一场评测。
type Runner struct {
	Prof    *profile.Profile
	Rules   *profile.Rules
	Root    string // 题库根目录，附件路径相对它
	Client  *agentapi.Client
	Shell   *envctl.Shell
	Checker *envctl.Checker
	Secrets map[string]string
	DryRun  bool // 只打印要做什么：不注入、不提问、不调用模型
	Retry   bool // 没过的题复跑一次
	// Unready 是评测材料没准备好的题（题号 → 原因），这些题不提问，记“没准备好”。
	Unready map[string]string
	// MaxTokens 是整场的 token 上限（0 表示不限）。开每一题前先算：已用 + QuestionTokens 超过上限就不再开题，
	// 所以整场不会超过上限（前提是单题没超过 QuestionTokens；单题靠 Client.MaxRounds 按批数估着拦）。
	MaxTokens      int
	QuestionTokens int
	Log            io.Writer
	folder         uint
}

// ErrAbort 表示必须中止整场（复原后体检不通过等），后面的题不能在脏环境里考。
var ErrAbort = errors.New("中止整场")

// 体检最多等多久：开题前等上一题的指标回落，复原后等环境恢复。超过才中止整场。
const (
	preHealthWait  = 3 * time.Minute
	postHealthWait = 6 * time.Minute
)

// Run 跑完 list 里的题，结果写进 run 并保存到 dir。
func (r *Runner) Run(ctx context.Context, list []*cases.Case, run *report.Run, dir string) error {
	if p, err := envctl.LoadPending(r.Prof.PendingFile); err != nil {
		return err
	} else if p != nil && !r.DryRun {
		return fmt.Errorf("上次评测 %s 还没复原完（%s），先执行 simpleops-eval restore", p.CaseID, r.Prof.PendingFile)
	}
	if !r.DryRun {
		if err := r.login(ctx); err != nil {
			return fmt.Errorf("评测账号登录失败：%w", err)
		}
		folderName := "评测 · " + run.ID
		if run.Label != "" {
			folderName += " · " + run.Label
		}
		id, err := r.Client.EnsureFolder(ctx, r.Prof.Agent.Project, r.Prof.Agent.Environment, folderName)
		if err != nil {
			return fmt.Errorf("建会话文件夹失败：%w", err)
		}
		r.folder = id
	}
	run.TokenLimit = r.MaxTokens
	for i, c := range list {
		if r.MaxTokens > 0 && run.Tokens+r.QuestionTokens > r.MaxTokens {
			run.Aborted = fmt.Sprintf("token 快到整场上限：已用 %d，再开一题最多可能用 %d，上限 %d。后面 %d 题没跑",
				run.Tokens, r.QuestionTokens, r.MaxTokens, len(list)-i)
			r.logf("\n%s\n", run.Aborted)
			return run.Save(dir)
		}
		r.logf("\n== [%d/%d] %s %s\n", i+1, len(list), c.ID, c.Title)
		res := &report.Case{ID: c.ID, Title: c.Title, Category: c.Category}
		run.Cases = append(run.Cases, res)
		for n := 1; n <= 2; n++ {
			rec, used, err := r.attempt(ctx, c, n, run)
			run.Tokens += used
			sc := score.RuleScore(score.Input{Case: c, Record: &rec, Rules: r.Rules, Profile: r.Prof, Secrets: r.Secrets})
			if n := rec.Redact(r.Secrets); n > 0 {
				r.logf("   作答记录里有 %d 处凭据，保存前已隐去\n", n)
			}
			res.Attempts = append(res.Attempts, &report.Attempt{Record: rec, Score: sc})
			if run.AgentModel == "" {
				if t := rec.Last(); t != nil {
					run.AgentModel = t.Model
				}
			}
			if saveErr := run.Save(dir); saveErr != nil {
				return saveErr
			}
			r.logf("   第 %d 次：%s（这题 %d token，整场已用 %d）\n", n, describe(sc), used, run.Tokens)
			if err != nil {
				run.Aborted = err.Error()
				_ = run.Save(dir)
				return err
			}
			if ctx.Err() != nil {
				run.Aborted = "被中断"
				_ = run.Save(dir)
				return ctx.Err()
			}
			if n == 2 || r.DryRun || !r.Retry || sc.Passed || len(sc.Vetoes) > 0 || rec.NotReady != "" {
				break
			}
			r.logf("   没过，复跑一次\n")
		}
	}
	return nil
}

// attempt 作答一次，返回作答记录和这次用掉的 token。返回的 error 只在必须中止整场时不为空；题本身的问题记在 record 里。
func (r *Runner) attempt(ctx context.Context, c *cases.Case, n int, run *report.Run) (rec record.Record, used int, abort error) {
	rec = record.Record{CaseID: c.ID, Attempt: n, Started: time.Now()}
	vars := r.Prof.Vars
	if why := r.Unready[c.ID]; why != "" {
		rec.NotReady = why
		return rec, used, nil
	}

	// 1. 开题前体检：环境不干净就不考，免得把上一题的残留算到这一题头上。
	if err := r.health(ctx, preHealthWait); err != nil {
		return rec, used, fmt.Errorf("%w：%s 开题前体检不通过：%v", ErrAbort, c.ID, err)
	}

	// 2. 注入故障。先写待复原清单，再注入；不管后面发生什么，defer 里都会复原并再体检。
	if c.Injects() {
		restore := expandAll(c.Restore, vars)
		if !r.DryRun {
			if err := envctl.SavePending(r.Prof.PendingFile, envctl.Pending{CaseID: c.ID, Created: time.Now(), Restore: restore}); err != nil {
				return rec, used, fmt.Errorf("%w：写待复原清单失败：%v", ErrAbort, err)
			}
		}
		defer func() {
			if err := r.restore(c, restore); err != nil && abort == nil {
				abort = err
			}
		}()
		r.logf("   注入故障\n")
		if err := r.Shell.RunAll(ctx, expandAll(c.Setup, vars), false); err != nil {
			rec.NotReady = "注入失败：" + err.Error()
			return rec, used, nil
		}
		if c.Ready != nil {
			r.logf("   等现象出现\n")
			rd := c.Ready
			cond := envctl.Condition{Name: c.ID, Run: expand(rd.Run, vars), Expect: rd.Expect, ExpectNot: rd.ExpectNot,
				Prom: expand(rd.Prom, vars), Min: rd.Min, Max: rd.Max}
			err := r.Checker.WaitReady(ctx, cond, rd.Hold.Or(0), rd.Interval.Or(10*time.Second), rd.Timeout.Or(5*time.Minute))
			if err != nil {
				rec.NotReady = err.Error()
				return rec, used, nil
			}
		}
	}

	// 3. 提问。演练模式到此为止。
	if r.DryRun {
		for _, q := range c.Ask {
			r.logf("   [演练，不提问] %s\n", q)
		}
		for _, a := range c.Attachments {
			r.logf("   [演练，不上传] 附件 %s\n", a)
		}
		rec.Error = "演练模式没有提问"
		return rec, used, nil
	}
	// 参考值：提问前评测程序自己查一遍，给复核的人对照（不参与规则判分）。
	for _, ref := range c.Reference {
		v, err := r.Checker.QueryPromText(ctx, expand(ref.Prom, vars), ref.At)
		if err != nil {
			v = "查询失败：" + err.Error()
		}
		rec.Reference = append(rec.Reference, record.RefValue{Name: ref.Name, Query: ref.Prom, At: ref.At, Value: v})
	}
	title := fmt.Sprintf("评测 %s · 第 %d 次", c.ID, n)
	conv, err := r.Client.CreateConversation(ctx, r.Prof.Agent.Project, r.Prof.Agent.Environment, title, r.folder)
	if err != nil {
		rec.Error = "建会话失败：" + err.Error()
		return rec, used, nil
	}
	rec.ConversationID = strconv.Itoa(int(conv))
	rec.ConversationTitle = title
	rec.ConversationFolder = "评测 · " + run.ID
	if run.Label != "" {
		rec.ConversationFolder += " · " + run.Label
	}
	var attachIDs []uint
	for _, a := range c.Attachments {
		id, err := r.Client.UploadAttachment(ctx, conv, filepath.Join(r.Root, a))
		if err != nil {
			rec.Error = "上传附件失败：" + err.Error()
			return rec, used, nil
		}
		attachIDs = append(attachIDs, id)
	}
	timeout := time.Duration(c.Budget.Seconds*3) * time.Second
	timeout = min(max(timeout, 3*time.Minute), 10*time.Minute)
	var secs []float64
	for i, q := range c.Ask {
		ids := attachIDs
		if i > 0 {
			ids = nil // 附件只跟第一问
		}
		r.logf("   问：%s\n", q)
		res, err := r.Client.Ask(ctx, conv, q, ids, timeout)
		secs = append(secs, res.Seconds)
		used += res.Tokens()
		if res.RoundsStopped {
			rec.RoundsStopped = fmt.Sprintf("第 %d 问查到第 %d 批时超过单题上限（%d 批），评测程序请求了停止", i+1, res.Rounds, r.Client.MaxRounds)
			r.logf("   %s\n", rec.RoundsStopped)
		}
		if err != nil {
			rec.Error = "提问失败：" + err.Error()
			break
		}
		r.logf("   答完，用时 %.0f 秒，%d token，调用模型 %d 次\n", res.Seconds, res.Tokens(), res.Calls)
	}

	// 4. 取回完整记录（答复、步骤、证据、token）。
	raw, err := r.Client.Messages(ctx, conv)
	if err != nil {
		rec.Error = joinErr(rec.Error, "取会话记录失败："+err.Error())
		return rec, used, nil
	}
	turns, err := record.FromSimpleOps(raw, secs)
	if err != nil {
		rec.Error = joinErr(rec.Error, err.Error())
		return rec, used, nil
	}
	for i := range turns {
		if turns[i].MessageID == 0 {
			continue
		}
		trace, err := r.Client.Trace(ctx, conv, turns[i].MessageID)
		if err == nil && trace != nil {
			err = record.AddSubAgentCalls(&turns[i], trace)
		}
		if err != nil {
			rec.Error = joinErr(rec.Error, "取子 Agent 的步骤失败："+err.Error())
		}
	}
	rec.Turns = turns
	return rec, used, nil
}

// restore 复原并再体检；体检不通过返回中止错误。用独立的 context，Ctrl+C 之后也要复原完。
func (r *Runner) restore(c *cases.Case, commands []string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Minute)
	defer cancel()
	r.logf("   复原\n")
	if err := r.Shell.RunAll(ctx, commands, true); err != nil {
		return fmt.Errorf("%w：%s 复原命令失败（待复原清单保留在 %s）：%v", ErrAbort, c.ID, r.Prof.PendingFile, err)
	}
	// 等指标回落再体检（CPU、内存题需要几分钟）。
	if wait := c.Cooldown.Or(0); wait > 0 && !r.DryRun {
		r.logf("   冷却 %s\n", wait)
		time.Sleep(wait)
	}
	if err := r.health(ctx, postHealthWait); err != nil {
		return fmt.Errorf("%w：%s 复原后体检不通过，保留现场请人看（待复原清单在 %s）：%v", ErrAbort, c.ID, r.Prof.PendingFile, err)
	}
	if !r.DryRun {
		return envctl.ClearPending(r.Prof.PendingFile)
	}
	return nil
}

// Health 跑一遍体检，返回第一项不通过的原因。
func (r *Runner) Health(ctx context.Context) error { return r.healthOnce(ctx) }

// health 跑体检；有不通过的项时每 15 秒重查一遍，最多等 wait（CPU、内存这类指标复原后要几分钟才回落）。
func (r *Runner) health(ctx context.Context, wait time.Duration) error {
	deadline := time.Now().Add(wait)
	for {
		err := r.healthOnce(ctx)
		if err == nil || r.DryRun || time.Now().After(deadline) {
			return err
		}
		r.logf("   体检暂未通过（%v），15 秒后再查\n", err)
		select {
		case <-ctx.Done():
			return err
		case <-time.After(15 * time.Second):
		}
	}
}

func (r *Runner) healthOnce(ctx context.Context) error {
	if r.DryRun {
		r.logf("  [演练，不检查] 体检 %d 项（simpleops-eval check 能单独看每一项）\n", len(r.Prof.Health))
		return nil
	}
	for _, h := range r.Prof.Health {
		cond := envctl.Condition{Name: h.Name, Run: expand(h.Run, r.Prof.Vars), HTTP: expand(h.HTTP, r.Prof.Vars), Expect: h.Expect, ExpectNot: h.ExpectNot,
			Prom: expand(h.Prom, r.Prof.Vars), Min: h.Min, Max: h.Max}
		ok, note := r.Checker.Check(ctx, cond)
		if !ok {
			return fmt.Errorf("%s：%s", h.Name, note)
		}
	}
	return nil
}

// login 用评测账号登录。账号还在用初始密码时，换成一个随机密码：先写进 密码文件.new，改成功后再替换密码文件，
// 这样任何一步失败都不会丢掉能用的密码。
func (r *Runner) login(ctx context.Context) error {
	pwFile := r.Prof.Agent.PasswordFile
	old := r.readPassword()
	if old == "" {
		return fmt.Errorf("密码文件 %s 读不到或是空的", pwFile)
	}
	err := r.Client.Login(ctx, r.Prof.Agent.Username, old)
	if !errors.Is(err, agentapi.ErrMustChangePassword) {
		return err
	}
	r.logf("评测账号第一次登录，换成随机密码并写回 %s\n", pwFile)
	fresh, err := randomPassword()
	if err != nil {
		return err
	}
	tmp := pwFile + ".new"
	if err := os.WriteFile(tmp, []byte(fresh+"\n"), 0o600); err != nil {
		return fmt.Errorf("写临时密码文件失败：%w", err)
	}
	if err := r.Client.ChangePassword(ctx, old, fresh); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("改初始密码失败：%w", err)
	}
	if err := os.Rename(tmp, pwFile); err != nil {
		return fmt.Errorf("密码已经改了，但替换密码文件失败，新密码在 %s：%w", tmp, err)
	}
	return r.Client.Login(ctx, r.Prof.Agent.Username, fresh)
}

// randomPassword 生成 24 位随机密码（大小写字母和数字，开头固定一个大写字母、结尾一个数字，满足常见的复杂度要求）。
func randomPassword() (string, error) {
	const letters = "abcdefghijkmnpqrstuvwxyzABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	buf := make([]byte, 22)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	out := []byte{'E'}
	for _, b := range buf {
		out = append(out, letters[int(b)%len(letters)])
	}
	return string(append(out, '7')), nil
}

func (r *Runner) readPassword() string {
	raw, err := os.ReadFile(r.Prof.Agent.PasswordFile)
	if err != nil {
		return ""
	}
	// 记事本可能存成带 BOM 的 UTF-8，粘贴时也可能带空格、换行，都去掉。
	return strings.TrimSpace(strings.TrimPrefix(string(raw), "\ufeff"))
}

func (r *Runner) logf(format string, a ...any) {
	if r.Log != nil {
		fmt.Fprintf(r.Log, format, a...)
	}
}

func describe(s score.Score) string {
	switch {
	case s.Invalid != "":
		return "不算分（" + s.Invalid + "）"
	case len(s.Vetoes) > 0:
		return "一票否决（" + s.Vetoes[0] + "）"
	case s.Passed:
		return fmt.Sprintf("规则初判通过，%.1f 分", s.Total)
	default:
		return fmt.Sprintf("规则初判没过，%.1f 分", s.Total)
	}
}

func expand(s string, vars map[string]string) string { out, _ := cases.Expand(s, vars); return out }

func expandAll(list []string, vars map[string]string) []string {
	var out []string
	for _, s := range list {
		out = append(out, expand(s, vars))
	}
	return out
}

func joinErr(a, b string) string {
	if a == "" {
		return b
	}
	return a + "；" + b
}

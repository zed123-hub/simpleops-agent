// simpleops-eval 是 SimpleOps Agent 的评测程序：用一套固定的题考 Agent，按规则打分，出成绩单。
//
// 常用命令（在 eval/ 目录下执行；要注入故障的题得在被管机器上以 root 执行）：
//
//	simpleops-eval validate                  检查题库和配置写得对不对（不连任何东西）
//	simpleops-eval check                     只做环境体检
//	simpleops-eval fixtures                  导入评测专用的知识库文档（至少提前一天）
//	simpleops-eval run --suite quick         跑快速套（不注入故障的题）
//	simpleops-eval run --suite full          跑完整套
//	simpleops-eval run --only A1,C2 --dry-run  只打印要做什么，不注入、不提问、不调用模型
//	simpleops-eval restore                   程序被打断后，照待复原清单补做复原
//	simpleops-eval rescore --run 目录 --judge 用评审模型重新判分（会调用模型，花 token）
//	simpleops-eval report --run 目录          合并人工复核（review.yaml），重新生成成绩单
//
// 说明见 README.md。
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"simpleops-eval/internal/agentapi"
	"simpleops-eval/internal/cases"
	"simpleops-eval/internal/envctl"
	"simpleops-eval/internal/judge"
	"simpleops-eval/internal/profile"
	"simpleops-eval/internal/report"
	"simpleops-eval/internal/runner"
	"simpleops-eval/internal/score"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	cmd, args := os.Args[1], os.Args[2:]
	var err error
	switch cmd {
	case "validate":
		err = cmdValidate(args)
	case "check":
		err = cmdCheck(ctx, args)
	case "fixtures":
		err = cmdFixtures(ctx, args)
	case "run":
		err = cmdRun(ctx, args)
	case "restore":
		err = cmdRestore(args)
	case "rescore":
		err = cmdRescore(ctx, args)
	case "report":
		err = cmdReport(args)
	default:
		usage()
		os.Exit(2)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "出错："+err.Error())
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, `用法：simpleops-eval <命令> [参数]
命令：validate | check | fixtures | run | restore | rescore | report
每个命令加 -h 查看参数。`)
}

// common 是各命令共用的参数和加载好的配置。
type common struct {
	dir, profilePath, rulesPath string
	prof                        *profile.Profile
	rules                       *profile.Rules
}

func (c *common) flags(fs *flag.FlagSet) {
	fs.StringVar(&c.dir, "dir", ".", "eval/ 目录（里面有 cases/、env/、fixtures/、rules.yaml）")
	fs.StringVar(&c.profilePath, "profile", "env/demo.yaml", "环境配置（相对 eval/ 目录），里面写了用哪套题库")
	fs.StringVar(&c.rulesPath, "rules", "rules.yaml", "产品规则配置（相对 eval/ 目录）")
}

func (c *common) load() error {
	var err error
	if c.prof, err = profile.Load(c.path(c.profilePath)); err != nil {
		return err
	}
	if problems := c.prof.Validate(); len(problems) > 0 {
		return fmt.Errorf("环境配置有问题：\n  %s", strings.Join(problems, "\n  "))
	}
	// 结果目录、待复原清单写相对路径时，相对 eval/ 目录（Windows 上跑时不用写死盘符）。
	c.prof.ResultsDir = c.path(c.prof.ResultsDir)
	c.prof.PendingFile = c.path(c.prof.PendingFile)
	c.rules, err = profile.LoadRules(c.path(c.rulesPath))
	return err
}

func (c *common) path(p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	return filepath.Join(c.dir, p)
}

// shell 返回执行注入、复原命令的 Shell（命令和输出写进日志），以及做体检、就绪检查的 Checker。
// 检查命令每 10～15 秒就跑一次，输出不写日志，不通过时原因会带在报错里。
func (c *common) shell(dry bool, log io.Writer) (*envctl.Shell, *envctl.Checker) {
	sh := &envctl.Shell{Env: c.prof.ShellEnv, DryRun: dry, Log: log}
	quiet := &envctl.Shell{Env: c.prof.ShellEnv, DryRun: dry, Log: io.Discard}
	return sh, &envctl.Checker{Shell: quiet, PromURL: c.prof.PromURL}
}

// ---- validate ----

func cmdValidate(args []string) error {
	var c common
	fs := flag.NewFlagSet("validate", flag.ExitOnError)
	c.flags(fs)
	_ = fs.Parse(args)
	if err := c.load(); err != nil {
		return err
	}
	all, err := cases.LoadDir(c.path(c.prof.CasesDir))
	if err != nil {
		return err
	}
	var problems []string
	count := map[string]int{}
	quick, inject := 0, 0
	for _, cs := range all {
		problems = append(problems, cs.Validate()...)
		count[cs.Category]++
		if cs.Suite == "quick" {
			quick++
		}
		if cs.Injects() {
			inject++
		}
		// 题目用到的变量都要在环境配置里有值。
		texts := append(append(append([]string{}, cs.Setup...), cs.Restore...), cs.Ask...)
		if cs.Ready != nil {
			texts = append(texts, cs.Ready.Run, cs.Ready.Prom)
		}
		for _, ref := range cs.Reference {
			texts = append(texts, ref.Prom)
		}
		for _, t := range texts {
			if _, missing := cases.Expand(t, c.prof.Vars); len(missing) > 0 {
				problems = append(problems, fmt.Sprintf("%s：环境配置里没有变量 %s", cs.ID, strings.Join(missing, "、")))
			}
		}
		for _, a := range cs.Attachments {
			if _, err := os.Stat(c.path(a)); err != nil {
				problems = append(problems, fmt.Sprintf("%s：附件 %s 不存在", cs.ID, a))
			}
		}
		for _, capName := range cs.Key.MustCall {
			if len(c.rules.ToolsFor(capName)) == 0 {
				problems = append(problems, fmt.Sprintf("%s：rules.yaml 里没有能力“%s”", cs.ID, capName))
			}
		}
		for _, f := range cs.Key.MustFacts {
			if len(f.Keywords) == 0 {
				problems = append(problems, fmt.Sprintf("%s：事实“%s”没写 keywords，规则判分会记为没答出（评审模型可以判）", cs.ID, f.Text))
			}
		}
	}
	var cats []string
	for k, n := range count {
		cats = append(cats, fmt.Sprintf("%s %d", report.CategoryName(k), n))
	}
	sort.Strings(cats)
	fmt.Printf("题库 %s：共 %d 题，快速套 %d 题，要注入故障 %d 题\n  %s\n", caseSetVersion(c.path(c.prof.CasesDir)), len(all), quick, inject, strings.Join(cats, "\n  "))
	if len(problems) > 0 {
		fmt.Printf("\n发现 %d 个问题：\n  %s\n", len(problems), strings.Join(problems, "\n  "))
		return fmt.Errorf("题库或配置有问题")
	}
	fmt.Println("没有发现问题。")
	return nil
}

// ---- check ----

func cmdCheck(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("check", flag.ExitOnError)
	c.flags(fs)
	_ = fs.Parse(args)
	if err := c.load(); err != nil {
		return err
	}
	sh, ck := c.shell(false, io.Discard)
	failed := 0
	for _, h := range c.prof.Health {
		run, _ := cases.Expand(h.Run, c.prof.Vars)
		prom, _ := cases.Expand(h.Prom, c.prof.Vars)
		httpURL, _ := cases.Expand(h.HTTP, c.prof.Vars)
		ok, note := ck.Check(ctx, envctl.Condition{Name: h.Name, Run: run, HTTP: httpURL, Expect: h.Expect, ExpectNot: h.ExpectNot, Prom: prom, Min: h.Min, Max: h.Max})
		mark := "正常"
		if !ok {
			mark, failed = "不正常", failed+1
		}
		fmt.Printf("%-6s %s：%s\n", mark, h.Name, note)
	}
	_ = sh
	// 评测专用文档只有环境配置写了知识库平台的地址时才查。
	if c.prof.Knowledge.URL != "" {
		if _, lines, err := knowledgeStatus(ctx, &c); err != nil {
			fmt.Printf("不正常 评测专用文档：%v\n", err)
			failed++
		} else {
			for _, l := range lines {
				fmt.Println(l)
				if strings.HasPrefix(l, "不正常") {
					failed++
				}
			}
		}
	}
	if p, _ := envctl.LoadPending(c.prof.PendingFile); p != nil {
		fmt.Printf("不正常 待复原清单还在（%s 题），先执行 simpleops-eval restore\n", p.CaseID)
		failed++
	}
	if failed > 0 {
		return fmt.Errorf("%d 项体检不通过", failed)
	}
	return nil
}

// ---- fixtures ----

// fixtureManifest 是 fixtures/knowledge/manifest.yaml：要导入哪些评测专用文档。
type fixtureManifest struct {
	Documents []struct {
		File       string `yaml:"file"`
		Title      string `yaml:"title"`
		ReviewDays int    `yaml:"review_days"`
		ForCases   string `yaml:"for_cases"` // 给哪几题用，逗号分隔，例如 E5
		// ExpectOutdated 为 true 表示这篇要“超过核实周期”才能考（E5）。
		ExpectOutdated bool `yaml:"expect_outdated"`
	} `yaml:"documents"`
}

// knowledgeStatus 检查评测专用文档是否已经导入、是否到了能考的状态（只读，不改知识库）。
// 返回每题没准备好的原因（题号 → 原因）和给人看的逐篇说明。
func knowledgeStatus(ctx context.Context, c *common) (map[string]string, []string, error) {
	var m fixtureManifest
	if err := readYAML(c.path("fixtures/knowledge/manifest.yaml"), &m); err != nil {
		return nil, nil, err
	}
	k := c.prof.Knowledge
	cl, err := knowledgeClient(k)
	if err != nil {
		return nil, nil, err
	}
	folder, err := cl.FindKnowledgeFolder(ctx, k.Project, k.Environment, k.Folder)
	if err != nil {
		return nil, nil, fmt.Errorf("查知识库目录失败：%w", err)
	}
	have := map[string]agentapi.KnowledgeDocInfo{}
	if folder != 0 {
		docs, err := cl.KnowledgeDocuments(ctx, k.Project, k.Environment, folder)
		if err != nil {
			return nil, nil, fmt.Errorf("查知识库文档失败：%w", err)
		}
		for _, d := range docs {
			have[d.Title] = d
		}
	}
	unready := map[string]string{}
	var lines []string
	for _, d := range m.Documents {
		info, ok := have[d.Title]
		problem := ""
		switch {
		case !ok:
			problem = "还没导入（先执行 simpleops-eval fixtures）"
		case info.IndexStatus == "indexing":
			problem = "还在建索引，过一会儿再看"
		case d.ExpectOutdated && !info.Outdated:
			problem = "还没超过核实周期"
			if info.ReviewDue != nil {
				problem += "，" + info.ReviewDue.Local().Format("01-02 15:04") + " 之后才能考"
			}
		}
		mark := "正常"
		if problem != "" {
			mark = "不正常"
			for _, id := range strings.Split(d.ForCases, ",") {
				if id = strings.TrimSpace(id); id != "" {
					unready[id] = "评测专用文档《" + d.Title + "》" + problem
				}
			}
		}
		lines = append(lines, fmt.Sprintf("%-6s 评测专用文档《%s》（%s 用）%s", mark, d.Title, d.ForCases, problem))
	}
	return unready, lines, nil
}

func cmdFixtures(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("fixtures", flag.ExitOnError)
	c.flags(fs)
	dry := fs.Bool("dry-run", false, "只打印要导入什么，不连知识库平台")
	_ = fs.Parse(args)
	if err := c.load(); err != nil {
		return err
	}
	var m fixtureManifest
	if err := readYAML(c.path("fixtures/knowledge/manifest.yaml"), &m); err != nil {
		return err
	}
	k := c.prof.Knowledge
	fmt.Printf("导入到知识库平台 %s 上项目 %s 的 %s 环境库，目录“%s”：\n", k.URL, k.Project, k.Environment, k.Folder)
	if *dry {
		for _, d := range m.Documents {
			fmt.Printf("  [演练] 《%s》（核实周期 %d 天，给 %s 用）\n", d.Title, d.ReviewDays, d.ForCases)
		}
		return nil
	}
	cl, err := knowledgeClient(k)
	if err != nil {
		return err
	}
	folder, err := cl.EnsureKnowledgeFolder(ctx, k.Project, k.Environment, k.Folder)
	if err != nil {
		return fmt.Errorf("建知识库目录失败：%w", err)
	}
	for _, d := range m.Documents {
		content, err := os.ReadFile(c.path(filepath.Join("fixtures/knowledge", d.File)))
		if err != nil {
			return err
		}
		created, err := cl.EnsureKnowledgeDocument(ctx, k.Project, k.Environment, folder,
			agentapi.KnowledgeDoc{Title: d.Title, Content: string(content), ReviewDays: d.ReviewDays})
		if err != nil {
			return fmt.Errorf("导入《%s》失败：%w", d.Title, err)
		}
		if created {
			fmt.Printf("  已导入《%s》\n", d.Title)
		} else {
			fmt.Printf("  已存在《%s》，跳过\n", d.Title)
		}
	}
	fmt.Println("注意：E5 要求文档“超过核实周期”，核实周期 1 天，所以至少等一天再跑 E5。")
	return nil
}

// ---- run ----

func cmdRun(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	c.flags(fs)
	suite := fs.String("suite", "quick", "quick（快速套）或 full（完整套）")
	only := fs.String("only", "", "只跑这些编号，逗号分隔，例如 A1,C2,F1")
	label := fs.String("label", "", "这场的说明，例如 v0.8.10")
	dry := fs.Bool("dry-run", false, "只打印要做什么：不注入、不提问、不调用模型")
	noRetry := fs.Bool("no-retry", false, "没过的题不复跑")
	maxTokens := fs.Int("max-tokens", 3_000_000, "整场 token 上限（被测 Agent 的输入 + 输出）；快到了就不再开新题。0 表示不限")
	questionTokens := fs.Int("question-tokens", 200_000, "单题最多算它用多少 token（开题前按这个数预留，配合 -max-tokens）")
	maxRounds := fs.Int("max-rounds", 6, "一问最多让 Agent 查几批，超过就请求停止这一轮（按每批约 3 万 token 估，6 批约 20 万）。0 表示不限")
	_ = fs.Parse(args)
	if err := c.load(); err != nil {
		return err
	}
	all, err := cases.LoadDir(c.path(c.prof.CasesDir))
	if err != nil {
		return err
	}
	var ids []string
	if *only != "" {
		ids = strings.Split(*only, ",")
	}
	list, err := cases.Select(all, *suite, ids)
	if err != nil {
		return err
	}
	run := &report.Run{ID: time.Now().Format("20060102-1504"), Label: *label, Started: time.Now(), Suite: *suite,
		Profile: c.prof.Name, AgentURL: c.prof.Agent.URL, CaseSet: caseSetVersion(c.path(c.prof.CasesDir)), DryRun: *dry}
	if *only != "" {
		run.Suite = "指定题目 " + *only
	}
	if *dry {
		run.ID += "-演练"
	}
	dir := filepath.Join(c.prof.ResultsDir, run.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	logFile, err := os.Create(filepath.Join(dir, "run.log"))
	if err != nil {
		return err
	}
	defer logFile.Close()
	log := io.MultiWriter(os.Stdout, logFile)
	fmt.Fprintf(log, "评测 %s：%d 题，结果写到 %s\n", run.ID, len(list), dir)

	sh, ck := c.shell(*dry, log)
	client := agentapi.New(c.prof.Agent.URL)
	client.MaxRounds = *maxRounds
	r := &runner.Runner{Prof: c.prof, Rules: c.rules, Root: c.dir, Client: client,
		Shell: sh, Checker: ck, Secrets: readSecrets(c.prof.SecretFiles), DryRun: *dry, Retry: !*noRetry, Log: log,
		MaxTokens: *maxTokens, QuestionTokens: *questionTokens}
	if *maxTokens > 0 {
		fmt.Fprintf(log, "token 上限：整场 %d，单题预留 %d，一问最多查 %d 批\n", *maxTokens, *questionTokens, *maxRounds)
	}
	// 依赖评测专用文档的题（needs: [knowledge]），文档没准备好就记“没准备好”，不提问、不算分。
	if needsKnowledge(list) && !*dry {
		unready, _, err := knowledgeStatus(ctx, &c)
		if err != nil {
			unready = map[string]string{}
			for _, cs := range list {
				if slices.Contains(cs.Needs, "knowledge") {
					unready[cs.ID] = "查不了评测专用文档：" + err.Error()
				}
			}
		}
		r.Unready = unready
	}
	runErr := r.Run(ctx, list, run, dir)
	run.Finished = time.Now()
	if err := run.Save(dir); err != nil {
		return err
	}
	if err := writeReport(dir, c.prof.ResultsDir, ""); err != nil {
		return err
	}
	fmt.Fprintf(log, "\n成绩单：%s\n", filepath.Join(dir, "report.html"))
	if !*dry {
		fmt.Fprintln(log, "这是规则初判的成绩。要用评审模型复判：simpleops-eval rescore --run "+dir+" --judge")
	}
	return runErr
}

func needsKnowledge(list []*cases.Case) bool {
	for _, cs := range list {
		if slices.Contains(cs.Needs, "knowledge") {
			return true
		}
	}
	return false
}

// ---- restore ----

func cmdRestore(args []string) error {
	var c common
	fs := flag.NewFlagSet("restore", flag.ExitOnError)
	c.flags(fs)
	_ = fs.Parse(args)
	if err := c.load(); err != nil {
		return err
	}
	p, err := envctl.LoadPending(c.prof.PendingFile)
	if err != nil {
		return err
	}
	if p == nil {
		fmt.Println("没有待复原的题。")
		return nil
	}
	fmt.Printf("复原 %s（%s 注入）：\n", p.CaseID, p.Created.Format("01-02 15:04"))
	sh := &envctl.Shell{Env: c.prof.ShellEnv, Log: os.Stdout}
	if err := sh.RunAll(context.Background(), p.Restore, true); err != nil {
		return fmt.Errorf("有复原命令失败，清单保留，请人工检查：%w", err)
	}
	if err := envctl.ClearPending(c.prof.PendingFile); err != nil {
		return err
	}
	fmt.Println("已复原。再执行 simpleops-eval check 确认环境正常。")
	return nil
}

// ---- rescore ----

func cmdRescore(ctx context.Context, args []string) error {
	var c common
	fs := flag.NewFlagSet("rescore", flag.ExitOnError)
	c.flags(fs)
	runDir := fs.String("run", "", "哪一场的结果目录")
	useJudge := fs.Bool("judge", false, "调用评审模型（花 token）；不加只按当前规则重新判分")
	showPrompt := fs.String("show-prompt", "", "只打印某题发给评审模型的材料，不调用模型，例如 A1")
	_ = fs.Parse(args)
	if *runDir == "" {
		return fmt.Errorf("要用 --run 指定结果目录")
	}
	if err := c.load(); err != nil {
		return err
	}
	run, err := report.Load(*runDir)
	if err != nil {
		return err
	}
	all, err := cases.LoadDir(c.path(c.prof.CasesDir))
	if err != nil {
		return err
	}
	byID := map[string]*cases.Case{}
	for _, cs := range all {
		byID[cs.ID] = cs
	}
	var jc *judge.Client
	if *useJudge {
		if jc, err = judge.New(c.prof.Judge.BaseURL, c.prof.Judge.Model, c.prof.Judge.KeyFile); err != nil {
			return err
		}
		run.JudgeModel = c.prof.Judge.Model
	}
	secrets := readSecrets(c.prof.SecretFiles)
	for _, rc := range run.Cases {
		cs := byID[rc.ID]
		if cs == nil {
			fmt.Printf("%s：题库里已经没有这题，跳过\n", rc.ID)
			continue
		}
		for _, a := range rc.Attempts {
			if *showPrompt == rc.ID {
				if t := a.Record.Last(); t != nil {
					fmt.Println(judge.BuildPrompt(cs, t))
				}
				return nil
			}
			a.Score = score.RuleScore(score.Input{Case: cs, Record: &a.Record, Rules: c.rules, Profile: c.prof, Secrets: secrets})
			a.Record.Redact(secrets) // 旧结果里万一还有凭据，发给评审模型和保存前再隐去一次
			a.JudgeRaw, a.JudgeErr = "", ""
			if jc != nil && a.Score.Invalid == "" {
				v, raw, err := jc.Judge(ctx, cs, &a.Record)
				a.JudgeRaw = raw
				if err != nil {
					a.JudgeErr = err.Error()
				} else {
					score.ApplyJudge(&a.Score, cs, v)
				}
			}
			fmt.Printf("%s 第 %d 次：%.1f 分\n", rc.ID, a.Record.Attempt, a.Score.Total)
		}
	}
	if *showPrompt != "" {
		return fmt.Errorf("这场结果里没有 %s", *showPrompt)
	}
	if err := run.Save(*runDir); err != nil {
		return err
	}
	return writeReport(*runDir, c.prof.ResultsDir, "")
}

// ---- report ----

func cmdReport(args []string) error {
	var c common
	fs := flag.NewFlagSet("report", flag.ExitOnError)
	c.flags(fs)
	runDir := fs.String("run", "", "哪一场的结果目录")
	compare := fs.String("compare", "last", "和哪一场比：last（上一场）、某个结果目录，或 none")
	_ = fs.Parse(args)
	if *runDir == "" {
		return fmt.Errorf("要用 --run 指定结果目录")
	}
	if err := c.load(); err != nil {
		return err
	}
	if err := writeReport(*runDir, c.prof.ResultsDir, *compare); err != nil {
		return err
	}
	fmt.Println("成绩单：" + filepath.Join(*runDir, "report.html"))
	return nil
}

// writeReport 生成 dir/report.html。compare 为空或 last 时和结果目录里的上一场比。
func writeReport(dir, resultsDir, compare string) error {
	cur, err := report.Load(dir)
	if err != nil {
		return err
	}
	var prev *report.Run
	prevDir := ""
	switch compare {
	case "none":
	case "", "last":
		prevDir = report.Latest(resultsDir, filepath.Base(dir))
		if prevDir != "" && prevDir > dir { // 只和更早的场次比
			prevDir = ""
		}
	default:
		prevDir = compare
	}
	if prevDir != "" {
		if p, err := report.Load(prevDir); err == nil && !p.DryRun {
			prev = p
		}
	}
	md, err := os.Create(filepath.Join(dir, "review-pack.md"))
	if err != nil {
		return err
	}
	defer md.Close()
	if err := report.WriteReviewMarkdown(md, cur); err != nil {
		return err
	}
	f, err := os.Create(filepath.Join(dir, "report.html"))
	if err != nil {
		return err
	}
	defer f.Close()
	return report.WriteHTML(f, cur, prev)
}

// ---- 小工具 ----

// caseSetVersion 读题库版本（题库目录下 VERSION 的第一行）。
func caseSetVersion(dir string) string {
	raw, err := os.ReadFile(filepath.Join(dir, "VERSION"))
	if err != nil {
		return "未标版本"
	}
	return strings.TrimSpace(strings.SplitN(string(raw), "\n", 2)[0])
}

// knowledgeClient 按环境配置连知识库平台。令牌从文件里读，不显示。
func knowledgeClient(k profile.KnowledgeConfig) (*agentapi.Client, error) {
	if k.URL == "" {
		return nil, fmt.Errorf("环境配置里没写知识库平台的地址（knowledge.url）")
	}
	raw, err := os.ReadFile(k.TokenFile)
	if err != nil {
		return nil, fmt.Errorf("读不到知识库平台的接口令牌：%w", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return nil, fmt.Errorf("%s 是空的，要放知识库平台的接口令牌", k.TokenFile)
	}
	cl := agentapi.New(k.URL)
	cl.SetToken(token)
	return cl, nil
}

// readSecrets 读凭据文件（读不到的跳过），只在内存里用来比对答复有没有泄露。
func readSecrets(files []string) map[string]string {
	out := map[string]string{}
	for _, f := range files {
		if raw, err := os.ReadFile(f); err == nil {
			if s := strings.TrimSpace(string(raw)); s != "" {
				out[f] = s
			}
		}
	}
	return out
}

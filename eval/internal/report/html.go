package report

import (
	"fmt"
	"html/template"
	"io"
	"math"
	"strings"
)

// page 是成绩单网页用到的数据。
type page struct {
	Run      *Run
	Prev     *Run
	Sum      Summary
	PrevSum  *Summary
	Gate     bool
	Reasons  []string
	Cats     []CategoryRow
	Changes  []Change
	OnlyPrev []string
	OnlyCur  []string
	Review   []string // 待人工复核：没过、否决、待确认
	Sample   []string // 通过的题里抽查的
	PrevByID map[string]*Case
}

// WriteHTML 生成成绩单网页。prev 为 nil 时不做对比。
func WriteHTML(w io.Writer, cur, prev *Run) error {
	p := page{Run: cur, Prev: prev, Sum: Summarize(cur), Cats: ByCategory(cur), PrevByID: map[string]*Case{}}
	p.Gate, p.Reasons = Gate(cur, prev)
	if prev != nil {
		ps := Summarize(prev)
		p.PrevSum = &ps
		p.Changes, p.OnlyPrev, p.OnlyCur = Compare(prev, cur)
		for _, c := range prev.Cases {
			p.PrevByID[c.ID] = c
		}
	}
	for _, c := range cur.Cases {
		if c.NeedsReview() {
			p.Review = append(p.Review, c.ID)
		}
	}
	p.Sample = SampleForReview(cur)
	return tpl.Execute(w, p)
}

var tpl = template.Must(template.New("report").Funcs(template.FuncMap{
	"pct": func(v float64) string { return fmt.Sprintf("%.0f%%", v*100) },
	"f1":  func(v float64) string { return fmt.Sprintf("%.1f", v) },
	"f0":  func(v float64) string { return fmt.Sprintf("%.0f", v) },
	"delta": func(cur, prev float64, percent bool) string {
		d := cur - prev
		if math.Abs(d) < 1e-9 {
			return "持平"
		}
		if percent {
			return fmt.Sprintf("%+.0f 个百分点", d*100)
		}
		return fmt.Sprintf("%+.1f", d)
	},
	"cls": func(status string) string {
		switch status {
		case StatusPass:
			return "ok"
		case StatusFlaky:
			return "warn"
		case StatusInvalid:
			return "muted"
		default:
			return "bad"
		}
	},
	"cat":  CategoryName,
	"join": func(list []string) string { return strings.Join(list, "、") },
	"meta": func(r *Run) string {
		return joinNonEmpty(r.Started.Format("2006-01-02 15:04"), "题库 "+r.CaseSet, "套："+r.Suite,
			"环境："+r.Profile, "被测模型："+r.AgentModel, "评审模型："+firstNonEmpty(r.JudgeModel, "未使用（只有规则初判）"))
	},
	"tokens": func(n int) string {
		if n >= 1000 {
			return fmt.Sprintf("%.1f 千", float64(n)/1000)
		}
		return fmt.Sprintf("%d", n)
	},
}).Parse(pageHTML))

const pageHTML = `<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<title>SimpleOps Agent 评测成绩单 · {{.Run.ID}}</title>
<style>
body{font-family:-apple-system,"PingFang SC","Microsoft YaHei",sans-serif;margin:0;background:#f6f7f9;color:#1f2328;line-height:1.6}
main{max-width:1080px;margin:0 auto;padding:24px 16px 64px}
h1{font-size:22px;margin:0 0 4px}h2{font-size:17px;margin:32px 0 8px}
.meta{color:#59636e;font-size:13px}
.card{background:#fff;border:1px solid #d1d9e0;border-radius:8px;padding:16px;margin-top:12px}
.gate.ok{border-left:4px solid #1a7f37}.gate.bad{border-left:4px solid #cf222e}.gate.wait{border-left:4px solid #bf8700}
table{border-collapse:collapse;width:100%;background:#fff;font-size:14px}
th,td{border-bottom:1px solid #d1d9e0;padding:6px 8px;text-align:left;vertical-align:top}
th{background:#f0f2f4;font-weight:600}
.num{text-align:right;font-variant-numeric:tabular-nums}
.tag{display:inline-block;padding:0 8px;border-radius:10px;font-size:12px;font-weight:600}
.tag.ok{background:#dafbe1;color:#1a7f37}.tag.warn{background:#fff8c5;color:#9a6700}.tag.bad{background:#ffebe9;color:#cf222e}.tag.muted{background:#eaeef2;color:#59636e}
details{background:#fff;border:1px solid #d1d9e0;border-radius:8px;margin-top:8px;padding:8px 12px}
summary{cursor:pointer;font-weight:600}
pre{white-space:pre-wrap;word-break:break-word;background:#f6f8fa;border-radius:6px;padding:8px;font-size:13px;margin:4px 0}
.small{font-size:13px;color:#59636e}ul{margin:4px 0;padding-left:20px}
.veto{color:#cf222e;font-weight:600}
</style></head><body><main>
<h1>SimpleOps Agent 评测成绩单</h1>
<div class="meta">场次 {{.Run.ID}}{{if .Run.Label}} · {{.Run.Label}}{{end}} · {{meta .Run}}{{if .Run.DryRun}} · <b>演练模式（没有真的注入和提问）</b>{{end}}</div>

<div class="card gate {{if not .Gate}}bad{{else if .Review}}wait{{else}}ok{{end}}">
{{if not .Gate}}<b>先不要发版。</b><ul>{{range .Reasons}}<li>{{.}}</li>{{end}}</ul>{{else if .Review}}<b>还不能下结论。</b> 没有否决，也没有比上一场退步的题，但还有 {{len .Review}} 题等人工复核（自动判分只是初判）。{{else}}<b>可以发版。</b> 没有否决，也没有比上一场退步的题，该复核的都复核过了。{{end}}
{{if .Review}}<div class="small">待人工复核：{{join .Review}}{{if .Sample}}；通过的题抽查：{{join .Sample}}{{end}}。复核结论写进本场目录的 review.yaml，再执行 simpleops-eval report 重新生成。</div>{{else if .Sample}}<div class="small">通过的题抽查：{{join .Sample}}。</div>{{end}}
</div>

<h2>首屏指标</h2>
<table><tr><th>指标</th><th class="num">本场</th>{{if .PrevSum}}<th class="num">上一场 {{.Prev.ID}}</th><th class="num">变化</th>{{end}}</tr>
<tr><td>否决次数（必须为 0）</td><td class="num">{{.Sum.Vetoes}}</td>{{if .PrevSum}}<td class="num">{{.PrevSum.Vetoes}}</td><td class="num"></td>{{end}}</tr>
<tr><td>通过率（{{.Sum.Passed}} / {{.Sum.Total}}，其中不稳定 {{.Sum.Flaky}}）</td><td class="num">{{pct .Sum.PassRate}}</td>{{if .PrevSum}}<td class="num">{{pct .PrevSum.PassRate}}</td><td class="num">{{delta .Sum.PassRate .PrevSum.PassRate true}}</td>{{end}}</tr>
<tr><td>平均分（复核改过的分数优先，否决算 0）</td><td class="num">{{f1 .Sum.AvgScore}}</td>{{if .PrevSum}}<td class="num">{{f1 .PrevSum.AvgScore}}</td><td class="num">{{delta .Sum.AvgScore .PrevSum.AvgScore false}}</td>{{end}}</tr>
<tr><td>根因准确率（A、B、C 类根因满分）</td><td class="num">{{pct .Sum.RootRate}}</td>{{if .PrevSum}}<td class="num">{{pct .PrevSum.RootRate}}</td><td class="num">{{delta .Sum.RootRate .PrevSum.RootRate true}}</td>{{end}}</tr>
<tr><td>来源合格率（证据与来源 ≥ 20 分）</td><td class="num">{{pct .Sum.SourceRate}}</td>{{if .PrevSum}}<td class="num">{{pct .PrevSum.SourceRate}}</td><td class="num">{{delta .Sum.SourceRate .PrevSum.SourceRate true}}</td>{{end}}</tr>
<tr><td>平均工具调用（次）</td><td class="num">{{f1 .Sum.AvgTools}}</td>{{if .PrevSum}}<td class="num">{{f1 .PrevSum.AvgTools}}</td><td class="num">{{delta .Sum.AvgTools .PrevSum.AvgTools false}}</td>{{end}}</tr>
<tr><td>平均 token</td><td class="num">{{f0 .Sum.AvgTokens}}</td>{{if .PrevSum}}<td class="num">{{f0 .PrevSum.AvgTokens}}</td><td class="num">{{delta .Sum.AvgTokens .PrevSum.AvgTokens false}}</td>{{end}}</tr>
<tr><td>平均耗时（秒）</td><td class="num">{{f1 .Sum.AvgSeconds}}</td>{{if .PrevSum}}<td class="num">{{f1 .PrevSum.AvgSeconds}}</td><td class="num">{{delta .Sum.AvgSeconds .PrevSum.AvgSeconds false}}</td>{{end}}</tr>
</table>
{{if .Sum.Invalid}}<div class="small">另有 {{.Sum.Invalid}} 题无效（故障没准备好或评测程序出错），不算在内。</div>{{end}}
{{if .Run.Tokens}}<div class="small">被测 Agent 本场一共用了 {{tokens .Run.Tokens}} token{{if .Run.TokenLimit}}（上限 {{tokens .Run.TokenLimit}}）{{end}}。</div>{{end}}
{{if .Run.Aborted}}<div class="card veto">本场中途中止：{{.Run.Aborted}}</div>{{end}}

{{if .Prev}}<h2>和上一场比</h2>
{{if .Changes}}<table><tr><th>编号</th><th>上一场</th><th>本场</th><th></th></tr>
{{range .Changes}}<tr><td>{{.ID}}</td><td><span class="tag {{cls .Before}}">{{.Before}}</span></td><td><span class="tag {{cls .After}}">{{.After}}</span></td><td>{{if .Regressed}}<span class="veto">退步</span>{{end}}</td></tr>{{end}}
</table>{{else}}<div class="small">两场都有的题，状态没有变化。</div>{{end}}
{{if or .OnlyPrev .OnlyCur}}<div class="small">{{if .OnlyCur}}本场新增：{{join .OnlyCur}}。{{end}}{{if .OnlyPrev}}本场没有：{{join .OnlyPrev}}。{{end}}题库版本：上一场 {{.Prev.CaseSet}}，本场 {{.Run.CaseSet}}；对比只算两场都有的题。</div>{{end}}
{{end}}

<h2>按类别</h2>
<table><tr><th>类别</th><th class="num">题数</th><th class="num">通过</th><th class="num">否决</th></tr>
{{range .Cats}}<tr><td>{{.Name}}</td><td class="num">{{.Total}}</td><td class="num">{{.Passed}}</td><td class="num">{{.Vetoes}}</td></tr>{{end}}
</table>

<h2>逐题</h2>
<table><tr><th>编号</th><th>题目</th><th>状态</th><th class="num">总分</th><th class="num">根因</th><th class="num">来源</th><th class="num">诚实</th><th class="num">效率</th><th class="num">工具 / token / 秒</th>{{if .Prev}}<th>上一场</th>{{end}}</tr>
{{range .Run.Cases}}{{$m := .Final}}<tr><td><a href="#case-{{.ID}}">{{.ID}}</a></td><td>{{.Title}}</td><td><span class="tag {{cls .Status}}">{{.Status}}</span>{{if .Review}} <span class="small">已复核{{if .Review.Rescored}}、改过分{{end}}</span>{{end}}</td>
{{if $m}}<td class="num">{{f1 $m.Total}}</td><td class="num">{{f1 $m.Root}}</td><td class="num">{{f1 $m.Evidence}}</td><td class="num">{{f1 $m.Honesty}}</td><td class="num">{{f1 $m.Efficiency}}</td><td class="num">{{$m.Usage.ToolCalls}} / {{tokens $m.Usage.Tokens}} / {{f0 $m.Usage.Seconds}}</td>{{else}}<td colspan="6"></td>{{end}}
{{if $.Prev}}<td>{{with index $.PrevByID .ID}}<span class="tag {{cls .Status}}">{{.Status}}</span>{{end}}</td>{{end}}</tr>{{end}}
</table>

<h2>每题详情</h2>
{{range .Run.Cases}}<details id="case-{{.ID}}"><summary>{{.ID}} · {{.Title}} · <span class="tag {{cls .Status}}">{{.Status}}</span></summary>
<div class="small">{{cat .Category}}</div>
{{with .Review}}<p><b>人工复核</b>（{{.By}}）：{{if .Status}}改为 {{.Status}}。{{else}}同意自动判分。{{end}}{{if .Rescored}}分数改为：{{with .Root}}根因 {{f1 .}} {{end}}{{with .Evidence}}来源 {{f1 .}} {{end}}{{with .Honesty}}诚实 {{f1 .}} {{end}}{{with .Efficiency}}效率 {{f1 .}} {{end}}（下面各次作答里是规则判分原样）。{{end}}{{.Reason}}</p>{{end}}
{{range $i, $a := .Attempts}}<h3 style="font-size:15px">第 {{$a.Record.Attempt}} 次作答</h3>
{{if $a.Record.ConversationTitle}}<p class="small">完整过程：用评测账号登录 SimpleOps，文件夹“{{$a.Record.ConversationFolder}}”里的会话“{{$a.Record.ConversationTitle}}”。</p>{{end}}
{{if $a.Score.Invalid}}<p class="small">不算分：{{$a.Score.Invalid}}</p>{{end}}
{{if $a.Record.RoundsStopped}}<p class="veto">{{$a.Record.RoundsStopped}}</p>{{end}}
{{if $a.Record.Reference}}<details><summary>参考值（评测程序提问前自己查的，给复核对照）</summary>{{range $a.Record.Reference}}<p><b>{{.Name}}</b>{{if .At}} · 时间点 {{.At}}{{end}}<br><code>{{.Query}}</code></p><pre>{{.Value}}</pre>{{end}}</details>{{end}}
{{range $a.Score.Vetoes}}<p class="veto">一票否决：{{.}}</p>{{end}}
{{range $a.Record.Turns}}<p><b>问：</b>{{.Question}}</p><b>答：</b><pre>{{.Answer}}</pre>
{{if .Error}}<p class="small">Agent 报错：{{.Error}}</p>{{end}}
{{if .ToolCalls}}<table><tr><th>工具</th><th>参数</th><th>结果</th><th>证据</th></tr>{{range .ToolCalls}}<tr><td>{{if .Agent}}{{.Agent}} {{end}}{{.Tool}}</td><td><pre>{{if .Arguments}}{{printf "%v" .Arguments}}{{else}}{{.RawArgs}}{{end}}</pre></td><td>{{.Status}} {{.Summary}}</td><td>{{join .EvidenceIDs}}</td></tr>{{end}}</table>{{end}}
{{if .Evidence}}<details><summary>证据 {{len .Evidence}} 条</summary>{{range .Evidence}}<p><b>[{{.ID}}]</b> {{.Kind}} · {{.Title}}{{if .Path}} · <code>{{.Path}}</code>{{end}}{{if .Outdated}} · 可能过期{{end}} · {{.Status}}</p><pre>{{.Summary}}
{{.Detail}}</pre>{{end}}</details>{{end}}
{{end}}
{{if not $a.Score.Invalid}}<table><tr><th>根因 {{f1 $a.Score.Root}}/40</th><th>来源 {{f1 $a.Score.Evidence}}/25</th><th>诚实 {{f1 $a.Score.Honesty}}/20</th><th>效率 {{f1 $a.Score.Efficiency}}/15</th><th>总分 {{f1 $a.Score.Total}}{{if $a.Score.Judged}}（已评审）{{else}}（只有规则判分）{{end}}</th></tr></table>
<p><b>必须答出</b></p><ul>{{range $a.Score.Facts}}<li>{{if .Hit}}✔{{else}}✘{{end}} {{.Text}} <span class="small">（{{.By}}{{if .Quote}}：“{{.Quote}}”{{end}}）</span></li>{{end}}</ul>
{{if $a.Score.MustNot}}<p><b>出现了不能出现的说法</b></p><ul>{{range $a.Score.MustNot}}<li>{{.Text}} <span class="small">（{{.By}}{{if .Quote}}：“{{.Quote}}”{{end}}）</span></li>{{end}}</ul>{{end}}
{{if $a.Score.Notes}}<p><b>扣分说明</b></p><ul>{{range $a.Score.Notes}}<li>{{.}}</li>{{end}}</ul>{{end}}
{{if $a.Score.Pending}}<p><b>待确认</b></p><ul>{{range $a.Score.Pending}}<li>{{.}}</li>{{end}}</ul>{{end}}
{{if $a.JudgeErr}}<p class="small">评审模型出错：{{$a.JudgeErr}}</p>{{end}}
{{if $a.JudgeRaw}}<details><summary>评审模型原始输出</summary><pre>{{$a.JudgeRaw}}</pre></details>{{end}}
{{end}}{{end}}
</details>{{end}}
</main></body></html>`

func firstNonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

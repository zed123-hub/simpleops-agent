package prompts

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 这些测试管的是“文件夹和代码对得上”：每个文件都有人用、每处引用都有文件、文件格式统一。
// 提示词的内容对不对由各包的提示词快照测试（testdata/prompt-golden）管。

var (
	// goRef 匹配 Go 代码里的 prompts.Text("…") / prompts.Render("…")。
	goRef = regexp.MustCompile(`prompts\.(?:Text|Render)\(\s*"([^"]+)"`)
	// templateRef 匹配模板里的 {{template "…"}} / {{text "…"}}。
	templateRef = regexp.MustCompile(`\{\{-?\s*(?:template|text)\s+"([^"]+)"`)
	// goString 匹配 Go 代码里的字符串字面量，用来找工具名常量。
	goString = regexp.MustCompile(`"([a-z_]+)"`)
)

// sources 读出 internal 下除本包外的全部非测试 Go 文件（文件名 → 内容）。
func sources(t *testing.T) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p == filepath.Join("..", "prompts") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[p] = string(data)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// references 收集全部引用：引用的文件名 → 在哪里引用的。
func references(t *testing.T) map[string][]string {
	refs := map[string][]string{}
	for file, src := range sources(t) {
		for _, m := range goRef.FindAllStringSubmatch(src, -1) {
			refs[m[1]] = append(refs[m[1]], file)
		}
	}
	for _, name := range Names() {
		if !strings.HasSuffix(name, ".tmpl") {
			continue
		}
		for _, m := range templateRef.FindAllStringSubmatch(set.texts[name], -1) {
			refs[m[1]] = append(refs[m[1]], name)
		}
	}
	return refs
}

// toolNames 是 agent/tools 和 agent 代码里出现过的字符串字面量（工具名常量就在里面；协作工具在 agent/team_tools.go）。
func toolNames(t *testing.T) map[string]bool {
	names := map[string]bool{}
	for file, src := range sources(t) {
		if dir := filepath.Dir(file); dir != filepath.Join("..", "agent", "tools") && dir != filepath.Join("..", "agent") {
			continue
		}
		for _, m := range goString.FindAllStringSubmatch(src, -1) {
			names[m[1]] = true
		}
	}
	return names
}

// 每个提示词文件都要有人用：Go 代码 Text/Render 它、别的模板引用它，或者（tools/ 下）有同名的工具。
func TestEveryFileReferenced(t *testing.T) {
	refs := references(t)
	tools := toolNames(t)
	for _, name := range Names() {
		if len(refs[name]) > 0 || referencedPart(refs, name) {
			continue
		}
		if dir, file := path2(name); dir == "tools" && tools[strings.TrimSuffix(strings.TrimSuffix(file, ".md"), ".tmpl")] {
			continue
		}
		t.Errorf("提示词文件 %s 没有任何地方用到：删掉它，或者在代码里引用", name)
	}
}

// referencedPart 判断有没有地方引用了这个文件里 {{define}} 出来的子模板（名字写成“文件名#子模板”）。
func referencedPart(refs map[string][]string, name string) bool {
	for ref := range refs {
		if strings.HasPrefix(ref, name+"#") {
			return true
		}
	}
	return false
}

// 每处引用都要有文件（模板里 {{define}} 出来的子模板也算）。
func TestEveryReferenceExists(t *testing.T) {
	for name, where := range references(t) {
		if _, ok := set.texts[name]; ok {
			continue
		}
		if strings.Contains(name, "#") && set.templates.Lookup(name) != nil {
			continue
		}
		t.Errorf("%v 引用了不存在的提示词 %s", where, name)
	}
}

// 文件格式统一：只用 .md / .tmpl，结尾恰好一个换行，不能有 \r 和行尾空格（看不见，改的时候容易误伤快照）。
func TestFileFormat(t *testing.T) {
	err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		s := string(data)
		switch {
		case !strings.HasSuffix(name, ".md") && !strings.HasSuffix(name, ".tmpl"):
			t.Errorf("%s：提示词文件只能是 .md 或 .tmpl", name)
		case !strings.HasSuffix(s, "\n") || strings.HasSuffix(s, "\n\n"):
			t.Errorf("%s：文件要以恰好一个换行结尾（内容需要以换行结束时，在模板里写 {{/* 以换行结尾 */}}）", name)
		case strings.Contains(s, "\r"):
			t.Errorf("%s：有 \\r，请用 LF 换行保存", name)
		}
		for i, line := range strings.Split(s, "\n") {
			if strings.TrimRight(line, " \t") != line {
				t.Errorf("%s 第 %d 行末尾有空格", name, i+1)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// tools/ 下的 .md 都要能按工具说明格式解析（.tmpl 要填数据，由 agent/tools 的快照测试逐个解析）。
func TestToolFilesParse(t *testing.T) {
	for _, name := range Names() {
		dir, file := path2(name)
		if dir != "tools" || !strings.HasSuffix(file, ".md") {
			continue
		}
		tt, err := parseTool(strings.TrimSuffix(file, ".md"), set.texts[name])
		if err != nil {
			t.Error(err)
			continue
		}
		if strings.TrimSpace(tt.Desc) == "" {
			t.Errorf("%s：工具说明是空的", name)
		}
		for _, p := range tt.Order {
			if strings.TrimSpace(tt.Params[p]) == "" {
				t.Errorf("%s：参数 %s 的说明是空的", name, p)
			}
		}
	}
}

func TestParseToolErrors(t *testing.T) {
	bad := map[string]string{
		"缺破折号":   "说明\n\n## 参数\n\nquery：查询语句",
		"缺冒号":    "说明\n\n## 参数\n\n- query 查询语句",
		"参数名带空格": "说明\n\n## 参数\n\n- my query：查询语句",
		"重复":     "说明\n\n## 参数\n\n- query：a\n- query：b",
	}
	for label, src := range bad {
		if _, err := parseTool("x", src); err == nil {
			t.Errorf("%s：应该报错", label)
		}
	}
	tt, err := parseTool("x", "第一段\n\n第二段\n\n## 参数\n\n- b：B\n- a：A")
	if err != nil || tt.Desc != "第一段\n\n第二段" || tt.Param("a") != "A" || strings.Join(tt.Order, ",") != "b,a" {
		t.Fatalf("解析结果不对: %+v %v", tt, err)
	}
}

func TestCounter(t *testing.T) {
	c := &Counter{}
	if c.Next() != 1 || c.Set(5) != "" || c.Next() != 6 {
		t.Fatal("Counter 编号不对")
	}
}

func TestWrongKindPanics(t *testing.T) {
	for label, fn := range map[string]func(){
		"Text 取模板":    func() { Text("agent/system.tmpl") },
		"Render 取 md": func() { Render("agent/description.md", nil) },
		"不存在的文件":      func() { Text("agent/nope.md") },
		"模板缺字段":       func() { Render("chat/memory-summary.tmpl", map[string]string{}) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s：应该 panic", label)
				}
			}()
			fn()
		}()
	}
}

// path2 把 "tools/query_logs.md" 拆成 "tools" 和 "query_logs.md"。
func path2(name string) (dir, file string) {
	dir, file, _ = strings.Cut(name, "/")
	return dir, file
}

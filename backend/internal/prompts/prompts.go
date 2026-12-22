// Package prompts 集中存放交给模型的全部提示词：系统提示词、工作规则、各种说明、工具说明……
// 每段提示词一个文件，按用途分子目录（见 README.md），用 go:embed 打包进程序，运行时不读磁盘。
//
// 两种文件：
//   - .md   原样使用的文字，用 Text 取；
//   - .tmpl Go 模板（text/template），里面有要按情况填的部分（环境名、主机列表、开关），用 Render 渲染。
//     模板之间可以用 {{template "agent/work-rules.tmpl" .}} 互相引用，用 {{text "agent/xxx.md"}} 引用 .md 文件。
//
// 文件末尾的一个换行不算内容（编辑器保存时都会加上），读的时候去掉；其余空格、空行都原样保留。
//
// 工具说明（tools/ 目录）另有格式，见 tools.go。
package prompts

import (
	"bytes"
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
	"text/template"
)

//go:embed agent chat devwork incident llm memory skill task tools vision
var files embed.FS

// set 是全部提示词：texts 是每个文件去掉末尾换行后的内容，templates 是所有 .tmpl 文件解析成的一组模板。
var set = load(files)

type promptSet struct {
	texts     map[string]string
	templates *template.Template
}

// load 读出全部文件并解析模板。文件有问题（模板写错）直接 panic：这是打包进程序的内容，测试里就会发现。
func load(fsys fs.FS) *promptSet {
	s := &promptSet{texts: map[string]string{}}
	s.templates = template.New("").Option("missingkey=error").Funcs(template.FuncMap{
		"text":    s.text,
		"join":    strings.Join,
		"counter": func() *Counter { return &Counter{} },
	})
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		content := strings.TrimSuffix(string(data), "\n")
		s.texts[name] = content
		if path.Ext(name) == ".tmpl" {
			if _, err := s.templates.New(name).Parse(content); err != nil {
				return fmt.Errorf("提示词模板 %s 写错了: %w", name, err)
			}
		}
		return nil
	})
	if err != nil {
		panic(err)
	}
	return s
}

func (s *promptSet) text(name string) (string, error) {
	if path.Ext(name) != ".md" {
		return "", fmt.Errorf("提示词 %s 不是 .md 文件，模板要用 Render", name)
	}
	t, ok := s.texts[name]
	if !ok {
		return "", fmt.Errorf("没有提示词文件 %s", name)
	}
	return t, nil
}

// Text 返回 .md 提示词的原文（去掉文件末尾的换行）。文件不存在是程序写错了，直接 panic。
func Text(name string) string {
	t, err := set.text(name)
	if err != nil {
		panic(err)
	}
	return t
}

// Render 用 data 渲染 .tmpl 提示词。模板里用到 data 没有的字段、文件不存在都是程序写错了，直接 panic
// （提示词快照测试会覆盖到每个模板，不会带到线上）。
func Render(name string, data any) string {
	if path.Ext(name) != ".tmpl" {
		panic(fmt.Errorf("提示词 %s 不是 .tmpl 文件，原样的文字要用 Text", name))
	}
	t := set.templates.Lookup(name)
	if t == nil {
		panic(fmt.Errorf("没有提示词模板 %s", name))
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		panic(fmt.Errorf("渲染提示词 %s 失败: %w", name, err))
	}
	return b.String()
}

// Names 返回全部提示词文件名（排好序），测试和“查看全部提示词”用。
func Names() []string {
	names := make([]string, 0, len(set.texts))
	for name := range set.texts {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// Counter 是模板里给列表编号用的计数器：{{$n := counter}}{{$n.Next}}. 第一条 {{$n.Next}}. 第二条……
// 列表里有的条目要看情况才写时，编号仍然连续。
type Counter struct{ n int }

// Next 返回下一个编号（从 1 开始）。
func (c *Counter) Next() int {
	c.n++
	return c.n
}

// Set 把下一个编号定为 n+1（模板里写 {{$n.Set 3}} 表示接着从 4 编）；返回空字符串，不往提示词里写东西。
func (c *Counter) Set(n int) string {
	c.n = n
	return ""
}

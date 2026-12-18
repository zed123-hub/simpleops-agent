package prompts

import (
	"fmt"
	"strings"
)

// 工具说明放在 tools/<工具名>.md（说明里有要按情况填的部分时是 .tmpl），格式：
//
//	工具说明（可以多段）
//
//	## 参数
//
//	- 参数名：参数说明
//	- 参数名：参数说明
//
// 参数说明各占一行。嵌套参数（例如数组里每一项的字段）也按字段名写，同一个工具里字段名不能重复。
// 没有参数的工具不写“## 参数”一节。

// paramsHeading 分开工具说明和参数说明。
const paramsHeading = "\n\n## 参数\n\n"

// ToolText 是一个工具交给模型的说明和每个参数的说明。
type ToolText struct {
	Name   string
	Desc   string
	Params map[string]string
	Order  []string // 参数在文件里的顺序
}

// Tool 读出工具 name 的说明。data 只给 .tmpl 用（.md 传 nil）。文件不存在或格式不对是程序写错了，直接 panic。
func Tool(name string, data any) ToolText {
	tt, err := parseTool(name, toolSource(name, data))
	if err != nil {
		panic(err)
	}
	return tt
}

// toolSource 取工具说明文件的内容：有 tools/<name>.md 用它，否则渲染 tools/<name>.tmpl。
func toolSource(name string, data any) string {
	if text, ok := set.texts["tools/"+name+".md"]; ok {
		return text
	}
	return Render("tools/"+name+".tmpl", data)
}

func parseTool(name, src string) (ToolText, error) {
	tt := ToolText{Name: name, Params: map[string]string{}}
	desc, params, found := strings.Cut(src, paramsHeading)
	tt.Desc = desc
	if !found {
		return tt, nil
	}
	for i, line := range strings.Split(params, "\n") {
		key, value, ok := strings.Cut(strings.TrimPrefix(line, "- "), "：")
		if !strings.HasPrefix(line, "- ") || !ok || key == "" || strings.ContainsAny(key, " \t") {
			return tt, fmt.Errorf("工具说明 %s 的参数第 %d 行要写成“- 参数名：说明”：%q", name, i+1, line)
		}
		if _, dup := tt.Params[key]; dup {
			return tt, fmt.Errorf("工具说明 %s 的参数 %s 写了两次", name, key)
		}
		tt.Params[key] = value
		tt.Order = append(tt.Order, key)
	}
	return tt, nil
}

// Param 返回参数说明；文件里没写这个参数是程序和说明对不上，直接 panic。
func (tt ToolText) Param(name string) string {
	desc, ok := tt.Params[name]
	if !ok {
		panic(fmt.Errorf("工具说明 tools/%s 里没有参数 %s 的说明", tt.Name, name))
	}
	return desc
}

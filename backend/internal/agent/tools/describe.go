package tools

import (
	"fmt"
	"reflect"
	"strings"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/components/tool/utils"
	"github.com/eino-contrib/jsonschema"

	"github.com/zed123-hub/simpleops-agent/internal/prompts"
)

// 工具交给模型的说明和参数说明都写在 internal/prompts/tools/<工具名>.md（或 .tmpl），代码里只定义参数的结构。

// inferTool 和 utils.InferTool 一样按参数结构生成工具，只是说明和参数说明取自 prompts/tools/<name>。
// data 给 .tmpl 说明填空（.md 传 nil）。参数结构里每个字段都要有说明、说明里的每个参数都要有字段，对不上返回错误。
func inferTool[T, D any](name string, data any, fn utils.InvokeFunc[T, D]) (tool.InvokableTool, error) {
	text := prompts.Tool(name, data)
	fields := map[string]reflect.Type{}
	if err := collectFields(reflect.TypeOf((*T)(nil)).Elem(), fields); err != nil {
		return nil, fmt.Errorf("工具 %s 的参数结构：%w", name, err)
	}
	for field := range fields {
		if _, ok := text.Params[field]; !ok {
			return nil, fmt.Errorf("工具说明 prompts/tools/%s 里缺少参数 %s 的说明", name, field)
		}
	}
	for _, param := range text.Order {
		if _, ok := fields[param]; !ok {
			return nil, fmt.Errorf("工具说明 prompts/tools/%s 里的参数 %s 在代码里没有", name, param)
		}
	}
	// jsonschema 生成每个字段的格式后回调这里。数组的元素、map 的值也会带着字段名回调一次，
	// 用类型区分开：只给字段本身写说明。
	describe := func(jsonName string, t reflect.Type, _ reflect.StructTag, schema *jsonschema.Schema) {
		if ft, ok := fields[jsonName]; ok && ft == t {
			schema.Description = text.Params[jsonName]
		}
	}
	return utils.InferTool(name, text.Desc, fn, utils.WithSchemaModifier(describe))
}

// collectFields 列出参数结构里的全部字段（按 json 名，包括数组、map 里嵌套结构的字段）和它们的类型。
// 同一个工具里字段名不能重复，否则说明文件里分不清是哪个。
func collectFields(t reflect.Type, out map[string]reflect.Type) error {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		if !f.IsExported() {
			continue
		}
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "-" {
			continue
		}
		if name == "" {
			if f.Anonymous {
				if err := collectFields(f.Type, out); err != nil {
					return err
				}
				continue
			}
			name = f.Name
		}
		if _, dup := out[name]; dup {
			return fmt.Errorf("字段名 %s 出现了两次", name)
		}
		out[name] = f.Type
		if err := collectFields(f.Type, out); err != nil {
			return err
		}
	}
	return nil
}

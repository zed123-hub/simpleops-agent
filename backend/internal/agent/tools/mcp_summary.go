package tools

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// 本文件给 MCP 工具的结果写一行摘要。摘要会出现在来源列表、程序列出的阶段性答复里，也随结果交给模型。
//
// 以前直接把结果压成一行截断，像 kubernetes-mcp-server 的 pods_get 返回的整份 Pod YAML，
// 压成一行就是“apiVersion: v1 kind: Pod metadata: annotations: …”，人看不出任何要点。
// 现在先认几种常见的结构，挑出要点：
//
//   - Kubernetes 对象（有 kind 和 metadata）：类型、命名空间/名字，再加状态要点（Pod 的阶段、每个容器是否就绪、
//     重启次数和原因；Deployment 等的副本数；不正常的 condition）。
//   - Kubernetes 列表（有 items）：多少个、各种状态各几个。
//   - JSON 数组：多少条、第一条是什么。
//   - 多行文字（表格、日志等）：共几行、开头一两行。
//
// 都认不出时照旧压成一行。摘要只是方便一眼看懂，完整内容仍然在证据详情和交给模型的结果里。

const (
	// mcpSummaryRunes 是摘要最多多少字。
	mcpSummaryRunes = 300
	// mcpSummaryParseLimit 是尝试按 YAML/JSON 解析的结果最多多少字节，太大的不解析（直接按多行文字写摘要），省内存和时间。
	mcpSummaryParseLimit = 256 * 1024
)

// mcpSummary 给 MCP 工具返回的文字写一行摘要。
func mcpSummary(text string) string {
	text = strings.TrimSpace(text)
	if len(text) <= mcpSummaryParseLimit {
		if s := structuredSummary(text); s != "" {
			return truncate(s, mcpSummaryRunes)
		}
	}
	lines := nonEmptyLines(text)
	if len(lines) > 3 {
		head := oneLine(lines[0])
		if len([]rune(head)) < 80 && len(lines) > 1 {
			head += " ｜ " + oneLine(lines[1])
		}
		return truncate(fmt.Sprintf("共 %d 行：%s", len(lines), truncate(head, 200)), mcpSummaryRunes)
	}
	return truncate(oneLine(text), mcpSummaryRunes)
}

// structuredSummary 认 Kubernetes 对象、Kubernetes 列表和 JSON 数组，认不出返回空。
func structuredSummary(text string) string {
	if text == "" || !(strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") || strings.Contains(text, "kind:")) {
		return ""
	}
	var doc any
	if strings.HasPrefix(text, "{") || strings.HasPrefix(text, "[") {
		if json.Unmarshal([]byte(text), &doc) != nil {
			return ""
		}
	} else if yaml.Unmarshal([]byte(text), &doc) != nil {
		return ""
	}
	switch v := doc.(type) {
	case map[string]any:
		if items, ok := v["items"].([]any); ok && looksLikeObjects(items) {
			return k8sListSummary(v, items)
		}
		if isK8sObject(v) {
			return k8sObjectSummary(v)
		}
	case []any:
		if len(v) == 0 {
			return "返回 0 条"
		}
		if looksLikeObjects(v) {
			return k8sListSummary(nil, v)
		}
		first, _ := json.Marshal(v[0])
		return fmt.Sprintf("返回 %d 条，第一条：%s", len(v), truncate(string(first), 200))
	}
	return ""
}

// isK8sObject 判断是不是一个 Kubernetes 对象：有字符串 kind 和 metadata.name。
func isK8sObject(m map[string]any) bool {
	kind, _ := m["kind"].(string)
	return kind != "" && k8sStr(m, "metadata", "name") != ""
}

// looksLikeObjects 判断数组里是不是 Kubernetes 对象（看第一个）。
func looksLikeObjects(items []any) bool {
	if len(items) == 0 {
		return false
	}
	first, ok := items[0].(map[string]any)
	return ok && k8sStr(first, "metadata", "name") != ""
}

// k8sObjectSummary 写一个 Kubernetes 对象的要点，例如“Pod shop/storefront-7d9：Running，容器 app 就绪、重启 2 次（上次 OOMKilled）”。
func k8sObjectSummary(obj map[string]any) string {
	kind, _ := obj["kind"].(string)
	name := k8sStr(obj, "metadata", "name")
	if ns := k8sStr(obj, "metadata", "namespace"); ns != "" {
		name = ns + "/" + name
	}
	var parts []string
	status, _ := obj["status"].(map[string]any)
	switch kind {
	case "Pod":
		if phase, _ := status["phase"].(string); phase != "" {
			parts = append(parts, phase)
		}
		if node := k8sStr(obj, "spec", "nodeName"); node != "" {
			parts = append(parts, "节点 "+node)
		}
		for _, c := range k8sList(status, "containerStatuses") {
			parts = append(parts, containerSummary(c))
		}
	case "Deployment", "StatefulSet", "ReplicaSet":
		parts = append(parts, fmt.Sprintf("副本 期望 %v、就绪 %v、可用 %v", k8sNum(obj["spec"], "replicas"), k8sNum(status, "readyReplicas"), k8sNum(status, "availableReplicas")))
	case "DaemonSet":
		parts = append(parts, fmt.Sprintf("期望 %v、就绪 %v", k8sNum(status, "desiredNumberScheduled"), k8sNum(status, "numberReady")))
	}
	if bad := badConditions(status, kind); bad != "" {
		parts = append(parts, bad)
	}
	if len(parts) == 0 {
		return kind + " " + name
	}
	return kind + " " + name + "：" + strings.Join(parts, "，")
}

// containerSummary 写一个容器的状态：就绪与否、重启次数、正在等待或上次退出的原因。
func containerSummary(c map[string]any) string {
	name, _ := c["name"].(string)
	s := "容器 " + name
	if ready, _ := c["ready"].(bool); ready {
		s += " 就绪"
	} else {
		s += " 未就绪"
	}
	if n := k8sNum(c, "restartCount"); fmt.Sprint(n) != "0" {
		s += fmt.Sprintf("、重启 %v 次", n)
	}
	if reason := k8sStr(c, "state", "waiting", "reason"); reason != "" {
		s += "、等待中（" + reason + "）"
	}
	if reason := k8sStr(c, "state", "terminated", "reason"); reason != "" {
		s += "、已退出（" + reason + "）"
	}
	if reason := k8sStr(c, "lastState", "terminated", "reason"); reason != "" {
		s += "（上次退出 " + reason + "）"
	}
	return s
}

// badConditions 列出不正常的 condition：Ready、Available 这类该是 True 的却不是，
// 节点的 MemoryPressure、DiskPressure 这类该是 False 的却是 True。
func badConditions(status map[string]any, kind string) string {
	var bad []string
	for _, c := range k8sList(status, "conditions") {
		typ, _ := c["type"].(string)
		value, _ := c["status"].(string)
		if typ == "" || value == "" {
			continue
		}
		pressure := strings.HasSuffix(typ, "Pressure") || typ == "NetworkUnavailable" || typ == "ReplicaFailure"
		if (pressure && value == "True") || (!pressure && value != "True") {
			item := typ + "=" + value
			if reason, _ := c["reason"].(string); reason != "" {
				item += "（" + reason + "）"
			}
			bad = append(bad, item)
		}
	}
	if len(bad) == 0 {
		if kind == "Node" && len(k8sList(status, "conditions")) > 0 {
			return "状态正常"
		}
		return ""
	}
	return "不正常：" + strings.Join(bad, "、")
}

// k8sListSummary 写一组 Kubernetes 对象的要点：共几个、各种状态各几个（Pod 按阶段，其余按类型）。
func k8sListSummary(doc map[string]any, items []any) string {
	counts := map[string]int{}
	kind := ""
	for _, it := range items {
		obj, _ := it.(map[string]any)
		if k, _ := obj["kind"].(string); k != "" && kind == "" {
			kind = k
		}
		if phase := k8sStr(obj, "status", "phase"); phase != "" {
			counts[phase]++
		}
	}
	if kind == "" && doc != nil {
		kind = strings.TrimSuffix(fmt.Sprint(doc["kind"]), "List")
	}
	s := fmt.Sprintf("共 %d 个", len(items))
	if kind != "" && kind != "<nil>" {
		s += " " + kind
	}
	if len(counts) > 0 {
		keys := make([]string, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		var parts []string
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s %d", k, counts[k]))
		}
		s += "：" + strings.Join(parts, "、")
	}
	return s
}

// k8sStr 按路径取字符串字段，取不到返回空。
func k8sStr(m any, path ...string) string {
	for _, key := range path {
		mm, ok := m.(map[string]any)
		if !ok {
			return ""
		}
		m = mm[key]
	}
	s, _ := m.(string)
	return s
}

// k8sNum 取数字字段（JSON 解析出来是 float64，YAML 是 int），没有时返回 0。
func k8sNum(m any, key string) any {
	mm, ok := m.(map[string]any)
	if !ok {
		return 0
	}
	switch v := mm[key].(type) {
	case float64:
		return int64(v)
	case int, int64:
		return v
	}
	return 0
}

// k8sList 取对象数组字段。
func k8sList(m map[string]any, key string) []map[string]any {
	var out []map[string]any
	items, _ := m[key].([]any)
	for _, it := range items {
		if obj, ok := it.(map[string]any); ok {
			out = append(out, obj)
		}
	}
	return out
}

// nonEmptyLines 返回去掉空行后的各行。
func nonEmptyLines(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		if strings.TrimSpace(line) != "" {
			out = append(out, line)
		}
	}
	return out
}

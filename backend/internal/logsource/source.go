// Package logsource 是“查日志”的统一适配接口。
//
// Agent 只看到一个查日志的工具（agent/tools/query_logs.go）：按时间段、标签或字段、关键字、级别查，
// 也可以直接写日志系统自己的查询语句。每种日志系统实现一个 Source（适配器），负责：
//
//   - 把统一的查询条件翻译成自己的查询语言（Loki 是 LogQL）；
//   - 调用只读的查询接口，把结果整理成统一的 Line / Series；
//   - 查不到时列出有哪些标签和值，帮模型改筛选条件。
//
// 打码、相似行归并、限制行数这些防护放在调用方（工具层）统一做，适配器不用各写一遍。
//
// 目前只有 Loki（loki.go）。以后加 CloudWatch Logs、Elasticsearch / OpenSearch、阿里云 SLS 时，
// 新增一个适配器文件并在 factories 里登记，再把类型加进 inventory.LogSourceTypes 即可。
// 还没有适配器的日志系统，可以先由项目方提供 MCP 服务接入。
package logsource

import (
	"context"
	"fmt"
	"sort"
	"time"
)

// Query 是一次日志查询，和具体的日志系统无关。
type Query struct {
	// Labels 按标签（或字段）精确筛选，例如 {"host": "web-01"}。主机的日志标签登记在资源清单的 log_labels。
	Labels map[string]string
	// Contains 是日志行里必须都出现的关键字（不区分大小写）。
	Contains []string
	// Level 只看某个级别以上的行：error（错误）、warn（警告和错误），空表示不限。
	Level string
	// Native 是日志系统自己的查询语句（Loki 是 LogQL）。填了就忽略 Labels、Contains、Level、Count。
	Native string
	// Count 为 true 时按时间统计行数（每个时间间隔多少行），而不是取日志行。
	Count bool
	// Start、End 是时间段；Limit 是最多取多少行（取最新的）；Step 是统计的时间间隔。
	Start, End time.Time
	Limit      int
	Step       time.Duration
}

// Line 是一行日志。
type Line struct {
	Time   time.Time
	Labels map[string]string // 这行所在日志流的标签（或文档的关键字段）
	Text   string
}

// Sample 是统计结果的一个数据点。
type Sample struct {
	Time  time.Time
	Value float64
}

// Series 是统计结果的一条序列。
type Series struct {
	Labels  map[string]string
	Samples []Sample
}

// Result 是一次查询的结果。
type Result struct {
	// Executed 是实际执行的原生查询语句，写进来源，人可以拿去日志系统里核对。出错时也会填。
	Executed string
	// IsLines 为 true 表示结果是日志行（Lines），否则是统计序列（Series）。
	IsLines bool
	Lines   []Line
	Series  []Series
}

// Hints 是查不到日志时给模型的提示：这段时间有哪些标签名，以及查询里用到的标签有哪些值。
type Hints struct {
	Names  []string
	Values map[string][]string
}

// Source 是一种日志系统的适配器。
type Source interface {
	// Dialect 是原生查询语言的名字（例如 LogQL），写进工具说明和提示词。
	Dialect() string
	// Search 执行查询。Result.Executed 在出错时也会填上（翻译失败时为空）。
	Search(ctx context.Context, q Query) (Result, error)
	// Hints 列出时间段内的标签名，以及 names 里每个标签的值。
	Hints(ctx context.Context, start, end time.Time, names []string) (Hints, error)
	// ExploreType 是 Grafana 里对应的数据源类型（loki），用来生成“在 Grafana 中打开”的链接；没有就返回空。
	ExploreType() string
}

// Config 是创建适配器需要的连接信息。凭据由调用方从引用里读出来再传进来，适配器不保存引用。
type Config struct {
	Type        string // 中间件类型，例如 loki
	URL         string
	TenantID    string // 多租户时的租户名（Loki 的 X-Scope-OrgID）
	Username    string
	Password    string
	BearerToken string
	Timeout     time.Duration
}

// factory 根据连接信息创建一个适配器。
type factory func(Config) (Source, error)

// factories 是已经实现的适配器，按中间件类型登记。
var factories = map[string]struct {
	name    string // 给人看的名字
	dialect string
	create  factory
}{
	"loki": {name: "Loki", dialect: "LogQL", create: newLoki},
}

// New 按中间件类型创建适配器。
func New(cfg Config) (Source, error) {
	f, ok := factories[cfg.Type]
	if !ok {
		return nil, fmt.Errorf("还不支持直接查询 %s 类型的日志（目前支持 %v），可以先让项目方提供 MCP 接入", cfg.Type, Types())
	}
	return f.create(cfg)
}

// Types 返回已经实现适配器的类型（排序后）。
func Types() []string {
	types := make([]string, 0, len(factories))
	for t := range factories {
		types = append(types, t)
	}
	sort.Strings(types)
	return types
}

// Describe 返回某种类型给人看的名字和原生查询语言，例如 ("Loki", "LogQL")；不支持的类型返回空。
func Describe(kind string) (name, dialect string) {
	f, ok := factories[kind]
	if !ok {
		return "", ""
	}
	return f.name, f.dialect
}

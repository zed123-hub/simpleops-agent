package vendordocs

import (
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// 来源目录：每种软件的官方资料从哪里取。
//
// 原则：优先读结构化的官方来源（GitHub Releases、CHANGELOG、按版本的发布说明页、
// 漏洞库接口），能直接按地址读就不搜索。所以每个来源都是“写死的地址模板”，对外请求里只有产品（来自目录）
// 和版本号（校验过），不会带上问题原文、主机名、IP 这类内部信息。
//
// 出站白名单就是目录里出现的主机：内置来源的主机 + 管理员加的来源的主机 + 漏洞库接口（api.osv.dev）。
// 不在名单上的主机（包括跳转过去的）一律不连。

// Source 是一种软件的官方资料来源。
type Source struct {
	ID      string   `json:"id"`                // 目录里的编号，Agent 调用工具时用它，例如 nginx
	Name    string   `json:"name"`              // 显示名，例如 NGINX
	Aliases []string `json:"aliases,omitempty"` // 别名（进程名、资源登记里的类型），帮 Agent 认出是哪个产品

	// GitHub 是 GitHub 上的仓库（owner/repo），从它的 Releases 取各版本的发布说明。
	GitHub string `json:"github,omitempty"`
	// TagFormat 是版本号对应的 Git 标签格式，默认 v{version}；例如 nginx 是 release-{version}，redis 是 {version}。
	// 中途改过格式的项目用 | 隔开几种，按顺序认（例如 Moby 从 29 版起是 docker-v{version}，之前是 v{version}）。
	TagFormat string `json:"tag_format,omitempty"`
	// Changelog 是一个文件里写着所有版本变更的地址（CHANGES、CHANGELOG.md），可以用 {major}、{minor}
	// （例如 Kubernetes 每个小版本一个文件）。Heading 是版本标题行的正则，必须有命名分组 v；不填按 Markdown 标题认。
	Changelog string `json:"changelog,omitempty"`
	Heading   string `json:"heading,omitempty"`
	// PreferChangelog 为 true 时先用 Changelog（GitHub Releases 里内容不全的项目）。
	PreferChangelog bool `json:"prefer_changelog,omitempty"`
	// NotesPage 是“一个版本一页”的发布说明地址模板，例如 https://www.postgresql.org/docs/release/{version}/。
	NotesPage string `json:"notes_page,omitempty"`
	// OSV 是在漏洞库 OSV.dev 里查这个软件用的包名（可以有几个，结果合并去重）。
	OSV []OSVPackage `json:"osv,omitempty"`
	// SecurityPage 是官方安全公告页（给人看的链接）。漏洞库没查到记录时让人到这里核对。
	SecurityPage string `json:"security_page,omitempty"`
	Homepage     string `json:"homepage,omitempty"`

	Custom bool `json:"custom,omitempty"` // 管理员在设定页加的
}

// OSVPackage 是 OSV.dev 里的一个包。Ecosystem 为 GIT 时 Name 是仓库地址、版本按 Version 模板换成 Git 标签。
type OSVPackage struct {
	Ecosystem string `json:"ecosystem"`
	Name      string `json:"name"`
	Version   string `json:"version,omitempty"` // 版本模板，默认 {version}
}

// 常用的标题格式。
const (
	headingMarkdown = `^#{1,4}\s*\[?v?(?P<v>\d+\.\d+[0-9A-Za-z.+-]*)`
)

// builtinSources 是内置的来源目录（2026-12 核对过地址格式）。管理员可以在设定页停用某个来源，或者加自己的来源。
var builtinSources = []Source{
	{
		ID: "nginx", Name: "NGINX", Aliases: []string{"nginx"},
		GitHub: "nginx/nginx", TagFormat: "release-{version}",
		Changelog: "https://nginx.org/en/CHANGES", Heading: `^Changes with nginx (?P<v>\S+)`, PreferChangelog: true,
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/nginx/nginx", Version: "release-{version}"}},
		SecurityPage: "https://nginx.org/en/security_advisories.html", Homepage: "https://nginx.org/",
	},
	{
		ID: "redis", Name: "Redis", Aliases: []string{"redis", "redis-server"},
		GitHub: "redis/redis", TagFormat: "{version}",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/redis/redis"}},
		SecurityPage: "https://github.com/redis/redis/security/advisories", Homepage: "https://redis.io/",
	},
	{
		ID: "postgresql", Name: "PostgreSQL", Aliases: []string{"postgres", "postgresql", "pg"},
		NotesPage:    "https://www.postgresql.org/docs/release/{version}/",
		SecurityPage: "https://www.postgresql.org/support/security/", Homepage: "https://www.postgresql.org/",
	},
	{
		ID: "mysql", Name: "MySQL", Aliases: []string{"mysql", "mysqld"},
		NotesPage:    "https://dev.mysql.com/doc/relnotes/mysql/{major}.{minor}/en/news-{major}-{minor}-{patch}.html",
		SecurityPage: "https://www.oracle.com/security-alerts/", Homepage: "https://dev.mysql.com/",
	},
	{
		ID: "kafka", Name: "Apache Kafka", Aliases: []string{"kafka"},
		NotesPage:    "https://archive.apache.org/dist/kafka/{version}/RELEASE_NOTES.html",
		SecurityPage: "https://kafka.apache.org/cve-list", Homepage: "https://kafka.apache.org/",
	},
	{
		ID: "prometheus", Name: "Prometheus", Aliases: []string{"prometheus"},
		GitHub:       "prometheus/prometheus",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/prometheus/prometheus", Version: "v{version}"}},
		SecurityPage: "https://prometheus.io/docs/operating/security/", Homepage: "https://prometheus.io/",
	},
	{
		ID: "alertmanager", Name: "Alertmanager", Aliases: []string{"alertmanager"},
		GitHub:       "prometheus/alertmanager",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/prometheus/alertmanager", Version: "v{version}"}},
		SecurityPage: "https://prometheus.io/docs/operating/security/", Homepage: "https://prometheus.io/",
	},
	{
		ID: "node_exporter", Name: "Node Exporter", Aliases: []string{"node_exporter", "node-exporter"},
		GitHub:       "prometheus/node_exporter",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/prometheus/node_exporter", Version: "v{version}"}},
		SecurityPage: "https://prometheus.io/docs/operating/security/", Homepage: "https://prometheus.io/",
	},
	{
		ID: "grafana", Name: "Grafana", Aliases: []string{"grafana", "grafana-server"},
		GitHub:       "grafana/grafana",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/grafana/grafana", Version: "v{version}"}},
		SecurityPage: "https://grafana.com/security/security-advisories/", Homepage: "https://grafana.com/",
	},
	{
		ID: "loki", Name: "Grafana Loki", Aliases: []string{"loki"},
		GitHub:       "grafana/loki",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/grafana/loki", Version: "v{version}"}},
		SecurityPage: "https://grafana.com/security/security-advisories/", Homepage: "https://grafana.com/oss/loki/",
	},
	{
		ID: "kubernetes", Name: "Kubernetes", Aliases: []string{"kubernetes", "k8s", "kubelet", "kube-apiserver"},
		GitHub:    "kubernetes/kubernetes",
		Changelog: "https://raw.githubusercontent.com/kubernetes/kubernetes/master/CHANGELOG/CHANGELOG-{major}.{minor}.md",
		Heading:   `^# v(?P<v>\d+\.\d+\.\d+\S*)`, PreferChangelog: true,
		OSV: []OSVPackage{
			{Ecosystem: "GIT", Name: "https://github.com/kubernetes/kubernetes", Version: "v{version}"},
			{Ecosystem: "Go", Name: "k8s.io/kubernetes", Version: "v{version}"},
		},
		SecurityPage: "https://kubernetes.io/docs/reference/issues-security/official-cve-feed/", Homepage: "https://kubernetes.io/",
	},
	{
		ID: "k3s", Name: "K3s", Aliases: []string{"k3s"},
		GitHub:       "k3s-io/k3s",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/k3s-io/k3s", Version: "v{version}"}},
		SecurityPage: "https://github.com/k3s-io/k3s/security/advisories", Homepage: "https://k3s.io/",
	},
	{
		ID: "etcd", Name: "etcd", Aliases: []string{"etcd"},
		GitHub:       "etcd-io/etcd",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/etcd-io/etcd", Version: "v{version}"}},
		SecurityPage: "https://github.com/etcd-io/etcd/security/advisories", Homepage: "https://etcd.io/",
	},
	{
		ID: "containerd", Name: "containerd", Aliases: []string{"containerd"},
		GitHub:       "containerd/containerd",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/containerd/containerd", Version: "v{version}"}},
		SecurityPage: "https://github.com/containerd/containerd/security/advisories", Homepage: "https://containerd.io/",
	},
	{
		ID: "docker", Name: "Docker Engine (Moby)", Aliases: []string{"docker", "dockerd", "moby"},
		// 29 版起标签是 docker-v29.x.y（仓库拆了模块），之前是 v28.x.y
		GitHub: "moby/moby", TagFormat: "docker-v{version}|v{version}",
		OSV: []OSVPackage{
			{Ecosystem: "GIT", Name: "https://github.com/moby/moby", Version: "docker-v{version}"},
			{Ecosystem: "GIT", Name: "https://github.com/moby/moby", Version: "v{version}"},
		},
		SecurityPage: "https://github.com/moby/moby/security/advisories", Homepage: "https://docs.docker.com/engine/release-notes/",
	},
	{
		ID: "rabbitmq", Name: "RabbitMQ", Aliases: []string{"rabbitmq", "rabbitmq-server"},
		GitHub:       "rabbitmq/rabbitmq-server",
		OSV:          []OSVPackage{{Ecosystem: "GIT", Name: "https://github.com/rabbitmq/rabbitmq-server", Version: "v{version}"}},
		SecurityPage: "https://github.com/rabbitmq/rabbitmq-server/security/advisories", Homepage: "https://www.rabbitmq.com/",
	},
	{
		ID: "haproxy", Name: "HAProxy", Aliases: []string{"haproxy"},
		Changelog:    "https://www.haproxy.org/download/{major}.{minor}/src/CHANGELOG",
		Heading:      `^\d{4}/\d{2}/\d{2}\s*:\s*(?P<v>\d\S*)`,
		SecurityPage: "https://www.haproxy.org/", Homepage: "https://www.haproxy.org/",
	},
}

// 对外接口的主机（不随目录变化）。
const (
	defaultGitHubAPI = "https://api.github.com"
	defaultOSVAPI    = "https://api.osv.dev"
)

var (
	idRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,39}$`)
	githubRe = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}/[A-Za-z0-9_.-]{1,100}$`)
	tagRe    = regexp.MustCompile(`^[A-Za-z0-9_.+/-]{0,40}\{version\}[A-Za-z0-9_.+-]{0,40}$`)
)

// Validate 检查一个来源（管理员加的来源保存前、内置来源在测试里）：
// 编号、显示名必填；至少有一种发布说明来源；地址只能是 https，模板里只允许 {version}{major}{minor}{patch}。
func (s *Source) Validate() error {
	s.ID = strings.ToLower(strings.TrimSpace(s.ID))
	s.Name = strings.TrimSpace(s.Name)
	if !idRe.MatchString(s.ID) {
		return fmt.Errorf("来源编号 %q 不对：小写字母、数字、下划线、点、横线，最长 40 个字符", s.ID)
	}
	if s.Name == "" || len([]rune(s.Name)) > 60 {
		return fmt.Errorf("来源 %s 的名称要填（最长 60 个字）", s.ID)
	}
	if s.GitHub == "" && s.Changelog == "" && s.NotesPage == "" {
		return fmt.Errorf("来源 %s 至少要有 GitHub 仓库、变更记录文件、按版本的发布说明页中的一种", s.ID)
	}
	if s.GitHub != "" && !githubRe.MatchString(s.GitHub) {
		return fmt.Errorf("来源 %s 的 GitHub 仓库要写成 owner/repo", s.ID)
	}
	if s.TagFormat != "" {
		for _, f := range strings.Split(s.TagFormat, "|") {
			if !tagRe.MatchString(f) {
				return fmt.Errorf("来源 %s 的标签格式要包含 {version}，例如 v{version}（几种格式用 | 隔开）", s.ID)
			}
		}
	}
	for label, u := range map[string]string{"变更记录文件": s.Changelog, "发布说明页": s.NotesPage, "安全公告页": s.SecurityPage, "主页": s.Homepage} {
		if u == "" {
			continue
		}
		if err := checkTemplateURL(u); err != nil {
			return fmt.Errorf("来源 %s 的%s：%v", s.ID, label, err)
		}
	}
	if s.Heading != "" {
		re, err := regexp.Compile(s.Heading)
		if err != nil || re.SubexpIndex("v") < 0 {
			return fmt.Errorf("来源 %s 的标题格式要是正则，并用 (?P<v>…) 标出版本号", s.ID)
		}
	}
	for i, p := range s.OSV {
		p.Ecosystem, p.Name = strings.TrimSpace(p.Ecosystem), strings.TrimSpace(p.Name)
		if p.Ecosystem == "" || p.Name == "" || len(p.Name) > 200 {
			return fmt.Errorf("来源 %s 的漏洞库包名不完整", s.ID)
		}
		if p.Version != "" && !strings.Contains(p.Version, "{version}") {
			return fmt.Errorf("来源 %s 的漏洞库版本格式要包含 {version}", s.ID)
		}
		s.OSV[i] = p
	}
	if len(s.Aliases) > 10 {
		return fmt.Errorf("来源 %s 的别名最多 10 个", s.ID)
	}
	return nil
}

// checkTemplateURL 检查地址模板：https、有主机、没有账号，大括号只用来放版本号。
func checkTemplateURL(raw string) error {
	probe := expand(raw, "1.2.3")
	if strings.ContainsAny(probe, "{}") {
		return fmt.Errorf("地址里只能用 {version}、{major}、{minor}、{patch}")
	}
	u, err := url.Parse(probe)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("地址要以 https:// 开头")
	}
	if u.User != nil {
		return fmt.Errorf("地址里不能带账号或密码")
	}
	return nil
}

// hosts 返回一个来源会连的主机（出站白名单用）。
func (s Source) hosts(githubAPI string) []string {
	var out []string
	add := func(raw string) {
		if raw == "" {
			return
		}
		if u, err := url.Parse(expand(raw, "1.2.3")); err == nil && u.Host != "" {
			out = append(out, strings.ToLower(u.Host))
		}
	}
	if s.GitHub != "" {
		add(githubAPI)
	}
	add(s.Changelog)
	add(s.NotesPage)
	return out
}

// tagFormats 返回标签格式（可能有几种，见 TagFormat），没写时是 v{version}。
func (s Source) tagFormats() []string {
	if s.TagFormat == "" {
		return []string{"v{version}"}
	}
	return strings.Split(s.TagFormat, "|")
}

// versionFromTag 从 Git 标签里取出版本号（按标签格式去掉前后缀），取不出时 ok 为 false。
func (s Source) versionFromTag(tag string) (string, bool) {
	for _, f := range s.tagFormats() {
		i := strings.Index(f, "{version}")
		prefix, suffix := f[:i], f[i+len("{version}"):]
		if !strings.HasPrefix(tag, prefix) || !strings.HasSuffix(tag, suffix) || len(tag) <= len(prefix)+len(suffix) {
			continue
		}
		v := tag[len(prefix) : len(tag)-len(suffix)]
		if _, ok := parseVersion(v); ok {
			return v, true
		}
	}
	// 标签格式没写对时退一步：去掉前缀 v 再试
	if v, err := CleanVersion(tag); err == nil {
		if _, ok := parseVersion(v); ok {
			return v, true
		}
	}
	return "", false
}

// sortedIDs 返回按编号排好的来源编号（错误提示里列可选的产品）。
func sortedIDs(list []Source) []string {
	ids := make([]string, 0, len(list))
	for _, s := range list {
		ids = append(ids, s.ID)
	}
	sort.Strings(ids)
	return ids
}

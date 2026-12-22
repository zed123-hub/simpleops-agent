package productdocs

import (
	"context"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 检查仓库里随安装包发布的手册（docs/manual/zh）。手册改动后跑 go test 就能发现：
// 目录和文件对不上、页面没有标题、示例里混进了真实地址或邮箱。手册写法见 docs/manual/README.md。

// shippedManualDir 是仓库里手册的位置（相对本包目录）。
const shippedManualDir = "../../../docs/manual"

// 手册示例只许用文档专用的地址段（RFC 5737）和少数本机地址。
var allowedIPPrefixes = []string{"192.0.2.", "198.51.100.", "203.0.113."}
var allowedIPs = map[string]bool{"127.0.0.1": true, "0.0.0.0": true}

// 手册里的网址只许指向这些主机（及 example.com 的子域名）。尖括号占位符（<服务器地址>）不算主机。
var allowedURLHosts = map[string]bool{
	"example.com": true, "github.com": true, "raw.githubusercontent.com": true,
	"api.githubcopilot.com": true, "localhost": true,
	"download.postgresql.org": true, // 手册“准备数据库”一节装 PostgreSQL 官方源
	"models.dev":              true, // 手册“模型”一节：取不到厂商的模型列表时用的公开模型目录
}

var (
	ipPattern    = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b`)
	urlPattern   = regexp.MustCompile("https?://[^\\s)`\"'<>]+")
	emailPattern = regexp.MustCompile(`[A-Za-z0-9._%+-]+@([A-Za-z0-9-]+(?:\.[A-Za-z0-9-]+)+)`)
	// pageLinkPattern 匹配页面之间的相对链接 [文字](页名.md) 或 [文字](页名.md#小节)。
	pageLinkPattern = regexp.MustCompile(`\[([^\]]+)\]\(\s*(?:\./)?([^)\s:/#]+)\.md(?:#[^)\s]*)?\s*\)`)
)

func readShippedManual(t *testing.T) map[string]string {
	t.Helper()
	dir := filepath.Join(shippedManualDir, defaultLanguage)
	files, err := filepath.Glob(filepath.Join(dir, "*.md"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Skipf("仓库里没有手册（%s），跳过", dir)
	}
	pages := map[string]string{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text, err := checkText(b)
		if err != nil {
			t.Errorf("%s：%v", filepath.Base(f), err)
			continue
		}
		pages[strings.TrimSuffix(filepath.Base(f), ".md")] = text
	}
	return pages
}

// TestShippedManualIndexMatchesFiles：目录里每一项都有文件，每个文件都在目录里，页名合规、有一级标题。
func TestShippedManualIndexMatchesFiles(t *testing.T) {
	pages := readShippedManual(t)
	index, ok := pages[IndexPage]
	if !ok {
		t.Fatal("缺少目录页 index.md")
	}
	titles := map[string]string{}
	for name, content := range pages {
		titles[name], _ = outline(content)
	}
	listed := map[string]bool{}
	for _, e := range parseIndex(index) {
		listed[e.Name] = true
		if _, ok := pages[e.Name]; !ok {
			t.Errorf("目录里有 %s，但没有 %s.md", e.Name, e.Name)
		}
	}
	for name, content := range pages {
		if name == IndexPage {
			continue
		}
		if !pageNamePattern.MatchString(name) {
			t.Errorf("文件名 %s.md 不合规：只能用小写字母、数字和 -", name)
		}
		if !listed[name] {
			t.Errorf("%s.md 不在目录 index.md 里，Agent 读不到它", name)
		}
		if title, _ := outline(content); title == "" {
			t.Errorf("%s.md 没有一级标题（# 标题）", name)
		}
		if len(content) > maxPageBytes {
			t.Errorf("%s.md 超过 %d 字节，联网读取会被截断拒绝，请拆页", name, maxPageBytes)
		}
	}
	// 页面之间的链接：目标页要存在，链接文字和目标页的标题一致（改了标题要同步改链接，目录也算）。
	for name, content := range pages {
		for _, m := range pageLinkPattern.FindAllStringSubmatch(content, -1) {
			text, target := m[1], m[2]
			title, ok := titles[target]
			switch {
			case !ok:
				t.Errorf("%s.md 链接到不存在的页面 %s.md", name, target)
			case text != title:
				t.Errorf("%s.md 里链接到 %s.md 的文字是“%s”，和那一页的标题“%s”不一致", name, target, text, title)
			}
		}
	}
}

// TestShippedManualUsesExampleAddressesOnly：示例里不许出现真实 IP、真实域名和真实邮箱。
func TestShippedManualUsesExampleAddressesOnly(t *testing.T) {
	for name, content := range readShippedManual(t) {
		for _, ip := range ipPattern.FindAllString(content, -1) {
			if net.ParseIP(ip) == nil || allowedIPs[ip] || hasAnyPrefix(ip, allowedIPPrefixes) {
				continue
			}
			t.Errorf("%s.md 里有 IP %s：示例请用 192.0.2.x、198.51.100.x 或 203.0.113.x", name, ip)
		}
		for _, raw := range urlPattern.FindAllString(content, -1) {
			u, err := url.Parse(strings.TrimRight(raw, ".,;:，。；："))
			if err != nil || u.Hostname() == "" || strings.HasPrefix(u.Hostname(), "$") {
				continue // 占位符，例如 http://<服务器地址>:18800，或 Nginx 配置里的 https://$host$request_uri
			}
			host := u.Hostname()
			if ipPattern.MatchString(host) || allowedURLHosts[host] || strings.HasSuffix(host, ".example.com") {
				continue // IP 已在上面检查
			}
			t.Errorf("%s.md 里有网址 %s：示例请用 example.com，或把主机加进 allowedURLHosts", name, raw)
		}
		for _, m := range emailPattern.FindAllStringSubmatch(content, -1) {
			if domain := strings.ToLower(m[1]); domain != "example.com" && !strings.HasSuffix(domain, ".example.com") {
				t.Errorf("%s.md 里有邮箱 %s：示例请用 @example.com", name, m[0])
			}
		}
	}
}

// TestShippedManualReadsThroughLocalCopy：按安装包的方式（只读副本）能读出目录和每一页。
func TestShippedManualReadsThroughLocalCopy(t *testing.T) {
	readShippedManual(t) // 没有手册时跳过
	d := mustNew(t, Config{LocalDir: shippedManualDir, Offline: true, Version: "v0.0.0"})
	if !d.Available() {
		t.Fatal("有 index.md 时工具应该可用")
	}
	ctx := context.Background()
	index, err := d.Index(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(index.Entries) == 0 {
		t.Fatal("目录是空的")
	}
	for _, e := range index.Entries {
		p, _, err := d.Page(ctx, e.Name)
		if err != nil {
			t.Errorf("读 %s 失败：%v", e.Name, err)
			continue
		}
		if p.Source != SourceLocal || p.Title == "" {
			t.Errorf("%s：来源 %q、标题 %q", e.Name, p.Source, p.Title)
		}
	}
}

func hasAnyPrefix(s string, prefixes []string) bool {
	for _, p := range prefixes {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}

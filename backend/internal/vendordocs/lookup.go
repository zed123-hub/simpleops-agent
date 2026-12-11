package vendordocs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"
)

// 一次查询：发布说明（某个版本之后到目标版本之间的变更）、已知漏洞（某个版本受哪些漏洞影响）、最近的版本列表。

// Kind 是查询的种类。
type Kind string

const (
	KindReleases Kind = "releases" // 发布说明：from 之后（不含）到 to（含）之间每个版本的变更
	KindSecurity Kind = "security" // 已知漏洞：影响 from 这个版本的漏洞（OSV.dev）
	KindVersions Kind = "versions" // 最近的版本列表（看最新版本是多少）
)

// 预算：交给模型的发布说明总字数和每个版本的字数，超过时截断并说明还有多少没列。
const (
	maxNotesRunes      = 14000
	maxPerReleaseRunes = 4000
	maxVulns           = 30
	maxGitHubPages     = 3
	maxChangelogFiles  = 6
)

// Request 是一次查询的参数。只有 Product（来源目录里的编号）和版本号会用来拼对外的地址；Keyword 只在本地筛选。
type Request struct {
	Product     string `json:"product"`
	Kind        Kind   `json:"kind"`
	FromVersion string `json:"from_version"`
	ToVersion   string `json:"to_version"`
	Keyword     string `json:"keyword"`
}

// Release 是一个版本的发布说明。
type Release struct {
	Version string `json:"version"`
	Title   string `json:"title,omitempty"`
	Date    string `json:"date,omitempty"`
	URL     string `json:"url,omitempty"`
	Notes   string `json:"notes,omitempty"`
	Pre     bool   `json:"prerelease,omitempty"`
}

// Vuln 是一条已知漏洞。
type Vuln struct {
	ID        string   `json:"id"`
	Aliases   []string `json:"aliases,omitempty"` // CVE 编号等
	Summary   string   `json:"summary"`
	Severity  string   `json:"severity,omitempty"`
	Fixed     []string `json:"fixed,omitempty"` // 修复的版本（取得到时）
	Published string   `json:"published,omitempty"`
	URL       string   `json:"url"`
}

// Fetched 是这次查询读过的一个地址（来源面板里列出来，人能自己点开核对）。
type Fetched struct {
	URL       string    `json:"url"`
	Cached    bool      `json:"cached"`
	FetchedAt time.Time `json:"fetched_at"`
}

// Result 是一次查询的结果。
type Result struct {
	Product      string    `json:"product"`
	ProductName  string    `json:"product_name"`
	Kind         Kind      `json:"kind"`
	From         string    `json:"from,omitempty"`
	To           string    `json:"to,omitempty"`
	Latest       string    `json:"latest,omitempty"` // 已知的最新正式版
	SourceType   string    `json:"source_type"`      // 用了哪种来源：GitHub Releases / 变更记录文件 / 发布说明页 / OSV.dev
	Releases     []Release `json:"releases,omitempty"`
	Omitted      int       `json:"omitted,omitempty"` // 范围内没列出来的版本数（太多或没匹配关键字）
	Vulns        []Vuln    `json:"vulns,omitempty"`
	Notes        []string  `json:"notes,omitempty"` // 给模型和人的说明（例如“漏洞库没有记录不代表没有漏洞”）
	Link         string    `json:"link,omitempty"`  // 最主要的原文链接
	SecurityPage string    `json:"security_page,omitempty"`
	Fetched      []Fetched `json:"fetched"`
}

// ErrUnknownProduct 表示来源目录里没有这个产品（或者被停用了）。
var ErrUnknownProduct = errors.New("来源目录里没有这个产品")

// lookup 按种类查。src 是已经确认启用的来源。
func (s *Service) lookup(ctx context.Context, src Source, req Request) (*Result, error) {
	from, err := CleanVersion(req.FromVersion)
	if err != nil {
		return nil, err
	}
	to, err := CleanVersion(req.ToVersion)
	if err != nil {
		return nil, err
	}
	res := &Result{Product: src.ID, ProductName: src.Name, Kind: req.Kind, From: from, To: to, SecurityPage: src.SecurityPage, Fetched: []Fetched{}}
	f := s.fetcher()
	switch req.Kind {
	case KindSecurity:
		if from == "" {
			from, res.From = to, to
		}
		if from == "" {
			return nil, errors.New("查漏洞要给出版本号（from_version，先查清环境里实际跑的版本）")
		}
		err = s.security(ctx, f, src, from, res)
	case KindVersions:
		err = s.versions(ctx, f, src, res)
	default:
		res.Kind = KindReleases
		err = s.releases(ctx, f, src, from, to, strings.TrimSpace(req.Keyword), res)
	}
	return res, err
}

// note 记一条说明。
func (r *Result) note(format string, args ...any) {
	r.Notes = append(r.Notes, fmt.Sprintf(format, args...))
}

func (r *Result) saw(resp *response) {
	r.Fetched = append(r.Fetched, Fetched{URL: resp.URL, Cached: resp.Cached, FetchedAt: resp.Fetched})
}

// ---------- 发布说明 ----------

// releases 取 from 之后到 to 之间的发布说明。to 为空时取最新正式版；from 为空时只取 to 这一个版本。
func (s *Service) releases(ctx context.Context, f *fetcher, src Source, from, to, keyword string, res *Result) error {
	var all []Release
	var errs []string
	tryGitHub := func() {
		if src.GitHub == "" || len(all) > 0 {
			return
		}
		list, err := s.githubReleases(ctx, f, src, from, res)
		if err != nil {
			errs = append(errs, err.Error())
			return
		}
		if len(list) > 0 {
			all, res.SourceType, res.Link = list, "GitHub Releases", "https://github.com/"+src.GitHub+"/releases"
		}
	}
	tryChangelog := func() {
		if src.Changelog == "" || len(all) > 0 {
			return
		}
		target := to
		if target == "" && strings.Contains(src.Changelog, "{minor}") {
			// 一个小版本一个文件，又没给目标版本：先从 GitHub 取最新版本号
			if latest, err := s.latestFromGitHub(ctx, f, src, res); err == nil {
				target = latest
			}
		}
		list, link, err := s.changelogReleases(ctx, f, src, from, target, res)
		if err != nil {
			errs = append(errs, err.Error())
			return
		}
		if len(list) > 0 {
			all, res.SourceType, res.Link = list, "变更记录文件", link
		}
	}
	if src.PreferChangelog {
		tryChangelog()
		tryGitHub()
	} else {
		tryGitHub()
		tryChangelog()
	}
	if len(all) == 0 && src.NotesPage != "" {
		return s.notesPage(ctx, f, src, from, to, keyword, res)
	}
	if len(all) == 0 {
		if len(errs) > 0 {
			return errors.New(strings.Join(errs, "；"))
		}
		return fmt.Errorf("没有从 %s 的官方来源取到版本列表", src.Name)
	}

	res.Latest = latestStable(all)
	if to == "" {
		to = res.Latest
		res.To = to
	}
	toV, ok := parseVersion(to)
	if !ok {
		return ErrBadVersion
	}
	fromV, hasFrom := parseVersion(from)
	var picked []Release
	found := false
	for _, r := range all {
		v, ok := parseVersion(r.Version)
		if !ok {
			continue
		}
		c := compare(v, toV)
		if c == 0 {
			found = true
		}
		if c > 0 || (r.Pre && c != 0) {
			continue // 比目标新的、目标之外的预发布版不要
		}
		if from == "" {
			if c == 0 {
				picked = append(picked, r)
			}
			continue
		}
		if hasFrom && compare(v, fromV) > 0 {
			picked = append(picked, r)
		}
	}
	if !found {
		res.note("官方来源里没有找到版本 %s（最新正式版是 %s），请确认版本号", to, res.Latest)
	}
	sort.Slice(picked, func(i, j int) bool {
		a, _ := parseVersion(picked[i].Version)
		b, _ := parseVersion(picked[j].Version)
		return compare(a, b) < 0
	})
	res.Releases, res.Omitted = fitReleases(picked, keyword)
	if keyword != "" {
		res.note("只列出发布说明里提到“%s”的段落（关键字只在本地筛选，没有发给官方网站）", keyword)
	}
	if res.Omitted > 0 {
		res.note("范围内还有 %d 个版本没有列出（内容太多或没提到关键字）：缩小版本范围或加关键字再查", res.Omitted)
	}
	return nil
}

// ghRelease 是 GitHub Releases 接口返回的一项。
type ghRelease struct {
	TagName     string `json:"tag_name"`
	Name        string `json:"name"`
	Body        string `json:"body"`
	HTMLURL     string `json:"html_url"`
	PublishedAt string `json:"published_at"`
	Draft       bool   `json:"draft"`
	Prerelease  bool   `json:"prerelease"`
}

// githubReleases 按页取 GitHub Releases（新的在前），取到比 from 还旧的版本就停，最多 3 页。
func (s *Service) githubReleases(ctx context.Context, f *fetcher, src Source, from string, res *Result) ([]Release, error) {
	fromV, hasFrom := parseVersion(from)
	var out []Release
	for page := 1; page <= maxGitHubPages; page++ {
		u := fmt.Sprintf("%s/repos/%s/releases?per_page=100&page=%d", strings.TrimRight(s.githubAPI(), "/"), src.GitHub, page)
		resp, err := f.get(ctx, u, ttlList)
		if err != nil {
			return nil, err
		}
		res.saw(resp)
		if resp.Status != http.StatusOK {
			return nil, fmt.Errorf("GitHub 上没有仓库 %s", src.GitHub)
		}
		var list []ghRelease
		if err := json.Unmarshal(resp.Body, &list); err != nil {
			return nil, fmt.Errorf("GitHub 返回的内容看不懂：%v", err)
		}
		reachedFrom := false
		for _, r := range list {
			if r.Draft {
				continue
			}
			ver, ok := src.versionFromTag(r.TagName)
			if !ok {
				continue
			}
			v, _ := parseVersion(ver)
			if hasFrom && compare(v, fromV) <= 0 {
				reachedFrom = true
			}
			out = append(out, Release{
				Version: ver, Title: strings.TrimSpace(r.Name), Date: dateOnly(r.PublishedAt), URL: r.HTMLURL,
				Notes: tidyText(r.Body), Pre: r.Prerelease || v.prerelease(),
			})
		}
		if len(list) < 100 || reachedFrom || (!hasFrom && len(out) > 0) {
			break
		}
	}
	return out, nil
}

// latestFromGitHub 只取第一页，返回最新正式版。
func (s *Service) latestFromGitHub(ctx context.Context, f *fetcher, src Source, res *Result) (string, error) {
	if src.GitHub == "" {
		return "", errors.New("没有 GitHub 仓库")
	}
	u := fmt.Sprintf("%s/repos/%s/releases?per_page=100&page=1", strings.TrimRight(s.githubAPI(), "/"), src.GitHub)
	resp, err := f.get(ctx, u, ttlList)
	if err != nil {
		return "", err
	}
	res.saw(resp)
	var list []ghRelease
	if resp.Status != http.StatusOK || json.Unmarshal(resp.Body, &list) != nil {
		return "", errors.New("取不到版本列表")
	}
	var all []Release
	for _, r := range list {
		if ver, ok := src.versionFromTag(r.TagName); ok && !r.Draft {
			v, _ := parseVersion(ver)
			all = append(all, Release{Version: ver, Pre: r.Prerelease || v.prerelease()})
		}
	}
	if latest := latestStable(all); latest != "" {
		return latest, nil
	}
	return "", errors.New("取不到版本列表")
}

// changelogReleases 读变更记录文件，按标题行切成每个版本一段。地址模板带 {minor} 时按小版本取几个文件。
func (s *Service) changelogReleases(ctx context.Context, f *fetcher, src Source, from, to string, res *Result) ([]Release, string, error) {
	heading := src.Heading
	if heading == "" {
		heading = headingMarkdown
	}
	re, err := regexp.Compile(heading)
	if err != nil {
		return nil, "", err
	}
	var urls []string
	if strings.Contains(src.Changelog, "{minor}") || strings.Contains(src.Changelog, "{major}") {
		if to == "" {
			return nil, "", errors.New("这个来源的变更记录按版本分文件，请给出目标版本")
		}
		urls = changelogFiles(src.Changelog, from, to)
	} else {
		urls = []string{src.Changelog}
	}
	var out []Release
	link := ""
	for _, u := range urls {
		resp, err := f.get(ctx, u, ttlList)
		if err != nil {
			return nil, "", err
		}
		res.saw(resp)
		if resp.Status != http.StatusOK {
			continue // 某个小版本的文件不存在（还没发布）就跳过
		}
		link = u
		out = append(out, splitChangelog(string(resp.Body), re, u)...)
	}
	if len(out) == 0 && link == "" {
		return nil, "", fmt.Errorf("官方没有这个版本的变更记录文件（%s）", urls[len(urls)-1])
	}
	return out, link, nil
}

// changelogFiles 列出 from 到 to 之间每个小版本的文件地址（同一个大版本内，最多 6 个；跨大版本只取两头）。
func changelogFiles(tmpl, from, to string) []string {
	toV, _ := parseVersion(to)
	fromV, ok := parseVersion(from)
	if !ok || at(fromV.nums, 0) != at(toV.nums, 0) || !strings.Contains(tmpl, "{minor}") {
		if ok && expand(tmpl, from) != expand(tmpl, to) {
			return []string{expand(tmpl, from), expand(tmpl, to)}
		}
		return []string{expand(tmpl, to)}
	}
	start, end := at(fromV.nums, 1), at(toV.nums, 1)
	if end-start >= maxChangelogFiles {
		start = end - maxChangelogFiles + 1
	}
	var out []string
	for m := start; m <= end; m++ {
		out = append(out, expand(tmpl, fmt.Sprintf("%d.%d.0", at(toV.nums, 0), m)))
	}
	return out
}

// splitChangelog 按标题行把变更记录切开。标题行之外的内容归到上一个版本。
func splitChangelog(text string, heading *regexp.Regexp, link string) []Release {
	var out []Release
	var cur *Release
	var body strings.Builder
	flush := func() {
		if cur != nil {
			cur.Notes = tidyText(body.String())
			out = append(out, *cur)
		}
		body.Reset()
	}
	idx := heading.SubexpIndex("v")
	for _, line := range strings.Split(text, "\n") {
		if m := heading.FindStringSubmatch(strings.TrimRight(line, "\r")); m != nil {
			if ver, err := CleanVersion(m[idx]); err == nil {
				if v, ok := parseVersion(ver); ok {
					flush()
					cur = &Release{Version: ver, Title: strings.TrimSpace(line), URL: link, Pre: v.prerelease()}
					continue
				}
			}
		}
		if cur != nil {
			body.WriteString(line + "\n")
		}
	}
	flush()
	return out
}

// notesPage 读“一个版本一页”的发布说明页（PostgreSQL、MySQL、Kafka）。只取目标版本这一页。
func (s *Service) notesPage(ctx context.Context, f *fetcher, src Source, from, to, keyword string, res *Result) error {
	if to == "" {
		return fmt.Errorf("%s 的发布说明一个版本一页，请给出要看的版本（to_version）", src.Name)
	}
	u := expand(src.NotesPage, to)
	resp, err := f.get(ctx, u, ttlPage)
	if err != nil {
		return err
	}
	res.saw(resp)
	res.SourceType, res.Link = "发布说明页", u
	if resp.Status != http.StatusOK {
		return fmt.Errorf("官方没有版本 %s 的发布说明页（版本号写对了吗？）", to)
	}
	text := string(resp.Body)
	if strings.Contains(strings.ToLower(text[:min(len(text), 2000)]), "<html") {
		text = htmlToText(text)
	}
	rel := Release{Version: to, URL: u, Notes: text}
	res.Releases, res.Omitted = fitReleases([]Release{rel}, keyword)
	if from != "" && from != to {
		res.note("%s 的发布说明一个版本一页，这里只取了 %s；%s 之后、%s 之前的版本请分别查", src.Name, to, from, to)
	}
	if keyword != "" {
		res.note("只列出提到“%s”的段落（关键字只在本地筛选，没有发给官方网站）", keyword)
	}
	return nil
}

// fitReleases 按关键字筛段落、按预算截断。返回留下的版本和没列出的版本数。
func fitReleases(list []Release, keyword string) ([]Release, int) {
	var out []Release
	omitted, used := 0, 0
	for _, r := range list {
		if keyword != "" {
			r.Notes = matchingParagraphs(r.Notes, keyword)
			if r.Notes == "" {
				omitted++
				continue
			}
		}
		r.Notes = cutRunes(r.Notes, maxPerReleaseRunes, r.URL)
		n := utf8.RuneCountInString(r.Notes)
		if used+n > maxNotesRunes && len(out) > 0 {
			omitted++
			continue
		}
		used += n
		out = append(out, r)
	}
	return out, omitted
}

// matchingParagraphs 留下提到关键字的段落（按空行分段；列表项按行），不区分大小写；关键字可以用空格分开写几个，任一个命中就留。
func matchingParagraphs(text, keyword string) string {
	words := strings.Fields(strings.ToLower(keyword))
	if len(words) == 0 {
		return text
	}
	hit := func(s string) bool {
		low := strings.ToLower(s)
		for _, w := range words {
			if strings.Contains(low, w) {
				return true
			}
		}
		return false
	}
	var keep []string
	for _, para := range strings.Split(text, "\n\n") {
		lines := strings.Split(para, "\n")
		if isList(lines) { // 列表：按行挑，命中的行前面带上所在的小标题
			heading := ""
			for _, l := range lines {
				t := strings.TrimSpace(l)
				if strings.HasPrefix(t, "#") {
					heading = t
					continue
				}
				if hit(l) {
					if heading != "" {
						keep = append(keep, heading)
						heading = ""
					}
					keep = append(keep, l)
				}
			}
			continue
		}
		if hit(para) {
			keep = append(keep, para)
		}
	}
	return strings.Join(keep, "\n")
}

// isList 表示这一段里有列表项（- 、* 、*) 、1. 开头的行），要按行筛。
func isList(lines []string) bool {
	for _, l := range lines {
		t := strings.TrimSpace(l)
		if strings.HasPrefix(t, "- ") || strings.HasPrefix(t, "* ") || strings.HasPrefix(t, "*) ") || listNum.MatchString(t) {
			return true
		}
	}
	return false
}

var listNum = regexp.MustCompile(`^\d+[.)] `)

// cutRunes 截断到 n 个字，并注明还有多少字没列。
func cutRunes(s string, n int, link string) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	r := []rune(s)
	more := len(r) - n
	tail := fmt.Sprintf("\n…（还有 %d 字没列出，见原文）", more)
	if link == "" {
		tail = fmt.Sprintf("\n…（还有 %d 字没列出）", more)
	}
	return string(r[:n]) + tail
}

// latestStable 返回列表里最大的正式版。
func latestStable(list []Release) string {
	best := ""
	var bestV version
	for _, r := range list {
		v, ok := parseVersion(r.Version)
		if !ok || r.Pre || v.prerelease() {
			continue
		}
		if best == "" || compare(v, bestV) > 0 {
			best, bestV = r.Version, v
		}
	}
	return best
}

func dateOnly(ts string) string {
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

// ---------- 版本列表 ----------

// versions 列出最近的 10 个正式版（GitHub Releases 或变更记录文件里的标题）。
func (s *Service) versions(ctx context.Context, f *fetcher, src Source, res *Result) error {
	var all []Release
	var errs []string
	tryGitHub := func() {
		if src.GitHub == "" || len(all) > 0 {
			return
		}
		// githubReleases 在没有 from 时取到第一页就停，正好是最近的
		list, err := s.githubReleases(ctx, f, src, "", res)
		if err != nil {
			errs = append(errs, err.Error())
			return
		}
		if len(list) > 0 {
			all, res.SourceType, res.Link = list, "GitHub Releases", "https://github.com/"+src.GitHub+"/releases"
		}
	}
	tryChangelog := func() {
		// 一个小版本一个文件的变更记录列不出全部版本，跳过
		if src.Changelog == "" || strings.Contains(src.Changelog, "{minor}") || len(all) > 0 {
			return
		}
		list, link, err := s.changelogReleases(ctx, f, src, "", "", res)
		if err != nil {
			errs = append(errs, err.Error())
			return
		}
		if len(list) > 0 {
			all, res.SourceType, res.Link = list, "变更记录文件", link
		}
	}
	// 和发布说明一样按 prefer_changelog 定先后，一个取不到再用另一个
	if src.PreferChangelog {
		tryChangelog()
		tryGitHub()
	} else {
		tryGitHub()
		tryChangelog()
	}
	if len(all) == 0 {
		if len(errs) > 0 {
			return errors.New(strings.Join(errs, "；"))
		}
		if src.GitHub == "" && (src.Changelog == "" || strings.Contains(src.Changelog, "{minor}")) {
			return fmt.Errorf("%s 的官方来源没有版本列表（只能按具体版本查发布说明）", src.Name)
		}
		return fmt.Errorf("没有从 %s 的官方来源取到版本列表", src.Name)
	}
	var stable []Release
	for _, r := range all {
		if !r.Pre {
			r.Notes = ""
			stable = append(stable, r)
		}
	}
	sort.Slice(stable, func(i, j int) bool {
		a, _ := parseVersion(stable[i].Version)
		b, _ := parseVersion(stable[j].Version)
		return compare(a, b) > 0
	})
	if len(stable) > 10 {
		stable = stable[:10]
	}
	res.Releases = stable
	res.Latest = latestStable(stable)
	return nil
}

// ---------- 已知漏洞 ----------

// osvVuln 是 OSV.dev 返回的一条漏洞（只取用得到的字段）。
type osvVuln struct {
	ID        string   `json:"id"`
	Summary   string   `json:"summary"`
	Details   string   `json:"details"`
	Aliases   []string `json:"aliases"`
	Published string   `json:"published"`
	Severity  []struct {
		Type  string `json:"type"`
		Score string `json:"score"`
	} `json:"severity"`
	DatabaseSpecific map[string]any `json:"database_specific"`
	Affected         []struct {
		Ranges []struct {
			Type   string              `json:"type"`
			Events []map[string]string `json:"events"`
		} `json:"ranges"`
		EcosystemSpecific map[string]any `json:"ecosystem_specific"`
		DatabaseSpecific  map[string]any `json:"database_specific"`
	} `json:"affected"`
}

var commitRe = regexp.MustCompile(`^[0-9a-f]{12,40}$`)

// security 在 OSV.dev 里查影响这个版本的漏洞。请求体只有包名和版本号。
func (s *Service) security(ctx context.Context, f *fetcher, src Source, ver string, res *Result) error {
	res.SourceType = "OSV.dev 漏洞库"
	res.Link = src.SecurityPage
	if len(src.OSV) == 0 {
		res.note("%s 没有配置漏洞库查询，请看官方安全公告：%s", src.Name, nonEmpty(src.SecurityPage, src.Homepage))
		return nil
	}
	seen := map[string]bool{}
	var errs []string
	ok := 0
	for _, p := range src.OSV {
		tmpl := p.Version
		if tmpl == "" {
			tmpl = "{version}"
		}
		token := ""
		for page := 0; page < 3; page++ {
			q := map[string]any{"package": map[string]string{"ecosystem": p.Ecosystem, "name": p.Name}, "version": strings.ReplaceAll(tmpl, "{version}", ver)}
			if token != "" {
				q["page_token"] = token
			}
			body, _ := json.Marshal(q)
			resp, err := f.do(ctx, http.MethodPost, strings.TrimRight(s.osvAPI(), "/")+"/v1/query", body, ttlSecurity)
			if err != nil {
				errs = append(errs, err.Error())
				break
			}
			res.saw(resp)
			if resp.Status != http.StatusOK {
				errs = append(errs, fmt.Sprintf("OSV.dev 返回 HTTP %d", resp.Status))
				break
			}
			ok++
			var out struct {
				Vulns         []osvVuln `json:"vulns"`
				NextPageToken string    `json:"next_page_token"`
			}
			if err := json.Unmarshal(resp.Body, &out); err != nil {
				errs = append(errs, "OSV.dev 返回的内容看不懂")
				break
			}
			for _, v := range out.Vulns {
				if seen[v.ID] || anySeen(seen, v.Aliases) {
					continue
				}
				seen[v.ID] = true
				for _, a := range v.Aliases {
					seen[a] = true
				}
				res.Vulns = append(res.Vulns, toVuln(v))
			}
			token = out.NextPageToken
			if token == "" {
				break
			}
		}
	}
	if ok == 0 && len(errs) > 0 {
		return errors.New(strings.Join(errs, "；"))
	}
	sort.SliceStable(res.Vulns, func(i, j int) bool { return res.Vulns[i].Published > res.Vulns[j].Published })
	if len(res.Vulns) > maxVulns {
		res.note("一共 %d 条，只列出最近的 %d 条", len(res.Vulns), maxVulns)
		res.Vulns = res.Vulns[:maxVulns]
	}
	res.note("OSV.dev 汇总了 GitHub 安全公告、NVD 等漏洞库；没有记录不代表没有漏洞，以官方安全公告为准：%s", nonEmpty(src.SecurityPage, src.Homepage))
	return nil
}

func toVuln(v osvVuln) Vuln {
	out := Vuln{ID: v.ID, Published: dateOnly(v.Published), URL: "https://osv.dev/vulnerability/" + v.ID}
	for _, a := range v.Aliases {
		if strings.HasPrefix(a, "CVE-") || strings.HasPrefix(a, "GHSA-") {
			out.Aliases = append(out.Aliases, a)
		}
	}
	out.Summary = strings.TrimSpace(v.Summary)
	if out.Summary == "" {
		out.Summary = cutRunes(strings.TrimSpace(strings.SplitN(v.Details, "\n\n", 2)[0]), 300, "")
	}
	// 严重程度：数据库给的等级（GitHub 安全公告是 LOW/MODERATE/HIGH/CRITICAL），没有就写 CVSS 的种类
	sev := func(m map[string]any) string {
		if s, ok := m["severity"].(string); ok {
			return s
		}
		return ""
	}
	out.Severity = sev(v.DatabaseSpecific)
	for _, a := range v.Affected {
		if out.Severity == "" {
			out.Severity = nonEmpty(sev(a.EcosystemSpecific), sev(a.DatabaseSpecific))
		}
		for _, r := range a.Ranges {
			for _, e := range r.Events {
				if fx := e["fixed"]; fx != "" && !commitRe.MatchString(fx) && !contains(out.Fixed, fx) {
					out.Fixed = append(out.Fixed, fx)
				}
			}
		}
	}
	if out.Severity == "" && len(v.Severity) > 0 {
		out.Severity = v.Severity[0].Type
	}
	if len(out.Fixed) > 6 {
		out.Fixed = out.Fixed[:6]
	}
	return out
}

func anySeen(seen map[string]bool, ids []string) bool {
	for _, id := range ids {
		if seen[id] {
			return true
		}
	}
	return false
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func nonEmpty(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

package devwork

import (
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// 本文件是跨阶段一致性检查：程序比对概要设计、详细设计、参数表（还有需求说明），找出前后矛盾和遗漏。
// 不调模型、不花 token；打开阶段时现算（见 checks.go），定稿前列出来让人确认，确认后照样能定稿。
//
// 比对的是最容易出错、程序也最容易认准的两样东西：
//   - 地址和网段（IPv4 地址、CIDR）：
//     同一个名字（例如“Pod 网段”）前后阶段写的值不一样（value_conflict）；
//     参数表标了出处“阶段2”，阶段 2 里却找不到这个值（stage_value_missing），标“需求”的同理（requirement_value_missing）；
//     前面阶段写到的网段、地址，参数表里没有（design_value_missing）。
//   - 组件名（Calico、MetalLB、Harbor……）：前面阶段提到了，参数表里一个相关的参数都没有（component_missing）。
//
// 出处里找值时，除了地址，版本号、主机名这类带字母数字的值也会找（逐个词找，大小写不分）。
//
// “同一个名字”的认法：文档里取表格行（第一个不是地址的单元格当名字）和“名字：值”这样的行，参数表取参数名；
// 名字统一成小写，去掉空格、括号里的说明，以及“网段 / CIDR / 地址 / 范围 / IP / 网络”这类后缀以后再比。
// 认不出名字的地址只参与“有没有出现”的比较。程序认不准的地方宁可不报，结果都是警告或提示。

// stageDoc 是参与比对的一个阶段（当前版本）。
type stageDoc struct {
	Seq     int
	Name    string
	Kind    string // ArtifactDoc / ArtifactParams
	Content string
	Params  []ParamRow
}

// 每类结果最多报几条（再多就是整体对不上，人一看就知道，不用逐条列）。
const (
	maxConflictChecks = 20
	maxListedItems    = 8
)

// addr 是文中的一个地址或网段。
type addr struct {
	key  string // 规范写法：网段写网络地址（10.0.1.5/24 → 10.0.1.0/24），地址原样
	kind string // cidr / ip
	host string // 写成“地址/掩码”时的地址部分（192.168.10.10/24 → 192.168.10.10），否则为空
}

// labeled 是一个名字下的值。
type labeled struct {
	raw   string            // 第一次出现时的原名（显示用）
	row   int               // 参数表的行号（文档为 0）
	vals  map[string]string // 地址 → 种类
	order []string
}

// facts 是从一个阶段里认出来的东西。
type facts struct {
	labels     map[string]*labeled // 规范化的名字 → 值
	labelOrder []string
	all        map[string]string // 出现过的所有地址（含“地址/掩码”里的地址部分）→ 种类
	order      []string          // 地址按出现顺序（报遗漏用；“地址/掩码”只记地址部分）
	text       string            // 小写全文（找版本号这类值用）
	words      map[string]bool   // 提到的组件
	wordOrder  []string
}

var (
	parenPart     = regexp.MustCompile(`[（(][^（）()]*[)）]`)
	kvLine        = regexp.MustCompile(`^(?:[-*+]\s+|\d+[.)、]\s*)?([^:：|]{1,40}?)\s*[:：]\s*(.+)$`)
	valueWord     = regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9._:/+-]*`)
	asciiWord     = regexp.MustCompile(`[A-Za-z][A-Za-z0-9._+-]*`)
	labelSuffixes = []string{"网段", "cidr", "地址", "范围", "网络"}
)

// components 是认得的组件名（小写）；左边是别名，右边是统一的名字。
var components = func() map[string]string {
	m := map[string]string{}
	for _, name := range []string{
		"calico", "flannel", "cilium", "weave", "metallb", "kube-vip", "traefik", "nginx", "haproxy", "keepalived", "envoy",
		"istio", "linkerd", "harbor", "prometheus", "grafana", "alertmanager", "loki", "promtail", "fluentd", "fluent-bit",
		"elasticsearch", "kibana", "opensearch", "redis", "postgresql", "mysql", "mariadb", "mongodb", "kafka", "rabbitmq",
		"zookeeper", "etcd", "flux", "argocd", "velero", "longhorn", "ceph", "rook", "nfs", "minio", "vault", "cert-manager",
		"coredns", "containerd", "cri-o", "kubeadm", "k3s", "rke2", "helm", "kustomize", "jenkins", "gitlab", "sonarqube",
		"nexus", "chrony", "pgbouncer", "patroni", "sops",
	} {
		m[name] = name
	}
	for alias, name := range map[string]string{"postgres": "postgresql", "argo-cd": "argocd", "fluentbit": "fluent-bit",
		"certmanager": "cert-manager", "crio": "cri-o", "kubevip": "kube-vip"} {
		m[alias] = name
	}
	return m
}()

// CheckConsistency 比对 cur 和前面的阶段（prior，按顺序）；cur 是参数表时还对照需求说明。
// rules 是组织约束的网络规则：前面阶段提到允许网段、保留网段是在讲规划背景，不算参数表的遗漏。
func CheckConsistency(cur stageDoc, prior []stageDoc, requirement string, rules NetRules) []Check {
	if len(prior) == 0 && cur.Kind != ArtifactParams {
		return nil
	}
	curF := factsOf(cur)
	priorF := make([]*facts, len(prior))
	for i := range prior {
		priorF[i] = factsOf(prior[i])
	}
	checks := valueConflicts(cur, curF, prior, priorF)
	context := map[string]bool{}
	for _, p := range append(append([]netip.Prefix{}, rules.Allowed...), rules.Reserved...) {
		context[p.String()] = true
	}
	if cur.Kind == ArtifactParams {
		conflicted := map[int]bool{} // 已经报了值对不上的行，不再报“出处里找不到”（说的是同一件事）
		for _, c := range checks {
			conflicted[c.Row] = true
		}
		checks = append(checks, sourceMismatches(cur.Params, prior, priorF, requirement, conflicted)...)
		checks = append(checks, missingFromParams(curF, prior, priorF, context)...)
	} else {
		checks = append(checks, missingFromDoc(curF, prior, priorF, context)...)
	}
	return checks
}

func factsOf(d stageDoc) *facts {
	if d.Kind == ArtifactParams {
		return paramFacts(d.Params)
	}
	return docFacts(d.Content)
}

// valueConflicts 找同一个名字前后写的值不一样的地方（每个名字只报和前面第一个对不上的阶段）。
func valueConflicts(cur stageDoc, curF *facts, prior []stageDoc, priorF []*facts) []Check {
	var checks []Check
	for _, key := range curF.labelOrder {
		l := curF.labels[key]
		for j, pf := range priorF {
			pl := pf.labels[key]
			if pl == nil {
				continue
			}
			mine, theirs, ok := conflict(l, pl)
			if !ok {
				continue
			}
			var msg string
			if cur.Kind == ArtifactParams {
				msg = fmt.Sprintf("第 %d 行「%s」是 %s，阶段 %d「%s」里写的是 %s", l.row, l.raw, listItems(mine), prior[j].Seq, prior[j].Name, listItems(theirs))
			} else {
				msg = fmt.Sprintf("「%s」这一版写的是 %s，阶段 %d「%s」里写的是 %s", l.raw, listItems(mine), prior[j].Seq, prior[j].Name, listItems(theirs))
			}
			checks = append(checks, Check{Level: LevelWarn, Code: "value_conflict", Row: l.row, Message: msg})
			break
		}
		if len(checks) >= maxConflictChecks {
			break
		}
	}
	return checks
}

// conflict 比较同一个名字的两组值：有一种（网段或地址）两边都有、却一个都不相同，另一种也没有相同的，算矛盾。
func conflict(a, b *labeled) (mine, theirs []string, ok bool) {
	for _, kind := range []string{"cidr", "ip"} {
		x, y := a.pick(kind), b.pick(kind)
		if len(x) == 0 || len(y) == 0 {
			continue
		}
		if intersects(x, y) {
			return nil, nil, false
		}
		if mine == nil {
			mine, theirs = x, y
		}
	}
	return mine, theirs, mine != nil
}

func (l *labeled) pick(kind string) []string {
	var out []string
	for _, v := range l.order {
		if l.vals[v] == kind {
			out = append(out, v)
		}
	}
	return out
}

func intersects(a, b []string) bool {
	for _, x := range a {
		if containsString(b, x) {
			return true
		}
	}
	return false
}

// sourceMismatches 找参数表里出处对不上的值：出处是阶段 N，阶段 N 里找不到；出处是需求，需求里找不到。
func sourceMismatches(rows []ParamRow, prior []stageDoc, priorF []*facts, requirement string, skip map[int]bool) []Check {
	var (
		checks []Check
		reqF   *facts
	)
	for i, r := range rows {
		n := i + 1
		if r.Value == "" || skip[n] {
			continue
		}
		switch r.SourceKind {
		case SourceStage:
			j := -1
			for k := range prior {
				if prior[k].Seq == r.Stage {
					j = k
				}
			}
			if j < 0 {
				continue
			}
			if miss := valueMissing(r.Value, priorF[j]); miss != "" {
				checks = append(checks, Check{Level: LevelWarn, Code: "stage_value_missing", Row: n,
					Message: fmt.Sprintf("第 %d 行「%s」的出处是阶段 %d，但阶段 %d「%s」里找不到 %s", n, r.Name, r.Stage, r.Stage, prior[j].Name, miss)})
			}
		case SourceRequirement:
			if reqF == nil {
				reqF = newFacts(requirement)
			}
			if miss := valueMissing(r.Value, reqF); miss != "" {
				checks = append(checks, Check{Level: LevelWarn, Code: "requirement_value_missing", Row: n,
					Message: fmt.Sprintf("第 %d 行「%s」的出处是需求，但需求说明里找不到 %s", n, r.Name, miss)})
			}
		}
	}
	return checks
}

// valueMissing 在 f 里找一个值，返回找不到的部分（都找到了返回空）。
// 值里有地址就找地址；没有的话找值里带字母数字的词（版本号、主机名、组件名），只有中文的值不找。
func valueMissing(value string, f *facts) string {
	if addrs := addrTokens(value); len(addrs) > 0 {
		var miss []string
		for _, a := range addrs {
			if _, ok := f.all[a.key]; ok {
				continue
			}
			if a.host != "" {
				if _, ok := f.all[a.host]; ok {
					continue
				}
			}
			miss = append(miss, a.key)
		}
		return strings.Join(miss, "、")
	}
	if utf8.RuneCountInString(value) > 60 {
		return ""
	}
	var miss []string
	for _, w := range valueWord.FindAllString(value, -1) {
		w = strings.ToLower(strings.TrimRight(w, ".:/"))
		if len(w) > 1 && w[0] == 'v' && w[1] >= '0' && w[1] <= '9' {
			w = w[1:] // v1.36.7 和 1.36.7 算同一个
		}
		if w != "" && !strings.Contains(f.text, w) {
			miss = append(miss, w)
		}
	}
	return strings.Join(miss, "、")
}

// missingFromParams 找前面阶段写到、参数表里没有的地址和组件（每个阶段各一条）。
func missingFromParams(curF *facts, prior []stageDoc, priorF []*facts, context map[string]bool) []Check {
	var checks []Check
	for j, pf := range priorF {
		if prior[j].Kind == ArtifactParams {
			continue
		}
		if miss := missingAddrs(pf, curF, context); len(miss) > 0 {
			checks = append(checks, Check{Level: LevelWarn, Code: "design_value_missing",
				Message: fmt.Sprintf("阶段 %d「%s」里的 %s 在参数表里没有出现", prior[j].Seq, prior[j].Name, listItems(miss))})
		}
		var comps []string
		for _, w := range pf.wordOrder {
			if !curF.words[w] {
				comps = append(comps, w)
			}
		}
		if len(comps) > 0 {
			checks = append(checks, Check{Level: LevelInfo, Code: "component_missing",
				Message: fmt.Sprintf("阶段 %d「%s」提到了 %s，参数表里没有相关参数", prior[j].Seq, prior[j].Name, listItems(comps))})
		}
	}
	return checks
}

// missingFromDoc 找前面阶段写到、这一版文档里没提到的地址（提示，不一定是遗漏）。
func missingFromDoc(curF *facts, prior []stageDoc, priorF []*facts, context map[string]bool) []Check {
	var checks []Check
	for j, pf := range priorF {
		if miss := missingAddrs(pf, curF, context); len(miss) > 0 {
			checks = append(checks, Check{Level: LevelInfo, Code: "prior_value_missing",
				Message: fmt.Sprintf("阶段 %d「%s」里的 %s 在这一版里没有提到", prior[j].Seq, prior[j].Name, listItems(miss))})
		}
	}
	return checks
}

func missingAddrs(from, in *facts, context map[string]bool) []string {
	var miss []string
	for _, key := range from.order {
		if _, ok := in.all[key]; ok || context[key] {
			continue
		}
		miss = append(miss, key)
	}
	return miss
}

// listItems 把一组值写成“a、b、c”，太多时只列前几个。
func listItems(items []string) string {
	if len(items) <= maxListedItems {
		return strings.Join(items, "、")
	}
	return fmt.Sprintf("%s 等 %d 个", strings.Join(items[:maxListedItems], "、"), len(items))
}

// docFacts 从文档里认出地址、名字和值、组件。
func docFacts(content string) *facts {
	f := newFacts(content)
	for _, raw := range strings.Split(content, "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "|") {
			cells := splitRow(line)
			if isSeparator(cells) {
				continue
			}
			label := ""
			var vals []addr
			for _, c := range cells {
				if as := addrTokens(c); len(as) > 0 {
					vals = append(vals, as...)
				} else if label == "" {
					label = c
				}
			}
			f.addLabeled(label, 0, vals)
			continue
		}
		if m := kvLine.FindStringSubmatch(line); m != nil && len(addrTokens(m[1])) == 0 {
			f.addLabeled(m[1], 0, addrTokens(m[2]))
		}
	}
	return f
}

// paramFacts 从参数表里认出地址（值和说明里的都算出现过）、名字和值、组件。
func paramFacts(rows []ParamRow) *facts {
	var b strings.Builder
	for _, r := range rows {
		b.WriteString(r.Category + " " + r.Name + " " + r.Value + " " + r.Note + "\n")
	}
	f := newFacts(b.String())
	for i, r := range rows {
		f.addLabeled(r.Name, i+1, addrTokens(r.Value))
	}
	return f
}

func newFacts(text string) *facts {
	f := &facts{labels: map[string]*labeled{}, all: map[string]string{}, words: map[string]bool{}, text: strings.ToLower(text)}
	listed := map[string]bool{}
	for _, a := range addrTokens(text) {
		if _, ok := f.all[a.key]; !ok {
			f.all[a.key] = a.kind
		}
		first := a.key
		if a.host != "" {
			first = a.host
			if _, ok := f.all[a.host]; !ok {
				f.all[a.host] = "ip"
			}
		}
		if !listed[first] {
			listed[first] = true
			f.order = append(f.order, first)
		}
	}
	for _, w := range asciiWord.FindAllString(text, -1) {
		w = strings.ToLower(w)
		for _, part := range append([]string{w}, strings.FieldsFunc(w, func(r rune) bool { return r == '-' || r == '_' || r == '.' })...) {
			if name, ok := components[part]; ok && !f.words[name] {
				f.words[name] = true
				f.wordOrder = append(f.wordOrder, name)
			}
		}
	}
	return f
}

func (f *facts) addLabeled(raw string, row int, vals []addr) {
	if len(vals) == 0 {
		return
	}
	key := normLabel(raw)
	if key == "" {
		return
	}
	l := f.labels[key]
	if l == nil {
		l = &labeled{raw: strings.TrimSpace(strings.Trim(strings.TrimSpace(raw), "*`")), row: row, vals: map[string]string{}}
		f.labels[key] = l
		f.labelOrder = append(f.labelOrder, key)
	}
	for _, v := range vals {
		if _, ok := l.vals[v.key]; !ok {
			l.vals[v.key] = v.kind
			l.order = append(l.order, v.key)
		}
	}
}

// normLabel 把名字统一成能比较的写法：小写，去掉空格、标点、括号里的说明和“网段 / CIDR / 地址”这类后缀。
// 去完是空的、全是数字（表格的序号列），或者太长（一句话，不是名字）时返回空。
func normLabel(s string) string {
	s = strings.ToLower(parenPart.ReplaceAllString(s, ""))
	s = strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) || strings.ContainsRune("*`_-:：|#>", r) {
			return -1
		}
		return r
	}, s)
	for changed := true; changed; {
		changed = false
		for _, suf := range labelSuffixes {
			if len(s) > len(suf) && strings.HasSuffix(s, suf) {
				s, changed = strings.TrimSuffix(s, suf), true
			}
		}
		// “节点 IP”去掉 ip；“vip”不去（前面是字母）
		if rest, ok := strings.CutSuffix(s, "ip"); ok && rest != "" {
			if last, _ := utf8.DecodeLastRuneInString(rest); !(last >= 'a' && last <= 'z') {
				s, changed = rest, true
			}
		}
	}
	if utf8.RuneCountInString(s) > 40 || !strings.ContainsFunc(s, unicode.IsLetter) {
		return ""
	}
	return s
}

// addrTokens 找出文中的 IPv4 地址和网段。0.0.0.0、回环地址、子网掩码（255.x）、组播地址不算。
func addrTokens(s string) []addr {
	var out []addr
	for _, raw := range ipToken.FindAllString(s, -1) {
		if a, ok := parseAddr(raw); ok {
			out = append(out, a)
		}
	}
	return out
}

func parseAddr(raw string) (addr, bool) {
	if strings.Contains(raw, "/") {
		p, err := netip.ParsePrefix(raw)
		if err != nil || !p.Addr().Is4() || p.Bits() == 0 || ignoredAddr(p.Addr()) {
			return addr{}, false
		}
		a := addr{key: p.Masked().String(), kind: "cidr"}
		if p.Masked() != p {
			a.host = p.Addr().String()
		}
		return a, true
	}
	ip, err := netip.ParseAddr(raw)
	if err != nil || !ip.Is4() || ignoredAddr(ip) {
		return addr{}, false
	}
	return addr{key: ip.String(), kind: "ip"}, true
}

func ignoredAddr(a netip.Addr) bool {
	return a.IsUnspecified() || a.IsLoopback() || a.As4()[0] >= 224
}

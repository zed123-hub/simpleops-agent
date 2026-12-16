// Package knowledgetest 给测试用：一个放在内存里的假“自家知识库”，接给 Agent 当 knowledge.Searcher，
// 不用真的起知识库平台（它在另一个仓库 simpleops-knowledge）。
//
// 检索只做最简单的关键词匹配：英文和数字按词、中文按相邻两个字，标题或正文里出现就算命中，命中的词越多越靠前。
// 结果的形状和经 MCP 从知识库平台拿到的一样（Own 里是 kbapi.HitMeta）。
package knowledgetest

import (
	"context"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/kbapi"
	"github.com/zed123-hub/simpleops-agent/internal/knowledge"
)

// Fake 是内存里的假知识库。零值就能用。
type Fake struct {
	mu   sync.Mutex
	docs []kbapi.Document
	body map[uint]string
}

var _ knowledge.Searcher = (*Fake)(nil)

// CreateDocument 放进一篇已发布的文档（第 1 版）。
func (f *Fake) CreateDocument(_ context.Context, in kbapi.DocumentInput) (*kbapi.SaveResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.body == nil {
		f.body = map[uint]string{}
	}
	now := time.Now().UTC()
	d := kbapi.Document{ID: uint(len(f.docs) + 1), ProjectID: in.ProjectID, Environment: in.Environment, FolderID: in.FolderID,
		Title: in.Title, Services: in.Services, Owner: in.Owner, Status: kbapi.StatusPublished, Origin: in.Origin,
		CreatedBy: in.By, UpdatedBy: in.By, CreatedAt: now, UpdatedAt: now}
	f.docs = append(f.docs, d)
	f.body[d.ID] = in.Content
	v := kbapi.Version{ID: d.ID, DocumentID: d.ID, VersionNo: 1, Content: in.Content, Format: "markdown", CreatedBy: in.By, CreatedAt: now}
	return &kbapi.SaveResult{Document: d, Version: &v}, nil
}

// Available 总是可用。
func (f *Fake) Available(context.Context, inventory.Scope) bool { return true }

// Search 在项目的环境库和通用库里按关键词找。
func (f *Fake) Search(_ context.Context, q knowledge.Query) (*knowledge.Result, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	words := terms(q.Text)
	type scored struct {
		doc   kbapi.Document
		score int
	}
	var found []scored
	for _, d := range f.docs {
		if d.ProjectID != q.ProjectID || (d.Environment != "" && d.Environment != q.Environment) {
			continue
		}
		if q.Service != "" && len(d.Services) > 0 && !contains(d.Services, q.Service) {
			continue
		}
		text := strings.ToLower(d.Title + "\n" + f.body[d.ID])
		n := 0
		for _, w := range words {
			if strings.Contains(text, w) {
				n++
			}
		}
		if n > 0 {
			found = append(found, scored{d, n})
		}
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].score > found[j].score })
	top := q.TopK
	if top <= 0 {
		top = 6
	}
	out := &knowledge.Result{}
	for i, s := range found {
		if i == top {
			break
		}
		d, content := s.doc, f.body[s.doc.ID]
		path := kbapi.KBPath(nil, kbapi.DisplayName(d.Title, ""))
		meta := kbapi.HitMeta{
			Hit: kbapi.Hit{ChunkID: d.ID, DocumentID: d.ID, VersionID: d.ID, VersionNo: 1, Seq: 1, Title: d.Title, Heading: d.Title,
				Content: content, StartLine: 1, EndLine: strings.Count(content, "\n") + 1, Format: "markdown", Path: path,
				Environment: d.Environment, Score: float64(s.score), MatchedBy: []string{"keyword"}, Owner: d.Owner},
			Project: d.ProjectID, Library: kbapi.LibraryLabel(d.Environment),
		}
		out.Hits = append(out.Hits, knowledge.Hit{
			SourceID: knowledge.OwnSourceID, SourceName: knowledge.OwnSourceName, ID: strconv.FormatUint(uint64(d.ID), 10),
			Title: kbapi.DisplayName(d.Title, ""), Content: content, Score: float64(s.score), Own: &meta,
		})
	}
	return out, nil
}

// terms 把检索词拆成小写的英文、数字单词（两个字符以上）和中文的相邻两个字。
func terms(text string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(w string) {
		if !seen[w] {
			seen[w] = true
			out = append(out, w)
		}
	}
	var word []rune
	var han []rune
	flush := func() {
		if len(word) >= 2 {
			add(strings.ToLower(string(word)))
		}
		word = word[:0]
		for i := 0; i+1 < len(han); i++ {
			add(string(han[i : i+2]))
		}
		han = han[:0]
	}
	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			if len(word) > 0 {
				w := han
				flush()
				han = w
			}
			han = append(han, r)
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if len(han) > 0 {
				flush()
			}
			word = append(word, r)
		default:
			flush()
		}
	}
	flush()
	return out
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

package rag

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
)

// 检索评估（见 docs/design/12 4.4 节）：维护一组标准问题，每个问题标注“应该找到哪几篇文档”，
// 运行后按四种方式（只用关键词 / 只用向量 / 混合 / 混合 + 重排）分别统计：
//   - 命中率：前 K 段里有期望文档的问题占多少；
//   - MRR：期望文档第一次出现的名次的倒数的平均值（第 1 名得 1，第 2 名得 0.5，没找到得 0）。
// 换模型、调参数后跑一遍，就知道效果是变好还是变差。
// 标准问题按库分（见 docs/design/19）：环境库的问题按这个环境检索（环境库 + 通用库），通用库的问题只查通用库。

// evalTopK 是评估时看前几段。
const evalTopK = 5

// evalModes 是评估对比的四种方式。
var evalModes = []struct {
	Mode  Mode
	Label string
}{
	{ModeKeyword, "只用关键词"},
	{ModeVector, "只用向量"},
	{ModeHybrid, "混合"},
	{ModeHybridRerank, "混合 + 重排"},
}

// EvalCaseInput 是新建或修改标准问题时填写的内容。
type EvalCaseInput struct {
	ProjectID      string `json:"project_id"`
	Environment    string `json:"environment"` // 所在的库：环境 ID，空表示通用库
	Question       string `json:"question"`
	ExpectedDocIDs []uint `json:"expected_doc_ids"`
	Note           string `json:"note"`
}

// EvalModeSummary 是一种检索方式的汇总。
type EvalModeSummary struct {
	Mode      Mode    `json:"mode"`
	Label     string  `json:"label"`
	Available bool    `json:"available"` // 例如没配置向量模型时，“只用向量”不可用
	Note      string  `json:"note"`
	HitRate   float64 `json:"hit_rate"`
	MRR       float64 `json:"mrr"`
}

// EvalCaseResult 是一个问题在各方式下的结果。
type EvalCaseResult struct {
	CaseID   uint   `json:"case_id"`
	Question string `json:"question"`
	Expected []uint `json:"expected_doc_ids"`
	// Ranks 是期望文档第一次出现的名次（按文档去重后，从 1 开始），0 表示前 K 段里没有。
	Ranks map[Mode]int `json:"ranks"`
	// Found 是每种方式找到的前几篇文档的标题，方便看错在哪里。
	Found map[Mode][]string `json:"found"`
}

// EvalReport 是一次评估的结果。
type EvalReport struct {
	RanAt time.Time         `json:"ran_at"`
	TopK  int               `json:"top_k"`
	Modes []EvalModeSummary `json:"modes"`
	Cases []EvalCaseResult  `json:"cases"`
}

// ListEvalCases 列出一个库的标准问题。
func (s *Service) ListEvalCases(ctx context.Context, lib Library) ([]EvalCase, error) {
	var cases []EvalCase
	err := s.db.WithContext(ctx).Where("project_id = ? AND environment = ?", lib.ProjectID, lib.Environment).
		Order("id").Find(&cases).Error
	return cases, err
}

// CreateEvalCase 新建一个标准问题。
func (s *Service) CreateEvalCase(ctx context.Context, in EvalCaseInput, by string) (*EvalCase, error) {
	c := EvalCase{CreatedBy: by}
	if err := fillEvalCase(&c, in); err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Create(&c).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

// UpdateEvalCase 修改一个标准问题。
func (s *Service) UpdateEvalCase(ctx context.Context, id uint, in EvalCaseInput) (*EvalCase, error) {
	var c EvalCase
	if err := s.db.WithContext(ctx).First(&c, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, fmt.Errorf("%w：标准问题不存在", ErrInvalid)
		}
		return nil, err
	}
	if err := fillEvalCase(&c, in); err != nil {
		return nil, err
	}
	if err := s.db.WithContext(ctx).Save(&c).Error; err != nil {
		return nil, err
	}
	return &c, nil
}

// DeleteEvalCase 删除一个标准问题。
func (s *Service) DeleteEvalCase(ctx context.Context, id uint) error {
	return s.db.WithContext(ctx).Delete(&EvalCase{}, id).Error
}

func fillEvalCase(c *EvalCase, in EvalCaseInput) error {
	in.Question = strings.TrimSpace(in.Question)
	switch {
	case strings.TrimSpace(in.ProjectID) == "":
		return fmt.Errorf("%w：没有指定项目", ErrInvalid)
	case in.Question == "":
		return fmt.Errorf("%w：问题不能为空", ErrInvalid)
	case len(in.ExpectedDocIDs) == 0:
		return fmt.Errorf("%w：至少选一篇应该找到的文档", ErrInvalid)
	}
	c.ProjectID, c.Environment, c.Question = in.ProjectID, strings.TrimSpace(in.Environment), in.Question
	c.ExpectedDocIDs, c.Note = in.ExpectedDocIDs, strings.TrimSpace(in.Note)
	return nil
}

// RunEval 对一个库的全部标准问题跑一遍评估。
func (s *Service) RunEval(ctx context.Context, lib Library) (*EvalReport, error) {
	cases, err := s.ListEvalCases(ctx, lib)
	if err != nil {
		return nil, err
	}
	report := &EvalReport{RanAt: s.now(), TopK: evalTopK, Cases: make([]EvalCaseResult, len(cases))}
	for i, c := range cases {
		report.Cases[i] = EvalCaseResult{
			CaseID: c.ID, Question: c.Question, Expected: c.ExpectedDocIDs,
			Ranks: map[Mode]int{}, Found: map[Mode][]string{},
		}
	}

	// 先看各方式能不能用：没有向量模型时只有关键词可比，没有重排模型时没有“混合 + 重排”。
	hasVector := s.hasActiveGeneration(ctx)
	rerank, err := s.rerankConfig(ctx)
	if err != nil {
		return nil, err
	}
	cache := queryVectors{} // 同一个问题的向量只算一次
	for _, m := range evalModes {
		summary := EvalModeSummary{Mode: m.Mode, Label: m.Label, Available: true}
		switch {
		case m.Mode != ModeKeyword && !hasVector:
			summary.Available, summary.Note = false, "没有配置向量模型"
		case m.Mode == ModeHybridRerank && rerank == nil:
			summary.Available, summary.Note = false, "没有配置重排模型"
		}
		if summary.Available && len(cases) > 0 {
			var hits, rr float64
			for i, c := range cases {
				res, err := s.search(ctx, Query{
					ProjectID: lib.ProjectID, Environment: c.Environment, Text: c.Question, TopK: evalTopK, Mode: m.Mode,
				}, cache)
				if err != nil {
					return nil, err
				}
				if len(res.Notes) > 0 && summary.Note == "" {
					summary.Note = res.Notes[0] // 例如“重排失败，用的是融合排序的结果”
				}
				rank, titles := rankOf(res.Hits, c.ExpectedDocIDs)
				report.Cases[i].Ranks[m.Mode] = rank
				report.Cases[i].Found[m.Mode] = titles
				if rank > 0 {
					hits++
					rr += 1 / float64(rank)
				}
			}
			summary.HitRate = hits / float64(len(cases))
			summary.MRR = rr / float64(len(cases))
		}
		report.Modes = append(report.Modes, summary)
	}
	return report, nil
}

// rankOf 按文档去重后，找期望文档第一次出现的名次（从 1 开始，0 表示没有），并返回找到的文档标题。
func rankOf(hits []Hit, expected []uint) (int, []string) {
	want := map[uint]bool{}
	for _, id := range expected {
		want[id] = true
	}
	seen := map[uint]bool{}
	rank := 0
	titles := []string{}
	for _, h := range hits {
		if seen[h.DocumentID] {
			continue
		}
		seen[h.DocumentID] = true
		titles = append(titles, h.Title)
		if rank == 0 && want[h.DocumentID] {
			rank = len(titles)
		}
	}
	return rank, titles
}

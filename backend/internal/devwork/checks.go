package devwork

import (
	"context"
	"fmt"
	"strings"

	"gorm.io/gorm"
)

// 本文件把检查结果分成两类：
//
//   - 存下来的：只取决于这一版本身、之后不会变的——参数的出处（缺出处、来源编号不存在、待确认）、
//     内容可能不完整、范本没用上。起草或保存时算好，存进 dev_artifacts.checks。
//   - 现算的：取决于别的东西、别的东西改了就要跟着变的——网络检查和组织约束（取决于约束，约束随时能改）、
//     跨阶段一致性（取决于前面阶段的当前版本，前面的阶段能重新打开修改）。
//     每次打开开发单、打开阶段、定稿时按最新的约束和前面阶段重算，不存库，所以不会过时，也不用为此重新起草。
//
// 现算的部分都是程序做的字符串和网段比较，不调模型。

// 检查结果的分组（Check.Group，页面上按组显示）。
const (
	GroupSource      = "source"      // 出处和内容：缺出处、来源不存在、待确认、内容可能不完整
	GroupNetwork     = "network"     // 网络：CIDR 写法、网段重叠、对全网开放的端口
	GroupConstraint  = "constraint"  // 组织约束：允许的网段、保留网段、禁止开放的端口、必须有的参数
	GroupConsistency = "consistency" // 前后阶段一致：值对不上、出处里找不到、前面写了参数表里没有
)

var checkGroups = map[string]string{
	// 网络（netcheck.go）
	"cidr_invalid": GroupNetwork, "cidr_host_bits": GroupNetwork, "cidr_overlap": GroupNetwork, "cidr_duplicate": GroupNetwork,
	"k8s_cidr_overlap": GroupNetwork, "vpc_overlap": GroupNetwork, "subnet_outside_vpc": GroupNetwork,
	"open_to_world": GroupNetwork, "open_sensitive_port": GroupNetwork, "port_invalid": GroupNetwork, "port_range": GroupNetwork,
	// 组织约束（netcheck.go、本文件）
	"outside_allowed": GroupConstraint, "reserved_overlap": GroupConstraint, "forbidden_public_port": GroupConstraint,
	"required_missing": GroupConstraint,
	// 跨阶段一致性（consistency.go）
	"value_conflict": GroupConsistency, "stage_value_missing": GroupConsistency, "requirement_value_missing": GroupConsistency,
	"design_value_missing": GroupConsistency, "component_missing": GroupConsistency, "prior_value_missing": GroupConsistency,
}

// checkGroup 是检查项所在的组；不在表里的都是“出处和内容”。
func checkGroup(code string) string {
	if g, ok := checkGroups[code]; ok {
		return g
	}
	return GroupSource
}

// checkContext 是重算一张开发单的检查结果要用的材料。
type checkContext struct {
	work    *Work
	stages  []Stage
	current map[uint]*Artifact // 各阶段的当前版本
	eff     *effective         // 合在一起的组织约束
}

func (s *Service) newCheckContext(ctx context.Context, db *gorm.DB, w *Work, stages []Stage) (*checkContext, error) {
	current, err := s.currentArtifacts(ctx, db, stages)
	if err != nil {
		return nil, err
	}
	eff, err := s.effectiveConstraints(ctx, db, w.ProjectID, w.Environment)
	if err != nil {
		return nil, err
	}
	return &checkContext{work: w, stages: stages, current: current, eff: eff}, nil
}

// withLiveChecks 给一版产物加上现算的检查结果（读开发单、各阶段和约束）。
func (s *Service) withLiveChecks(ctx context.Context, workID, stageID uint, a *Artifact) error {
	w, err := s.getWork(ctx, s.db, workID)
	if err != nil {
		return err
	}
	stages, err := s.stages(ctx, s.db, workID)
	if err != nil {
		return err
	}
	cc, err := s.newCheckContext(ctx, s.db, w, stages)
	if err != nil {
		return err
	}
	cc.apply(stageID, a)
	return nil
}

// apply 把 a 的检查结果换成“存下来的 + 现算的”，都标上分组。
func (c *checkContext) apply(stageID uint, a *Artifact) {
	var live []Check
	if i := indexOf(c.stages, stageID); i >= 0 {
		live = c.live(i, a)
	}
	a.Checks = mergeChecks(a.Checks, live)
}

// live 现算第 i 个阶段的一版产物 a 的检查结果：参数表查网络和组织约束；都和前面阶段的当前版本比对一致性。
func (c *checkContext) live(i int, a *Artifact) []Check {
	var out []Check
	if a.Kind == ArtifactParams {
		out = append(out, CheckNetwork(a.Params, c.eff.Net)...)
		out = append(out, checkRequired(a.Params, c.eff.Required)...)
	}
	var prior []stageDoc
	for _, st := range c.stages[:i] {
		if p := c.current[st.ID]; p != nil {
			prior = append(prior, stageDoc{Seq: st.Seq, Name: st.Name, Kind: p.Kind, Content: p.Content, Params: p.Params})
		}
	}
	st := c.stages[i]
	cur := stageDoc{Seq: st.Seq, Name: st.Name, Kind: a.Kind, Content: a.Content, Params: a.Params}
	return append(out, CheckConsistency(cur, prior, c.work.Requirement, c.eff.Net)...)
}

// mergeChecks 合并存下来的和现算的检查结果。存下来的里如果有现算的那几组（第一版把网络检查存进了库），
// 以现算的为准。
func mergeChecks(stored, live []Check) []Check {
	out := make([]Check, 0, len(stored)+len(live))
	for _, ch := range stored {
		if ch.Group = checkGroup(ch.Code); ch.Group == GroupSource {
			out = append(out, ch)
		}
	}
	for _, ch := range live {
		ch.Group = checkGroup(ch.Code)
		out = append(out, ch)
	}
	return out
}

// checkRequired 检查组织约束要求必须有的参数：参数表里一行都没有时报错（有这一行、值待确认不算缺）。
// 参数名按 normLabel 统一写法后比较，参数表里的名字包含要求的名字也算有（“NTP 服务器地址”算有“NTP 服务器”）。
func checkRequired(rows []ParamRow, required []string) []Check {
	var checks []Check
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		if n := normLabel(r.Name); n != "" {
			names = append(names, n)
		} else {
			names = append(names, strings.ToLower(strings.TrimSpace(r.Name)))
		}
	}
	for _, want := range required {
		key := normLabel(want)
		if key == "" {
			key = strings.ToLower(strings.TrimSpace(want))
		}
		found := false
		for _, n := range names {
			if n == key || (key != "" && strings.Contains(n, key)) {
				found = true
				break
			}
		}
		if !found {
			checks = append(checks, Check{Level: LevelError, Code: "required_missing",
				Message: fmt.Sprintf("组织约束要求参数表里有「%s」，现在没有（没有依据也要列出来写“待确认”）", want)})
		}
	}
	return checks
}

// confirmIssues 挑出定稿前要人确认的问题：错误，和前后阶段对不上的警告。
func confirmIssues(checks []Check) (errs, mismatches []string) {
	for _, ch := range checks {
		switch {
		case ch.Level == LevelError:
			errs = append(errs, ch.Message)
		case ch.Level == LevelWarn && checkGroup(ch.Code) == GroupConsistency:
			mismatches = append(mismatches, ch.Message)
		}
	}
	return errs, mismatches
}

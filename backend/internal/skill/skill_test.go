package skill

import (
	"context"
	"errors"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
)

func newTestService(t *testing.T) *Service {
	t.Helper()
	db := storagetest.Gorm(t)
	return NewService(db)
}

func TestCreateValidates(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	if _, err := svc.Create(ctx, Input{Name: "磁盘排查", Description: "磁盘满", Content: "df -h"}); err != nil {
		t.Fatal(err)
	}
	bad := map[string]Input{
		"重名":     {Name: "磁盘排查", Description: "x", Content: "x"},
		"没有适用场景": {Name: "a", Content: "x"},
		"没有步骤":   {Name: "b", Description: "x"},
		"名字换行":   {Name: "c\nd", Description: "x", Content: "x"},
		"正文太长":   {Name: "e", Description: "x", Content: strings.Repeat("字", maxContentRunes+1)},
	}
	for name, in := range bad {
		if _, err := svc.Create(ctx, in); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s：应拒绝，得到 %v", name, err)
		}
	}
}

func TestUpdateCanDisable(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	sk, _ := svc.Create(ctx, Input{Name: "a", Description: "x", Content: "x"})
	off := false
	if _, err := svc.Update(ctx, sk.ID, Input{Name: "a2", Description: "y", Content: "z", Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(ctx, sk.ID)
	if got.Enabled || got.Name != "a2" || got.Content != "z" {
		t.Fatalf("修改没有保存：%+v", got)
	}
}

// 三层规则：全局停用的谁都不用；文件夹默认固定加载；会话可以指定和排除；其余自动匹配。
func TestResolveThreeLayers(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	mk := func(name string) *Skill {
		sk, err := svc.Create(ctx, Input{Name: name, Description: name + "的场景", Content: name + "的步骤"})
		if err != nil {
			t.Fatal(err)
		}
		return sk
	}
	folderSkill, folderExcluded, convSkill, autoSkill, disabled := mk("A"), mk("B"), mk("C"), mk("D"), mk("E")
	_, _ = svc.SetEnabled(ctx, disabled.ID, false, "")

	folderID := uint(7)
	_ = svc.SetFolderSkills(ctx, folderID, []uint{folderSkill.ID, folderExcluded.ID, disabled.ID})
	_ = svc.SetConversationMode(ctx, 1, folderExcluded.ID, ModeExclude)
	_ = svc.SetConversationMode(ctx, 1, convSkill.ID, ModeInclude)
	_ = svc.SetConversationMode(ctx, 1, disabled.ID, ModeInclude) // 全局停用的，会话里指定也不行

	res, err := svc.Resolve(ctx, Target{ConversationID: 1, FolderID: &folderID, FolderName: "存储"})
	if err != nil {
		t.Fatal(err)
	}
	var pinned []string
	for _, p := range res.Pinned {
		pinned = append(pinned, p.Skill.Name+":"+p.How)
	}
	if strings.Join(pinned, ",") != "A:folder,C:conversation" {
		t.Fatalf("固定加载应是 A（文件夹）和 C（会话），得到 %v", pinned)
	}
	if len(res.Candidates) != 1 || res.Candidates[0].ID != autoSkill.ID {
		t.Fatalf("自动候选应只有 D，得到 %+v", res.Candidates)
	}

	prompt := res.PromptSection("随便问问")
	for _, want := range []string{"A的步骤", "C的步骤", "文件夹「存储」默认", "- D：D的场景", "load_skill", "以工作规则为准"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("提示词里缺少 %q", want)
		}
	}
	for _, unwanted := range []string{"B的", "E的", "D的步骤"} {
		if strings.Contains(prompt, unwanted) {
			t.Errorf("提示词里不应有 %q", unwanted)
		}
	}

	recorder := evidence.NewRecorder()
	res.RecordPinned(recorder)
	if got := recorder.Skills(); len(got) != 2 || got[0].From != "存储" {
		t.Fatalf("固定加载的技能应记进用到的技能：%+v", got)
	}

	// 页面上的状态和计算结果一致。
	views, _ := svc.ConversationView(ctx, Target{ConversationID: 1, FolderID: &folderID})
	effects := map[string]string{}
	for _, v := range views {
		effects[v.Name] = v.Effect
	}
	want := map[string]string{"A": EffectPinned, "B": EffectOff, "C": EffectPinned, "D": EffectAuto, "E": EffectOff}
	for name, effect := range want {
		if effects[name] != effect {
			t.Errorf("%s 的效果应是 %s，得到 %s", name, effect, effects[name])
		}
	}

	// 恢复跟随：B 回到文件夹默认。
	_ = svc.SetConversationMode(ctx, 1, folderExcluded.ID, ModeInherit)
	res, _ = svc.Resolve(ctx, Target{ConversationID: 1, FolderID: &folderID})
	if len(res.Pinned) != 3 {
		t.Fatalf("恢复跟随后 B 应重新固定加载，得到 %d 个", len(res.Pinned))
	}

	// 删除技能时，文件夹和会话上的设置一起删掉。
	_ = svc.Delete(ctx, folderSkill.ID)
	if ids, _ := svc.FolderSkillIDs(ctx, folderID); len(ids) != 2 {
		t.Fatalf("删除技能后文件夹设置应少一个，得到 %v", ids)
	}
}

func TestNoSkillsNoPrompt(t *testing.T) {
	svc := newTestService(t)
	res, err := svc.Resolve(context.Background(), Target{ConversationID: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.PromptSection("x") != "" || len(res.LoadableDocs()) != 0 {
		t.Fatal("没有技能时不应往提示词里加东西，也不提供 load_skill")
	}
}

// 按关键词把和问题相关的候选标出来、排在前面；太泛的词（例如“告警”）不算。
func TestPromptMarksRelatedCandidates(t *testing.T) {
	res := &Resolution{Candidates: []Skill{
		{Name: "主机磁盘满排查", Description: "磁盘使用率高、No space left on device、DemoHostDiskHigh 告警"},
		{Name: "Pod 反复重启排查", Description: "Pod 反复重启、CrashLoopBackOff、OOMKilled"},
	}}
	prompt := res.PromptSection("demo-shop 命名空间里哪些 pod 不正常，为什么？")
	pod := strings.Index(prompt, "- Pod 反复重启排查：")
	disk := strings.Index(prompt, "- 主机磁盘满排查：")
	if pod < 0 || disk < 0 || pod > disk {
		t.Fatalf("相关的技能应排在前面：\n%s", prompt)
	}
	if !strings.Contains(prompt, "和本轮问题相关（问题里提到了：Pod）") || strings.Count(prompt, "和本轮问题相关（") != 1 {
		t.Fatalf("只有 Pod 那个技能应标为相关：\n%s", prompt)
	}

	// 英文词按单词开头匹配：“space”不能命中 namespace，“No”太短不算。
	if terms := relatedTerms("看看 namespace 里有没有 node 异常", res.Candidates[0]); len(terms) != 0 {
		t.Fatalf("不应命中：%v", terms)
	}

	// 告警自动调查的问题里带告警名，能命中；每个问题都有的“告警”不算命中。
	prompt = res.PromptSection("【告警自动调查】告警：DemoHostDiskHigh（级别 warning）")
	if !strings.Contains(prompt, "问题里提到了：DemoHostDiskHigh）") || strings.Count(prompt, "和本轮问题相关（") != 1 {
		t.Fatalf("应只按告警名命中磁盘技能：\n%s", prompt)
	}
}

// 版本号：改名称、适用场景或步骤才 +1，并把旧内容存进历史；只开关不加版本。
func TestUpdateKeepsVersions(t *testing.T) {
	svc := newTestService(t)
	ctx := context.Background()
	sk, err := svc.Create(ctx, Input{Name: "磁盘排查", Description: "磁盘满", Content: "df -h"})
	if err != nil || sk.Version != 1 || sk.Kind != "general" || sk.Status != "active" {
		t.Fatalf("新技能应是第 1 版：%+v %v", sk, err)
	}
	off := false
	if _, err := svc.Update(ctx, sk.ID, Input{Name: "磁盘排查", Description: "磁盘满", Content: "df -h", Enabled: &off}); err != nil {
		t.Fatal(err)
	}
	got, _ := svc.Get(ctx, sk.ID)
	if got.Version != 1 {
		t.Fatalf("只停用不应加版本：%d", got.Version)
	}
	if _, err := svc.Update(ctx, sk.ID, Input{Name: "磁盘排查", Description: "磁盘满", Content: "df -h\ndu -sh /var/*"}); err != nil {
		t.Fatal(err)
	}
	got, _ = svc.Get(ctx, sk.ID)
	versions, err := svc.Versions(ctx, sk.ID)
	if err != nil || got.Version != 2 || len(versions) != 1 || versions[0].Version != 1 || versions[0].Content != "df -h" {
		t.Fatalf("改步骤应变第 2 版、旧内容进历史：%d %+v %v", got.Version, versions, err)
	}
}

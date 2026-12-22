package cases

import "testing"

func TestSelect(t *testing.T) {
	all := []*Case{{ID: "A1", Suite: "full"}, {ID: "B1", Suite: "quick"}, {ID: "C1", Suite: "quick"}, {ID: "C2", Suite: "full"}}
	ids := func(list []*Case) (out []string) {
		for _, c := range list {
			out = append(out, c.ID)
		}
		return out
	}
	got, err := Select(all, "quick", nil)
	if err != nil || len(got) != 2 {
		t.Fatalf("快速套应该只有 B1、C1，实际 %v %v", ids(got), err)
	}
	if got, _ = Select(all, "full", nil); len(got) != 4 {
		t.Fatalf("完整套应该有 4 题，实际 %v", ids(got))
	}
	// 指定编号时只跑这些，不管属于哪一套；找到最后一个之后也不能把后面的题带进来。
	if got, _ = Select(all, "quick", []string{"A1"}); len(got) != 1 || got[0].ID != "A1" {
		t.Fatalf("--only A1 应该只有 A1，实际 %v", ids(got))
	}
	if _, err = Select(all, "quick", []string{"Z9"}); err == nil {
		t.Fatal("不存在的编号应该报错")
	}
}

func TestExpand(t *testing.T) {
	out, missing := Expand("kubectl -n ${app_ns} get deploy; curl ${app_url}", map[string]string{"app_ns": "demo-shop"})
	if out != "kubectl -n demo-shop get deploy; curl ${app_url}" || len(missing) != 1 || missing[0] != "app_url" {
		t.Fatalf("变量替换不对：%q %v", out, missing)
	}
}

func TestLessIDSortsNumerically(t *testing.T) {
	if !lessID("A2", "A10") || lessID("B1", "A9") {
		t.Fatal("编号排序应该按类别再按数字：A2 < A10，A9 < B1")
	}
}

func TestRealCaseSetsAreValid(t *testing.T) {
	for _, set := range []struct {
		dir   string
		count int
	}{
		{"../../cases/live", 20}, // 真实的多机环境，只读
		{"../../cases/demo", 29}, // 单机演示环境（examples/demo-env），单元测试拿它当样例
	} {
		all, err := LoadDir(set.dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(all) != set.count {
			t.Fatalf("%s 应该有 %d 题，实际 %d", set.dir, set.count, len(all))
		}
		for _, c := range all {
			if p := c.Validate(); len(p) > 0 {
				t.Errorf("%s %s：%v", set.dir, c.ID, p)
			}
		}
	}
}

package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/evidence"
	"github.com/zed123-hub/simpleops-agent/internal/inventory"
	"github.com/zed123-hub/simpleops-agent/internal/storage/storagetest"
	"github.com/zed123-hub/simpleops-agent/internal/vendordocs"
)

// newTestVendorDocs 建一个指向模拟官方站点（https）的联网资料服务，按 settings 保存。
func newTestVendorDocs(t *testing.T, settings vendordocs.Settings) *vendordocs.Service {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("/CHANGES", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, "Changes with web 1.10.0\n\n    *) Change: TLS 1.0 off.\n\nChanges with web 1.9.2\n\n    *) Bugfix: timeout.\n")
	})
	official := httptest.NewTLSServer(mux)
	t.Cleanup(official.Close)
	svc, err := vendordocs.New(context.Background(), storagetest.Gorm(t), vendordocs.Config{
		GitHubAPI: official.URL, OSVAPI: official.URL, HTTPClient: official.Client(),
		Builtins: []vendordocs.Source{{ID: "web", Name: "Web", Aliases: []string{"webd"}, Changelog: official.URL + "/CHANGES", Heading: `^Changes with web (?P<v>\S+)`}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Save(context.Background(), settings, "admin"); err != nil {
		t.Fatal(err)
	}
	return svc
}

func buildVendorToolset(t *testing.T, vd *vendordocs.Service, unattended bool) (*Toolset, *evidence.Recorder) {
	t.Helper()
	inv, err := inventory.Parse([]byte(mcpTestInventory))
	if err != nil {
		t.Fatal(err)
	}
	recorder := evidence.NewRecorder()
	ts, err := Build(context.Background(), Deps{Inventory: inv, VendorDocs: vd},
		Turn{Scope: inventory.Scope{ProjectID: "demo", Environment: "dev"}, Recorder: recorder, Unattended: unattended})
	if err != nil {
		t.Fatal(err)
	}
	return ts, recorder
}

func TestLookupVendorDocsRecordsEvidence(t *testing.T) {
	ts, recorder := buildVendorToolset(t, newTestVendorDocs(t, vendordocs.Settings{Enabled: true}), false)
	tl := findTool(t, ts, NameLookupVendorDocs)
	if tl == nil || !ts.VendorDocs {
		t.Fatal("打开总开关后有人看着的对话里应提供 lookup_vendor_docs（提示词据此加规则）")
	}
	info, _ := tl.Info(context.Background())
	if !strings.Contains(info.Desc, "可以查的软件：web") {
		t.Fatalf("工具说明里要列出启用的软件：%s", info.Desc)
	}

	run := func(args string) Output {
		raw, err := tl.InvokableRun(context.Background(), args)
		if err != nil {
			t.Fatal(err)
		}
		var out Output
		if err := json.Unmarshal([]byte(raw), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	out := run(`{"product":"webd","kind":"releases","from_version":"1.9.0","to_version":"1.10.0"}`)
	data, _ := json.Marshal(out.Data)
	if out.Status != "ok" || !strings.Contains(string(data), "TLS 1.0 off") {
		t.Fatalf("别名也能认出软件，取到两个版本的说明：%+v %s", out, data)
	}
	items := recorder.All()
	last := items[len(items)-1]
	if last.Kind != evidence.KindVendorDoc || last.Title != "外部官方资料：Web 1.9.0 → 1.10.0 发布说明" ||
		last.LinkLabel != "打开官方原文" || !strings.Contains(last.Detail, "读过的官方地址") {
		t.Fatalf("应记一条外部官方资料证据：%+v", last)
	}

	out = run(`{"product":"web","from_version":"10.0.0.1"}`)
	if out.Status != "denied" {
		t.Fatalf("像 IP 的版本号不出站：%+v", out)
	}
	out = run(`{"product":"mysql","from_version":"8.0.36"}`)
	if out.Status != "denied" {
		t.Fatalf("目录里没启用的软件不出站：%+v", out)
	}
}

func TestLookupVendorDocsOnlyWhenAllowed(t *testing.T) {
	if ts, _ := buildVendorToolset(t, nil, false); findTool(t, ts, NameLookupVendorDocs) != nil || ts.VendorDocs {
		t.Fatal("没有联网资料服务时不提供工具")
	}
	if ts, _ := buildVendorToolset(t, newTestVendorDocs(t, vendordocs.Settings{}), false); findTool(t, ts, NameLookupVendorDocs) != nil {
		t.Fatal("默认关：不提供工具")
	}
	on := newTestVendorDocs(t, vendordocs.Settings{Enabled: true})
	if ts, _ := buildVendorToolset(t, on, true); findTool(t, ts, NameLookupVendorDocs) != nil {
		t.Fatal("只开总开关时，无人值守（任务、自动调查）不提供工具")
	}
	both := newTestVendorDocs(t, vendordocs.Settings{Enabled: true, Unattended: true})
	if ts, _ := buildVendorToolset(t, both, true); findTool(t, ts, NameLookupVendorDocs) == nil {
		t.Fatal("两个开关都开时无人值守也提供")
	}
	none := newTestVendorDocs(t, vendordocs.Settings{Enabled: true, Disabled: []string{"web"}})
	if ts, _ := buildVendorToolset(t, none, false); findTool(t, ts, NameLookupVendorDocs) != nil {
		t.Fatal("来源全部停用时不提供工具")
	}
}

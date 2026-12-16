package kbapi

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
)

// contractFile 是和知识库平台共用的接口样例（两个仓库各放一份一模一样的，见 contract/README.md）。
const contractFile = "../../../contract/knowledge-api.json"

func loadContract(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(contractFile)
	if err != nil {
		t.Fatal(err)
	}
	var fx map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("%s 不是合法的 JSON：%v", contractFile, err)
	}
	return fx
}

func generic(t *testing.T, raw []byte) any {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

// subset 检查 got 里的每个字段在 want 里都有、值也一样（want 可以多出 Agent 不用的字段）。
func subset(path string, got, want any) error {
	switch g := got.(type) {
	case map[string]any:
		w, ok := want.(map[string]any)
		if !ok {
			return fmt.Errorf("%s：Agent 当成对象，样例里不是", path)
		}
		for k, gv := range g {
			wv, ok := w[k]
			if !ok {
				return fmt.Errorf("%s.%s：Agent 读这个字段，样例（知识库平台的回答）里没有", path, k)
			}
			if err := subset(path+"."+k, gv, wv); err != nil {
				return err
			}
		}
	case []any:
		w, ok := want.([]any)
		if !ok || len(w) != len(g) {
			return fmt.Errorf("%s：数组和样例对不上", path)
		}
		for i := range g {
			if err := subset(fmt.Sprintf("%s[%d]", path, i), g[i], w[i]); err != nil {
				return err
			}
		}
	default:
		if !reflect.DeepEqual(got, want) {
			return fmt.Errorf("%s：Agent 读到 %v，样例是 %v（字段类型或名字对不上）", path, got, want)
		}
	}
	return nil
}

// TestContractResponses：Agent 解析知识库平台的回答时，用到的每个字段名字、类型都和样例一致。
// 失败说明接口格式变了：先确认 contract/knowledge-api.json 和 simpleops-knowledge 仓库里的一样，再改 kbapi 的结构。
func TestContractResponses(t *testing.T) {
	fx := loadContract(t)
	responses := map[string]any{
		"info":              new(Info),
		"mcp_search_output": new(SearchOutput),
		"mcp_fetch_output":  new(FetchOutput),
		"document":          new(DocumentView),
		"documents": new(struct {
			Documents []DocumentSummary `json:"documents"`
		}),
		"versions": new(struct {
			Versions []Version `json:"versions"`
		}),
		"folders": new(struct {
			Folders []Folder `json:"folders"`
		}),
		"folder":                  new(Folder),
		"save_result":             new(SaveResult),
		"incident_draft_response": new(IncidentDraftResponse),
		"error":                   new(ErrorResponse),
		"sensitive_error":         new(ErrorResponse),
	}
	for name, out := range responses {
		raw, ok := fx[name]
		if !ok {
			t.Errorf("样例里没有 %s", name)
			continue
		}
		if err := json.Unmarshal(raw, out); err != nil {
			t.Errorf("%s：Agent 解析不了样例：%v", name, err)
			continue
		}
		again, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if err := subset(name, generic(t, again), generic(t, raw)); err != nil {
			t.Error(err)
		}
	}
}

// TestContractRequests：Agent 发出的请求和样例一模一样（字段名、类型都对，也没有少字段）。
func TestContractRequests(t *testing.T) {
	fx := loadContract(t)
	requests := map[string]any{
		"mcp_search_input":        new(SearchInput),
		"mcp_fetch_input":         new(FetchInput),
		"create_document_request": new(CreateDocumentRequest),
		"save_content_request":    new(SaveContentRequest),
		"create_folder_request":   new(CreateFolderRequest),
		"rename_folder_request":   new(RenameFolderRequest),
		"incident_draft_request":  new(IncidentDraftRequest),
	}
	for name, out := range requests {
		raw, ok := fx[name]
		if !ok {
			t.Errorf("样例里没有 %s", name)
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(out); err != nil {
			t.Errorf("%s：样例里有 Agent 不发的字段：%v", name, err)
			continue
		}
		again, err := json.Marshal(out)
		if err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(generic(t, again), generic(t, raw)) {
			t.Errorf("%s：Agent 发的请求和样例不一样\n样例：%s\nAgent：%s", name, raw, again)
		}
	}
}

// TestContractErrorMessages：Agent 按错误原文认出是哪种错，原文要和知识库平台的一致。
func TestContractErrorMessages(t *testing.T) {
	fx := loadContract(t)
	var msgs map[string]string
	if err := json.Unmarshal(fx["error_messages"], &msgs); err != nil {
		t.Fatal(err)
	}
	want := map[string]error{
		"name_taken":         ErrNameTaken,
		"folder_not_found":   ErrFolderNotFound,
		"document_not_found": ErrDocumentNotFound,
		"version_not_found":  ErrVersionNotFound,
		"no_file":            ErrNoFile,
	}
	if len(msgs) != len(want) || len(KnownErrors) != len(want) {
		t.Errorf("error_messages、KnownErrors 都应该正好有 %d 条：样例 %d 条，KnownErrors %d 条", len(want), len(msgs), len(KnownErrors))
	}
	for key, err := range want {
		if msgs[key] != err.Error() {
			t.Errorf("error_messages.%s：样例是 %q，Agent 是 %q", key, msgs[key], err.Error())
		}
	}
}

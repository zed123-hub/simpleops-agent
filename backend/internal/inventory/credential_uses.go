package inventory

import "encoding/json"

// CredentialUse 是资源登记里用到某个凭据的一处，给“凭据和令牌”列表显示“谁在用”，删之前心里有数。
type CredentialUse struct {
	Scope string `json:"scope"` // 项目/环境，例如 default/dev
	Kind  string `json:"kind"`  // host、middleware、mcp_server、alert_source
	ID    string `json:"id"`
	Name  string `json:"name,omitempty"`
}

// CredentialUses 找出资源登记里引用了这些凭据的资源，键是引用（file:… / env:…）。
// 值等于引用、或是“Bearer <引用>”这类带前缀的写法都算。逐个资源把所有字符串字段都看一遍，
// 以后资源加了新的凭据字段也照样找得到。
func (inv *Inventory) CredentialUses(refs []string) map[string][]CredentialUse {
	want := map[string]bool{}
	for _, ref := range refs {
		if ref != "" {
			want[ref] = true
		}
	}
	out := map[string][]CredentialUse{}
	if len(want) == 0 {
		return out
	}
	file := inv.current()
	for _, project := range file.Projects {
		for _, env := range project.Environments {
			scope := project.ID + "/" + env.ID
			check := func(kind, id, name string, item any) {
				raw, err := json.Marshal(item)
				if err != nil {
					return
				}
				var value any
				if json.Unmarshal(raw, &value) != nil {
					return
				}
				seen := map[string]bool{}
				eachString(value, func(s string) {
					_, ref := SplitSecretHeader(s)
					if want[ref] && !seen[ref] {
						seen[ref] = true
						out[ref] = append(out[ref], CredentialUse{Scope: scope, Kind: kind, ID: id, Name: name})
					}
				})
			}
			for _, h := range env.Hosts {
				check("host", h.ID, h.Name, h)
			}
			for _, m := range env.Middlewares {
				check("middleware", m.ID, m.Name, m)
			}
			for _, s := range env.MCPServers {
				check("mcp_server", s.ID, s.Name, s)
			}
			for _, a := range env.AlertSources {
				check("alert_source", a.ID, a.Name, a)
			}
		}
	}
	return out
}

// eachString 对 JSON 值里的每个字符串（含对象的值、数组的元素）调用 fn。
func eachString(value any, fn func(string)) {
	switch v := value.(type) {
	case string:
		fn(v)
	case []any:
		for _, item := range v {
			eachString(item, fn)
		}
	case map[string]any:
		for _, item := range v {
			eachString(item, fn)
		}
	}
}

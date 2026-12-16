package knowledge

import (
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/inventory"
)

func TestResolveTarget(t *testing.T) {
	shop := KBProject{ID: "shop", Environments: []KBEnvironment{{ID: "dev"}, {ID: "prd"}}}
	other := KBProject{ID: "other", Environments: []KBEnvironment{{ID: "dev"}}}
	scope := func(env string) inventory.Scope { return inventory.Scope{ProjectID: "default", Environment: env} }

	cases := []struct {
		name     string
		v        saved
		projects []KBProject
		known    bool
		env      string
		want     Target
		problem  bool
	}{
		// 令牌只能看到一个项目：Agent 的项目 ID 不一样也自动用它；同 ID 的环境库自动对上，没有的只查通用库
		{"auto one project, same env", saved{}, []KBProject{shop}, true, "dev", Target{Project: "shop", Library: "dev"}, false},
		{"auto one project, no such env", saved{}, []KBProject{shop}, true, "prod", Target{Project: "shop"}, false},
		// 选过项目和环境库
		{"chosen library", saved{Project: "shop", Libraries: map[string]string{"prod": "prd"}}, []KBProject{shop, other}, true, "prod",
			Target{Project: "shop", Library: "prd", Chosen: true}, false},
		{"only common", saved{Project: "shop", Libraries: map[string]string{"dev": NoLibrary}}, []KBProject{shop}, true, "dev",
			Target{Project: "shop", Chosen: true}, false},
		// 选的环境库没了：只查通用库并说明
		{"chosen library gone", saved{Project: "shop", Libraries: map[string]string{"dev": "old"}}, []KBProject{shop}, true, "dev",
			Target{Project: "shop", Chosen: true}, true},
		// 几个项目、没有同 ID 的，又没选：提示去选
		{"ambiguous", saved{}, []KBProject{shop, other}, true, "dev", Target{Project: "default"}, true},
		// 连不上知识库平台：按同 ID
		{"unknown", saved{}, nil, false, "dev", Target{Project: "default", Library: "dev"}, false},
	}
	for _, c := range cases {
		got := resolveTarget(c.v, c.projects, c.known, scope(c.env))
		if (got.Problem != "") != c.problem {
			t.Errorf("%s：问题说明 %q", c.name, got.Problem)
		}
		got.Problem = ""
		if got != c.want {
			t.Errorf("%s：想要 %+v，得到 %+v", c.name, c.want, got)
		}
	}
}

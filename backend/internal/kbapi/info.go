package kbapi

// Info 是知识库平台 GET /api/v1/info 的回答：Agent 接知识库时用它确认地址和令牌、列出令牌能看到的项目。
type Info struct {
	Product   string    `json:"product"` // 固定是 simpleops-knowledge
	Version   string    `json:"version"`
	PublicURL string    `json:"public_url"` // 用户浏览器打开知识库平台的地址（侧栏“知识库”跳过去）
	Principal Principal `json:"principal"`
	// Projects 是令牌能看到的项目：每个项目一个通用库，每个环境一个环境库。
	Projects []Project `json:"projects"`
}

// Principal 是知识库平台认出的调用者（接口令牌）。
type Principal struct {
	Name     string   `json:"name"`
	Role     string   `json:"role"`
	Projects []string `json:"projects,omitempty"` // 令牌限定的项目（空 = 不限）
}

// Project 是知识库平台上的一个项目和它的环境库。
type Project struct {
	ID           string        `json:"id"`
	Name         string        `json:"name"`
	Description  string        `json:"description,omitempty"`
	Environments []Environment `json:"environments"`
}

// Environment 是项目下的一个环境库。
type Environment struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Color string `json:"color,omitempty"`
}

// HasEnvironment 报告项目下有没有这个环境库。
func (p *Project) HasEnvironment(id string) bool {
	for _, e := range p.Environments {
		if e.ID == id {
			return true
		}
	}
	return false
}

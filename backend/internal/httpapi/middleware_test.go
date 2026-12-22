package httpapi

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRouteAction(t *testing.T) {
	cases := map[string]string{
		"PUT /inventory":                   "inventory.update",
		"PUT /model/profiles/:id/default":  "model.profiles.default.update",
		"PUT /model/profiles/:id/query":    "model.profiles.query.update",
		"DELETE /model/query":              "model.query.delete",
		"DELETE /knowledge/eval-cases/:id": "knowledge.eval-cases.delete",
		"POST /incidents/:id/investigate":  "incidents.investigate.create",
	}
	for route, want := range cases {
		if got := routeAction(route); got != want {
			t.Errorf("routeAction(%q) = %q，期望 %q", route, got, want)
		}
	}
}

// 网页带的界面语言头决定这一轮答复的语言；不带或认不出的按中文。
func TestChatActorLanguage(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for header, want := range map[string]string{"en": "en", "en-GB": "en", "zh-CN": "", "": "", "fr": ""} {
		c, _ := gin.CreateTestContext(httptest.NewRecorder())
		c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/conversations/1/messages", nil)
		if header != "" {
			c.Request.Header.Set(LanguageHeader, header)
		}
		if got := chatActor(c).Language; got != want {
			t.Errorf("%s: %q 时得到 %q，应为 %q", LanguageHeader, header, got, want)
		}
	}
}

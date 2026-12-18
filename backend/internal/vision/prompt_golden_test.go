package vision

import (
	"testing"

	"github.com/zed123-hub/simpleops-agent/internal/prompts/prompttest"
)

// 提示词快照：图片理解的系统提示词和随图片发的说明。
func TestVisionPromptGolden(t *testing.T) {
	prompttest.Golden(t, "vision-system", systemPrompt)
	prompttest.Golden(t, "vision-user-bare", userPrompt("  "))
	prompttest.Golden(t, "vision-user-hint", userPrompt(" 这是值班手册第 3 页的图。 "))
}

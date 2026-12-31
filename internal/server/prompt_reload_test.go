package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"okhuman/internal/config"
	"okhuman/internal/llm"
	"okhuman/internal/prompt"
)

// 提示词热更新的**接线**：重载之后，组装请求用的 system 必须跟着变。
// Manager 内部那段有 internal/context 的测试钉；这条钉的是 configpatch 里两处
// a.CM().SetSystemPrompt —— 删掉任一处，/prompts/reload 照样 200、照样返回文件
// 清单，只有组装用的提示词停在旧值，此前没有任何测试会红（小邻）。
func TestReloadPromptReachesComposedRequest(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	a := CreateAgentState(cfg, llm.NewFakeLLM(nil), "出厂提示词", []PromptFileInfo{}, true, "")

	dir := t.TempDir()
	marker := "提示词标记-AAA"
	if err := os.WriteFile(filepath.Join(dir, "01-a.md"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	a.PromptDir = dir
	if got := reloadAgentPrompt(a); got.Fallback {
		t.Fatalf("有 .md 却报 Fallback：%+v", got)
	}
	if sp, _ := a.CM().Compose()[0].Content.(string); !strings.Contains(sp, marker) {
		t.Fatalf("重载没到组装请求（正常分支的 CM().SetSystemPrompt 被删了？）：%q", sp)
	}

	// 提示词目录读不到（被删/路径错）：回落到出厂默认，同样必须走到 CM。
	a.PromptDir = filepath.Join(dir, "no-such-dir")
	if got := reloadAgentPrompt(a); !got.Fallback {
		t.Fatalf("目录不存在应 Fallback：%+v", got)
	}
	if sp, _ := a.CM().Compose()[0].Content.(string); !strings.Contains(sp, prompt.DefaultSystemPrompt) {
		t.Fatalf("回落出厂提示词没到组装请求（ReadDir 失败分支的 CM().SetSystemPrompt 被删了？）：%q", sp)
	}
}

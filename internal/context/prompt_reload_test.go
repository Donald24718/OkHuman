package context

import (
	"strings"
	"testing"

	"okhuman/internal/types"
)

// 系统提示词只有一份可读副本（context.Manager 那份）：热更新之后组装请求里的 system
// 必须是新值。删掉 Agent 里那份只写不读的副本不改变行为，这条就是这类"第二份拷贝"
// 的钉子——两份一旦各自更新，这里先红。
func TestSetSystemPromptReachesComposedRequest(t *testing.T) {
	m := snManager(t, nil)
	m.AddMessage(&types.RawEntry{Role: "user", Content: "你好"})
	sp0, _ := m.Compose()[0].Content.(string)
	if !strings.Contains(sp0, "系统提示") {
		t.Fatalf("初始 system 里没有原提示词：%q", sp0)
	}
	m.SetSystemPrompt("改后的系统提示词")
	sp1, _ := m.Compose()[0].Content.(string)
	if !strings.Contains(sp1, "改后的系统提示词") {
		t.Fatalf("SetSystemPrompt 没落到组装请求里：%q", sp1)
	}
}

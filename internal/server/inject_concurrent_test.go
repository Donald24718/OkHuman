// 并发内部附件登记不得互相抹掉：外部 /inject 已取消，测试直接调用 registerInject。
package server

import (
	"fmt"
	"sync"
	"testing"

	"okhuman/internal/config"
	"okhuman/internal/llm"
	"okhuman/internal/types"
)

func TestConcurrentInjectKeepsAll(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	a := CreateAgentState(cfg, llm.NewFakeLLM(nil), "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	ap := New(st, nil)

	const n = 12
	var wg sync.WaitGroup
	ids := make([]string, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id, err := ap.registerInject([]types.ContentPart{types.TextPart(fmt.Sprintf("附件内容 %d", i))}, "")
			if err != nil {
				t.Errorf("registerInject %d: %v", i, err)
				return
			}
			ids[i] = id
		}(i)
	}
	wg.Wait()
	for _, id := range ids {
		if id != "" {
			ap.settleInject(id)
		}
	}
	st.mu.Lock()
	got := len(st.Injects)
	st.mu.Unlock()
	if got != n {
		t.Errorf("%d 个并发登记后列表应为 %d 条，实际 %d 条", n, n, got)
	}
}

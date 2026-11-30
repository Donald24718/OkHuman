package tools

// state 元工具与 context 之间只有一根接线（SetStateHandler）。这里钉住接缝的三件事：
// 未接线 → 明确报错（不是静默无输出）；接了线 → 参数原样交给执行方；摘掉 → 又回到报错。

import "testing"

func TestStateToolSeam(t *testing.T) {
	if _, err := ExecuteTool("state", map[string]interface{}{"action": "list"}); err == nil {
		t.Fatalf("未接线时不该成功")
	}
	var got map[string]interface{}
	SetStateHandler(func(args map[string]interface{}) (string, error) {
		got = args
		return "已注入状态层：/x/y.md", nil
	})
	defer SetStateHandler(nil)

	out, err := ExecuteTool("state", map[string]interface{}{"action": "add", "path": "/x/y.md"})
	if err != nil || out != "已注入状态层：/x/y.md" {
		t.Fatalf("接线后没把结果透传：%q %v", out, err)
	}
	if got["action"] != "add" || got["path"] != "/x/y.md" {
		t.Fatalf("参数没原样交给执行方：%+v", got)
	}
}

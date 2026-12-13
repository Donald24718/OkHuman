// 压缩轮的"不带思考"必须在线上成立。这个引擎只认 chat_template_kwargs 里的
// enable_thinking（serve/qwen4_dialect.py 的 template_kwargs 把它规范化后交给
// chat_template.jinja；serve/frontend.py 的注释写明这是 vLLM/llama.cpp 的约定）。
// 键名拼错、或者多带一个 reasoning_effort 把它顶掉，都是"以为关了其实没关"，
// 只能在请求体这一层看见。
package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"okhuman/internal/types"
)

func captureSrv(t *testing.T, got *map[string]interface{}) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(got); err != nil {
			t.Errorf("请求体不是合法 JSON：%v", err)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
}

func TestNoThinkingRequestOnTheWire(t *testing.T) {
	var got map[string]interface{}
	srv := captureSrv(t, &got)
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m"})
	msgs := []types.Message{{Role: "system", Content: "s"}, {Role: "user", Content: "u"}}
	if _, err := c.CompleteStreamNoThinking(context.Background(), msgs, nil, 5000); err != nil {
		t.Fatal(err)
	}
	kt, ok := got["chat_template_kwargs"].(map[string]interface{})
	if !ok {
		t.Fatalf("请求里没有 chat_template_kwargs：%v", got)
	}
	if kt["enable_thinking"] != false {
		t.Errorf("enable_thinking 必须是 false，实际 %v", kt["enable_thinking"])
	}
	for _, bad := range []string{"tools", "tool_choice", "reasoning_effort"} {
		if _, ok := got[bad]; ok {
			t.Errorf("压缩轮请求不该带 %s（带了就给了模型可模仿的工具形状，或与关思考冲突）", bad)
		}
	}
}

// 对照：普通调用不受影响，默认照常思考。
func TestOrdinaryStreamDoesNotDisableThinking(t *testing.T) {
	var got map[string]interface{}
	srv := captureSrv(t, &got)
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m"})
	if _, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "u"}}, nil, nil, 5000); err != nil {
		t.Fatal(err)
	}
	if _, ok := got["chat_template_kwargs"]; ok {
		t.Errorf("普通轮不该带 chat_template_kwargs：%v", got["chat_template_kwargs"])
	}
}

// 任何轮都不该带 chat_template_kwargs。这个引擎只认它里面的 enable_thinking
// （serve/qwen4_dialect.py 的 template_kwargs 规范化后交给 chat_template.jinja），
// 所以"偷偷关了思考"只能在这一层看见。2026-12-23 压缩轮不再关思考，
// 原本钉"压缩轮带 enable_thinking=false"的用例随之删掉；这条是剩下的那一半。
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

// 普通调用不带任何 chat_template_kwargs（含工具声明照常带）。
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

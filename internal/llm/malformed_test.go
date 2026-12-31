package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"okhuman/internal/types"
)

// sseUpstream 按给定行序吐 SSE 的假上游（每行后补空行，模拟真实分帧）
func sseUpstream(t *testing.T, lines []string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fl, _ := w.(http.Flusher)
		for _, l := range lines {
			fmt.Fprint(w, l+"\n\n")
			if fl != nil {
				fl.Flush()
			}
		}
	}))
}

// TestMalformedFramesCounted（2026-10-18 复查修 2）：旧实现把解析不出来的帧直接跳过，
// 不计数不日志不报错——回复少了一截永远查不出原因。现在：少量畸形帧照常返回，
// 但计数带出 + 明细进日志。
func TestMalformedFramesCounted(t *testing.T) {
	lines := []string{
		`data: {"choices":[{"delta":{"content":"前半"}}]}`,
		`data: {这不是 json`,
		`data: {"choices":[{"delta":`, // 被截断的半行
		`data: ][明显坏帧[`,
		`data: {"choices":[{"delta":{"content":"后半"}}]}`,
		`data: [DONE]`,
	}
	srv := sseUpstream(t, lines)
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m", TimeoutMS: 5000, StreamIdleMS: 3000})
	var logged []string
	c.SetLogger(func(m string) { logged = append(logged, m) })

	resp, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil, nil, 3000)
	if err != nil {
		t.Fatalf("少量畸形帧不该终止本轮：%v", err)
	}
	if resp.BadFrames != 3 {
		t.Fatalf("BadFrames 应为 3，得 %d", resp.BadFrames)
	}
	if resp.Content != "前半后半" {
		t.Fatalf("正常帧内容不该被牵连：%q", resp.Content)
	}
	if len(logged) != 3 {
		t.Fatalf("畸形帧明细日志应 3 条，得 %d：%v", len(logged), logged)
	}
}

// TestMalformedFramesFatal：畸形帧多到阈值 = 上游在持续吐读不懂的东西，
// 继续跑只会得到一条"少了不知道多少"的回复 → 必须明确报错终止本轮。
func TestMalformedFramesFatal(t *testing.T) {
	lines := make([]string, 0, maxMalformedFrames+4)
	lines = append(lines, `data: {"choices":[{"delta":{"content":"开头"}}]}`)
	for i := 0; i < maxMalformedFrames+5; i++ {
		lines = append(lines, fmt.Sprintf(`data: {坏帧%d 不是json`, i))
	}
	srv := sseUpstream(t, lines)
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m", TimeoutMS: 5000, StreamIdleMS: 3000})
	logCount := 0
	c.SetLogger(func(m string) { logCount++ })

	_, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil, nil, 3000)
	if err == nil {
		t.Fatal("畸形帧超阈值必须报错，却正常返回了")
	}
	var mse *MalformedStreamError
	if !errors.As(err, &mse) {
		t.Fatalf("应为 MalformedStreamError，得 %T: %v", err, err)
	}
	if mse.Count < maxMalformedFrames {
		t.Fatalf("Count=%d 应达阈值 %d", mse.Count, maxMalformedFrames)
	}
	if logCount > malformedLogLimit+1 {
		t.Fatalf("明细日志应限流（≤%d+收尾一条），得 %d", malformedLogLimit, logCount)
	}
}

// 2026-12-21 二轮 B2：base_url 写成带尾斜杠的，不能拼出 //chat/completions
// （多数后端容忍，严格代理直接 404）。剪斜杠在客户端入口做一次，不每次请求补。
func TestBaseURLTrailingSlashIsNotDoubled(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL + "/v1/", Model: "m"})
	if _, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil, func(types.Delta) {}, 5000); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/chat/completions" {
		t.Fatalf("请求路径不对（双斜杠或丢了段）：%q", got)
	}
}

// 多个尾斜杠也一次剪净（`http://h/v1//` 仍会拼出 //chat/completions）。
func TestBaseURLMultipleTrailingSlashes(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.URL.Path
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL + "/v1//", Model: "m"})
	if _, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "hi"}}, nil, func(types.Delta) {}, 5000); err != nil {
		t.Fatal(err)
	}
	if got != "/v1/chat/completions" {
		t.Fatalf("双尾斜杠没剪净：%q", got)
	}
}

// TestMalformedFramesSummaryLogged（2026-12-21 三轮）：明细日志有上限（malformedLogLimit），
// 超上限后必须还能看到"一共丢了多少"。这条同时钉住汇总日志本身——它上一轮没有测试，
// 把代码撤掉测试全绿，等于"改错没人知道"（.3:8451 与 .2:8453 各自独立指出）。
func TestMalformedFramesSummaryLogged(t *testing.T) {
	n := malformedLogLimit + 2 // 超过明细上限、未达终止上限
	lines := []string{`data: {"choices":[{"delta":{"content":"开头"}}]}`}
	for i := 0; i < n; i++ {
		lines = append(lines, fmt.Sprintf("data: {坏帧%d 非json", i))
	}
	lines = append(lines, `data: {"choices":[{"delta":{"content":"结尾"}}]}`, `data: [DONE]`)
	srv := sseUpstream(t, lines)
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m", TimeoutMS: 5000, StreamIdleMS: 3000})
	var logged []string
	c.SetLogger(func(m string) { logged = append(logged, m) })
	resp, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil, nil, 3000)
	if err != nil {
		t.Fatalf("未达终止上限不该报错：%v", err)
	}
	if resp.BadFrames != n {
		t.Fatalf("BadFrames=%d，期望 %d", resp.BadFrames, n)
	}
	want := fmt.Sprintf("畸形帧共 %d 条", n)
	var hit bool
	for _, l := range logged {
		if strings.Contains(l, want) {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("超明细上限后必须打一条总数汇总（应含 %q）：%v", want, logged)
	}
}

// TestFinishReasonLengthLogged：被 max_tokens 掐断要留痕，正常收笔不该留痕。
// 不记的话上游设了小 max_tokens 或模型话说到一半被截，看起来都像"它主动收笔"。
func TestFinishReasonLengthLogged(t *testing.T) {
	run := func(t *testing.T, reason string) []string {
		t.Helper()
		lines := []string{
			`data: {"choices":[{"delta":{"content":"说了一半"}}]}`,
			`data: {"choices":[{"delta":{},"finish_reason":"` + reason + `"}]}`,
			`data: [DONE]`,
		}
		srv := sseUpstream(t, lines)
		defer srv.Close()
		c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m", TimeoutMS: 5000, StreamIdleMS: 3000})
		var logged []string
		c.SetLogger(func(m string) { logged = append(logged, m) })
		if _, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil, nil, 3000); err != nil {
			t.Fatalf("流不该报错：%v", err)
		}
		return logged
	}
	var hit bool
	for _, l := range run(t, "length") {
		if strings.Contains(l, "finish_reason=length") {
			hit = true
		}
	}
	if !hit {
		t.Fatalf("finish_reason=length 必须留一行日志（这条输出没说完，不记就成了模型主动收笔）")
	}
	for _, l := range run(t, "stop") {
		if strings.Contains(l, "max_tokens 截断") {
			t.Fatalf("正常收笔不该出现截断日志：%v", l)
		}
	}
}

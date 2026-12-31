package llm

// 2026-12-30 六项之 3 与之 4：
//   3 = HTTP 200 但响应不是一条可读的流 → 协议错，不能产出空回复进会话；
//   4 = 空闲定时器换代：已经到期的旧回调不能把"刚收到数据"的请求判成空闲超时。
import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"okhuman/internal/types"
)

func rawUpstream(t *testing.T, contentType, body string) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if contentType != "" {
			w.Header().Set("Content-Type", contentType)
		}
		_, _ = fmt.Fprint(w, body)
	}))
}

// TestNonStreamBodyIsProtocolError：网关把上游的错误页/普通 JSON 挂在 200 上、空 body ——
// 旧实现不报错，返回一个空 Response，agent 当"无工具的正常回复"收笔：会话里多出一条空
// assistant，人只看到"它没说话"。现在必须明确报错、本轮终止。
func TestNonStreamBodyIsProtocolError(t *testing.T) {
	for _, tc := range []struct {
		name        string
		contentType string
		body        string
		wantSnippet string
	}{
		{"代理错误页", "text/html", "<html><body>502 Bad Gateway</body></html>", "502 Bad Gateway"},
		{"非流式 JSON", "application/json", `{"choices":[{"message":{"content":"不是流"},"finish_reason":"stop"}]}`, ""},
		{"空 body", "text/event-stream", "", ""},
		{"只有注释帧", "text/event-stream", ": ping\n\n: ping\n\n", ""},
		{"不带 content-type 的 HTML", "", "<html>网关挂了</html>", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := rawUpstream(t, tc.contentType, tc.body)
			defer srv.Close()
			c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m", TimeoutMS: 5000, StreamIdleMS: 3000})
			var gotDelta bool
			resp, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil,
				func(types.Delta) { gotDelta = true }, 3000)
			if err == nil {
				t.Fatalf("可读的流都没有，不该正常返回：%+v", resp)
			}
			var nse *NotStreamError
			if !errors.As(err, &nse) {
				t.Fatalf("应为 NotStreamError，得 %T: %v", err, err)
			}
			if tc.wantSnippet != "" && !strings.Contains(nse.Snippet, tc.wantSnippet) {
				t.Errorf("错误里要带上代理给的那一小段（否则只知道协议不对，不知道谁在骗人）：%q", nse.Error())
			}
			if resp != nil {
				t.Errorf("协议错不该带出 Response：%+v", resp)
			}
			if gotDelta {
				t.Errorf("不该有 delta 推给调用方")
			}
		})
	}
}

// TestAllFramesUnreadableIsMalformed：帧有 data: 形状但一帧都解析不出来（且未达阈值）——
// 这同样不是"模型没话说"，而是上游在吐我们读不懂的内容，走 MalformedStreamError。
func TestAllFramesUnreadableIsMalformed(t *testing.T) {
	srv := rawUpstream(t, "text/event-stream", "data: {半截\n\ndata: ][坏\n\n")
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m", TimeoutMS: 5000, StreamIdleMS: 3000})
	_, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil, nil, 3000)
	var mse *MalformedStreamError
	if !errors.As(err, &mse) {
		t.Fatalf("应为 MalformedStreamError，得 %T: %v", err, err)
	}
	if mse.Count != 2 {
		t.Errorf("Count=%d，期望 2", mse.Count)
	}
}

// TestDoneMarkerAloneIsNotProtocolError：只有 [DONE] 是合法的空流（上游确实按协议收笔了），
// 与"读不到协议"要分开——这条钉住边界，别把判定扩大到把空回复也报成协议错。
func TestDoneMarkerAloneIsNotProtocolError(t *testing.T) {
	srv := rawUpstream(t, "text/event-stream", "data: [DONE]\n\n")
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m", TimeoutMS: 5000, StreamIdleMS: 3000})
	resp, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil, nil, 3000)
	if err != nil {
		t.Fatalf("[DONE] 是合法协议，不该报错：%v", err)
	}
	if resp.Content != "" {
		t.Errorf("应为空正文，得 %q", resp.Content)
	}
}

// TestStreamWithoutDoneMarkerIsComplete：[DONE] 不是 SSE 的必需终止符——上游每帧都解析
// 成功却不发 [DONE]（部分 OpenAI 兼容服务不发）时，这条流必须完整收下。旧零帧判定只数
// [DONE]，这种流会被判成 NotStreamError：帧全解析、delta 已推给调用方，整条响应却被拒
// （2026-12-30 交叉复核意见第 1 条）。与上面那条 [DONE] 单独的边界配对：一个钉"空流
// 合法"，这条钉"无终止符的满流合法"。
func TestStreamWithoutDoneMarkerIsComplete(t *testing.T) {
	srv := rawUpstream(t, "text/event-stream",
		"data: {\"choices\":[{\"delta\":{\"content\":\"hi\"}}]}\n\n"+
			"data: {\"choices\":[{\"delta\":{\"content\":\" there\"},\"finish_reason\":\"stop\"}]}\n\n")
	defer srv.Close()
	c := NewOpenAiClient(ClientConfig{BaseURL: srv.URL, Model: "m", TimeoutMS: 5000, StreamIdleMS: 3000})
	var deltas int
	resp, err := c.CompleteStream(context.Background(), []types.Message{{Role: "user", Content: "x"}}, nil,
		func(types.Delta) { deltas++ }, 3000)
	if err != nil {
		t.Fatalf("无 [DONE] 的合法流不该判协议错：%v", err)
	}
	if resp.Content != "hi there" {
		t.Errorf("正文应完整：%q", resp.Content)
	}
	if resp.FinishReason == nil || *resp.FinishReason != "stop" {
		t.Errorf("finish_reason 应带出，得 %v", resp.FinishReason)
	}
	if deltas != 2 {
		t.Errorf("两帧各应推一个 delta，得 %d", deltas)
	}
}

// TestIdleWatchdogOldGenerationCannotFire（六项之 4）：旧实现里 timer.Stop() 返回 false
// （回调已在跑）时，那个旧回调照样会写标志并 cancel —— "刚收到数据"的请求被误判成空闲
// 超时。换代之后旧回调的代号不匹配就作废。这里直接驱动 expire：真机上"到期"与"数据到达"
// 就在这一瞬竞争，按毫秒 sleep 去撞它只会得到一条偶尔红的测试。
func TestIdleWatchdogOldGenerationCannotFire(t *testing.T) {
	w := &idleWatchdog{timeout: time.Hour}
	fires := 0
	fire := func() { fires++ }
	old := w.arm(fire)           // 第一代
	time.Sleep(time.Millisecond) // 模拟：这一代的定时器已到期、回调已进入
	new := w.arm(fire)           // 模拟：数据到达 → 换代
	if w.expire(old, fire) || fires != 0 {
		t.Fatal("旧一代的到期回调不能把新一代的请求判成空闲超时")
	}
	if w.fired.Load() {
		t.Fatal("fired 标志同样只能由当前这一代写")
	}
	if !w.expire(new, fire) || fires != 1 {
		t.Fatal("当前这一代的到期必须照常生效")
	}
	// 消耗语义（CAS，不是 Load 比对）：同一代号第二次到期不再算数——两条回调同时在跑时
	// 只有一条能把请求定性。这两条断言就是 Load 写法与 CAS 写法的分界（改回 Load 即红）。
	if w.expire(new, fire) || fires != 1 {
		t.Fatal("已被消耗的这一代不能再触发第二次")
	}
	// 消耗把代号往前推了一格：之后的 arm 必须照常工作，代号只增不减。
	next := w.arm(fire)
	if next <= new {
		t.Fatal("代号必须只增不减")
	}
	if !w.expire(next, fire) || fires != 2 {
		t.Fatal("消耗过一次之后，新一代的到期必须照常生效")
	}
	w.stop()
}

// TestIdleWatchdogStillFiresOnRealIdle：换代不能把真的空闲一起免掉（arm → 到期 → cancel）。
func TestIdleWatchdogStillFiresOnRealIdle(t *testing.T) {
	w := &idleWatchdog{timeout: 5 * time.Millisecond}
	fired := make(chan struct{}, 1)
	w.arm(func() { fired <- struct{}{} })
	w.arm(func() { fired <- struct{}{} }) // 连续 arm：只有最后一次算数
	select {
	case <-fired:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("真的空闲必须触发 fire")
	}
	if !w.fired.Load() {
		t.Fatal("fire 之后 fired 必须为真（调用方据此把错误归成 IdleTimeoutError）")
	}
	w.stop()
}

package server

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"okhuman/internal/config"
	"okhuman/internal/llm"
	"okhuman/internal/types"
)

func TestQueueEndpointCarriesKind(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	a := CreateAgentState(cfg, llm.NewFakeLLM(nil), "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	srv := httptest.NewServer(authAs(New(st, nil)))
	defer srv.Close()

	st.mu.Lock()
	st.MessageQueue = []types.QueuedMessage{
		{Text: "用户正文", Kind: types.QueueKindUser},
		{Text: "（系统通知：后台任务完成——X", Kind: types.QueueKindBGNotice},
	}
	st.mu.Unlock()
	resp, err := srv.Client().Get(srv.URL + "/queue")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out struct {
		Queued      []string              `json:"queued"`
		QueuedItems []types.QueuedMessage `json:"queued_items"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("解码：%v", err)
	}
	if len(out.QueuedItems) != 2 {
		t.Fatalf("queued_items 应有 2 条：%v", out.QueuedItems)
	}
	if out.QueuedItems[0].Kind != types.QueueKindUser || out.QueuedItems[1].Kind != types.QueueKindBGNotice {
		t.Errorf("kind 必须随队列带出（前端不再靠猜）：%+v", out.QueuedItems)
	}
	if out.QueuedItems[1].Text != "（系统通知：后台任务完成——X" {
		t.Errorf("text 不对：%q", out.QueuedItems[1].Text)
	}
	if len(out.Queued) != 2 || out.Queued[0] != "用户正文" || out.Queued[1] != out.QueuedItems[1].Text {
		t.Errorf("旧 queued 字段必须保留且与 items 正文一致：%v", out.Queued)
	}
}
func TestQueueEndpointEmptyQueue(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	a := CreateAgentState(cfg, llm.NewFakeLLM(nil), "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	srv := httptest.NewServer(authAs(New(st, nil)))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + "/queue")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatalf("解码：%v", err)
	}
	if v, ok := out["queued"]; !ok || v != nil {
		t.Errorf("空队列 queued 必须是 null（与改动前一致），实际 %v", out["queued"])
	}
	if v, ok := out["queued_items"]; ok && v != nil {
		t.Errorf("空队列 queued_items 也应是 null，实际 %v", v)
	}
}
func TestRunDrainRolesAndSingleMessageRuns(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "text", Text: "reply-1"}, {Type: "text", Text: "reply-2"}})
	a := CreateAgentState(cfg, fake, "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	h := &drainHandle{done: make(chan struct{})}
	st.ActiveDrain, st.MessageQueue = h, []types.QueuedMessage{
		{Text: "用户正文", Kind: types.QueueKindUser},
		{Text: "后台通知", Kind: types.QueueKindBGNotice},
	}
	_, _, err := runDrain(st, a, h, func(types.AgentEvent) {})
	if err != nil {
		t.Fatal(err)
	}
	// 契约（system_notice 容器）：user 项仍是 user 消息；通知类是**一对**容器——
	// assistant{tool_calls:[system_notice kind=bg_notice]} + tool{正文}。
	msgs := a.CM().Session().Messages
	if len(msgs) != 5 {
		t.Fatalf("每条队列消息应独立运行（通知类占一对），messages=%d：%#v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || types.AsString(msgs[0].Content) != "用户正文" {
		t.Errorf("messages[0] 应是 user 正文：%+v", msgs[0])
	}
	if msgs[1].Role != "assistant" || types.AsString(msgs[1].Content) != "reply-1" {
		t.Errorf("messages[1] 应是模型回复：%+v", msgs[1])
	}
	call := msgs[2]
	if call.Role != "assistant" || len(call.ToolCalls) != 1 || call.ToolCalls[0].Function.Name != types.SystemNoticeTool {
		t.Fatalf("messages[2] 应是 system_notice 调用：%+v", call)
	}
	if got := call.ToolCalls[0].Function.Arguments; got != types.SystemNoticeArgs(types.NoticeBGNotice) {
		t.Errorf("容器 args 应是 %q，实际 %q", types.SystemNoticeArgs(types.NoticeBGNotice), got)
	}
	res := msgs[3]
	if res.Role != "tool" || res.ToolCallID == nil || *res.ToolCallID != call.ToolCalls[0].ID {
		t.Fatalf("messages[3] 应是配对的 tool 结果（tool_call_id 对得上）：%+v", res)
	}
	if types.AsString(res.Content) != "后台通知" {
		t.Errorf("容器正文不对：%v", res.Content)
	}
	if msgs[4].Role != "assistant" || types.AsString(msgs[4].Content) != "reply-2" {
		t.Errorf("messages[4] 应是模型回复：%+v", msgs[4])
	}
}

func TestRunDrainFailureQueuePolicy(t *testing.T) {
	clients := []llm.LlmClient{nil, nil, cutClient{}}
	for i, client := range clients {
		cfg := config.Default()
		cfg.Server.AuthToken = testToken
		cfg.Data.Dir = t.TempDir()
		a := CreateAgentState(cfg, client, "sys", []PromptFileInfo{}, true, "")
		st := NewAppState(cfg, t.TempDir(), a)
		if i == 0 {
			a.CfgRef.Store(nil)
		}
		h := &drainHandle{done: make(chan struct{})}
		st.ActiveDrain, st.MessageQueue = h, []types.QueuedMessage{{Text: "keep", Kind: types.QueueKindUser}}
		_, _, err := runDrain(st, a, h, func(types.AgentEvent) {})
		// want = [session messages, queue]：运行前 panic 恢复队列，运行后不重放。
		want := map[int][2]int{0: {0, 1}, 1: {1, 0}, 2: {2, 0}}[i]
		if err == nil || len(st.MessageQueue) != want[1] || st.ActiveDrain != nil {
			t.Fatalf("case %d: err=%v queue=%d active=%v", i, err, len(st.MessageQueue), st.ActiveDrain)
		}
		if got := len(a.CM().Session().Messages); got != want[0] {
			t.Errorf("case %d: session messages=%d, want %d", i, got, want[0])
		}
	}
}

// TestRunDrainErrorWakesRestOfQueue: 队列里某条消息运行出错、后面还排着别的时，
// 必须再醒一个 drain 把剩余排空——修复前（2026-12-30 一轮发现①）runDrain 错误路径
// 清完 ActiveDrain 直接返回，剩余消息只能等下一次 /enqueue / 心跳 / 后台 settle
// （心跳出厂关 → 可能没人取）。
// panic 是特例：运行前 panic 把原消息恢复回队列头，此时再唤醒会在同一条上死转
// （确定性 panic 重试也修不好），所以不唤醒、留给下一个外部入口。
func TestRunDrainErrorWakesRestOfQueue(t *testing.T) {
	errorCount := func(st *AppState) int {
		// s=0：从头取全部窗口批次（-1 只给「当前轮」起的，run 结束 roundSeq 归零后恒空）
		bs, _, _, _ := st.Evt.takeSince(0, 0)
		n := 0
		for _, b := range bs {
			for _, f := range b.Frames {
				// 帧是 SSE 文本：event: <t>\ndata: <json>\n\n
				i := strings.Index(f, "data: ")
				if i < 0 {
					continue
				}
				line := f[i+len("data: "):]
				if j := strings.IndexByte(line, '\n'); j >= 0 {
					line = line[:j]
				}
				var ev map[string]interface{}
				if json.Unmarshal([]byte(line), &ev) == nil && ev["type"] == "error" {
					n++
				}
			}
		}
		return n
	}
	waitDrain := func(h *drainHandle, what string) {
		select {
		case <-h.done:
		case <-time.After(5 * time.Second):
			t.Fatalf("drain 未结束：%s", what)
		}
	}
	waitFor := func(what string, cond func() bool) {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if cond() {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("等待超时：%s", what)
	}
	queueLen := func(st *AppState) int {
		st.mu.Lock()
		defer st.mu.Unlock()
		return len(st.MessageQueue)
	}

	// 1) 运行出错（消息已消费）：剩余消息被唤醒的 drain 按序排空。
	{
		cfg := config.Default()
		cfg.Server.AuthToken = testToken
		cfg.Data.Dir = t.TempDir()
		a := CreateAgentState(cfg, llm.LlmClient(nil), "sys", []PromptFileInfo{}, true, "")
		st := NewAppState(cfg, t.TempDir(), a)
		h, _ := enqueueAndWake(st, a, "first-fails", "", func(types.AgentEvent) {})
		_, _ = enqueueAndWake(st, a, "second-waits", "", func(types.AgentEvent) {})
		waitDrain(h, "drain1")
		waitFor("剩余队列被排空", func() bool { return queueLen(st) == 0 })
		waitFor("错误卡结算", func() bool { return errorCount(st) == 2 })
		if st.ActiveDrain != nil {
			t.Fatalf("drain 应已退出：ActiveDrain 仍置位")
		}
		sess := a.CM().Session().Messages
		if len(sess) != 2 {
			t.Fatalf("两条消息都应进会话，实际 %d 条", len(sess))
		}
		if sess[0].Content != "first-fails" || sess[1].Content != "second-waits" {
			t.Fatalf("会话顺序错：%q / %q", sess[0].Content, sess[1].Content)
		}
		if n := errorCount(st); n != 2 {
			t.Fatalf("应恰好 2 张错误卡（每个失败的 drain 一张），实际 %d", n)
		}
	}

	// 2) 运行前 panic（原消息恢复回队列头）：队列非空但必须不唤醒——
	//    唤醒会在同一条上死转；留给下一个外部入口。
	{
		cfg := config.Default()
		cfg.Server.AuthToken = testToken
		cfg.Data.Dir = t.TempDir()
		a := CreateAgentState(cfg, llm.NewFakeLLM(nil), "sys", []PromptFileInfo{}, true, "")
		a.CfgRef.Store(nil)
		st := NewAppState(cfg, t.TempDir(), a)
		h, _ := enqueueAndWake(st, a, "restore-me", "", func(types.AgentEvent) {})
		_, _ = enqueueAndWake(st, a, "behind-me", "", func(types.AgentEvent) {})
		waitDrain(h, "drain1")
		time.Sleep(50 * time.Millisecond) // 给「误唤醒」一个出现的机会
		st.mu.Lock()
		q := st.MessageQueue
		active := st.ActiveDrain
		st.mu.Unlock()
		if len(q) != 2 || q[0].Text != "restore-me" {
			t.Fatalf("队列应保留 2 条且 restore-me 在头，实际 %v", q)
		}
		if active != nil {
			t.Fatalf("运行前 panic 不应再唤醒 drain：ActiveDrain=%v", active)
		}
		if n := errorCount(st); n != 1 {
			t.Fatalf("应恰好 1 张错误卡（仅 drain1 隔离的 panic），实际 %d", n)
		}
		if got := len(a.CM().Session().Messages); got != 0 {
			t.Fatalf("运行前 panic 不留会话条目，实际 %d", got)
		}
	}
}

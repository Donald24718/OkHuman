package agent

// 2026-12-30 六项之 1 与之 2：
//   1 = finish_reason=length 不是"说完了"：半截正文带可见标记入账，被截断的 arguments 不执行；
//   2 = /stop 与调用中断的半截收尾必须是同一份规则（keepPartial），且两种中断仍可分辨。
import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/llm"
	"okhuman/internal/types"
)

type lenTextClient struct{ calls int }

func (c *lenTextClient) CompleteStream(_ context.Context, _ []types.Message, _ []types.ToolSpec,
	onDelta func(types.Delta), _ int) (*types.Response, error) {
	c.calls++
	onDelta(types.Delta{Thinking: "先想一句"})
	onDelta(types.Delta{Text: "这一段说到一半就"})
	return &types.Response{Content: "这一段说到一半就", ReasoningContent: types.StringPtr("先想一句"),
		FinishReason: types.StringPtr("length")}, nil
}

// TestTruncatedTextNotTreatedAsComplete：上游掐在 max_tokens 上，旧行为是当完整回复收笔——
// 会话里留下一条半截 assistant，人和下一轮的模型都看不出来它是断的（客户端只记一行日志）。
func TestTruncatedTextNotTreatedAsComplete(t *testing.T) {
	dir := t.TempDir()
	cm := ctxmgr.NewManager(&lenTextClient{}, ctxmgr.Cfg{
		MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
		StreamIdleMS: 30000, CharsPerToken: 2,
	}, "系统提示", dir)
	c := &lenTextClient{}
	a := New(c, cm)
	opt := testRunOpt()
	opt.DataDir = dir
	var events []string
	var body string
	opt.OnEvent = func(e types.AgentEvent) {
		if s, _ := e["type"].(string); s != "" {
			events = append(events, s)
		}
	}
	text, err := a.Run(context.Background(), "问", opt)
	if err != nil {
		t.Fatalf("截断不是错误，本轮正常结束：%v", err)
	}
	if !strings.Contains(text, "max_tokens") {
		t.Errorf("返回给调用方的本轮文本要带截断说明：%q", text)
	}
	for _, m := range cm.Session().Messages {
		if m.Role == "assistant" {
			body, _ = m.Content.(string)
		}
	}
	if !strings.Contains(body, "这一段说到一半就") || !strings.Contains(body, "截断") {
		t.Errorf("入账的 assistant 消息应含半截正文并明确标注被截断：%q", body)
	}
	if m := cm.Session().Messages[len(cm.Session().Messages)-1]; m.ReasoningContent == nil {
		t.Errorf("思考也要带出（下一轮的模型需要知道自己想过什么）")
	}
	if !hasEvent(events, "truncated") {
		t.Errorf("前端要有一条 truncated 事件可标注：%v", events)
	}
	if !hasEvent(events, "done") {
		t.Errorf("仍要正常收笔（done）：%v", events)
	}
	if c.calls != 1 {
		t.Errorf("被截断的正文不自动重问（收笔追问已整体撤掉），calls=%d", c.calls)
	}
}

type truncToolClient struct{ calls int }

func (c *truncToolClient) CompleteStream(_ context.Context, _ []types.Message, _ []types.ToolSpec,
	_ func(types.Delta), _ int) (*types.Response, error) {
	c.calls++
	if c.calls == 1 {
		return &types.Response{FinishReason: types.StringPtr("length"), ToolCalls: []types.ToolCall{
			{ID: "c1", Type: "function", Function: types.Function{Name: "state", Arguments: `{"action":"list"}`}},
			{ID: "c2", Type: "function", Function: types.Function{Name: "state", Arguments: `{"action": "add", "path": "/mn`}},
		}}, nil
	}
	return &types.Response{Content: "重发之后收笔", FinishReason: types.StringPtr("stop")}, nil
}

// TestTruncatedToolArgsNotExecuted：被 max_tokens 切断的 arguments 是半截 JSON。旧行为是
// parseArgs 把它兜成 {"_raw":…} 照样喂给工具 = 工具照猜出来的参数做不可逆的事。
// 现在：不执行，回填一条"未执行"的 tool 消息（保持 assistant.tool_calls 与 tool 消息配对），
// 让模型自己重发；同批里参数完整的那条照常执行。
func TestTruncatedToolArgsNotExecuted(t *testing.T) {
	dir := t.TempDir()
	cm := ctxmgr.NewManager(&truncToolClient{}, ctxmgr.Cfg{
		MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
		StreamIdleMS: 30000, CharsPerToken: 2,
	}, "系统提示", dir)
	c := &truncToolClient{}
	a := New(c, cm)
	opt := testRunOpt()
	opt.DataDir = dir
	var callIDs []string
	var results []string
	opt.OnEvent = func(e types.AgentEvent) {
		switch e["type"] {
		case "tool_call":
			callIDs = append(callIDs, e["call_id"].(string))
		case "tool_result":
			results = append(results, e["call_id"].(string))
		}
	}
	if _, err := a.Run(context.Background(), "问", opt); err != nil {
		t.Fatalf("截断的工具调用不该把整轮报错：%v", err)
	}
	if len(callIDs) != 1 || callIDs[0] != "c1" {
		t.Errorf("只有参数完整的那条该被前端看见：%v", callIDs)
	}
	if len(results) != 1 || results[0] != "c1" {
		t.Errorf("被截断的那条没有结果，不该发 tool_result：%v", results)
	}
	msgs := cm.Session().Messages
	var forC2, forC1 bool
	for _, m := range msgs {
		if m.Role != "tool" || m.ToolCallID == nil {
			continue
		}
		s, _ := m.Content.(string)
		switch *m.ToolCallID {
		case "c2":
			forC2 = true
			if !strings.Contains(s, "未执行") || !strings.Contains(s, "截断") {
				t.Errorf("给模型的回填要说明为什么没执行、该怎么办：%q", s)
			}
		case "c1":
			forC1 = s != ""
		}
	}
	if !forC2 {
		t.Fatalf("被截断的调用必须有一条 tool 消息，否则 assistant.tool_calls 永远不配对：%v", dump(msgs))
	}
	if !forC1 {
		t.Errorf("参数完整的那条应照常执行")
	}
	if c.calls != 2 {
		t.Errorf("回填之后要再问一次模型（它自己重发），calls=%d", c.calls)
	}
}

// stopClient 先吐一段，再等到被取消（模拟 /stop 打在正在生成的流上）
type stopClient struct{}

func (c stopClient) CompleteStream(ctx context.Context, _ []types.Message, _ []types.ToolSpec,
	onDelta func(types.Delta), _ int) (*types.Response, error) {
	onDelta(types.Delta{Thinking: "这段思考也想带进下一轮"})
	onDelta(types.Delta{Text: "停之前已经生成的正文"})
	<-ctx.Done()
	return nil, ctx.Err()
}

// errClient 同样先吐一段，再抛一个与停止无关的错误
type errClient struct{}

func (errClient) CompleteStream(_ context.Context, _ []types.Message, _ []types.ToolSpec,
	onDelta func(types.Delta), _ int) (*types.Response, error) {
	onDelta(types.Delta{Thinking: "这段思考也想带进下一轮"})
	onDelta(types.Delta{Text: "停之前已经生成的正文"})
	return nil, errors.New("上游流被掐断（模拟空闲超时）")
}

// TestStopAndErrorKeepSameShape：同一个半截输出此前被两套规则处理——/stop 连思考一起入、
// 调用中断只入正文；注释写的却是"两处口径一致"。现在同一份规则，只有说明句不同。
func TestStopAndErrorKeepSameShape(t *testing.T) {
	run := func(t *testing.T, stop bool) (string, *string) {
		t.Helper()
		dir := t.TempDir()
		var client llm.LlmClient = errClient{}
		if stop {
			client = stopClient{}
		}
		cm := ctxmgr.NewManager(client, ctxmgr.Cfg{
			MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
			StreamIdleMS: 30000, CharsPerToken: 2,
		}, "系统提示", dir)
		a := New(client, cm)
		opt := testRunOpt()
		opt.DataDir = dir
		if stop {
			go func() {
				time.Sleep(30 * time.Millisecond)
				a.Stop()
			}()
		}
		a.Run(context.Background(), "问", opt) // 停止 → nil error；错误 → 上抛；两条都不看返回值
		for _, m := range cm.Session().Messages {
			if m.Role == "assistant" {
				s, _ := m.Content.(string)
				return s, m.ReasoningContent
			}
		}
		return "", nil
	}
	stopBody, stopThink := run(t, true)
	errBody, errThink := run(t, false)

	for name, body := range map[string]string{"stop": stopBody, "error": errBody} {
		if !strings.Contains(body, "停之前已经生成的正文") {
			t.Errorf("%s：已生成的正文必须入账（前端已经逐块推过，丢了就找不回来）：%q", name, body)
		}
		if !strings.Contains(body, "中断") {
			t.Errorf("%s：半截输出要能看出来是中断：%q", name, body)
		}
	}
	if stopThink == nil || errThink == nil {
		t.Errorf("思考在两条路里都要带出：stop=%v error=%v", stopThink, errThink)
	}
	if !strings.Contains(stopBody, "手动停止") || strings.Contains(stopBody, "调用在此中断") {
		t.Errorf("手动停止的说明要指明是被人停的：%q", stopBody)
	}
	if !strings.Contains(errBody, "调用在此中断") || strings.Contains(errBody, "手动停止") {
		t.Errorf("调用中断的说明不能说是用户停的（两种中断必须可分辨）：%q", errBody)
	}
}

func hasEvent(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

func dump(ms []types.RawEntry) string {
	var b strings.Builder
	for _, m := range ms {
		s, _ := m.Content.(string)
		b.WriteString(m.Role + "|" + s + "\n")
	}
	return b.String()
}

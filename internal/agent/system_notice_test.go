package agent

import (
	"context"
	"strings"
	"testing"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/llm"
	"okhuman/internal/types"
)

// 两条系统写入路径都要发 tool_call + tool_result 事件对（G1a）：只落会话不发事件，
// 活页上就看不见这条通知（只能靠重载）。
func TestSystemNoticeEmitsEventPair(t *testing.T) {
	dir := t.TempDir()
	// 第一轮必须是工具调用：轮内搭车的排空发生在工具循环里（纯文本回复直接收笔）。
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "tool", Name: "bash", Args: map[string]interface{}{"command": "echo hi"}}, {Type: "text", Text: "收笔"}})
	cm := ctxmgr.NewManager(fake, ctxmgr.Cfg{
		MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
		StreamIdleMS: 30000, CharsPerToken: 2,
	}, "系统提示", dir)
	a := New(fake, cm)
	var evs []types.AgentEvent
	opt := testRunOpt()
	opt.DataDir = dir
	opt.OnEvent = func(e types.AgentEvent) { evs = append(evs, e) }
	opt.TakePendingUsers = func() []types.QueuedMessage {
		return []types.QueuedMessage{{Text: "后台通知正文", Kind: types.QueueKindBGNotice}}
	}
	if _, err := a.Run(context.Background(), "启动", opt); err != nil {
		t.Fatal(err)
	}
	var calls, results int
	for _, e := range evs {
		if e["type"] != "tool_call" && e["type"] != "tool_result" {
			continue
		}
		if e["name"] != types.SystemNoticeTool {
			continue
		}
		if e["type"] == "tool_call" {
			calls++
		} else {
			results++
			if types.AsString(e["content"]) != "后台通知正文" {
				t.Errorf("tool_result 正文不对：%v", e["content"])
			}
		}
	}
	if calls != 1 || results != 1 {
		t.Errorf("轮内搭车的通知应发一对事件，实际 call=%d result=%d", calls, results)
	}
}

// §8 对 system_notice 按名字计数（不看 args）：run 循环没有迭代上限，只认 name+args
// 的话，模型换 args 复读容器就会无界空转。
func TestRepeatedSystemNoticeCountedByKind(t *testing.T) {
	dir := t.TempDir()
	steps := []llm.FakeStep{}
	for i := 0; i < 6; i++ {
		steps = append(steps, llm.FakeStep{Type: "tool", Name: types.SystemNoticeTool,
			Args: map[string]interface{}{"kind": "bg_notice", "n": i}})
	}
	steps = append(steps, llm.FakeStep{Type: "text", Text: "终于收笔"})
	fake := llm.NewFakeLLM(steps)
	cm := ctxmgr.NewManager(fake, ctxmgr.Cfg{
		MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
		StreamIdleMS: 30000, CharsPerToken: 2,
	}, "系统提示", dir)
	a := New(fake, cm)
	opt := testRunOpt()
	opt.DataDir = dir
	opt.DoomWarnAfter = 2
	if _, err := a.Run(context.Background(), "启动", opt); err != nil {
		t.Fatal(err)
	}
	warns := sessionWarnings(a)
	if len(warns) == 0 {
		t.Fatalf("换 args 复读 system_notice 必须被接住（否则本轮无界）")
	}
	if !strings.Contains(warns[0], "system_notice") && !strings.Contains(warns[0], "重复") {
		t.Errorf("警告文案不对：%q", warns[0])
	}
}

// 空会话不发起通知轮：那对容器会成为会话首条 assistant{tool_calls}。
func TestNoticeSkippedInEmptySession(t *testing.T) {
	dir := t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "text", Text: "不该被调用"}})
	cm := ctxmgr.NewManager(fake, ctxmgr.Cfg{
		MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
		StreamIdleMS: 30000, CharsPerToken: 2,
	}, "系统提示", dir)
	a := New(fake, cm)
	opt := testRunOpt()
	opt.DataDir = dir
	opt.Kind = types.QueueKindHeartbeat
	if _, err := a.Run(context.Background(), "（心跳提示词）", opt); err != nil {
		t.Fatal(err)
	}
	if n := len(cm.Session().Messages); n != 0 {
		t.Errorf("空会话里通知不该造出消息：%d 条", n)
	}
	if n := len(fake.Requests); n != 0 {
		t.Errorf("空会话里通知不该付 LLM 调用：%d 次", n)
	}
}

// 判据是"会话为空"，不是"会话里没有 user 消息"（小邻 ①）：保留窗按字符划，末段全是
// 工具输出时窗里可以一条 user 都没有（更早的已在 summary 里）。那种会话必须照常收到
// 心跳与后台通知，否则这个状态自持、通知从此永久静默。
func TestNoticeStillWrittenWhenNoUserEntryInWindow(t *testing.T) {
	dir := t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "text", Text: "收笔"}})
	cm := ctxmgr.NewManager(fake, ctxmgr.Cfg{
		MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
		StreamIdleMS: 30000, CharsPerToken: 2,
	}, "系统提示", dir)
	cm.AddMessage(&types.RawEntry{Role: "assistant", ToolCalls: []types.ToolCall{
		{ID: "old-1", Type: "function", Function: types.Function{Name: "bash", Arguments: "{}"}}}})
	cm.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: strPtr("old-1"), Content: "一段工具输出"})
	a := New(fake, cm)
	opt := testRunOpt()
	opt.DataDir = dir
	opt.Kind = types.QueueKindBGNotice
	if _, err := a.Run(context.Background(), "后台跑完了", opt); err != nil {
		t.Fatal(err)
	}
	// 期望：原有 2 条 + 容器一对 + 模型回复 = 5 条。
	msgs := cm.Session().Messages
	if len(msgs) != 5 {
		t.Fatalf("通知应照常写成一对容器，会话变成 %d 条：%+v", len(msgs), msgs)
	}
	if len(msgs[2].ToolCalls) != 1 || msgs[2].ToolCalls[0].Function.Name != types.SystemNoticeTool {
		t.Errorf("容器调用不对：%+v", msgs[2])
	}
	if types.AsString(msgs[3].Content) != "后台跑完了" {
		t.Errorf("通知正文不对：%+v", msgs[3])
	}
}

func strPtr(s string) *string { return &s }

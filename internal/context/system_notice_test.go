package context

import (
	"strings"
	"testing"

	"okhuman/internal/llm"
	"okhuman/internal/types"
)

func snManager(t *testing.T, steps []llm.FakeStep) *Manager {
	t.Helper()
	return NewManager(llm.NewFakeLLM(steps), Cfg{
		MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
		StreamIdleMS: 30000, CharsPerToken: 2,
	}, "系统提示", t.TempDir())
}

// AppendSystemNotice 落会话的是一对：assistant{tool_calls: system_notice kind} + tool{正文}。
// assistant 那侧不写正文（正文只在 tool 侧，模型读的是工具返回）。
func TestAppendSystemNoticeWritesPair(t *testing.T) {
	m := snManager(t, nil)
	m.AddMessage(&types.RawEntry{Role: "user", Content: "用户正文"})
	id := m.AppendSystemNotice(types.NoticeBGNotice, "后台跑完了")
	msgs := m.Session().Messages
	if len(msgs) != 3 {
		t.Fatalf("一对应是两条消息：%+v", msgs)
	}
	call, res := msgs[1], msgs[2]
	if call.Role != "assistant" || types.AsString(call.Content) != "" {
		t.Errorf("调用侧不该有正文：%+v", call)
	}
	if len(call.ToolCalls) != 1 || call.ToolCalls[0].ID != id ||
		call.ToolCalls[0].Function.Name != types.SystemNoticeTool ||
		call.ToolCalls[0].Function.Arguments != types.SystemNoticeArgs(types.NoticeBGNotice) {
		t.Errorf("调用侧不对：%+v", call.ToolCalls)
	}
	if res.Role != "tool" || res.ToolCallID == nil || *res.ToolCallID != id || types.AsString(res.Content) != "后台跑完了" {
		t.Errorf("结果侧不对：%+v", res)
	}
}

// 重启后 sys-* 必须抬到历史里已有的最大序号之上（落进 session.json 的 id 会撞号，
// 与 InjectSeq 同一判例）。
func TestSysSeqMonotonicAcrossRestore(t *testing.T) {
	m := snManager(t, nil)
	m.AddMessage(&types.RawEntry{Role: "user", Content: "u"})
	m.AppendSystemNotice(types.NoticeHeartbeat, "一")
	m.AppendSystemNotice(types.NoticeHeartbeat, "二")
	saved := m.Session()
	m2 := snManager(t, nil)
	m2.Restore(saved)
	id := m2.AppendSystemNotice(types.NoticeHeartbeat, "三")
	if id != "sys-3" {
		t.Errorf("Restore 后应接着往上涨，实际新 id=%q", id)
	}
	for _, e := range m2.Session().Messages {
		for _, tc := range e.ToolCalls {
			if tc.ID == id && tc.Function.Name == types.SystemNoticeTool {
				return
			}
		}
	}
	t.Errorf("新容器没落进会话：%+v", m2.Session().Messages)
}

// 被裁窗切散的孤儿结果：compose 补一个 system_notice 调用把它接成完整 pair——
// 不降级成 assistant 正文，也不丢。（复用 result 自带的 tool_call_id，不消耗 sys-* 计数）
func TestOrphanToolResultBecomesContainer(t *testing.T) {
	m := snManager(t, nil)
	m.AddMessage(&types.RawEntry{Role: "user", Content: "u"})
	orphanID := "call-gone"
	m.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: &orphanID, Content: "被切散的结果"})
	out := m.Compose()
	var callAt, resAt = -1, -1
	for i, msg := range out {
		if msg.Role == "assistant" && len(msg.ToolCalls) == 1 && msg.ToolCalls[0].ID == orphanID &&
			msg.ToolCalls[0].Function.Name == types.SystemNoticeTool &&
			msg.ToolCalls[0].Function.Arguments == types.SystemNoticeArgs(types.NoticeOrphan) {
			callAt = i
		}
		if msg.Role == "tool" && msg.ToolCallID != nil && *msg.ToolCallID == orphanID {
			resAt = i
		}
	}
	if callAt < 0 || resAt != callAt+1 {
		t.Fatalf("孤儿结果应是「合成调用 + 原结果」相邻一对：call@%d result@%d（%+v）", callAt, resAt, out)
	}
	for _, msg := range out {
		if msg.Role == "assistant" && strings.Contains(types.AsString(msg.Content), "被切散的结果") {
			t.Errorf("不该再把孤儿结果降级成 assistant 正文：%+v", msg)
		}
	}
}

// 裁窗切点必须 pair 原子：预算刚好落在 pair 中间时，把调用一起纳入保留窗，
// 不能只留 tool 结果（或只留调用）。
func TestKeepWindowDoesNotSplitPairs(t *testing.T) {
	m := snManager(t, nil)
	m.AddMessage(&types.RawEntry{Role: "user", Content: "第一条"})
	m.AddMessage(&types.RawEntry{Role: "assistant", ToolCalls: []types.ToolCall{
		{ID: "c1", Type: "function", Function: types.Function{Name: "bash", Arguments: strings.Repeat("填", 100)}}}})
	m.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: strPtr("c1"), Content: strings.Repeat("结果", 50)})
	m.AddMessage(&types.RawEntry{Role: "assistant", Content: "收笔"})
	msgs := m.Session().Messages
	// 预算刚好够「收笔 + tool 结果」，不够再往前含住那次调用：按字符累加切点会落在
	// pair 中间，留下一个没有调用的 tool 结果。
	budget := messageChars(msgs[3], m.est) + messageChars(msgs[2], m.est)
	keep, _ := m.keepWindowLocked(budget)
	start := len(msgs) - keep
	if start <= 0 {
		t.Fatalf("这条用例要开窗落在 pair 里：keep=%d（start=%d）", keep, start)
	}
	if msgs[start].Role == "tool" {
		t.Fatalf("切点落在 pair 中间（开窗以 tool 结果开头）：keep=%d start=%d", keep, start)
	}
	if keep != 3 {
		t.Errorf("应当把那次调用一起纳入（keep=3），实际 keep=%d", keep)
	}
}

func strPtr(s string) *string { return &s }

// 扩窗之后，卡片上报的「实际字符数」必须是**扩窗后**那一段的真实计数（小鲸：删掉重算段
// 全套测试仍绿，这是空档）。预算刚好够「收笔 + tool 结果」，切点落在 pair 中间，扩窗必然
// 发生，而窗口前面还有一条被丢掉 —— 旧写法会少算被拉回来的那一对。
func TestHardTruncateCharsAccountsExpandedWindow(t *testing.T) {
	m := snManager(t, nil)
	m.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("开", 80)})
	m.AddMessage(&types.RawEntry{Role: "assistant", ToolCalls: []types.ToolCall{
		{ID: "c1", Type: "function", Function: types.Function{Name: "bash", Arguments: strings.Repeat("填", 100)}}}})
	m.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: strPtr("c1"), Content: strings.Repeat("结果", 50)})
	m.AddMessage(&types.RawEntry{Role: "assistant", Content: "收笔"})
	msgs := m.Session().Messages
	budget := messageChars(msgs[3], m.est) + messageChars(msgs[2], m.est)
	keep, acc := m.keepWindowLocked(budget)
	start := len(msgs) - keep
	if start != 1 || keep != 3 {
		t.Fatalf("用例要恰好扩窗到那次调用：keep=%d start=%d", keep, start)
	}
	want := 0
	for _, x := range msgs[start:] {
		want += messageChars(x, m.est)
	}
	if acc != want {
		t.Fatalf("扩窗后 acc 应为拉回来那段的真实计数 %d，实得 %d", want, acc)
	}
}

// G4：压缩范围锚点取第一条 / 最后一条**有正文**的，空正文的 assistant{tool_calls}
// 不能当锚（锚成"（空）"就没法定位）。
func TestAnchorsSkipEmptyEntries(t *testing.T) {
	entries := []types.RawEntry{
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "c0", Type: "function", Function: types.Function{Name: types.SystemNoticeTool}}}},
		{Role: "user", Content: "第一条有正文" + strings.Repeat("填", 40)},
		{Role: "tool", ToolCallID: strPtr("c0"), Content: "中间"},
		{Role: "assistant", Content: "最后一条有正文" + strings.Repeat("补", 40)},
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: "c1", Type: "function", Function: types.Function{Name: types.SystemNoticeTool}}}},
	}
	f, l := firstAnchor(entries), lastAnchor(entries)
	if !strings.HasPrefix(f, "第一条有正文") {
		t.Errorf("首锚没跳过空正文条目：%q", f)
	}
	if !strings.HasPrefix(l, "最后一条有正文") {
		t.Errorf("尾锚没跳过空正文条目：%q", l)
	}
}

package context

import (
	"fmt"
	"strings"
	"testing"

	"okhuman/internal/types"
)

// 载荷里 role=system 只允许一条（系统提示词）：摘要、状态层快照、状态层增量项一律走
// system_notice 容器对。判据来自真实服务端——qwen3.8 一族载的 chat_template.jinja 对第二条
// system 直接抛 "System message must be at the beginning"（2026-12-25 小影在 .3:8081 撞到的 400）。

func injectedBodies(msgs []types.Message, prefix string) []string {
	var out []string
	for _, m := range msgs {
		if m.Role == "tool" && strings.HasPrefix(types.AsString(m.Content), prefix) {
			out = append(out, types.AsString(m.Content))
		}
	}
	return out
}

// noticePairIndex 返回 kind 那对容器里 assistant 半边的下标；没有则 -1。
func noticePairIndex(msgs []types.Message, kind string) int {
	want := types.SystemNoticeArgs(kind)
	for i, m := range msgs {
		if m.Role != "assistant" || len(m.ToolCalls) == 0 {
			continue
		}
		for _, tc := range m.ToolCalls {
			if tc.Function.Name == types.SystemNoticeTool && tc.Function.Arguments == want {
				return i
			}
		}
	}
	return -1
}

func TestComposedRequestHasExactlyOneSystemMessage(t *testing.T) {
	sess := &types.SessionState{
		StateSnapshot: StateMarker + " 状态层快照：下列文件在册\n",
		Summaries: []types.SummaryEntry{
			{Content: "第一条总结"}, {Content: "第二条总结"},
		},
		Messages: []types.RawEntry{
			{Role: "user", Content: "正文"},
		},
	}
	// 会话里再放一对未压缩的状态项（真实形状：assistant tool_call + tool result）
	pair := types.SystemNoticePair("sys-1", types.NoticeState, StateMarker+" 正文 · /x/y.md\n内容\n")
	sess.Messages = append(pair, sess.Messages...)

	got := ComposeMessages(sess, "THE-PROMPT", true)
	var sysTexts []string
	for _, m := range got {
		if m.Role == "system" {
			sysTexts = append(sysTexts, types.AsString(m.Content))
		}
	}
	if len(sysTexts) != 1 || sysTexts[0] != "THE-PROMPT" {
		t.Fatalf("载荷里 role=system 必须只有开头那条提示词，实得 %d 条：%q", len(sysTexts), sysTexts)
	}
	if n := len(injectedBodies(got, SummaryMarker)); n != 2 {
		t.Fatalf("两条摘要应以容器注入，实得 %d", n)
	}
	if n := len(injectedBodies(got, StateMarker)); n != 2 {
		t.Fatalf("快照 + 会话里那对状态项都应在，实得 %d", n)
	}
	for _, kind := range []string{types.NoticeState, types.NoticeSummary} {
		i := noticePairIndex(got, kind)
		if i < 0 {
			t.Fatalf("缺 kind=%s 的容器对", kind)
		}
		if got[i+1].Role != "tool" || got[i+1].ToolCallID == nil || *got[i+1].ToolCallID != got[i].ToolCalls[0].ID {
			t.Fatalf("kind=%s 的容器没有配成对：%+v / %+v", kind, got[i], got[i+1])
		}
	}
}

// 注入顺序必须是：提示词 → 快照 → 摘要 →（合成对也要在真实历史之前）
func TestInjectedNoticesPrecedeHistory(t *testing.T) {
	sess := &types.SessionState{
		Summaries: []types.SummaryEntry{{Content: "一条总结"}},
		Messages:  []types.RawEntry{{Role: "user", Content: "USER-BODY"}},
	}
	got := ComposeMessages(sess, "P", true)
	hist := -1
	for i, m := range got {
		if types.AsString(m.Content) == "USER-BODY" {
			hist = i
			break
		}
	}
	if hist < 0 {
		t.Fatal("会话正文不见了")
	}
	if i := noticePairIndex(got, types.NoticeSummary); i < 0 || i > hist {
		t.Fatalf("摘要容器应在历史之前：容器=%d 正文=%d", i, hist)
	}
}

// withoutStateEntries 必须整对摘：只删一半会在载荷里留下孤儿 tool 调用（v10 那类 400）。
func TestWithoutStateEntriesDropsBothSides(t *testing.T) {
	in := []types.RawEntry{
		{Role: "user", Content: "留"},
	}
	in = append(in, types.SystemNoticePair("sys-7", types.NoticeState, StateMarker+" 正文 · /a\nx\n")...)
	in = append(in, types.RawEntry{Role: "user", Content: "也留"})
	out := withoutStateEntries(in)
	if len(out) != 2 {
		t.Fatalf("应只留下两条真人正文，实得 %d：%+v", len(out), out)
	}
	for _, e := range out {
		if e.Role != "user" {
			t.Fatalf("留下的不该是 %s：%+v", e.Role, e)
		}
	}
}

// 恰好以 [状态层] 开头的用户正文不能被当成状态项（role 必须 tool）。
func TestStateDetectionIgnoresUserTextWithSamePrefix(t *testing.T) {
	if isStateEntry(types.RawEntry{Role: "user", Content: StateMarker + " 用户自己抄的一段"}) {
		t.Fatal("user 正文以 StateMarker 开头就被认成状态项，摘除与计数都会错")
	}
}

// 载荷里的 call id 必须各不相同，也不与会话里持久登记的 sys-* 撞：严格服务端按 id 配对，
// 撞了会把 result 配到同名 tool_call 的第一个上（小邻 2026-12-25 的变异①：id 写死 → 全树全绿）。
func TestComposedCallIDsAreUnique(t *testing.T) {
	sess := &types.SessionState{
		StateSnapshot: StateMarker + " 快照\n",
		Summaries:     []types.SummaryEntry{{Content: "s1"}, {Content: "s2"}, {Content: "s3"}},
		Messages: append(
			types.SystemNoticePair("sys-1", types.NoticeState, StateMarker+" 正文 · /a\nx\n"),
			types.RawEntry{Role: "user", Content: "正文"},
		),
	}
	calls := map[string]int{}
	orphan := []string{}
	for i, m := range ComposeMessages(sess, "P", true) {
		for _, tc := range m.ToolCalls {
			calls[tc.ID]++
			if calls[tc.ID] > 1 {
				t.Errorf("call id %q 被用了 %d 次（从 #%d 起）：配对会错乱", tc.ID, calls[tc.ID], i)
			}
		}
		if m.ToolCallID != nil && calls[*m.ToolCallID] == 0 {
			orphan = append(orphan, fmt.Sprintf("#%d 的 result %q 找不到对应的调用", i, *m.ToolCallID))
		}
	}
	if len(orphan) > 0 {
		t.Fatalf("%v", orphan)
	}
	if len(calls) != 5 { // cstate-0 + csum-1..3 + 会话里那对 sys-1
		t.Errorf("夹具里本该有 5 对（4 对合成 + 会话里 1 对 sys-1），实得 %d 对：%v", len(calls), calls)
	}
}

// `state` 工具自己的输出（「状态层在册…」「状态层为空…」）是普通工具结果：它只差两个方括号，
// 认状态项一旦只看 role 不看 StateMarker，这些真实结果会被从压缩输入与保留窗里静默摘掉。
func TestStateToolOutputIsNotAStateEntry(t *testing.T) {
	for _, body := range []string{
		"状态层在册 1/10 个（单文件上限 10000 字符）：\n/mnt/x/a.md",
		"状态层为空（上限 10 个文件，单文件 10000 字符）",
	} {
		id := "call_x1"
		e := types.RawEntry{Role: "tool", ToolCallID: &id, Content: body}
		if isStateEntry(e) {
			t.Fatalf("state 工具的输出被认成状态注入项，会被摘出压缩输入：%q", body)
		}
		if len(withoutStateEntries([]types.RawEntry{e})) != 1 {
			t.Fatalf("真实工具结果被 withoutStateEntries 摘掉了：%q", body)
		}
	}
}

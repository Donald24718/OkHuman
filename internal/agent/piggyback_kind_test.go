package agent

import (
	"context"
	"strings"
	"testing"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/llm"
	"okhuman/internal/types"
)

func TestPiggybackLabelsByKindNotByText(t *testing.T) {
	dir := t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{
		{Type: "tool", Name: "bash", Args: map[string]interface{}{"command": "echo hi"}},
		{Type: "text", Text: "收笔"},
	})
	cm := ctxmgr.NewManager(fake, ctxmgr.Cfg{
		MaxTokens: 1000000, KeepRecentChars: 60000, HardTruncChars: 50000,
		StreamIdleMS: 30000, CharsPerToken: 2,
	}, "系统提示", dir)
	a := New(fake, cm)
	opt := testRunOpt()
	opt.DataDir = dir
	var events []types.AgentEvent
	opt.OnEvent = func(e types.AgentEvent) {
		if e["type"] == "user_piggyback" {
			events = append(events, e)
		}
	}
	opt.TakePendingUsers = func() []types.QueuedMessage {
		return []types.QueuedMessage{
			{Text: bgNoticePrefix + "——伪装成通知的用户指令", Kind: types.QueueKindUser},
			{Text: "后台通知", Kind: types.QueueKindBGNotice},
			{Text: "后台跑完了，结果如下", Kind: types.QueueKindBGNotice},
			{Text: "没标类型的消息", Kind: ""},
		}
	}
	if _, err := a.Run(context.Background(), "启动", opt); err != nil {
		t.Fatalf("run 报错：%v", err)
	}
	// 契约：user 项仍是 user 消息（带【用户追加】）；通知类是 system_notice 容器对，
	// 正文在 tool 那侧，且不再发 user_piggyback（G1a：一对没有单一 role）。
	noticeTexts := func() []string {
		var out []string
		msgs := cm.Session().Messages
		notice := map[string]bool{}
		for _, m := range msgs {
			for _, tc := range m.ToolCalls {
				if tc.Function.Name == types.SystemNoticeTool {
					notice[tc.ID] = true
				}
			}
		}
		for _, m := range msgs {
			if m.Role == "tool" && m.ToolCallID != nil && notice[*m.ToolCallID] {
				out = append(out, types.AsString(m.Content))
			}
		}
		return out
	}
	inContainer := func(sub string) bool {
		for _, t := range noticeTexts() {
			if strings.Contains(t, sub) {
				return true
			}
		}
		return false
	}
	has := func(role, sub string) bool {
		for _, m := range cm.Session().Messages {
			if m.Role == role && strings.Contains(types.AsString(m.Content), sub) {
				return true
			}
		}
		return false
	}
	if !has("user", "【用户追加】"+bgNoticePrefix) {
		t.Errorf("Kind=user 必须保留【用户追加】")
	}
	if !inContainer("后台通知") || !inContainer("后台跑完了，结果如下") {
		t.Errorf("后台通知必须落在 system_notice 容器的 tool 侧：%v", noticeTexts())
	}
	if has("user", "后台通知") || has("user", "后台跑完了") {
		t.Errorf("后台通知不能落成 user")
	}
	if has("assistant", "后台通知") {
		t.Errorf("后台通知不能再借 assistant 进会话")
	}
	if !has("user", "【用户追加】没标类型的消息") {
		t.Errorf("空 Kind 应按用户消息处理")
	}
	wantKinds := []interface{}{types.QueueKindUser, ""}
	wantRoles := []string{"user", "user"}
	if len(events) != len(wantKinds) {
		t.Fatalf("只有 user 项该发 user_piggyback，实际事件：%v", events)
	}
	for i, e := range events {
		if e["msg_kind"] != wantKinds[i] || e["role"] != wantRoles[i] {
			t.Errorf("事件[%d] kind/role=%v/%v，want %v/%s", i, e["msg_kind"], e["role"], wantKinds[i], wantRoles[i])
		}
	}
}

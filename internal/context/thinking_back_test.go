package context

// 思考回传（context.send_thinking_back）：历史 assistant 的 reasoning_content 进不进载荷。
// 判据只有 compose 这一处，所以测试打在 compose 上。
import (
	"strings"
	"testing"

	"okhuman/internal/textutil"

	"okhuman/internal/types"
)

func TestThinkingBackToggle(t *testing.T) {
	rc := "上一轮我是这样想的……"
	sess := &types.SessionState{Messages: []types.RawEntry{
		{Role: "user", Content: types.Content("问")},
		{Role: "assistant", Content: types.Content("答"), ReasoningContent: types.StringPtr(rc)},
	}}
	for _, tc := range []struct {
		name string
		send bool
		want bool
	}{
		{"回传（默认口径）", true, true},
		{"不回传", false, false},
	} {
		msgs := ComposeMessages(sess, "sys", tc.send)
		var got *types.Message
		for i := range msgs {
			if msgs[i].Role == "assistant" && len(msgs[i].ToolCalls) == 0 {
				got = &msgs[i]
			}
		}
		if got == nil {
			t.Fatalf("%s：载荷里没有那条 assistant", tc.name)
		}
		if has := got.ReasoningContent != nil; has != tc.want {
			t.Fatalf("%s：载荷里带 reasoning_content=%v，应为 %v", tc.name, has, tc.want)
		}
	}
}

// TestThinkingBackNotCounted：关了回传，那把唯一的尺子（Est.MessageChars）也不计这段思考。
// 差值必须正好等于思考的字符数——不是"少一点"这种模糊断言。
func TestThinkingBackNotCounted(t *testing.T) {
	rc := "这段思考很长，足以让差值不可能来自别的地方：" + strings.Repeat("思考", 40)
	e := types.RawEntry{Role: "assistant", Content: types.Content("正文"), ReasoningContent: types.StringPtr(rc)}
	wantDiff := textutil.UTF16Len(rc)
	on := NewEst(2.0, 0, true).MessageChars(e)
	off := NewEst(2.0, 0, false).MessageChars(e)
	if on-off != wantDiff {
		t.Fatalf("计与不计的差=%d，应为思考的字符数 %d", on-off, wantDiff)
	}
	if got := EstimateMessageTokens(e, NewEst(2.0, 0, false)); got > (on-wantDiff+1)/2 {
		t.Fatalf("不计思考时 token 估算仍按思考算：got=%d charsOff=%d", got, off)
	}
}

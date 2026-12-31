package context

// 载荷开头必须是：system → 那条形状占位（user，内容是一个句点）。复现的是 2026-12-26
// 副本实例上的 400 invalid_prompt："Jinja Exception: No user query found in messages."
// 无条件插，所以任何会话（全无 user / 有真实 user / 用户真打了一个句点）都走同一条断言。
import (
	"testing"

	"okhuman/internal/types"
)

// checkHead 钉三件事：首条是 system、没有第二条 system、index 1 正好是那条句点占位。
// 占位的**条数**按 k+1 判（小邻 2026-12-30 实测建议）：k = 这份会话自己带的、内容与占位
// 相同的条数，+1 是插入的那条。原来写死 ==1 并把"fixture 里没人真打句点"当前提写在注释里；
// 那个前提一旦被后来的用例破坏，代价不是报红而是**安静地绿**（用户那句句点顶掉了插入的那条），
// 所以把它变成从输入推导的量。位置与内容的断言不依赖 k，始终按原样判。
func checkHead(t *testing.T, s *types.SessionState, w []types.Message, label string) {
	t.Helper()
	if w[0].Role != "system" {
		t.Errorf("%s：首条必须是 system，得到 %s", label, w[0].Role)
	}
	for _, m := range w[1:] {
		if m.Role == "system" {
			t.Errorf("%s：出现了第二条 system（严格模板会 400）", label)
		}
	}
	if w[1].Role != "user" {
		t.Errorf("%s：index 1 应是 user 占位，得到 %s", label, w[1].Role)
	}
	if c, _ := w[1].Content.(string); c != ShapeOnlyUserPlaceholder {
		t.Errorf("%s：占位必须正好是那个句点，得到 %q", label, c)
	}
	k := 0
	for _, e := range s.Messages {
		if c, _ := e.Content.(string); e.Role == "user" && c == ShapeOnlyUserPlaceholder {
			k++
		}
	}
	for _, su := range s.Summaries { // 摘要正文整个就是一个句点时也算进来
		if su.Content == ShapeOnlyUserPlaceholder {
			k++
		}
	}
	n := 0
	for _, m := range w {
		if c, _ := m.Content.(string); m.Role == "user" && c == ShapeOnlyUserPlaceholder {
			n++
		}
	}
	if n != k+1 {
		t.Errorf("%s：占位应是 %d 条（会话自带 %d + 插入 1），得到 %d", label, k+1, k, n)
	}
}

func TestWireHeadShapeWithoutAnyUser(t *testing.T) {
	var s types.SessionState
	s.Messages = append(s.Messages, types.RawEntry{Role: "assistant", Content: "在看"})
	s.Messages = append(s.Messages, types.RawEntry{Role: "tool", Content: "结果"})
	s.StateSnapshot = "旧上下文快照"
	s.Summaries = append(s.Summaries, types.SummaryEntry{Content: "一段总结", Count: 3})
	checkHead(t, &s, ComposeMessages(&s, "你是小K", true), "全无 user")
}

// 有真实用户消息时也照插那一条，且**不**顶掉真实消息。
func TestWireHeadShapeWithRealUserTurn(t *testing.T) {
	var s types.SessionState
	s.Messages = append(s.Messages, types.RawEntry{Role: "user", Content: "干活"})
	s.Messages = append(s.Messages, types.RawEntry{Role: "assistant", Content: "好"})
	w := ComposeMessages(&s, "你是小K", true)
	checkHead(t, &s, w, "有真实 user")
	found := false
	for _, m := range w[2:] {
		if c, _ := m.Content.(string); m.Role == "user" && c == "干活" {
			found = true
		}
	}
	if !found {
		t.Error("真实的用户消息被丢了或被占位顶掉了")
	}
}

// 用户自己就发了一个句点（主人常用这种最小触发）：k=1。
// 这一格是 小邻 那 2×2 里会"安静地绿"的那格——写死 ==1 的旧写法在这里会把插入的那条
// 算作用户那句，去掉插入也不报错。按 k+1 判才钉得住。
func TestWireHeadShapeWhenUserTypesTheDotItself(t *testing.T) {
	var s types.SessionState
	s.Messages = append(s.Messages, types.RawEntry{Role: "user", Content: "."})
	s.Messages = append(s.Messages, types.RawEntry{Role: "assistant", Content: "好"})
	checkHead(t, &s, ComposeMessages(&s, "你是小K", true), "用户真打句点")
}

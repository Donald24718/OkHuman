package context

import (
	"strings"
	"testing"

	"okhuman/internal/types"
)

// 展示层（/status 的 raw_tail）和压缩预算必须是同一把尺子。曾经 server 那边自己算一遍、
// 附件按写死的 1000 字符计，这边按 context.attachment_tokens 配置换算 → 同一次响应两个数。
func TestEstMessageCharsIsTheOneRuler(t *testing.T) {
	est := NewEst(2.0, 500, true) // attach 500 token × cpl 2 = 1000 字符（默认 cpl 下才等于旧写死值）
	m := types.RawEntry{Role: "user", Content: []types.ContentPart{
		{Type: "text", Text: "abcd"},
		{Type: "image_url"},
	}}
	if got := est.MessageChars(m); got != 4+1000 {
		t.Errorf("附件应按 attachment_tokens×cpl 计：%d，期望 %d", got, 4+1000)
	}
	if got := est.MessageChars(m); got != messageChars(m, est) {
		t.Errorf("对外方法必须与内部实现同值：%d vs %d", got, messageChars(m, est))
	}
	// 非 assistant 带 tool_calls 也计（旧口径只计 assistant，两条路径会漂移）
	tool := types.RawEntry{Role: "tool", Content: "x", ToolCalls: []types.ToolCall{
		{Function: struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		}{Name: "bash", Arguments: strings.Repeat("汉", 10)}}}}
	if got := est.MessageChars(tool); got < 10+4+1 {
		t.Errorf("tool 角色的 tool_calls 也应计入：%d", got)
	}
}

// keep 窗口的边界：正好等于预算要继续收，超一个字符就停；且至少保留最新一条。
func TestKeepWindowKeepsLatestWithinBudget(t *testing.T) {
	mk := func(s string) types.RawEntry { return types.RawEntry{Role: "user", Content: s} }
	newMgr := func(keepChars int, msgs []types.RawEntry) *Manager {
		m := &Manager{est: NewEst(1.0, 0, true), session: &types.SessionState{}}
		m.cfg.KeepRecentChars = keepChars
		m.session.Messages = msgs
		return m
	}
	msgs := []types.RawEntry{mk("aaaa"), mk("bb"), mk("c")} // 从旧到新
	win := func(k int, ms []types.RawEntry) int {           // 预算由调用方给（A11：一份规则三个预算）
		m := newMgr(k, ms)
		keep, _ := m.keepWindowLocked(m.cfg.KeepRecentChars)
		return keep
	}
	if got := win(1, msgs); got != 1 {
		t.Errorf("预算只够最新一条时应为 1，得 %d", got)
	}
	if got := win(3, msgs); got != 2 { // "c"+"bb"=3 正好等于预算 → 收
		t.Errorf("累计正好等于预算时应继续收，得 %d", got)
	}
	if got := win(2, msgs); got != 1 { // "c"+"bb"=3 > 2 → 停
		t.Errorf("超预算一个字符即应停，得 %d", got)
	}
	if got := win(99, msgs); got != 3 {
		t.Errorf("预算足够时应全部保留，得 %d", got)
	}
	if got := win(0, nil); got != 0 {
		t.Errorf("空会话应为 0，得 %d", got)
	}
	m := newMgr(1, msgs) // cfg 里是小预算
	if keep, acc := m.keepWindowLocked(99); keep != 3 || acc == 0 {
		t.Errorf("切分必须按传入的预算，不看 cfg：keep=%d acc=%d", keep, acc)
	}
}

// 硬截断的预算边界与 keep 窗口同一口径：累计正好等于 hard_trunc_chars 要继续收，
// 超一个字符才停；裁无可裁时什么都不动（2026-12-13 小鲸 低危 9：这条边界原本没锁）。
func TestHardTruncateKeepsLatestWithinBudget(t *testing.T) {
	mk := func(s string) types.RawEntry { return types.RawEntry{Role: "user", Content: s} }
	msgs := func() []types.RawEntry { return []types.RawEntry{mk("aaaa"), mk("bb"), mk("c")} } // 从旧到新
	newMgr := func(budget int) *Manager {
		m := &Manager{est: NewEst(1.0, 0, true), session: &types.SessionState{}}
		m.cfg.HardTruncChars, m.cfg.KeepSummaries, m.cfg.SummaryMaxChars = budget, 5, 30000
		m.session.Messages = msgs()
		return m
	}
	for _, c := range []struct {
		budget  int
		want    int  // 应保留的条数
		changed bool // 是否真的改了会话
	}{
		{3, 2, true},   // "c"+"bb"=3 正好等于预算 → 收；再加 "aaaa" 就超 → 停
		{2, 1, true},   // 超一个字符即停，只留最新一条
		{99, 3, false}, // 全部在预算内：会话与摘要窗都不许动
	} {
		m := newMgr(c.budget)
		// 存档必须是"要裁才写"：裁不动还写 = 留一份没人引用的快照，同毫秒连点更会覆盖
		// 上一条摘要正引用的那份（2026-12-14 小和）。所以写次数必须等于 changed。
		writes, wantWrites := 0, 0
		if c.changed {
			wantWrites = 1
		}
		if got := m.hardTruncateLocked(func() (string, error) { writes++; return "rec.txt", nil }, m.cfg.KeepSummaries, false); got != c.changed {
			t.Errorf("预算 %d：应报改动=%v，实得 %v", c.budget, c.changed, got)
		}
		if n := len(m.session.Messages); n != c.want {
			t.Errorf("预算 %d：应保留 %d 条，实得 %d 条", c.budget, c.want, n)
		}
		if writes != wantWrites {
			t.Errorf("预算 %d：存档写 %d 次，应 %d 次", c.budget, writes, wantWrites)
		}
		if !c.changed && len(m.session.Summaries) != 0 {
			t.Errorf("预算 %d：什么都没裁，却往摘要窗加了占位", c.budget)
		}
	}
}

// 兜底（硬截断）路径也必须走同一处摘要窗口策略：超窗口就挤掉最旧的，并在事件里说清挤了几条。
// 2026-12-13 第六轮把这里原本自己写的那份裁剪合并进 appendSummaryLocked（两份策略必然漂移），
// 这条守卫就是防它再分叉：把 appendSummaryLocked 改成不裁窗口，这条必红。
func TestHardTruncateTrimsSummaryWindow(t *testing.T) {
	mk := func(s string) types.RawEntry { return types.RawEntry{Role: "user", Content: s} }
	m := &Manager{est: NewEst(1.0, 0, true), session: &types.SessionState{}}
	m.cfg.HardTruncChars, m.cfg.KeepSummaries, m.cfg.SummaryMaxChars = 1, 1, 30000
	m.session.Messages = []types.RawEntry{mk("aaaa"), mk("bb"), mk("c")} // 从旧到新
	m.session.Summaries = []types.SummaryEntry{{Content: "旧摘要一", Count: 4}, {Content: "旧摘要二", Count: 3}}
	var detail string
	m.AddCompressListener(func(e CompressEvent) { detail = e.Detail })

	if !m.hardTruncateLocked(func() (string, error) { return "rec.txt", nil }, m.cfg.KeepSummaries, false) {
		t.Fatal("裁得动时应报改动")
	}
	if n := len(m.session.Summaries); n != 1 {
		t.Fatalf("窗口只留 %d 条，实得 %d 条", m.cfg.KeepSummaries, n)
	}
	if got := m.session.Summaries[0].Count; got != 0 {
		t.Errorf("硬截断的占位不该填 Count（同一个字段两处口径会漂），实得 %d", got)
	}
	if !strings.Contains(detail, "挤出 2 条最旧摘要") {
		t.Errorf("事件要说清还挤掉了摘要：%s", detail)
	}
}

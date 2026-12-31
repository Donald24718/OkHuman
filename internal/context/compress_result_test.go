// CompressNow 的返回值必须与真实结果一致。
package context

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"okhuman/internal/llm"
	"okhuman/internal/types"
	"strings"
	"testing"
)

// stubCompressClient 按脚本逐次应答（text="" 即没有正文），并数出被调了几次。
// 计数器是必要的：废产物有几种成因（报错/空闲超时/空正文/只调工具），必须能证明
// **真的重试满 5 次**才硬截断，而不是只试一次就放弃。
type stubCompressClient struct {
	err         error
	texts       []string // 第 n 次调用返回第 n 条；耗尽后重复最后一条
	toolsByCall []string // 第 n 次只回一个这个名字的工具调用、不给正文（判废用例用）
	reasoning   string   // 非空则每次响应都带这段"思考"
	calls       int
}

func (c *stubCompressClient) CompleteStream(context.Context, []types.Message, []types.ToolSpec, func(types.Delta), int) (*types.Response, error) {
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	name := ""
	if c.calls-1 < len(c.toolsByCall) {
		name = c.toolsByCall[c.calls-1]
	}
	if name != "" { // 这一轮只调了工具、没有正文：压缩侧必须判废
		return &types.Response{ToolCalls: []types.ToolCall{{ID: "call_x", Function: types.Function{Name: name}}}}, nil
	}
	text := ""
	if len(c.texts) > 0 {
		i := c.calls - 1
		if i >= len(c.texts) {
			i = len(c.texts) - 1
		}
		text = c.texts[i]
	}
	resp := &types.Response{Content: text}
	if c.reasoning != "" {
		r := c.reasoning
		resp.ReasoningContent = &r
	}
	return resp, nil
}

func compressFixture(t *testing.T, client llm.LlmClient) *Manager {
	t.Helper()
	m := NewManager(client, Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", t.TempDir())
	for i := 0; i < 8; i++ {
		m.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("记录内容", 60)})
	}
	return m
}

// 契约（2026-12-23 主人定两条判据）：没有正文，或这一轮输出的是工具调用 → 丢掉重试，
// **共 5 次**；5 次都不行 → 硬截断（会话被改短 + 一条带存档指针的占位，不谎称生成了总结）。
// 更早的契约是"空输出不动会话，下一轮再试"；2026-12-13 改成 3 次，本次改成 5 次。
func TestCompressNowRetriesFiveTimesThenHardTruncates(t *testing.T) {
	dir := t.TempDir()
	client := &stubCompressClient{}
	m := NewManager(client, Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", dir)
	for i := 0; i < 8; i++ {
		m.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("记录内容", 60)})
	}
	before := len(m.Session().Messages)
	detail, ok := m.CompressNow()
	if !ok {
		t.Errorf("硬截断确实改了会话，应回 true：%s", detail)
	}
	if client.calls != 5 {
		t.Errorf("必须重试满 5 次才降级，实际调了 %d 次", client.calls)
	}
	if strings.Contains(detail, "新增 1 条总结") || strings.Contains(detail, "已提交压缩") {
		t.Errorf("没有生成总结，文案却这么写：%s", detail)
	}
	if !strings.Contains(detail, "没有正文") || !strings.Contains(detail, "硬截断") {
		t.Errorf("文案应说清是没正文导致的降级：%s", detail)
	}
	if after := len(m.Session().Messages); after >= before {
		t.Errorf("硬截断应当改短会话：%d → %d", before, after)
	}
	sums := m.Session().Summaries
	if len(sums) != 1 || !strings.Contains(sums[0].Content, "完整会话原文已存档") {
		t.Fatalf("降级必须留下带存档指针的占位，实际 %d 条：%+v", len(sums), sums)
	}
	// 埋点：五次尝试各一行 no_text，外加一行 hard_truncate —— 降级率要能直接数出来，
	// 不该靠"数第三条 no_text"反推（2026-12-13 小和 L-6）。
	lines := traceLines(t, dir)
	if len(lines) != 6 {
		t.Fatalf("埋点应是 5×no_text + 1×hard_truncate，实际 %d 行：%v", len(lines), lines)
	}
	want := []string{"no_text", "no_text", "no_text", "no_text", "no_text", "hard_truncate"}
	for i, l := range lines {
		if !strings.Contains(l, fmt.Sprintf(`"outcome":"%s"`, want[i])) || !strings.Contains(l, `"attempt":`) {
			t.Errorf("第 %d 行埋点不对：期望 outcome=%s，实际 %s", i+1, want[i], l)
		}
	}
}

// 前几次空、第四次出正文 → 必须提交总结（重试不是摆设），埋点里三次失败一次成功。
func TestCompressNowSucceedsOnFourthAttempt(t *testing.T) {
	dir := t.TempDir()
	client := &stubCompressClient{texts: []string{"", "", "", "第四次出的正文"}}
	m := NewManager(client, Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", dir)
	for i := 0; i < 8; i++ {
		m.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("记录内容", 60)})
	}
	if _, ok := m.CompressNow(); !ok {
		t.Fatalf("第四次出正文，压缩应成功")
	}
	if client.calls != 4 {
		t.Errorf("应是第 4 次成，调用数 %d", client.calls)
	}
	sums := m.Session().Summaries
	if len(sums) != 1 || !strings.Contains(sums[0].Content, "第四次出的正文") {
		t.Fatalf("总结没提交：%+v", sums)
	}
	lines := traceLines(t, dir)
	if len(lines) != 4 || !strings.Contains(lines[3], "\"outcome\":\"ok\"") || !strings.Contains(lines[3], "\"attempt\":4") {
		t.Fatalf("埋点应是三条失败 + 第 4 次成功：%v", lines)
	}
}

// traceLines 读回埋点文件（不存在 → 空）
func traceLines(t *testing.T, dir string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, "compress-trace.jsonl"))
	if err != nil {
		return nil
	}
	var out []string
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		if l != "" {
			out = append(out, l)
		}
	}
	return out
}

// 五次空闲超时 → 硬截断：会话确实变了（ok=true），但文案不能声称新增了总结。

func newPlainManager(dir string, client llm.LlmClient) *Manager {
	return NewManager(client, Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", dir)
}

func addNoise(m *Manager, n int) {
	for i := 0; i < n; i++ {
		m.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("记录内容", 60)})
	}
}

// /stop（run 信号已取消）：压缩中止，一次都不重试，会话与摘要一律不动。
func TestCompressNowCancelledLeavesSessionAlone(t *testing.T) {
	dir := t.TempDir()
	client := &stubCompressClient{err: context.Canceled}
	m := newPlainManager(dir, client)
	addNoise(m, 8)
	ctx, cancel := context.WithCancel(context.Background())
	m.SetRunSignal(&ctx)
	cancel()
	before, beforeSums := len(m.Session().Messages), len(m.Session().Summaries)
	detail, ok := m.CompressNow()
	if ok {
		t.Errorf("被停止的压缩不该报已改动：%s", detail)
	}
	if client.calls != 1 {
		t.Errorf("取消之后不该重试，实际调了 %d 次", client.calls)
	}
	if len(m.Session().Messages) != before || len(m.Session().Summaries) != beforeSums {
		t.Errorf("被停止却改了会话：%d→%d 条，摘要 %d→%d 条",
			before, len(m.Session().Messages), beforeSums, len(m.Session().Summaries))
	}
	if !strings.Contains(detail, "已被停止") {
		t.Errorf("文案应说明是被停止中止的：%s", detail)
	}
	lines := traceLines(t, dir)
	if len(lines) != 1 || !strings.Contains(lines[0], `"outcome":"cancelled"`) {
		t.Fatalf("埋点应恰好一行且标 cancelled：%v", lines)
	}
}

// 引擎连不上：这不是"模型没正文"，不能拿它去换一次硬截断。试一次盖掉抖动，
// 然后原样留着，下一轮再试（旧契约如此，我一度把它合并错了）。
func TestCompressNowTransportErrorLeavesSessionAlone(t *testing.T) {
	dir := t.TempDir()
	client := &stubCompressClient{err: errors.New("dial tcp 127.0.0.1:8080: connect: connection refused")}
	m := newPlainManager(dir, client)
	addNoise(m, 8)
	before, beforeSums := len(m.Session().Messages), len(m.Session().Summaries)
	detail, ok := m.CompressNow()
	if ok {
		t.Errorf("连不上时不该报改动：%s", detail)
	}
	if client.calls != 1 {
		t.Errorf("连不上就该停（不重试），实际调了 %d 次", client.calls)
	}
	if len(m.Session().Messages) != before || len(m.Session().Summaries) != beforeSums {
		t.Errorf("连不上却改了会话：%d→%d 条", before, len(m.Session().Messages))
	}
	if !strings.Contains(detail, "连不上") || !strings.Contains(detail, "下一轮再试") {
		t.Errorf("文案应说清是连不上、且下一轮再试：%s", detail)
	}
	lines := traceLines(t, dir)
	if len(lines) != 1 {
		t.Fatalf("这一次尝试要落一行埋点，实际 %d 行：%v", len(lines), lines)
	}
	for _, l := range lines {
		if !strings.Contains(l, `"outcome":"transport"`) || !strings.Contains(l, "connection refused") {
			t.Errorf("埋点要记出传输错误与原因：%s", l)
		}
		if strings.Contains(l, "tool_calls") {
			t.Errorf("请求都失败了，没有响应可记 tool_calls：%s", l)
		}
	}
}

// 结构化 tool_calls 与正文开头的工具调用写法都判废重试。
func TestCompressToolCallOutputIsDiscardedAndRetried(t *testing.T) {
	dir := t.TempDir()
	client := &stubCompressClient{
		texts:       []string{"第二次给的正经总结"},
		toolsByCall: []string{"bash"}, // 第一次只调工具
	}
	m := newPlainManager(dir, client)
	addNoise(m, 8)
	if _, ok := m.CompressNow(); !ok {
		t.Fatal("第二次给了正文，压缩应当成功")
	}
	if client.calls != 2 {
		t.Errorf("第一次判废后应重试一次，实际调了 %d 次", client.calls)
	}
	// 这条夹具的会话里本来没有 assistant 条目；出现了就是废产物被入账了
	for _, e := range m.Session().Messages {
		if e.Role == "assistant" {
			t.Errorf("废产物留在了会话里：%+v", e)
		}
	}
	sums := m.Session().Summaries
	if len(sums) != 1 || !strings.Contains(sums[0].Content, "第二次给的正经总结") {
		t.Fatalf("摘要窗里该只有第二次的正文，实际 %+v", sums)
	}
	rows := traceLines(t, dir)
	if len(rows) != 2 || !strings.Contains(rows[0], `"outcome":"tool_call"`) ||
		!strings.Contains(rows[0], "bash") || !strings.Contains(rows[1], `"outcome":"ok"`) {
		t.Fatalf("埋点应是一条 tool_call（带工具名）+ 一条 ok：%v", rows)
	}
}

// 裁无可裁（hard_trunc_chars 比整个会话还宽）：不改会话、不加占位摘要。
// 以前这里会追加一条 Count=0 的占位，把 keep_summaries 的格子换成"啥也没裁"的条目。
func TestCompressNowNoRoomChangesNothing(t *testing.T) {
	dir := t.TempDir()
	client := &stubCompressClient{err: &llm.IdleTimeoutError{IdleMS: 1, Cause: context.DeadlineExceeded}}
	m := NewManager(client, Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 10_000_000,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", dir)
	addNoise(m, 8)
	before, beforeSums := len(m.Session().Messages), len(m.Session().Summaries)
	detail, ok := m.CompressNow()
	if ok {
		t.Errorf("什么都没裁，不该报改动：%s", detail)
	}
	if len(m.Session().Messages) != before {
		t.Errorf("裁无可裁却改了会话：%d → %d", before, len(m.Session().Messages))
	}
	if len(m.Session().Summaries) != beforeSums {
		t.Errorf("裁无可裁却往摘要窗加了占位：%d → %d", beforeSums, len(m.Session().Summaries))
	}
	if !strings.Contains(detail, "裁无可裁") {
		t.Errorf("文案应说清是裁无可裁：%s", detail)
	}
	lines := traceLines(t, dir)
	if len(lines) != 5 {
		t.Fatalf("五次废产物都要记：%d 行", len(lines))
	}
	for _, l := range lines {
		if strings.Contains(l, "hard_truncate") {
			t.Errorf("什么都没裁，不该记降级行：%s", l)
		}
	}
}

// TestCompressEventReportsSessionChars：压缩事件的 Before/After 是**会话**字符数。
// 两处读者（WebUI 徽章、/status 历史卡片）显示的都是"before → after"，之前填的是总结
// 正文长度，硬截断时会画成"500KB → 100B"，像上下文被清空（2026-12-13 小黑 低危 6）。
func TestCompressEventReportsSessionChars(t *testing.T) {
	client := &stubCompressClient{texts: []string{strings.Repeat("摘要正文", 50)}}
	m := compressFixture(t, client)
	before := sessionChars(m.Session(), m.est)
	var evs []CompressEvent
	m.AddCompressListener(func(e CompressEvent) { evs = append(evs, e) })
	if _, changed := m.CompressNow(); !changed {
		t.Fatal("这次应当成功")
	}
	after := sessionChars(m.Session(), m.est)
	var last *CompressEvent
	for i := range evs {
		if evs[i].Text != "" {
			last = &evs[i]
		}
	}
	if last == nil {
		t.Fatalf("没有带正文的成功事件：%+v", evs)
	}
	if last.BeforeChars != before || last.AfterChars != after {
		t.Fatalf("前后字符数应是会话字符数（不是总结长度）：应为 %d→%d，实为 %d→%d",
			before, after, last.BeforeChars, last.AfterChars)
	}
	if after >= before {
		t.Fatalf("压缩后会话应更短：%d → %d", before, after)
	}
}

// TestCompressNowPersistsSession：压缩改了会话必须马上通知落盘（2026-12-13 小影）。
// 之前只有 AddMessage / 状态层路径 emitPersist，手动 /compress 之后没有任何写入 ——
// 盘上仍是压缩前的会话，这时重启，这次压缩白做（旧会话原样恢复）。
func TestCompressNowPersistsSession(t *testing.T) {
	client := &stubCompressClient{texts: []string{"这段总结应当被落盘"}}
	m := compressFixture(t, client)
	var got []*types.SessionState
	m.AddPersistListener(func(s *types.SessionState) { got = append(got, s) })
	if _, changed := m.CompressNow(); !changed {
		t.Fatal("这次应当成功")
	}
	if len(got) == 0 {
		t.Fatal("压缩改了会话，但没通知落盘（重启后这次压缩会丢）")
	}
	last := got[len(got)-1]
	if len(last.Summaries) != 1 || last.Summaries[0].Content != "这段总结应当被落盘" {
		t.Fatalf("落盘快照里没有这次的总结：%+v", last.Summaries)
	}
}

// 硬截断同样改了会话（旧原文被移出，只剩存档指针），也要落盘。
func TestHardTruncatePersistsSession(t *testing.T) {
	client := &stubCompressClient{} // 永不给正文 → 5 次后硬截断
	m := compressFixture(t, client)
	before := len(m.Session().Messages)
	var got []*types.SessionState
	m.AddPersistListener(func(s *types.SessionState) { got = append(got, s) })
	if _, changed := m.CompressNow(); !changed {
		t.Fatal("硬截断应当报已改动")
	}
	if len(got) == 0 {
		t.Fatalf("会话被裁短却没通知落盘（原来 %d 条）", before)
	}
	if n := len(got[len(got)-1].Messages); n >= before {
		t.Fatalf("落盘快照应当是裁短后的会话：原 %d 条，快照 %d 条", before, n)
	}
}

// TestCompressReasoningIsNeverTheSummary：思考永远不进总结，普通正文即使提到标记也有效。
// 只判废空正文、结构化工具调用和正文开头的工具调用写法。
func TestCompressReasoningIsNeverTheSummary(t *testing.T) {
	client := &stubCompressClient{
		texts:     []string{"时间线：先跑了 ALPHA，再跑了 BRAVO；正文提到 <tool_call> 不算调用。"},
		reasoning: "先想想这段要压什么……（这段绝不能出现在总结正文里）",
	}
	m := compressFixture(t, client)
	if _, changed := m.CompressNow(); !changed {
		t.Fatal("正文是一句普通文字也必须算成功")
	}
	if client.calls != 1 {
		t.Fatalf("一次就该成，实际调了 %d 次", client.calls)
	}
	sums := m.Session().Summaries
	if len(sums) != 1 {
		t.Fatalf("摘要窗口应有 1 条，实际 %d", len(sums))
	}
	if !strings.Contains(sums[0].Content, "ALPHA") {
		t.Fatalf("总结正文不对：%q", sums[0].Content)
	}
	if strings.Contains(sums[0].Content, "先想想") {
		t.Fatalf("思考混进了总结正文：%q", sums[0].Content)
	}
	if kind, _ := badCompressOutput(&CompressResult{Text: "<tool_call>bash"}); kind != "tool_call" {
		t.Errorf("leading tool-call text was accepted: %s", kind)
	}
}

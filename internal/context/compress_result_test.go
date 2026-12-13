// CompressNow 的返回值必须与真实结果一致（2026-11-13 四方审计：小影 R2、小黑 #11）。
// 旧实现无条件 return true + "已提交压缩…新增 1 条总结"，模型报错/空输出时
// 会话一点没变，webui 却弹"已压缩"。
package context

import (
	"context"
	"os"
	"path/filepath"

	"okhuman/internal/llm"
	"okhuman/internal/types"
	"strings"
	"testing"
)

// stubCompressClient 按脚本逐次应答（text="" 即没有正文），并数出被调了几次。
// 计数器是必要的：新判据下"报错/空闲超时/空正文"是同一件事，必须能证明**真的重试满
// 3 次**才硬截断，而不是只试一次就放弃。
type stubCompressClient struct {
	err   error
	texts []string // 第 n 次调用返回第 n 条；耗尽后重复最后一条
	calls int
}

func (c *stubCompressClient) CompleteStream(context.Context, []types.Message, []types.ToolSpec, func(types.Delta), int) (*types.Response, error) {
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	text := ""
	if len(c.texts) > 0 {
		i := c.calls - 1
		if i >= len(c.texts) {
			i = len(c.texts) - 1
		}
		text = c.texts[i]
	}
	return &types.Response{Content: text}, nil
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

// 2026-12-13 新契约：判据只有"有没有正文"。没有正文就重试，**共 3 次**；
// 3 次都没有 → 硬截断（会话被改短 + 一条带存档指针的占位，不谎称生成了总结）。
// 旧契约是"空输出不动会话，下一轮再试"，已随这条改掉。
func TestCompressNowRetriesThreeTimesThenHardTruncates(t *testing.T) {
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
	if client.calls != 3 {
		t.Errorf("必须重试满 3 次才降级，实际调了 %d 次", client.calls)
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
	// 埋点：3 行，都记着没正文。新实现只有一条判据，没这几行就无从核对。
	lines := traceLines(t, dir)
	if len(lines) != 3 {
		t.Fatalf("埋点应每次尝试各一行，实际 %d 行：%v", len(lines), lines)
	}
	for _, l := range lines {
		if !strings.Contains(l, "\"outcome\":\"no_text\"") || !strings.Contains(l, "\"attempt\":") {
			t.Errorf("埋点行缺字段：%s", l)
		}
	}
}

// 前两次空、第三次出正文 → 必须提交总结（重试不是摆设），埋点里两次失败一次成功。
func TestCompressNowSucceedsOnThirdAttempt(t *testing.T) {
	dir := t.TempDir()
	client := &stubCompressClient{texts: []string{"", "", "第三次出的正文"}}
	m := NewManager(client, Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", dir)
	for i := 0; i < 8; i++ {
		m.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("记录内容", 60)})
	}
	if _, ok := m.CompressNow(); !ok {
		t.Fatalf("第三次出正文，压缩应成功")
	}
	if client.calls != 3 {
		t.Errorf("应是第 3 次成，调用数 %d", client.calls)
	}
	sums := m.Session().Summaries
	if len(sums) != 1 || !strings.Contains(sums[0].Content, "第三次出的正文") {
		t.Fatalf("总结没提交：%+v", sums)
	}
	lines := traceLines(t, dir)
	if len(lines) != 3 || !strings.Contains(lines[2], "\"outcome\":\"ok\"") || !strings.Contains(lines[2], "\"attempt\":3") {
		t.Fatalf("埋点应是两条失败 + 第 3 次成功：%v", lines)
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

// 三次空闲超时 → 硬截断：会话确实变了（ok=true），但文案不能声称新增了总结。
func TestCompressNowHardTruncateDoesNotClaimSummary(t *testing.T) {
	m := compressFixture(t, &stubCompressClient{err: &llm.IdleTimeoutError{IdleMS: 1, Cause: context.DeadlineExceeded}})
	detail, ok := m.CompressNow()
	if !ok {
		t.Errorf("硬截断确实改了会话，应回 true：%s", detail)
	}
	if strings.Contains(detail, "新增 1 条总结") || strings.Contains(detail, "已提交压缩") {
		t.Errorf("硬截断没有生成总结，文案却这么写：%s", detail)
	}
	if !strings.Contains(detail, "硬截断") {
		t.Errorf("文案应说明降级成了硬截断：%s", detail)
	}
	// 硬截断会放一条指向全文存档的占位 summary（既有设计），这里只要求文案不冒充
	// "模型已生成总结"，且会话确实被改短了。
	if len(m.Session().Messages) >= 8 {
		t.Errorf("硬截断应当改短会话，实际仍 %d 条", len(m.Session().Messages))
	}
}

package context

// 第三轮跟进（.2:8452 的反证）：maybeCompress 里那条 `n <= 1` 守卫是冗余的——
// keepWindowLocked 的返回值从不超过消息条数，所以条数 ≤1 时 batch 即为空，走的正是下面
// len(batch)==0 的返回（正常压缩时 batch 非空，那由别的用例管）。守卫已删；这条把删掉之后必须仍然成立的行为钉住：没有消息 / 只有一条 /
// 全部在保留预算内，三种情况下都不改会话、不产生摘要、不 panic。
// 第五轮已亲测：把 keepWindowLocked 的 n==0 早返回删掉，这条 panic `index out of range [-1]`，
// 落在 keepWindowLocked 自己的 Messages[n-1]（不是 batch 切片处）——真正护着这里的是那条
// 钳制（返回值 ≤ 条数），不是"至少返回 1"。

import (
	"testing"

	"okhuman/internal/llm"
	"okhuman/internal/types"
)

func TestMaybeCompressWithNothingToCompressIsNoop(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []int{0, 1, 2} {
		m := NewManager(llm.NewFakeLLM(nil), Cfg{
			MaxTokens: 1, KeepRecentChars: 100000, HardTruncChars: 100000,
			CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
		}, "sys", dir)
		for i := 0; i < n; i++ {
			m.AddMessage(&types.RawEntry{Role: "user", Content: "一条超过阈值的长消息，用来把会话推到需要压缩的判定里"})
		}
		m.maybeCompress() // AddMessage 里已经调过一次，这里再显式调一次：两次都必须无事发生
		s := m.Session()
		if len(s.Messages) != n {
			t.Errorf("n=%d：没有原文可压时条数不该变，得 %d", n, len(s.Messages))
		}
		if len(s.Summaries) > 0 {
			t.Errorf("n=%d：不该产生任何摘要，得 %d 条", n, len(s.Summaries))
		}
	}
}

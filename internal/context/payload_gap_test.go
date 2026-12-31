package context

// 压缩阈值必须按「真发出去的载荷」对齐（小K F3 + 小邻 独立复核）：结构化估算只按
// system+摘要+消息+快照累加，而每轮请求还带工具声明等结构性片段。补法是在真要发请求
// 的地方量差值，所以这条钉的是「量到了」——不是某个具体数字。

import (
	"testing"

	"okhuman/internal/llm"
	"okhuman/internal/types"
)

func TestPayloadGapMeasuredAtSend(t *testing.T) {
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m.AddMessage(&types.RawEntry{Role: "user", Content: "主人的一条消息"})

	m.mu.Lock()
	before := m.estimateTotalLocked()
	gapBefore := m.payloadGapTokens
	m.mu.Unlock()
	if gapBefore != 0 {
		t.Fatalf("没发过请求时缺口应为 0，实得 %d", gapBefore)
	}

	m.Compose() // 真发请求的入口：它会顺手量一次真实载荷

	m.mu.Lock()
	after := m.estimateTotalLocked()
	gap := m.payloadGapTokens
	m.mu.Unlock()
	if gap <= 0 {
		t.Fatalf("工具声明每轮都在载荷里，量完必须出现缺口：%d", gap)
	}
	if after <= before {
		t.Fatalf("补上缺口后阈值应比纯结构估更高：%d → %d", before, after)
	}
}

// 缺口不能在"重启后到第一次 Compose 之前"这段是 0（小邻 复核）：那段时间 maybeCompress
// 看到的是纯结构估算，工具声明那一段没算进去——贴近上限的会话会晚一轮才压。
func TestGapMeasuredAtRestore(t *testing.T) {
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m.AddMessage(&types.RawEntry{Role: "user", Content: "重启前的一条消息"})
	snap := m.Session()

	m2 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m2.Restore(snap) // 没有 Compose、没有 SyncState
	m2.mu.Lock()
	gap := m2.payloadGapTokens
	m2.mu.Unlock()
	if gap <= 0 {
		t.Fatalf("恢复会话后缺口就该量出来（工具声明每轮都在载荷里）：%d", gap)
	}
}

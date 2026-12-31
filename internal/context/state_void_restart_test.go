package context

// 「已取消注入」那句作废声明不能只活在内存台账里（小邻 N1）：台账是按注册表现状重建的，
// 于是「取消之后还没跑过任何一轮就重启」这条路径上，历史里留着旧全文，模型却永远
// 不会看到一句作废。作废意图不必另存字段——历史本身就是「曾经注入过什么」的记录。

import (
	"strings"
	"testing"

	"okhuman/internal/llm"
)

func TestVoidNoteSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	p := writeFile(t, dir, "a.md", "曾经在上下文里的内容")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	if notes := m.SyncState(); len(notes) != 1 {
		t.Fatalf("先注入一条：%v", notes)
	}
	if _, err := m.StateRemove(p); err != nil {
		t.Fatal(err)
	}
	snap := m.Session()

	m2 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m2.Restore(snap)
	if notes := m2.SyncState(); len(notes) != 1 || !strings.HasSuffix(notes[0], " removed") {
		t.Fatalf("重启后仍欠一句作废声明：%v", notes)
	}
	if got := lastMsg(m2); !strings.Contains(got, "已取消注入") {
		t.Fatalf("那句作废没进上下文：%q", got)
	}
	// 说过一次就完了：再重启一遍不该又说一遍（否则每次重启多一条噪音）
	m3 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m3.Restore(m2.Session())
	if notes := m3.SyncState(); len(notes) != 0 {
		t.Fatalf("作废已经说过，重启后不该重复：%v", notes)
	}
}

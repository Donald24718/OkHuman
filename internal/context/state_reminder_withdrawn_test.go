package context

// 取消注入时那句话要说对两半（小邻 两次复核）：
//   真注入过正文 → 「此前注入的这份内容作废」；哪怕它后来长大到超限或读不到了，作废的仍是那份正文。
//   从没注入过（只提醒过"超上限未注入"/"读不到"）→ 撤的是**提醒**；说作废会把模型指到一个不存在的正文上。
// 判据是单调的 everInjected。我第一版用「历史最后一条是什么」判，把上面两半各说错了一遍，
// 而且下面的旧测试把错话钉成了契约——现在两种序列各钉一条，重启路径也各钉一条。

import (
	"strings"
	"testing"

	"okhuman/internal/llm"
)

// 序列：小文件注入过 → 长大到超限（只剩提醒）→ 取消。该说的是作废。
func TestInjectedThenOversizeStillSaysVoid(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10) // 单文件上限 10 字符
	p := writeFile(t, dir, "grow.md", "十个字符刚好进")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	if notes := m.SyncState(); len(notes) != 1 {
		t.Fatalf("先注入一份没超限的：%v", notes)
	}
	writeFile(t, dir, "grow.md", strings.Repeat("汉", 200))
	if notes := m.SyncState(); len(notes) != 1 {
		t.Fatalf("长大后要出一条「超上限未注入」的提醒：%v", notes)
	}
	if _, err := m.StateRemove(p); err != nil {
		t.Fatal(err)
	}
	m.SyncState()
	got := lastMsg(m)
	if !strings.Contains(got, "此前注入的这份内容作废") {
		t.Fatalf("那份正文真进过上下文，要作废的是它：%q", got)
	}
	if strings.Contains(got, "从来没有内容进过上下文") {
		t.Fatalf("说成了「从来没有内容进过上下文」，可它注入过：%q", got)
	}
}

// 序列：注册时小 → 在同步之前长大 → 只提醒过一次 → 取消。该说的是撤提醒。
func TestNeverInjectedSaysReminderWithdrawn(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10)
	p := writeFile(t, dir, "cold.md", "十个字符刚好进")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "cold.md", strings.Repeat("汉", 200)) // 一次都没同步过
	if notes := m.SyncState(); len(notes) != 1 {
		t.Fatalf("第一次同步只能出提醒：%v", notes)
	}
	if got := lastMsg(m); !strings.Contains(got, "超上限未注入") {
		t.Fatalf("提醒本身不对：%q", got)
	}
	if _, err := m.StateRemove(p); err != nil {
		t.Fatal(err)
	}
	m.SyncState()
	got := lastMsg(m)
	if !strings.Contains(got, "从来没有内容进过上下文") {
		t.Fatalf("这份正文从没进过上下文，要撤的是提醒：%q", got)
	}
	if strings.Contains(got, "此前注入的这份内容作废") {
		t.Fatalf("说作废会指向一个不存在的正文：%q", got)
	}
}

// 重启路径同两半。注入过 → 后来超限 → 取消（还没跑过一轮）→ 重启：必须补一句作废。
// 这正是上一版"只认历史最后一条"漏掉的那半。
func TestRestartSeedsVoidAfterPriorInjectionEvenIfLastWasOversize(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10)
	p := writeFile(t, dir, "grow2.md", "十个字符刚好进")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	if notes := m.SyncState(); len(notes) != 1 {
		t.Fatalf("先注入：%v", notes)
	}
	writeFile(t, dir, "grow2.md", strings.Repeat("汉", 200))
	if notes := m.SyncState(); len(notes) != 1 {
		t.Fatalf("要有一条超上限提醒：%v", notes)
	}
	if _, err := m.StateRemove(p); err != nil {
		t.Fatal(err)
	}
	snap := m.Session()

	m2 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10)
	m2.Restore(snap)
	if notes := m2.SyncState(); len(notes) != 1 || !strings.HasSuffix(notes[0], " removed") {
		t.Fatalf("那份正文注入过，重启后仍欠一句作废：%v", notes)
	}
	if got := lastMsg(m2); !strings.Contains(got, "此前注入的这份内容作废") {
		t.Fatalf("文案不对：%q", got)
	}
}

// 从没注入过 → 取消 → 重启：什么也不说（历史里没有欠着的正文）。
func TestRestartSilentWhenNeverInjected(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10)
	p := writeFile(t, dir, "cold2.md", "十个字符刚好进")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "cold2.md", strings.Repeat("汉", 200))
	if notes := m.SyncState(); len(notes) != 1 {
		t.Fatalf("只能出提醒：%v", notes)
	}
	if _, err := m.StateRemove(p); err != nil {
		t.Fatal(err)
	}
	snap := m.Session()

	m2 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10)
	m2.Restore(snap)
	if notes := m2.SyncState(); len(notes) != 0 {
		t.Fatalf("那份正文从没进过上下文，重启后不该说任何一句作废：%v ｜ %q", notes, lastMsg(m2))
	}
}

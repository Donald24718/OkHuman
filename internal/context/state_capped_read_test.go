package context

// 单文件上限是**上下文预算**，不是「读多少字节」的预算：判定超上限只需要读到
// 4*maxChars+1 字节（一个 UTF-16 unit 最少对应 4 个 UTF-8 字节）。这几条钉的是
// 小邻 N1——上限原本只拦「注入」，拦不住「读与计数」本身。

import (
	"os"
	"strings"
	"testing"
)

func TestOversizeConcludedWithoutReadingWholeFile(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, nil, 10, 10) // 上限 10 字符
	p := writeFile(t, dir, "big.md", strings.Repeat("x", 5000))
	_, err := m.StateAdd(p)
	if err == nil || !strings.Contains(err.Error(), "字符数超出限制") {
		t.Fatalf("5000 字节对 10 字符上限必须报错，实得 %v", err)
	}
	if !strings.Contains(err.Error(), "至少") {
		t.Fatalf("没读全就不能报出确切字符数，措辞要留下界：%q", err.Error())
	}
}

// 注册时小、之后被外部改大：注入侧与快照侧都按同一个「至少」口径说，不许一处报
// 精确值一处报下界（同一个事实两处口径不同是小影那轮簇 B 的形状）。
func TestGrownOversizeSaysLowerBoundBothSides(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, nil, 10, 10)
	p := writeFile(t, dir, "a.md", "十字")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("超", 2000)), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := m.SyncState(); len(got) != 1 || !strings.HasSuffix(got[0], " oversize") {
		t.Fatalf("改大后要按超上限处理：%v", got)
	}
	if got := lastMsg(m); !strings.Contains(got, "超过单文件上限") || !strings.Contains(got, "至少") {
		t.Fatalf("增量项措辞不对：%q", got)
	}
	m.refreshStateSnapshotLocked()
	if snap := m.Session().StateSnapshot; !strings.Contains(snap, "超过单文件上限") ||
		strings.Contains(snap, strings.Repeat("超", 2000)) {
		t.Fatalf("快照侧口径不一致或仍带正文：%q", snap[:120])
	}
}

func TestStateListMarksOverLimit(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, nil, 10, 10)
	p := writeFile(t, dir, "a.md", "十字")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	if got := m.StateList(); len(got) != 1 || got[0].OverLimit {
		t.Fatalf("未超限时不该标 over_limit：%+v", got)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("y", 4000)), 0o644); err != nil {
		t.Fatal(err)
	}
	got := m.StateList()
	if len(got) != 1 || !got[0].OverLimit || got[0].Chars == 0 {
		t.Fatalf("超上限要如实标出下界而非静默给个数：%+v", got)
	}
}

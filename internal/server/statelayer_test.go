package server

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	ctxmgr "okhuman/internal/context"
)

// list 行的 Chars 对超上限文件是**下界**（readStateCapped 到闸收手）：快照/增量项与
// StateAdd 的错误文本都写「至少」，工具文本不能报成精确数（2026-12-30 小邻 交叉复核）。
func TestStateCallListOversizeSaysLowerBound(t *testing.T) {
	dir := t.TempDir()
	m := ctxmgr.NewManager(nil, ctxmgr.Cfg{
		MaxTokens: 1_000_000, KeepRecentChars: 10, HardTruncChars: 4000,
		StreamIdleMS: 200, CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
		StateMaxFiles: 10, StateMaxChars: 10,
	}, "sys", dir)
	normal := filepath.Join(dir, "normal.txt")
	gone := filepath.Join(dir, "gone.txt")
	oversize := filepath.Join(dir, "oversize.txt")
	for _, p := range []string{normal, gone, oversize} {
		if err := os.WriteFile(p, []byte("ab"), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, err := m.StateAdd(p); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(normal, []byte("abcd"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(gone); err != nil {
		t.Fatal(err)
	}
	// 超上限文件进注册表的唯一路：注册时小、之后被外部改大
	if err := os.WriteFile(oversize, []byte(strings.Repeat("x", 4000)), 0o644); err != nil {
		t.Fatal(err)
	}

	text, err := stateCall(m, map[string]interface{}{"action": "list"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "- "+normal+"（4 字符）") {
		t.Fatalf("普通文件应报精确字符数：%s", text)
	}
	if !strings.Contains(text, "- "+gone+"（当前读不到）") {
		t.Fatalf("读不到的文件应有标记：%s", text)
	}
	// 4000 字节对 10 字符上限：闸 4*10+1=41 字节，读到的下界是 41 个字符
	if !strings.Contains(text, "- "+oversize+"（至少 41 字符：超单文件上限 10，未整份读，不会注入）") {
		t.Fatalf("超上限文件必须按下界措辞，实得整段：\n%s", text)
	}
	if strings.Contains(text, "（41 字符）") || strings.Contains(text, "（4000 字符）") {
		t.Fatalf("下界被报成了精确数：\n%s", text)
	}
}

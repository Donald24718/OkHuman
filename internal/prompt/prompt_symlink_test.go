package prompt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 2026-12-30 审计：软链来的 .md 以前被静默跳过（目录里明明有文件却不见了）。
func TestLoadPromptDirFollowsSymlinks(t *testing.T) {
	d := t.TempDir()
	real := filepath.Join(d, "real.txt")
	if err := os.WriteFile(real, []byte("链接过来的正文"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(d, "01-link.md")); err != nil {
		t.Fatal(err)
	}
	got := LoadPromptDir(d)
	if got.Fallback {
		t.Fatalf("软链 .md 应被读入，却回退了内置提示词")
	}
	if !strings.Contains(got.Prompt, "链接过来的正文") {
		t.Errorf("软链正文缺失：%q", got.Prompt)
	}
}

// 断链的 .md 不再静默消失：进 Unreadable 让人看见。
func TestLoadPromptDirBrokenSymlinkIsUnreadable(t *testing.T) {
	d := t.TempDir()
	if err := os.Symlink(filepath.Join(d, "missing.txt"), filepath.Join(d, "01-broken.md")); err != nil {
		t.Fatal(err)
	}
	got := LoadPromptDir(d)
	if len(got.Unreadable) != 1 || got.Unreadable[0] != "01-broken.md" {
		t.Fatalf("断链应进 Unreadable，得 %v", got.Unreadable)
	}
	if !got.Fallback {
		t.Errorf("只有断链时应回退内置提示词")
	}
}

package runtimeconfig

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadFromMissingConfigFails(t *testing.T) {
	_, err := LoadFrom(t.TempDir())
	if err == nil || !contains(err.Error(), "config.json 不存在") {
		t.Fatalf("缺 config 应明确报错，实际: %v", err)
	}
}

func TestLoadFromResolvesStateDirAndRoundTrips(t *testing.T) {
	root := t.TempDir()
	content := []byte(`{"state_dir":"data/browser","chrome_path":"/opt/browser/chrome"}`)
	if err := os.WriteFile(filepath.Join(root, "config.json"), content, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadFrom(root)
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "data/browser")
	if cfg.StateDir != want || cfg.ChromePath != "/opt/browser/chrome" {
		t.Fatalf("配置往返不对: %+v", cfg)
	}
	if got := StateFile(cfg, 1234, "state"); got != filepath.Join(want, "okhuman-browser-1234.state") {
		t.Fatalf("状态文件路径不对: %s", got)
	}
}

func TestLoadFromMissingKeysFail(t *testing.T) {
	for _, content := range []string{`{"chrome_path":"/opt/browser/chrome"}`, `{"state_dir":"data"}`} {
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "config.json"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadFrom(root); err == nil {
			t.Fatalf("缺键不应成功: %s", content)
		}
	}
}

func contains(s, sub string) bool {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}

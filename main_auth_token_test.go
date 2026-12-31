package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"okhuman/internal/config"
)

// 令牌必须"生成一次、落盘、之后复用"；写不回去就不能带着空令牌启动。
func TestEnsureAuthTokenGeneratesOnceThenReuses(t *testing.T) {
	root := t.TempDir()
	cfg := config.Default()
	if cfg.Server.AuthToken != "" {
		t.Fatal("出厂默认不该带令牌")
	}
	var logged []string
	logf := func(f string, a ...interface{}) { logged = append(logged, f) }

	got, err := ensureAuthToken(root, cfg, logf)
	if err != nil {
		t.Fatal(err)
	}
	if !got || len(cfg.Server.AuthToken) != 64 {
		t.Fatalf("应生成 64 位 hex 令牌，得 generated=%v len=%d", got, len(cfg.Server.AuthToken))
	}
	raw, err := os.ReadFile(filepath.Join(root, "config", "user.json"))
	if err != nil {
		t.Fatalf("令牌没落盘：%v", err)
	}
	var doc map[string]interface{}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	sec, ok := doc["server"].(map[string]interface{})
	if !ok || sec["auth_token"] != cfg.Server.AuthToken {
		t.Errorf("user.json 里的 server.auth_token 与生效配置不一致：%s", raw)
	}
	if len(logged) != 1 || strings.Contains(strings.Join(logged, "\n"), cfg.Server.AuthToken) {
		t.Errorf("应只打一行且不含令牌值：%q", logged)
	}

	// 第二次（相当于重启后重新 Load 到的配置）不许换令牌。
	before := cfg.Server.AuthToken
	again, err := ensureAuthToken(root, cfg, logf)
	if err != nil {
		t.Fatal(err)
	}
	if again || cfg.Server.AuthToken != before {
		t.Errorf("已有令牌时不该再生成（again=%v）", again)
	}
	if len(logged) != 1 {
		t.Errorf("第二次不该再打日志：%q", logged)
	}
}

func TestEnsureAuthTokenFailsWhenConfigUnwritable(t *testing.T) {
	root := t.TempDir()
	// config 是个文件而不是目录 → SaveUserPatch 必然写不进去
	if err := os.WriteFile(filepath.Join(root, "config"), []byte("not a dir"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.Default()
	if _, err := ensureAuthToken(root, cfg, func(string, ...interface{}) {}); err == nil {
		t.Fatal("写不回配置必须报错（不能带着空令牌启动）")
	}
}

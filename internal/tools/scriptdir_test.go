package tools

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func resetScriptDir(t *testing.T) {
	t.Helper()
	prev := ""
	if v, ok := scriptDir.Load().(string); ok {
		prev = v
	}
	t.Cleanup(func() {
		if prev == "" {
			scriptDir.Store("")
		} else {
			scriptDir.Store(prev)
		}
	})
}

// TestScriptLandsInConfiguredDirAndCleanedUp 脚本落点 = 配置的目录（不是共享 /tmp），
// 目录权限 0700（命令全文不外泄），执行完 defer 删除不留残留。
func TestScriptLandsInConfiguredDirAndCleanedUp(t *testing.T) {
	resetScriptDir(t)
	dir := filepath.Join(t.TempDir(), "bash-jobs") // 新建路径：MkdirAll 应给 0700
	SetScriptDir(dir)
	if scriptDirNow() != dir {
		t.Fatalf("SetScriptDir 未生效：%s", scriptDirNow())
	}
	if st, err := os.Stat(dir); err != nil || st.Mode().Perm() != 0o700 {
		t.Errorf("脚本目录应为 0700，实际 %v err=%v", st.Mode().Perm(), err)
	}
	// 预置一个权限松的目录：SetScriptDir 必须收紧（命令全文不外泄）
	loose := filepath.Join(t.TempDir(), "loose")
	if err := os.MkdirAll(loose, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Chmod(loose, 0o755)
	SetScriptDir(loose)
	if st, _ := os.Stat(loose); st.Mode().Perm() != 0o700 {
		t.Errorf("已存在目录应被收紧为 0700，实际 %s", st.Mode().Perm())
	}
	Configure(30000, 600000, SearchSpec{})
	out, err := ExecuteTool("bash", map[string]interface{}{"command": "echo ok-c5"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "ok-c5") {
		t.Errorf("输出异常：%q", out)
	}
	ms, _ := filepath.Glob(filepath.Join(dir, "okhuman-bash-*"))
	if len(ms) != 0 {
		t.Errorf("执行后脚本未删除：%v", ms)
	}
}

// TestCleanupStaleScripts 上次被 SIGKILL 留下的残留（mtime 早于本次进程启动）在启动时
// 被清掉；本次刚创建的（在用）不动。
func TestCleanupStaleScripts(t *testing.T) {
	resetScriptDir(t)
	dir := t.TempDir()
	SetScriptDir(dir)
	stale := filepath.Join(dir, "okhuman-bash-1-aaaa.sh")
	fresh := filepath.Join(dir, "okhuman-bash-2-bbbb.sh")
	for _, f := range []string{stale, fresh} {
		if err := os.WriteFile(f, []byte("echo x"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(stale, old, old); err != nil {
		t.Fatal(err)
	}
	if n := CleanupStaleScripts(); n != 1 {
		t.Errorf("应清 1 个，实际 %d", n)
	}
	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Error("遗留脚本未被清掉")
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Error("本次在用的脚本被误删")
	}
}

// TestCleanupSkipsFallbackDir 未接线（回退共享 /tmp）时绝不清理共享目录：
// 那里可能有别的实例的脚本正在用。
func TestCleanupSkipsFallbackDir(t *testing.T) {
	resetScriptDir(t)
	scriptDir.Store("")
	// 探针：放一条"若真去扫共享目录就会被清掉"的文件——CleanupStaleScripts 只清 mtime 早于
	// 本进程启动的 okhuman-bash-*（tools.go），所以把它拨到一小时前。不比对目录快照：别人的
	// 建/删都不影响它（小和压测里集合断言仍会被并发删除撞红），而 /tmp 里恰好没有旧文件时
	// 只断 n==0 什么也探不到（小邻：删掉回退闸门 3/3 仍 PASS）。
	// 名字带 pid：这台机器上常有两个副本同时验同一个 tip，固定名会让一方的 defer Remove 删掉另一方的探针（小邻）
	probe := filepath.Join(os.TempDir(), "okhuman-bash-cleanup-probe-"+strconv.Itoa(os.Getpid()))
	if err := os.WriteFile(probe, []byte("# probe\n"), 0o600); err != nil {
		t.Fatalf("放探针失败：%v", err)
	}
	defer os.Remove(probe)
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(probe, old, old); err != nil {
		t.Fatalf("拨旧 mtime 失败：%v", err)
	}
	if n := CleanupStaleScripts(); n != 0 {
		t.Errorf("回退态不应清理任何文件，实际清了 %d", n)
	}
	if _, err := os.Stat(probe); err != nil {
		t.Errorf("回退态去动共享目录了（探针被清）：%v", err)
	}
	if scriptDirNow() != os.TempDir() {
		t.Errorf("回退态应落 os.TempDir()，实际 %s", scriptDirNow())
	}
}

// TestSelfIDDeclaredToToolChild 身份声明走环境：跑工具的实例告诉子进程"我是谁"，
// 插件（agent-wire 等）据此知道回信投哪、等待记录落哪，不必猜父进程。
func TestSelfIDDeclaredToToolChild(t *testing.T) {
	prev, _ := selfID.Load().([]string)
	// 先清掉继承来的同名变量：这测试常由 agent 的 bash 工具跑，那个环境里就带着这两条声明，
	// 不清就把"父进程本来有声明"误判成"SetSelfID 污染了本进程"。
	prevURL, hadURL := os.LookupEnv("OKHUMAN_SELF_URL")
	prevDir, hadDir := os.LookupEnv("OKHUMAN_DATA_DIR")
	os.Unsetenv("OKHUMAN_SELF_URL")
	prevTok, hadTok := os.LookupEnv("OKHUMAN_AUTH_TOKEN")
	os.Unsetenv("OKHUMAN_DATA_DIR")
	os.Unsetenv("OKHUMAN_AUTH_TOKEN")
	t.Cleanup(func() {
		selfID.Store(prev) // atomic.Value 不许存 nil，空切片即"不注入"
		if hadURL {
			os.Setenv("OKHUMAN_SELF_URL", prevURL)
		}
		if hadDir {
			os.Setenv("OKHUMAN_DATA_DIR", prevDir)
		}
		if hadTok {
			os.Setenv("OKHUMAN_AUTH_TOKEN", prevTok)
		}
	})
	Configure(30000, 600000, SearchSpec{})
	SetSelfID(4321, filepath.Join(t.TempDir(), "data-4321"), "tok-4321")
	out, err := ExecuteTool("bash", map[string]interface{}{
		"command": "printf '%s|%s\\n' \"$OKHUMAN_SELF_URL\" \"$OKHUMAN_DATA_DIR\" \"$OKHUMAN_AUTH_TOKEN\""})
	if err != nil {
		t.Fatal(err)
	}
	// 令牌也声明下去：插件（agent-wire / voice-chat / lan-bridge）调本实例 API 时要带
	// Authorization，否则鉴权改成 token 之后它们的回调一律 401。
	if !strings.Contains(out, "http://127.0.0.1:4321") || !strings.Contains(out, "data-4321") || !strings.Contains(out, "tok-4321") {
		t.Errorf("工具子进程没收到身份声明：%q", out)
	}
	// 本进程环境不该被污染（否则会被 exec 出去的东西继承成假声明）
	if os.Getenv("OKHUMAN_SELF_URL") != "" {
		t.Errorf("SetSelfID 污染了本进程环境")
	}
}

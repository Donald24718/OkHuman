package tools

import (
	"os"
	"path/filepath"
	"testing"
)

// SetSelfID 除了给子进程声明 env，还必须把生效令牌落进 <dataDir>/auth-token：
// cron / lan-bridge / gpu-window 这类独立常驻服务收不到 env，只能按端口去数据目录取。
func TestSetSelfIDWritesAuthTokenFile(t *testing.T) {
	d := t.TempDir()
	if err := SetSelfID(8451, d, "tok-abc"); err != nil {
		t.Fatalf("写令牌文件失败：%v", err)
	}
	p := filepath.Join(d, "auth-token")
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("读 %s：%v", p, err)
	}
	if string(b) != "tok-abc" {
		t.Errorf("文件内容 = %q，要 %q（内容就是令牌本身，不加换行）", string(b), "tok-abc")
	}
	if fi, err := os.Stat(p); err != nil {
		t.Fatal(err)
	} else if fi.Mode().Perm() != 0600 {
		t.Errorf("权限 = %o，要 600（令牌不该被同机其它用户读到）", fi.Mode().Perm())
	}
	// 改令牌必须覆盖，不能追加或留旧值
	if err := SetSelfID(8451, d, "tok-rotated"); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(p); string(b) != "tok-rotated" {
		t.Errorf("换令牌后文件没跟上：%q", string(b))
	}
}

// 没配 dataDir / 没配令牌时不去建一个空文件（读方按"文件不存在 = 取不到"处理）。
func TestSetSelfIDSkipsEmptyTokenOrDir(t *testing.T) {
	d := t.TempDir()
	SetSelfID(8451, "", "x")
	SetSelfID(8451, d, "")
	if _, err := os.Stat(filepath.Join(d, "auth-token")); !os.IsNotExist(err) {
		t.Errorf("空令牌/空数据目录不该写出 auth-token，实得 err=%v", err)
	}
}

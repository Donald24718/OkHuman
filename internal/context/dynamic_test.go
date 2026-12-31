package context

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"okhuman/internal/types"
)

// TestPortToPID 真实监听端口 → 应找到自己（/proc 扫描链路 e2e）
func TestPortToPID(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	if got := portToPID(port); got != os.Getpid() {
		t.Fatalf("portToPID(%d)=%d，want %d", port, got, os.Getpid())
	}
	if got := portToPID(1); got != -1 {
		t.Fatalf("portToPID(1)=%d，want -1", got)
	}
}

// TestParseHostPort base_url 解析
func TestParseHostPort(t *testing.T) {
	cases := []struct {
		in, wantHost string
		wantPort     int
	}{
		{"http://127.0.0.1:8080/v1", "127.0.0.1:8080", 8080},
		{"http://localhost:9000", "localhost:9000", 9000},
		{"", "", 0},
	}
	for _, c := range cases {
		h, p := parseHostPort(c.in)
		if h != c.wantHost || p != c.wantPort {
			t.Fatalf("parseHostPort(%q)=(%q,%d)，want (%q,%d)", c.in, h, p, c.wantHost, c.wantPort)
		}
	}
}

// TestComposeLocked 动态注入：系统首自我块 + 每条消息尾时间戳
func TestComposeLocked(t *testing.T) {
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port
	m := NewManager(nil, Cfg{CharsPerToken: 1.5}, "原始系统提示词", t.TempDir())
	m.SetSelfInfo(SelfInfo{Port: 8461, DataDir: "/tmp/x", LLMBaseURL: "http://127.0.0.1:" + strconv.Itoa(port) + "/v1"})
	exeDir := ""
	if exe, err := os.Executable(); err == nil {
		exeDir = filepath.Dir(strings.TrimSuffix(exe, " (deleted)"))
	}
	m.AddMessage(&types.RawEntry{Role: "user", Content: "你好"})
	msgs := m.Compose()
	sys, _ := msgs[0].Content.(string)
	if !strings.HasPrefix(sys, "[你的生命]") {
		t.Fatalf("system 未以自我块开头: %s", sys[:min(40, len(sys))])
	}
	// 「压缩轮」那句在生命块之后（2026-12-23）：压缩请求复用这份 system，那句要在
	// 压缩轮的输入里出现，比每次等模型调了工具再判废重试省一整轮。
	wants := []string{"服务端口：8461", "进程 PID：", "源码位置：", "数据目录：/tmp/x", "127.0.0.1:" + strconv.Itoa(port), "原始系统提示词",
		"[压缩轮] 系统偶尔会把最旧的一段对话交给你写成总结",
		"真实数据目录 `/tmp/x`"}
	if exeDir != "" {
		wants = append(wants, exeDir)
	}
	for _, want := range wants {
		if !strings.Contains(sys, want) {
			t.Fatalf("自我块缺 %q:\n%s", want, sys)
		}
	}
	// [文件落点] 必须在 [指令] 与 [压缩轮] 之间：现网就是这个顺序（它是一条规则，不是末尾附注）。
	if iZhi, iWen, iYa := strings.Index(sys, "[指令]"), strings.Index(sys, "[文件落点]"), strings.Index(sys, "[压缩轮]"); iWen < 0 || iZhi > iWen || iWen > iYa {
		t.Fatalf("[文件落点] 应在 [指令] 与 [压缩轮] 之间，实得 指令=%d 落点=%d 压缩轮=%d", iZhi, iWen, iYa)
	}
	if !strings.HasSuffix(sys, "原始系统提示词") {
		t.Fatalf("system 尾应原样结束（无时间戳追加）: ...%s", sys[min(60, len(sys)):])
	}
	// 注意 msgs[1] 现在是紧跟 system 的形状占位（见 no_user_wire_test.go）——
	// 这里要核的是**真实** user 消息不被追加时间戳，所以跳过占位找它。
	found := false
	for i := 1; i < len(msgs); i++ {
		if u, _ := msgs[i].Content.(string); u == "你好" {
			found = true
		}
	}
	if !found {
		t.Fatalf("user 消息应原样（无时间戳、内容不被改写）：%q", msgs[min(1, len(msgs)-1)].Content)
	}
}

// {{DATA_DIR}}：提示词文件里可以写这个占位，出网前换成真实数据目录（与 [文件落点] 配套）。
// 去掉 manager.go 里那次 ReplaceAll，这条就红。
func TestSystemPromptDataDirPlaceholder(t *testing.T) {
	dir := t.TempDir()
	m := NewManager(nil, Cfg{CharsPerToken: 1.5}, "落点={{DATA_DIR}}/note 原始系统提示词", dir)
	sys, _ := m.Compose()[0].Content.(string)
	if strings.Contains(sys, "{{DATA_DIR}}") {
		t.Fatalf("占位没被替换：%s", sys)
	}
	if !strings.Contains(sys, "落点="+dir+"/note") {
		t.Errorf("应换成真实数据目录 %s，实际载荷：%s", dir, sys)
	}
}

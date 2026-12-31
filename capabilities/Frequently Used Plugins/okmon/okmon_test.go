package main

import "testing"

func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"/opt/svc":  `'/opt/svc'`,
		"/a b/c":    `'/a b/c'`,
		`it's here`: `'it'\''s here'`,
		"":          "''",
	}
	for in, want := range cases {
		if got := shellQuote(in); got != want {
			t.Errorf("shellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSsLineRe(t *testing.T) {
	// 192.0.2.0/24 是 RFC 5737 文档保留网段，不指本机任何服务
	line := "LISTEN 0      128        192.0.2.10:18081      0.0.0.0:*    users:((\"demo-svc\",pid=4242,fd=11))"
	m := ssLineRe.FindStringSubmatch(line)
	if m == nil {
		t.Fatalf("ssLineRe 没匹配: %s", line)
	}
	if m[1] != "18081" || m[2] != "demo-svc" || m[3] != "4242" {
		t.Errorf("分组提取错: %v", m)
	}
	if m2 := ssLineRe.FindStringSubmatch("LISTEN 0      4096   192.0.2.10:53        0.0.0.0:*"); m2 != nil {
		t.Errorf("没有 users 的行不应匹配: %v", m2)
	}
}

func TestFindPidMiss(t *testing.T) {
	// 端口 1（tcpmux 保留位）本不该有监听者；真有则夹具失效，跳过而不是错
	if pids := pidsByPort(1); len(pids) > 0 {
		t.Skipf("端口 1 有监听者 %v，换个夹具", pids)
	}
	s := Service{Port: 1, Match: "no-such-comm-xyz"}
	if pid := findPid(s); pid != 0 {
		t.Errorf("端口与 comm 都没中应返回 0，实得 %d", pid)
	}
}

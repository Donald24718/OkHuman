package main

// QQ 消息 → 实例 /enqueue 的鉴权（2026-12-25：实例侧改 Bearer 令牌后不带就 401，
// 用户那边只是"QQ 发消息没反应"）。令牌按端口现取，401 时点名试过的文件，
// 并且换令牌那一瞬重读重试一次。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

func noopLogf(string) {}

func writeToken(t *testing.T, root, port, tok string) string {
	t.Helper()
	d := filepath.Join(root, "okhuman-"+port)
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, "auth-token")
	if err := os.WriteFile(p, []byte(tok+"\n"), 0o600); err != nil { // 文件带尾换行，用时要裁掉
		t.Fatal(err)
	}
	return p
}

func TestEnqueueSendsInstanceToken(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	var gotAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/enqueue" {
			http.NotFound(w, r)
			return
		}
		gotAuth = r.Header.Get("Authorization")
		_ = json.NewEncoder(w).Encode(map[string]any{"queued": true, "position": 1})
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	writeToken(t, root, u.Port(), "qq-instance-tok")
	h := makeOnStream(srv.URL, "i1", noopLogf)
	if err := h("你好"); err != nil {
		t.Fatalf("入队失败: %v", err)
	}
	if gotAuth != "Bearer qq-instance-tok" {
		t.Errorf("没带上按端口取到的实例令牌（尾换行要裁掉）：%q", gotAuth)
	}
}

func TestEnqueue401NamesTriedFile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"令牌不对"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	want := writeToken(t, root, u.Port(), "wrong-tok")
	err := makeOnStream(srv.URL, "i1", noopLogf)("你好")
	if err == nil {
		t.Fatal("401 被吞了")
	}
	if !strings.Contains(err.Error(), want) {
		t.Errorf("401 报错里没点名试过的文件 %s：%v", want, err)
	}
}

// 实例换过令牌而本进程手里那份是旧的：撞 401 后重读文件再试一次，用户不该因此丢消息。
func TestEnqueue401RetriesWithRotatedToken(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	var gotAuths []string
	var path string // 端口要等 server 起来才知道；handler 只在请求里读它，那时已经写好
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuths = append(gotAuths, r.Header.Get("Authorization"))
		if len(gotAuths) == 1 {
			// 轮换发生在"第一个请求被处理时"——此刻 makeOnStream 必然已经读过旧令牌。
			// 另起 goroutine 写文件会抢窗口：`-race` 的插桩一改时序就红（小鲸实测约 1/10）。
			if err := os.WriteFile(path, []byte("new-tok\n"), 0o600); err != nil {
				t.Error(err)
			}
			http.Error(w, `{"error":"令牌不对"}`, http.StatusUnauthorized)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"queued": true, "position": 1})
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	path = writeToken(t, root, u.Port(), "old-tok")
	h := makeOnStream(srv.URL, "i1", noopLogf)
	if err := h("你好"); err != nil {
		t.Fatalf("换令牌后重试没救回这条消息: %v", err)
	}
	if strings.Join(gotAuths, ",") != "Bearer old-tok,Bearer new-tok" {
		t.Errorf("应当先试旧令牌、401 后重读文件重试一次：%v", gotAuths)
	}
}

// 除 /enqueue 以外，发往实例的其它口子（控制指令、/status 计数、/queue 快照）也必须带令牌。
// /history 与 /events 在 eventsLoop 里，起一条要整套配置，这里没钉住——照记为空档。
func TestInstanceHelpersSendToken(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	var auths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths = append(auths, r.Header.Get("Authorization"))
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"running":false,"queued":[],"context":{"messages":1,"msg_chars":2}}`))
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	writeToken(t, root, u.Port(), "shared-tok")

	if _, _, err := postAgentEndpoint(srv.URL+"/stop", 5*time.Second); err != nil {
		t.Fatalf("postAgentEndpoint: %v", err)
	}
	queueSnapshot(srv.URL)
	ctxSnapshot(srv.URL)
	if len(auths) != 3 {
		t.Fatalf("应打到三个口子，实际 %d", len(auths))
	}
	for i, a := range auths {
		if a != "Bearer shared-tok" {
			t.Errorf("第 %d 个口子没带实例令牌：%q", i+1, a)
		}
	}
}

// /status 读不到时不许把"没读到"说成"没动任何东西"，也不许报数。
func TestMakeOnCommandTruncateUnknownCountsDoesNotClaimNoOp(t *testing.T) {
	f := &fakeInstance{h: map[string]func(http.ResponseWriter){
		"/status": func(w http.ResponseWriter) { http.Error(w, "boom", 500) },
		"/hard-truncate": jsonHandler(map[string]interface{}{
			"ok": true, "detail": "已剥离 2 个注入附件（换成文本存根）\n已裁掉最旧 53 条，全文已存档：/mnt/…",
		}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	reply, err := makeOnCommand(srv.URL, "inst-1", func(string) {})("truncate")
	if err != nil {
		t.Fatalf("读不到计数不该报错：%v", err)
	}
	if strings.Contains(reply, "没动任何东西") {
		t.Errorf("读不到计数时不许断言未改动：%s", reply)
	}
	if !strings.Contains(reply, "已剥离 2 个注入附件") {
		t.Errorf("计数读不到时也要把实例原话给出：%s", reply)
	}
	if regexp.MustCompile(`\d+ → \d+`).MatchString(reply) {
		t.Errorf("没读到计数就不许报成对数字（%q）", reply)
	}
}

// 数据目录根：OKHUMAN_DATA_ROOT 与 config data_root 都没设 → 不猜、取不到令牌。
func TestInstanceTokenNoRootNoGuess(t *testing.T) {
	t.Setenv("OKHUMAN_DATA_ROOT", "")
	old := dataRootForToken
	dataRootForToken = ""
	defer func() { dataRootForToken = old }()
	if tok, tried := instanceToken("http://127.0.0.1:1845"); tok != "" || tried != "" {
		t.Fatalf("都没设时不该猜：%q %q", tok, tried)
	}
}

// config data_root 生效（env 优先于它：env 已设时 config 那份不生效，上面几个测试已覆盖 env 路径）。
func TestInstanceTokenUsesCfgDataRoot(t *testing.T) {
	t.Setenv("OKHUMAN_DATA_ROOT", "")
	old := dataRootForToken
	dataRootForToken = t.TempDir()
	defer func() { dataRootForToken = old }()
	writeToken(t, dataRootForToken, "1845", "cfg-root-tok")
	tok, tried := instanceToken("http://127.0.0.1:1845")
	if tok != "cfg-root-tok" {
		t.Fatalf("config data_root 没生效：tok=%q tried=%q", tok, tried)
	}
}

// 两半做成一半：附件永久剥掉了、最旧那半没裁动。说"没动任何东西"是假的——
// 12-14 的二进制里本来有这一支，重建时漏了（小黑逐字比出来的）。
func TestMakeOnCommandTruncateStrippedButNotCut(t *testing.T) {
	f := &fakeInstance{h: map[string]func(http.ResponseWriter){
		"/status":        jsonHandler(map[string]interface{}{"context": map[string]interface{}{"messages": 10, "msg_chars": 900}}),
		"/hard-truncate": jsonHandler(map[string]interface{}{"ok": true, "detail": "已剥离 2 个注入附件（换成文本存根，之后的调用不再发原内容）\n已裁无可裁：context.hard_trunc_chars=150000 比整个会话还宽"}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	reply, err := makeOnCommand(srv.URL, "inst-1", func(string) {})("truncate")
	if err != nil {
		t.Fatalf("做成一半不该报错：%v", err)
	}
	if strings.Contains(reply, "没动任何东西") {
		t.Errorf("附件已永久剥掉，不许说「没动任何东西」：%s", reply)
	}
	for _, want := range []string{"已剥离 2 个注入附件", "最旧那半没裁动", "这次做成的是剥附件"} {
		if !strings.Contains(reply, want) {
			t.Errorf("文案缺 %q：%s", want, reply)
		}
	}
}

// /d 的 no-op 文案：指路那句必须另起一行（拼在实例 detail 尾巴上会读成一句话）。
func TestMakeOnCommandTruncateNoOpPointsOnNewLine(t *testing.T) {
	f := &fakeInstance{h: map[string]func(http.ResponseWriter){
		"/status":        jsonHandler(map[string]interface{}{"context": map[string]interface{}{"messages": 10, "msg_chars": 900}}),
		"/hard-truncate": jsonHandler(map[string]interface{}{"ok": false, "detail": "会话里没有注入附件可剥离\n已裁无可裁：context.hard_trunc_chars=150000 比整个会话还宽"}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	reply, _ := makeOnCommand(srv.URL, "x", func(string) {})("truncate")
	for _, ln := range strings.Split(reply, "\n") {
		if strings.Contains(ln, "会话里没有注入附件可剥离") && strings.Contains(ln, "/r") {
			t.Errorf("指路拼到了实例 detail 那行尾巴上：%q", ln)
		}
	}
	if !strings.Contains(reply, "/r") || !strings.Contains(reply, "没动任何东西") {
		t.Errorf("没做成事要说清未改动并指路 /r：%q", reply)
	}
}

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMakeOnCommandClearSuccessNamesCount(t *testing.T) {
	f := &fakeInstance{h: map[string]func(http.ResponseWriter){
		"/status": jsonHandler(map[string]interface{}{"context": map[string]interface{}{"messages": 145, "msg_chars": 215567}}),
		// 原版的 /c 读的是结构化字段（count / failed），不解析中文 —— 夹具按真实响应形状。
		"/strip-injects": jsonHandler(map[string]interface{}{"ok": true, "count": 2, "failed": []string{"a.png"}, "detail": "已剥离 2 个注入附件（换成文本存根，之后的调用不再发原内容）"}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	reply, err := makeOnCommand(srv.URL, "i", func(string) {})("clear")
	if err != nil {
		t.Fatalf("clear 成功不该报错：%v", err)
	}
	// 成功里夹着部分失败：那句"另有 N 个剥离失败"必须出现（小邻：整句删掉此前全绿）
	for _, want := range []string{"已剥离注入附件", "2 个", "永久生效、不可撤销", "另有 1 个剥离失败"} {
		if !strings.Contains(reply, want) {
			t.Errorf("文案缺 %q：%s", want, reply)
		}
	}
}

func TestMakeOnCommandClearZeroSaysNothingChanged(t *testing.T) {
	f := &fakeInstance{h: map[string]func(http.ResponseWriter){
		"/status":        jsonHandler(map[string]interface{}{"context": map[string]interface{}{"messages": 10, "msg_chars": 900}}),
		"/strip-injects": jsonHandler(map[string]interface{}{"ok": true, "detail": "本会话没有外部注入附件，或它们已被剥离过"}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	reply, err := makeOnCommand(srv.URL, "i", func(string) {})("clear")
	if err != nil {
		t.Fatalf("0 个不是失败：%v", err)
	}
	if !strings.Contains(reply, "没动任何东西") || !strings.Contains(reply, "/restart") {
		t.Errorf("0 个要说清未改动并指路 /restart：%s", reply)
	}
}

// 有附件但一个都没剥掉：不能说成"没有可剥的附件"（实例原话会跟着，但两句话会打架）。
func TestMakeOnCommandClearAllFailedDoesNotClaimNoneAttached(t *testing.T) {
	f := &fakeInstance{h: map[string]func(http.ResponseWriter){
		"/status":        jsonHandler(map[string]interface{}{"context": map[string]interface{}{"messages": 10, "msg_chars": 900}}),
		"/hard-truncate": jsonHandler(map[string]interface{}{"ok": false, "detail": "注入附件一个都没剥掉（3 个剥离失败，明细见实例日志）\n已裁无可裁：context.hard_trunc_chars=150000 比整个会话还宽"}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	reply, _ := makeOnCommand(srv.URL, "i", func(string) {})("truncate")
	if !strings.Contains(reply, "一个都没剥掉") || strings.Contains(reply, "没有可剥的附件") {
		t.Errorf("剥失败 ≠ 没有附件，要把实例原话带出来：%s", reply)
	}
}

// /restart 的正面路径：会话号、计数、存档状态由结构化字段说成数字（他们的工作区测试断言过，
// 提交树里此前没有一条跑过这条 happy path）。
func TestMakeOnCommandRestartReportsSessionAndArchive(t *testing.T) {
	f := &fakeInstance{h: map[string]func(http.ResponseWriter){
		"/queue": jsonHandler(map[string]interface{}{"queued_count": 0, "running": false}),
		"/reset": jsonHandler(map[string]interface{}{"ok": true, "session": 7, "record": "/x/old.jsonl", "record_msgs": 12}),
	}}
	srv := httptest.NewServer(f)
	defer srv.Close()
	reply, err := makeOnCommand(srv.URL, "i", func(string) {})("restart")
	if err != nil {
		t.Fatalf("reset 成功不该报错：%v", err)
	}
	for _, want := range []string{"已重置会话", "新会话 #7", "12"} {
		if !strings.Contains(reply, want) {
			t.Errorf("文案缺 %q：%s", want, reply)
		}
	}
}

// 控制指令失败的两条出口：非 2xx 要点名状态码与原话；连不上要说"请求失败"。
// 此前提交树里只有 409 那条有测试，其余走不到成功分支的路径都没跑过。
func TestMakeOnCommandControlFailuresSurface(t *testing.T) {
	for _, tc := range []struct {
		name, cmd string
		code      int
		body      map[string]interface{}
	}{
		{"clear 500", "clear", 500, map[string]interface{}{"ok": false, "detail": "内部错"}},
		{"truncate 404", "truncate", 404, map[string]interface{}{"ok": false, "detail": "没有这个"}},
	} {
		f := &fakeInstance{h: map[string]func(http.ResponseWriter){
			"/status":        jsonHandler(map[string]interface{}{"context": map[string]interface{}{"messages": 10, "msg_chars": 900}}),
			"/strip-injects": statusHandler(tc.code, tc.body),
			"/hard-truncate": statusHandler(tc.code, tc.body),
		}}
		srv := httptest.NewServer(f)
		reply, err := makeOnCommand(srv.URL, "i", func(string) {})(tc.cmd)
		srv.Close()
		if err == nil {
			t.Errorf("%s：非 2xx 应当报错，却拿到文案：%s", tc.name, reply)
			continue
		}
		if !strings.Contains(err.Error(), fmt.Sprint(tc.code)) {
			t.Errorf("%s：错误里应当带状态码 %d：%v", tc.name, tc.code, err)
		}
	}
	// 连不上（端口没人听）：要说"请求失败"，不能报成"没动任何东西"（clear 与 restart 两条都要）
	for _, cmd := range []string{"clear", "restart"} {
		reply, err := makeOnCommand("http://127.0.0.1:1", "i", func(string) {})(cmd)
		if err == nil || !strings.Contains(err.Error(), "请求失败") {
			t.Errorf("%s 连不上要说请求失败：err=%v reply=%s", cmd, err, reply)
		}
	}
}

func statusHandler(code int, body interface{}) func(http.ResponseWriter) {
	return func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
	}
}

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMessageWithAttachmentsEnqueuesTextAndPath(t *testing.T) {
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("jpeg-data"))
	}))
	defer imageServer.Close()

	c := &QQChannel{
		shared:   defaultSharedCfg(),
		inboxDir: t.TempDir(),
		logf:     func(string) {},
	}
	c.bot.ChannelID = "c2c:owner"
	c.queueLim = &WindowLimiter{limit: 100}
	c.agentLim = &WindowLimiter{limit: 100}
	var got string
	c.onStream = func(text string) error { got = text; return nil }
	c.sendReplyFn = func(string, string) error { return nil }

	c.handleC2CMessage(&qqMsg{
		Content: sp("看看这张图"), UserOpenID: sp("owner"),
		Attachments: []*qqAttachment{{
			URL: sp(imageServer.URL + "/image"), Filename: sp("photo.jpg"), ContentType: sp("image/jpeg"),
		}},
	})
	if !strings.HasPrefix(got, "看看这张图\n[QQ附件] ") || !strings.Contains(got, ".jpg") {
		t.Fatalf("文字与附件路径没有一起入队：%q", got)
	}
}

func TestPureAttachmentAlsoEnqueues(t *testing.T) {
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("jpeg-data"))
	}))
	defer imageServer.Close()
	c := &QQChannel{shared: defaultSharedCfg(), inboxDir: t.TempDir(), logf: func(string) {}}
	c.bot.ChannelID = "c2c:owner"
	c.queueLim = &WindowLimiter{limit: 100}
	c.agentLim = &WindowLimiter{limit: 100}
	var got string
	c.onStream = func(text string) error { got = text; return nil }
	c.sendReplyFn = func(string, string) error { return nil }
	c.handleC2CMessage(&qqMsg{UserOpenID: sp("owner"), Attachments: []*qqAttachment{{
		URL: sp(imageServer.URL + "/image"), Filename: sp("photo.jpg"), ContentType: sp("image/jpeg"),
	}}})
	if !strings.HasPrefix(got, "[QQ附件] ") {
		t.Fatalf("纯附件应触发回合，得到：%q", got)
	}
}

func TestMakeOnStreamEnqueuesAttachmentText(t *testing.T) {
	var body map[string]interface{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/enqueue" {
			http.NotFound(w, r)
			return
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true, "queued": false, "position": 1})
	}))
	defer srv.Close()
	if err := makeOnStream(srv.URL, "default", func(string) {})("看看这张图\n[QQ附件] /tmp/qq-inbox/default/a.jpg"); err != nil {
		t.Fatal(err)
	}
	if body["message"] != "看看这张图\n[QQ附件] /tmp/qq-inbox/default/a.jpg" {
		t.Fatalf("enqueue 消息被改写：%#v", body)
	}
}

func TestAttachmentFailureDoesNotEnqueueTextOnly(t *testing.T) {
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "failed", http.StatusInternalServerError)
	}))
	defer failed.Close()

	c := &QQChannel{
		shared:   defaultSharedCfg(),
		inboxDir: t.TempDir(),
		logf:     func(string) {},
	}
	c.bot.ChannelID = "c2c:owner"
	c.queueLim = &WindowLimiter{limit: 100}
	c.agentLim = &WindowLimiter{limit: 100}
	called := false
	c.onStream = func(string) error { called = true; return nil }
	c.sendReplyFn = func(string, string) error { return nil }

	c.handleC2CMessage(&qqMsg{
		Content: sp("这张图呢"), UserOpenID: sp("owner"),
		Attachments: []*qqAttachment{{
			URL: sp(failed.URL + "/image"), Filename: sp("photo.jpg"), ContentType: sp("image/jpeg"),
		}},
	})
	if called {
		t.Fatal("附件全部下载失败时不应只入队文字，否则会假装图片已收到")
	}
}

// 群聊路径：旧代码群帧的附件字段没处理过，现在与 C2C 同构。
func TestGroupMessageWithAttachmentsEnqueues(t *testing.T) {
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("jpeg-data"))
	}))
	defer imageServer.Close()

	c := &QQChannel{
		shared:   defaultSharedCfg(),
		inboxDir: t.TempDir(),
		logf:     func(string) {},
	}
	c.bot.ChannelID = "chan:1"
	c.queueLim = &WindowLimiter{limit: 100}
	c.agentLim = &WindowLimiter{limit: 100}
	var got string
	c.onStream = func(text string) error { got = text; return nil }
	c.sendReplyFn = func(string, string) error { return nil }

	c.handleMessage(&qqMsg{
		ChannelID: sp("chan:1"), Content: sp("看看这张图"),
		Attachments: []*qqAttachment{{
			URL: sp(imageServer.URL + "/image"), Filename: sp("photo.jpg"), ContentType: sp("image/jpeg"),
		}},
	})
	if !strings.HasPrefix(got, "看看这张图\n[QQ附件] ") || !strings.Contains(got, ".jpg") {
		t.Fatalf("群消息文字与附件路径没有一起入队：%q", got)
	}
}

func TestGroupPureAttachmentAlsoEnqueues(t *testing.T) {
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("jpeg-data"))
	}))
	defer imageServer.Close()
	c := &QQChannel{shared: defaultSharedCfg(), inboxDir: t.TempDir(), logf: func(string) {}}
	c.bot.ChannelID = "chan:1"
	c.queueLim = &WindowLimiter{limit: 100}
	c.agentLim = &WindowLimiter{limit: 100}
	var got string
	c.onStream = func(text string) error { got = text; return nil }
	c.sendReplyFn = func(string, string) error { return nil }
	c.handleMessage(&qqMsg{ChannelID: sp("chan:1"), Attachments: []*qqAttachment{{
		URL: sp(imageServer.URL + "/image"), Filename: sp("photo.jpg"), ContentType: sp("image/jpeg"),
	}}})
	if !strings.HasPrefix(got, "[QQ附件] ") {
		t.Fatalf("纯附件群消息应触发回合，得到：%q", got)
	}
}

// 部分失败：只带下载成功的附件，不做全有全无的丢弃。
func TestAttachmentPartialFailureKeepsSucceeded(t *testing.T) {
	okServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("jpeg-data"))
	}))
	defer okServer.Close()
	failed := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "failed", http.StatusInternalServerError)
	}))
	defer failed.Close()

	c := &QQChannel{shared: defaultSharedCfg(), inboxDir: t.TempDir(), logf: func(string) {}}
	c.bot.ChannelID = "c2c:owner"
	c.queueLim = &WindowLimiter{limit: 100}
	c.agentLim = &WindowLimiter{limit: 100}
	var got string
	c.onStream = func(text string) error { got = text; return nil }
	c.sendReplyFn = func(string, string) error { return nil }
	c.handleC2CMessage(&qqMsg{
		Content: sp("两张图"), UserOpenID: sp("owner"),
		Attachments: []*qqAttachment{{
			URL: sp(okServer.URL + "/ok"), Filename: sp("ok.jpg"), ContentType: sp("image/jpeg"),
		}, {
			URL: sp(failed.URL + "/bad"), Filename: sp("bad.jpg"), ContentType: sp("image/jpeg"),
		}},
	})
	if strings.Count(got, "[QQ附件] ") != 1 || !strings.Contains(got, "ok.jpg") || strings.Contains(got, "bad.jpg") {
		t.Fatalf("部分失败应只带成功的附件：%q", got)
	}
}

// 截断只截用户正文，附件行拼在截断之后。
func TestContentTruncatedWithAttachmentLinesAppended(t *testing.T) {
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("jpeg-data"))
	}))
	defer imageServer.Close()

	c := &QQChannel{shared: defaultSharedCfg(), inboxDir: t.TempDir(), logf: func(string) {}}
	c.bot.ChannelID = "c2c:owner"
	c.queueLim = &WindowLimiter{limit: 100}
	c.agentLim = &WindowLimiter{limit: 100}
	var got string
	c.onStream = func(text string) error { got = text; return nil }
	c.sendReplyFn = func(string, string) error { return nil }
	long := strings.Repeat("长", 4500)
	c.handleC2CMessage(&qqMsg{
		Content: sp(long), UserOpenID: sp("owner"),
		Attachments: []*qqAttachment{{
			URL: sp(imageServer.URL + "/image"), Filename: sp("photo.jpg"), ContentType: sp("image/jpeg"),
		}},
	})
	want := strings.Repeat("长", 4000) + "\n[QQ附件] "
	if !strings.HasPrefix(got, want) {
		t.Fatalf("截断应只截正文、附件行拼在截断后，got 开头 %q", got[:64])
	}
}

// 语音附件：识别文本跟在附件行后，随正文一起入队。
func TestAttachmentWithASRReferTextEnqueuesAsrLine(t *testing.T) {
	imageServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("amr-data"))
	}))
	defer imageServer.Close()

	c := &QQChannel{shared: defaultSharedCfg(), inboxDir: t.TempDir(), logf: func(string) {}}
	c.bot.ChannelID = "c2c:owner"
	c.queueLim = &WindowLimiter{limit: 100}
	c.agentLim = &WindowLimiter{limit: 100}
	var got string
	c.onStream = func(text string) error { got = text; return nil }
	c.sendReplyFn = func(string, string) error { return nil }
	c.handleC2CMessage(&qqMsg{
		Content: sp("听一下"), UserOpenID: sp("owner"),
		Attachments: []*qqAttachment{{
			URL: sp(imageServer.URL + "/voice"), Filename: sp("v.amr"), ContentType: sp("audio/amr"),
			ASRReferText: sp("这是语音内容"),
		}},
	})
	if !strings.Contains(got, "\n语音识别文本：这是语音内容") {
		t.Fatalf("语音识别文本没有随附件行入队：%q", got)
	}
}

package server

// 手动压缩上下文 / 手动剥离全部注入附件（2026-10-18）。
// 这两个端点取代旧的"LLM 4xx 三级回退阶梯"：机器不再靠硬编码状态码猜附件坏了，
// 处置由人按 WebUI 按钮（重置会话右边两个）。

import (
	"bufio"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"okhuman/internal/config"
	"okhuman/internal/llm"
	"okhuman/internal/types"
)

func TestStripInjectsAndManualCompress(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	cfg.Context.KeepRecentChars = 40 // 保留预算压到极小 → 老消息可压，手动压缩有活干
	fake := llm.NewFakeLLM([]llm.FakeStep{
		{Type: "text", Text: "收到附件"},
		{Type: "compress", Text: "手动压缩的总结", Deltas: []types.Delta{
			{Thinking: "先扫最旧一批"},
			{Text: "手动压缩的总结"},
		}},
	})
	a := CreateAgentState(cfg, fake, "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	ap := New(st, nil)
	srv := httptest.NewServer(authAs(ap))
	defer srv.Close()

	do := func(method, path string, body interface{}, out interface{}) int {
		var rd io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			rd = bytes.NewReader(b)
		}
		req, _ := http.NewRequest(method, srv.URL+path, rd)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer resp.Body.Close()
		if out != nil {
			if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
				t.Fatalf("%s %s 解码: %v", method, path, err)
			}
		}
		return resp.StatusCode
	}

	// 1) 通过内部登记放置假图片附件（外部 /inject 已取消）
	id := injectForTest(t, ap, []types.ContentPart{
		types.TextPart("看图"),
		mustPartForTest(t, map[string]interface{}{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,dGVzdAo="}}),
	}, "")
	side := filepath.Join(cfg.Data.Dir, "inject", id+".json")
	raw, err := os.ReadFile(side)
	if err != nil || !strings.Contains(string(raw), "image_url") {
		t.Fatalf("侧车应含 image_url，实际 %s err=%v", raw, err)
	}

	// 2) 手动剥离全部附件 → 侧车永久回写文本提示，compose 不再发原内容
	var strip map[string]interface{}
	if code := do(http.MethodPost, "/strip-injects", map[string]interface{}{}, &strip); code != 200 {
		t.Fatalf("/strip-injects code=%d body=%v", code, strip)
	}
	if cnt, _ := strip["count"].(float64); cnt < 1 {
		t.Fatalf("剥离数 = %v，期望 ≥1", strip["count"])
	}
	raw, err = os.ReadFile(side)
	if err != nil {
		t.Fatalf("侧车读取失败: %v", err)
	}
	if strings.Contains(string(raw), "image_url") {
		t.Errorf("侧车应已被回写为文本提示: %s", raw)
	}
	if !strings.Contains(string(raw), "已按用户手动指令剥离") {
		t.Errorf("侧车应含手动剥离提示文案: %s", raw)
	}
	parts := composeText(a.CM().Compose())
	if strings.Contains(parts, "image_url") {
		t.Errorf("compose 仍在发原附件: %s", parts)
	}
	if !strings.Contains(parts, "已按用户手动指令剥离") {
		t.Errorf("compose 应带手动剥离提示: %s", parts)
	}

	// 3) 攒几条消息（否则全在保留预算内，手动压缩无事可做）
	runTurn(t, srv, "压缩前先说一句话，让会话里有足够多的老消息可供压缩")

	// 4) 手动压缩：不等阈值，立刻压最旧一批。
	//    同时订阅 /events —— 主人 2026-10-18 指出：点按钮后聊天区必须像自动压缩那样
	//    流式出现压缩思考/正文（此前手动压缩没人订阅压缩事件，界面全程无输出）。
	evConn, err := srv.Client().Get(srv.URL + "/events")
	if err != nil {
		t.Fatalf("订阅 /events: %v", err)
	}
	defer evConn.Body.Close()
	br := bufio.NewReader(evConn.Body)
	seenDeltaThinking, sawCompressFrame := "", false
	// 兜底：读不到最终 compress 帧时别把测试挂死
	time.AfterFunc(20*time.Second, func() { _ = evConn.Body.Close() })

	// 压缩在另一个 goroutine 打（主线程读事件流），结果经 channel 取回——
	// 不再补打第二次 /compress（第二次可能因"已压完无可压"返回 did=false → 测试不稳）
	type compressRes struct {
		code int
		body map[string]interface{}
	}
	resCh := make(chan compressRes, 1)
	go func() {
		var c map[string]interface{}
		resCh <- compressRes{do(http.MethodPost, "/compress", map[string]interface{}{}, &c), c}
	}()

	var cmp map[string]interface{}
	for {
		line, rerr := br.ReadString('\n')
		if rerr != nil {
			t.Fatalf("读 /events 帧失败（未看到 compress 帧）：%v；已见 delta 思考=%q", rerr, seenDeltaThinking)
		}
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "event: ") {
			continue
		}
		evName := strings.TrimPrefix(line, "event: ")
		data, _ := br.ReadString('\n')
		if evName == "compress_delta" && strings.Contains(data, "先扫最旧一批") {
			seenDeltaThinking = strings.TrimSpace(data)
		}
		if evName == "compress" {
			sawCompressFrame = true
			if seenDeltaThinking == "" {
				t.Errorf("手动压缩期间没收到 compress_delta 思考流帧")
			}
			if !strings.Contains(data, "手动压缩的总结") {
				t.Errorf("compress 帧应带压缩后正文：%s", data)
			}
			break
		}
	}
	if !sawCompressFrame {
		t.Fatalf("未在 /events 上看到 compress 帧")
	}
	res := <-resCh
	if res.code != 200 {
		t.Fatalf("/compress code=%d body=%v", res.code, res.body)
	}
	cmp = res.body
	if did, _ := cmp["ok"].(bool); !did {
		t.Fatalf("/compress 应真的压了: %v", cmp)
	}
	sums := a.CM().Session().Summaries
	if len(sums) == 0 {
		t.Errorf("摘要窗口为空（手动压缩没产出）")
	} else if last := sums[len(sums)-1]; !strings.Contains(last.Content, "手动压缩的总结") {
		t.Errorf("最新一条摘要内容不对：%q", last.Content)
	}
	// 手动压缩与自动压缩一样落两个文件：全文存档 + 总结文本（detail 里须报出路径）
	detail, _ := cmp["detail"].(string)
	rec, sum := "", ""
	for _, ln := range strings.Split(detail, "\n") {
		if strings.HasPrefix(ln, "全文存档：") {
			rec = strings.TrimPrefix(ln, "全文存档：")
		}
		if strings.HasPrefix(ln, "总结文本：") {
			sum = strings.TrimPrefix(ln, "总结文本：")
		}
	}
	for name, pth := range map[string]string{"全文存档": rec, "总结文本": sum} {
		if pth == "" {
			t.Fatalf("detail 未报出%s路径：%s", name, detail)
		}
		if _, err := os.Stat(pth); err != nil {
			t.Errorf("%s 文件不存在：%s", name, pth)
		}
	}
	if b, err := os.ReadFile(rec); err != nil || !strings.Contains(string(b), "触发=压缩") {
		t.Errorf("全文存档头应标 触发=压缩：%v %s", err, b)
	}

	// 5) 重置会话：旧会话全文自动落盘（重置会整体换掉 Manager，不存就无处可寻）
	var rst map[string]interface{}
	if code := do(http.MethodPost, "/reset", map[string]interface{}{}, &rst); code != 200 {
		t.Fatalf("/reset code=%d body=%v", code, rst)
	}
	rp, _ := rst["record"].(string)
	if rp == "" {
		t.Fatalf("/reset 应返回旧会话全文路径：%v", rst)
	}
	b, err := os.ReadFile(rp)
	if err != nil {
		t.Fatalf("读重置全文失败: %v", err)
	}
	if !strings.Contains(string(b), "触发=重置会话") || !strings.Contains(string(b), "压缩前先说一句话") {
		t.Errorf("重置全文应含触发标记与旧消息原文：%s", b)
	}
	if n, _ := rst["record_msgs"].(float64); n < 1 {
		t.Errorf("record_msgs = %v", rst["record_msgs"])
	}
}

// composeText 把 compose 结果的全部消息内容摊平成可断言的字符串
func composeText(msgs []types.Message) string {
	var b strings.Builder
	for _, m := range msgs {
		if ps := types.AsParts(m.Content); ps != nil {
			for _, p := range ps {
				b.WriteString(p.Type + " " + p.Text + " " + p.Ref + " " + string(p.Raw) + " ")
			}
		} else {
			b.WriteString(types.AsString(m.Content) + " ")
		}
	}
	return b.String()
}

// TestHardTruncateDropsAttachmentsAndOldest —— 手动「直接丢弃」（2026-12-14 主人定 C）：
// 一个动作两件：注入附件永久换成文本存根 + 最旧一批直接裁掉。全程不调 LLM、不生成总结，
// 只追加一条带存档指针的条目，且被裁原文先在 session-records/ 落盘。
func TestHardTruncateDropsAttachmentsAndOldest(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	// 预算必须明显小于**单条**消息，不能贴着夹具总量：messageChars 按 UTF-16 口径
	// （compose.go:209）算，旧夹具（预算 40、可见字符合计 23）是靠 /inject 的 inject_ref
	// 侥幸过线的——2026-12-14 小鲸 报，我复测去掉 /inject 后预算 40 与 15 都裁不动。
	// 现在每条 ≥90 字、预算 30：按字符或按字节都只能留最新 1 条。
	cfg.Context.HardTruncChars = 30
	long := func(s string) string { return s + strings.Repeat("填", 90) }
	fake := llm.NewFakeLLM([]llm.FakeStep{
		{Type: "text", Text: long("收到附件")},
		{Type: "text", Text: long("第二条回复")},
		{Type: "text", Text: long("第三条回复")},
	})
	a := CreateAgentState(cfg, fake, "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	ap := New(st, nil)
	srv := httptest.NewServer(authAs(ap))
	defer srv.Close()

	id := injectForTest(t, ap, []types.ContentPart{
		types.TextPart("看图"),
		mustPartForTest(t, map[string]interface{}{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,dGVzdAo="}}),
	}, "")
	side := filepath.Join(cfg.Data.Dir, "inject", id+".json")

	runTurn(t, srv, long("第一条"))
	runTurn(t, srv, long("第二条"))
	before := len(a.CM().Session().Messages)
	if before < 3 {
		t.Fatalf("会话只有 %d 条，夹具没搭起来", before)
	}

	// 事件必须能在 /events 上看到（2026-10-18 的教训：手动动作没人订阅压缩事件，
	// 人点了按钮界面全程无输出）。这里只验有没有 compress 帧，不验流式正文。
	evConn, err := srv.Client().Get(srv.URL + "/events")
	if err != nil {
		t.Fatalf("订阅 /events: %v", err)
	}
	defer evConn.Body.Close()
	time.AfterFunc(20*time.Second, func() { _ = evConn.Body.Close() })
	br := bufio.NewReader(evConn.Body)
	frameCh := make(chan string, 1)
	go func() {
		for {
			line, rerr := br.ReadString('\n')
			if rerr != nil {
				frameCh <- ""
				return
			}
			if strings.TrimSpace(line) == "event: compress" {
				data, _ := br.ReadString('\n')
				frameCh <- data
				return
			}
		}
	}()

	var out map[string]interface{}
	if code := postJSON(ap, "/hard-truncate", map[string]interface{}{}, &out); code != 200 {
		t.Fatalf("/hard-truncate code=%d body=%v", code, out)
	}
	if frame := <-frameCh; !strings.Contains(frame, "手动请求") {
		t.Errorf("/events 上没看到手动硬截断的 compress 帧（界面会全程无输出）：%q", frame)
	}
	if ok, _ := out["ok"].(bool); !ok {
		t.Fatalf("/hard-truncate 应真的裁了: %v", out)
	}
	// 预算 30 < 单条 90 字 → keep 只能取到 1（占位摘要进 Summaries，不占 Messages 条数）
	if after := len(a.CM().Session().Messages); after != 1 {
		t.Errorf("应裁到只剩最新 1 条：%d → %d 条", before, after)
	}

	// 附件那半：侧车被永久回写成文本存根，compose 不再发原内容
	raw, err := os.ReadFile(side)
	if err != nil || strings.Contains(string(raw), "image_url") {
		t.Errorf("侧车应已被回写为文本提示：%s err=%v", raw, err)
	}
	if strings.Contains(composeText(a.CM().Compose()), "image_url") {
		t.Errorf("compose 仍在发原附件")
	}

	// 裁那半：只追加带存档指针的条目，不填 Count、不算 summary 截断，存档真在盘上
	sums := a.CM().Session().Summaries
	if len(sums) == 0 {
		t.Fatalf("应追加一条带存档指针的条目")
	}
	last := sums[len(sums)-1]
	if !strings.Contains(last.Content, "手动请求直接丢弃") {
		t.Errorf("条目应说明这是手动请求：%q", last.Content)
	}
	if last.Count != 0 || last.Truncated {
		t.Errorf("硬截断条目不填 Count、不带 summary 截断标志：%+v", last)
	}
	if last.RecordFile == "" {
		t.Fatalf("条目要带被裁原文的存档指针")
	}
	if _, err := os.Stat(last.RecordFile); err != nil {
		t.Errorf("存档指针指向的文件不在盘上：%v", err)
	}
	if d, _ := out["detail"].(string); !strings.Contains(d, "附件") || !strings.Contains(d, "未生成总结") {
		t.Errorf("detail 应说清两件都做了：%q", d)
	}
}

// TestHardTruncateNoOp 覆盖"裁不动"这条常态分支（出厂预算 150000 下短会话必走）：
// A：附件已被永久剥离 → ok 必须是 true（只报截断那半会把它说成"未丢弃"）；
// B：没裁掉任何东西 → 不许在 session-records/ 留一份没人引用的快照；
// F：有活动 drain（批次间隙 Running() 为 false）→ 必须 409，不许插进排空的中途。
func TestHardTruncateNoOp(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken // HardTruncChars 用出厂值：短会话一定裁不动
	cfg.Data.Dir = t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "text", Text: "收到附件"}, {Type: "text", Text: "回复"}})
	a := CreateAgentState(cfg, fake, "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	ap := New(st, nil)
	srv := httptest.NewServer(authAs(ap))
	defer srv.Close()

	id := injectForTest(t, ap, []types.ContentPart{
		mustPartForTest(t, map[string]interface{}{"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,dGVzdAo="}}),
	}, "")

	runTurn(t, srv, "看看图")

	st.mu.Lock()
	st.ActiveDrain = &drainHandle{} // 模拟批次间隙：锁空着，但还在排空
	st.mu.Unlock()
	var busy map[string]interface{}
	if code := postJSON(ap, "/hard-truncate", map[string]interface{}{}, &busy); code != 409 {
		t.Errorf("有活动 drain 时应 409，实际 %d: %v", code, busy)
	}
	st.mu.Lock()
	st.ActiveDrain = nil
	st.mu.Unlock()

	var out map[string]interface{}
	if code := postJSON(ap, "/hard-truncate", map[string]interface{}{}, &out); code != 200 {
		t.Fatalf("/hard-truncate code=%d body=%v", code, out)
	}
	if ok, _ := out["ok"].(bool); !ok {
		t.Errorf("附件已被永久剥离 → ok 该是 true（做成的那一半不能被报成没做成）：%v", out)
	}
	if d, _ := out["detail"].(string); !strings.Contains(d, "已剥离 1 个注入附件") || !strings.Contains(d, "没有可丢弃的更旧条目") {
		t.Errorf("两半的真假都要说清：%q", d)
	}
	side := filepath.Join(cfg.Data.Dir, "inject", id+".json")
	raw, err := os.ReadFile(side)
	if err != nil || !strings.Contains(string(raw), "已按用户手动指令剥离") {
		t.Errorf("侧车应已被永久回写：%v %q", err, raw)
	}
	if fs, _ := os.ReadDir(filepath.Join(cfg.Data.Dir, "session-records")); len(fs) != 0 {
		t.Errorf("什么都没裁 → 不该留会话快照存档，实际留了 %d 份", len(fs))
	}
}

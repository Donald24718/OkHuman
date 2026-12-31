// 压缩轮的输入形状（2026-12-23 重做：复用主循环那份请求 + 末尾追加一条指令）。
// 钉的是：待压范围在历史前缀里、指令只给锚点不拼转写；工具声明与主循环同一份；
// 重试的请求逐字节相同（上一次的废产物不进请求）；转写本身（预览与字符口径用）
// 不含思考、图像字节、序号。
package context

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"okhuman/internal/llm"
	"okhuman/internal/tools"
	"okhuman/internal/types"
)

func TestTranscriptShape(t *testing.T) {
	img, err := types.FromPartMap(map[string]interface{}{
		"type": "image_url", "image_url": map[string]string{"url": "data:image/png;base64,QUJD"},
	})
	if err != nil {
		t.Fatal(err)
	}
	batch := []types.RawEntry{
		{Role: "user", Content: []types.ContentPart{types.TextPart("看下这张图"), img, types.RefPart("/tmp/inj-1.png")}},
		{Role: "assistant", Content: "我先跑一下", ReasoningContent: types.StringPtr("这里的思考绝不该进转写，它比正文还长"),
			ToolCalls: []types.ToolCall{{Function: types.Function{Name: "bash", Arguments: `{"command":"ls"}`}}}},
		{Role: "tool", Content: "a.txt\nb.txt\n…（结果过大，已截断）", ToolCallID: types.StringPtr("call_1")},
		{Role: "user", Content: "好，继续"},
	}
	out := transcriptTextForTest(batch)

	for _, want := range []string{
		"以下是需要总结的对话转写。",
		"用户: 看下这张图", "[图片]", "[附件] /tmp/inj-1.png",
		"模型回复: 我先跑一下",
		`调用工具: bash {"command":"ls"}`,
		"工具返回结果: a.txt", "已截断", // 截断标记必须留着：那是"这里不完整"的唯一信号
		"用户: 好，继续",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("转写里缺 %q：\n%s", want, out)
		}
	}
	for _, bad := range []string{"这里的思考", "data:image/png;base64", "QUJD", "seq ", "[压缩:"} {
		if strings.Contains(out, bad) {
			t.Errorf("转写里不该出现 %q：\n%s", bad, out)
		}
	}
}

// compressRoundFixture 一条会触发压缩的会话（口径同 compress_result_test）
func compressRoundFixture(t *testing.T, client llm.LlmClient) *Manager {
	t.Helper()
	m := NewManager(client, Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", t.TempDir())
	for i := 0; i < 8; i++ {
		m.AddMessage(&types.RawEntry{Role: "user", Content: fmt.Sprintf("第 %d 条记录内容%s", i, strings.Repeat("填", 60))})
	}
	return m
}

// TestCompressRoundReusesMainLoopPrefix 压缩请求 = 主循环那一刻那份 + 末尾一条指令。
// 这条是 2026-12-23 那次改动的全部理由：前缀不变，引擎的 KV 缓存才还在（旧形状
// system 不同、不带工具不带历史，实测 30 次压缩 cached_tokens 全 0）。
func TestCompressRoundReusesMainLoopPrefix(t *testing.T) {
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "compress", Text: "一段正经总结"}})
	m := compressRoundFixture(t, fake)
	want := m.Compose() // 主循环此刻那份；压缩请求的前缀必须与它逐字节相同
	if _, changed := m.CompressNow(); !changed {
		t.Fatal("这次应当压缩成功")
	}
	if len(fake.Requests) != 1 {
		t.Fatalf("应只发一次请求，实际 %d 次", len(fake.Requests))
	}
	req := fake.Requests[0]
	if len(req) != len(want)+1 {
		t.Fatalf("请求应是主循环那份 + 一条指令：%d 条，主循环 %d 条", len(req), len(want))
	}
	if !reflect.DeepEqual(req[:len(want)], want) {
		t.Errorf("前缀与主循环那份不一致——这次改动要省的就是这里")
	}
	if n := fake.ToolsSeen[0]; n != len(tools.Specs()) || n == 0 {
		t.Errorf("压缩请求必须带与主循环同一份工具声明（工具数 %d，主循环 %d）", n, len(tools.Specs()))
	}
	// system 内容与主循环那份一致已由上面的 DeepEqual 钉住；生命块里那句「压缩轮」
	// 由 dynamic_test 钉（那里的 Manager 配了 SelfInfo，这里没有）。
	last := types.AsString(req[len(req)-1].Content)
	// 指令是 user（G7）：它是给模型的"要求"，不落在被说成"信息"的信封里。
	if req[len(req)-1].Role != "user" || !strings.HasPrefix(last, types.CompressInstructionMarker) {
		t.Fatalf("末条必须是压缩指令（判据在 types.IsCompressRequest）：%q", last)
	}
	for _, wantSub := range []string{"最旧的", "不要调用任何工具", "第 0 条记录内容", "第 5 条记录内容"} {
		if !strings.Contains(last, wantSub) {
			t.Errorf("指令里缺 %q：%q", wantSub, last)
		}
	}
	// 范围在历史前缀里，指令里不该再拼一份转写（拼回去就是把省下的 prefill 付掉）
	if strings.Contains(last, "以下是需要总结的对话转写。") {
		t.Errorf("指令里又拼了一份转写：%q", last)
	}
	// 范围止于保留窗之前：留在保留窗里的最新几条不该被算进去
	if strings.Contains(last, "第 7 条记录内容") {
		t.Errorf("范围越进了保留窗：%q", last)
	}
}

// TestCompressRetryRequestsAreIdentical 重试的请求必须与上一次逐字节相同：失败那次的
// 产物既不入会话、也不拼进下一次请求（主人 2026-12-23 明确这一条）。
// 第一次故意只调工具不写正文（判废），第二次给正文。
func TestCompressRetryRequestsAreIdentical(t *testing.T) {
	fake := llm.NewFakeLLM([]llm.FakeStep{
		{Type: "compress", Tool: "bash"},
		{Type: "compress", Text: "第二次给的正经总结"},
	})
	m := compressRoundFixture(t, fake)
	if _, changed := m.CompressNow(); !changed {
		t.Fatal("第二次给了正文，应当成功")
	}
	if len(fake.Requests) != 2 {
		t.Fatalf("应重试一次，实际 %d 次请求", len(fake.Requests))
	}
	if !reflect.DeepEqual(fake.Requests[0], fake.Requests[1]) {
		t.Errorf("第二次请求不是第一次的原样重发——上一次的产品被带进去了（%d vs %d 条）",
			len(fake.Requests[0]), len(fake.Requests[1]))
	}
	for _, e := range m.Session().Messages {
		if e.Role == "assistant" {
			t.Errorf("失败那次的产物入了会话：%+v", e)
		}
	}
}

// TestCompressOnceRejectsWrongShape 形状不对就在付 LLM 调用之前失败：那种请求带着
// 一份没有上下文的指令，模型会凭空编一段总结。
func TestCompressOnceRejectsWrongShape(t *testing.T) {
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "text", Text: "凭空编的总结"}})
	// 指令必须是 user；assistant 那份是旧形状，不再认（不背旧形状）。
	_, err := CompressOnce(context.Background(), fake,
		[]types.Message{{Role: "assistant", Content: types.CompressInstructionMarker}}, nil, CompressOpts{})
	if err == nil {
		t.Fatal("形状不对必须报错")
	}
	if len(fake.Requests) != 0 {
		t.Errorf("形状不对就不该付这次 LLM 调用，实际发了 %d 次", len(fake.Requests))
	}
}

// transcriptTextForTest 生产代码只留 writeTranscriptParts（要么直接写、要么只数长度），
// 不再维护一个"先拼一整串再丢掉"的包装；测试要的是文本本身，就在测试里拼。
func transcriptTextForTest(batch []types.RawEntry) string {
	var b strings.Builder
	writeTranscriptParts(func(x string) { b.WriteString(x) }, batch)
	return b.String()
}

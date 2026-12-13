// 压缩轮的输入形状（2026-12-13 主人定的那三条消息）。这里钉的是：转写里不该出现的
// 东西（思考、图像字节、序号）真的没有，以及请求里 system 只有一句、要求放最后、
// 走的是关思考那条调用。线上开关（chat_template_kwargs）由 internal/llm 的 wire 测试钉。
package context

import (
	"context"
	"strings"
	"testing"

	"okhuman/internal/llm"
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
	out := Transcript(batch)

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

// TestCompressRequestShape 三条消息、system 只有一句、要求放最后。旧形状留下的
// 那些补丁（"忽略之前指令"、[压缩:scope] 前缀、带工具表）必须都不在。
func TestCompressRequestShape(t *testing.T) {
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "compress", Scope: "history", Text: "总结正文"}})
	transcript := Transcript([]types.RawEntry{{Role: "user", Content: "原始那句话"}})
	res, err := CompressOnce(context.Background(), fake, transcript, CompressOpts{
		Instruction: compressInstruction(30000),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(fake.Requests) != 1 {
		t.Fatalf("应当只发一次请求，实际 %d 次", len(fake.Requests))
	}
	req := fake.Requests[0]
	if len(req) != 3 {
		t.Fatalf("压缩请求必须是 system + 转写 + 要求 三条，实际 %d 条", len(req))
	}
	sys := types.AsString(req[0].Content)
	if req[0].Role != "system" || sys != types.CompressSystemPrompt {
		t.Fatalf("system 必须只有那一句，实际 role=%q content=%q", req[0].Role, sys)
	}
	// 只比对共享常量不够：有人往那句里加东西（主循环的规矩、示例、换行）时，常量比对
	// 仍然相等。这里钉的是形状本身 —— 一句、短、无换行。
	if strings.Contains(sys, "\n") || len([]rune(sys)) > 60 {
		t.Errorf("system 必须是单独一句短句，实际 %d 字：%q", len([]rune(sys)), sys)
	}
	if req[1].Role != "user" || !strings.Contains(types.AsString(req[1].Content), "原始那句话") {
		t.Fatalf("第二条必须是转写本体：%q", types.AsString(req[1].Content))
	}
	last := types.AsString(req[2].Content)
	if req[2].Role != "user" || !strings.Contains(last, "交接总结") || !strings.Contains(last, "不超过 30000 字符") {
		t.Fatalf("第三条必须是放在最后的总结要求：%q", last)
	}
	if strings.Contains(last, "忽略之前") || strings.Contains(last, "[压缩:") {
		t.Errorf("旧形状的补丁还在：%q", last)
	}
	// 要求里只留结构项，我自己写文档的规矩不该出现在给别人看的提示词里
	for _, bad := range []string{"只记录可复用", "寒暄"} {
		if strings.Contains(last, bad) {
			t.Errorf("总结要求里不该有 %q", bad)
		}
	}
	if fake.NoThinkingCalls != 1 || !res.ThinkingOff {
		t.Fatalf("压缩必须走关思考那条调用（NoThinkingCalls=%d ThinkingOff=%v）", fake.NoThinkingCalls, res.ThinkingOff)
	}
	if res.Text != "总结正文" {
		t.Fatalf("正文取错：%q", res.Text)
	}
}

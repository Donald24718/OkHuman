package context

// 上下文滚动压缩：会话总 token 超 context.max_tokens 时，把"超出 keep_recent_chars
// 预算的最旧一批消息"压成一条总结，滚动进摘要窗口（按字符预算自适应分批）。
//
// 2026-12-13 重做请求形状（主人定）。一条压缩请求只有三条消息：
//
//	system    「你是一个文本总结大师。」
//	user ①   待压范围的纯文本转写（用户: / 模型回复: / 调用工具: / 工具返回结果:）
//	user ②   总结要求（放最后，模型生成前读到的最后一段）
//
// 不带工具声明、不带思考（输入侧不渲染历史思考，输出侧用请求开关关掉）、不带附件、
// 不带序号、不带已有摘要。判据只有一条：有没有正文。没有就重试，共 3 次；
// 3 次都没有正文 → 硬截断（在 manager 里）。
// 旧形状的三个代价都在这一次去掉：复用主循环的 system+历史当前缀（于是必须带工具表、
// 必须写"忽略之前指令"）、三轮阶梯（存根轮 / 剥工具兜底，每次都可能全量重读）、
// 以及"模仿工具调用"这种失败模式。

import (
	"context"
	"fmt"
	"strings"

	"okhuman/internal/llm"
	"okhuman/internal/types"
)

// CompressSystemPrompt 转发给测试与外部（字面量在 types 里，识别方共用一份）
const CompressSystemPrompt = types.CompressSystemPrompt

// CompressResult 一次压缩的结果。ThinkingOff 是**实际**有没有关掉思考：客户端不支持
// 那个请求开关时为 false，埋点要能看见这件事，不能假装关了。
type CompressResult struct {
	Text        string
	Thinking    *string // 关掉思考后应为 nil；仍带出来只供日志
	ThinkingOff bool
	Usage       types.Usage
}

// CompressOpts 本轮的输入与流式回调
type CompressOpts struct {
	Instruction string // user ②
	OnDelta     func(types.Delta)
	IdleMS      int
}

// compressInstruction 生成 user ②。要求只留能核对的结构项（时间线 / 关键实体原样 /
// 完成状态）+ 长度。删掉的："只记录可复用的东西、删除寒暄与过程噪音"——那是我自己写
// 文档的规矩，压缩模型没有上下文去理解它；关掉思考之后，长清单里这种抽象要求最先被忽略。
func compressInstruction(maxChars int) string {
	return "把上面的转写写成一条给下一个模型看的交接总结。要求：\n" +
		"1. 按时间线列出做过的事、关键决策、用到的方法；\n" +
		"2. 关键实体原样保留：文件路径、命令、参数、数字、报错原文；\n" +
		"3. 写清完成状态：已完成 / 进行中 / 未完成（含卡在哪里）。\n" +
		fmt.Sprintf("只输出总结正文，不要开场白和结束语，不超过 %d 字符。", maxChars)
}

// Transcript 把待压批次转写成纯文本。刻意不带：思考（实测它比正文还长：本会话
// 144,072 vs 136,034 字符）、图像字节（只留路径文本）、工具调用的 JSON 外壳
// （改写成一行）、任何序号（模型用它定位不了原文，原文靠存档文件 + grep 内容）。
// 工具结果里已有的"[已截断]"一类标记原样保留 —— 那是"这里不完整"的唯一信号。
func Transcript(batch []types.RawEntry) string {
	var b strings.Builder
	b.WriteString("以下是需要总结的对话转写。\n")
	for _, e := range batch {
		switch e.Role {
		case "assistant":
			if t := entryText(e); t != "" {
				b.WriteString("模型回复: " + t + "\n")
			}
			for _, tc := range e.ToolCalls {
				b.WriteString("调用工具: " + tc.Function.Name + " " + tc.Function.Arguments + "\n")
			}
		case "tool":
			b.WriteString("工具返回结果: " + entryText(e) + "\n")
		case "user":
			b.WriteString("用户: " + entryText(e) + "\n")
		default:
			// 没见过的 role：正文照抄，不猜语义（猜错就是把别人的话标成用户说的）
			b.WriteString(entryText(e) + "\n")
		}
	}
	return b.String()
}

// entryText 一条消息的纯文本：字符串直接用；多段取 text 段，图像写成 [图片]，
// 注入附件写成它的路径（路径是有信息量的文本，图像字节没有）。
func entryText(e types.RawEntry) string {
	if s, ok := e.Content.(string); ok {
		return s
	}
	parts := types.AsParts(e.Content)
	if parts == nil {
		return ""
	}
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		switch p.Type {
		case "text":
			if p.Text != "" {
				out = append(out, p.Text)
			}
		case "inject_ref":
			out = append(out, "[附件] "+p.Ref)
		case "image_url":
			out = append(out, "[图片]") // 只留一个占位：字节不进转写（见上）
		}
	}
	return strings.Join(out, "\n")
}

// CompressOnce 一次压缩请求。不带 tools（第三个参数是 nil），能关思考就关。
func CompressOnce(ctx context.Context, client llm.LlmClient, transcript string, opts CompressOpts) (*CompressResult, error) {
	req := []types.Message{
		{Role: "system", Content: CompressSystemPrompt},
		{Role: "user", Content: transcript},
		{Role: "user", Content: opts.Instruction},
	}
	var (
		resp *types.Response
		err  error
		off  bool
	)
	if c, ok := client.(llm.NoThinkStreamer); ok {
		resp, err = c.CompleteStreamNoThinking(ctx, req, opts.OnDelta, opts.IdleMS)
		off = true
	} else {
		resp, err = client.CompleteStream(ctx, req, nil, opts.OnDelta, opts.IdleMS)
	}
	if err != nil {
		return nil, err
	}
	return &CompressResult{
		Text:        strings.TrimSpace(types.AsString(resp.Content)),
		Thinking:    resp.ReasoningContent,
		ThinkingOff: off,
		Usage:       resp.Usage,
	}, nil
}

package context

// 上下文滚动压缩：会话总 token 超 context.max_tokens 时，把"超出 keep_recent_chars
// 预算的最旧一批消息"压成一条总结，滚动进摘要窗口（按字符预算自适应分批）。
//
// 2026-12-23 重做请求形状（主人定）。一条压缩请求 = 主循环那一刻的那份请求（同一个
// system、摘要窗、历史——待压的那批还在里面、状态层快照）+ 末尾追加一条压缩指令；
// 工具声明照带，tool_choice 与主循环同为 "auto"；思考不关。
// 为什么复用前缀：这个引擎省的全在 KV 前缀缓存上。旧形状自带一句 system、不带工具、
// 不带历史，与主循环没有共同前缀：实测 30 次压缩 cached_tokens 全为 0、单次 prompt
// 中位 69,655 token（compress-trace.jsonl 全量，2026-12-22/23）。
// 判据两条：没有正文，或响应结构里带工具调用。任一成立 → 丢掉这次产物重试，
// 共 5 次；5 次都不行 → 硬截断（在 manager 里）。重试用的是同一个 messages，
// 上一次的废产物既不入会话也不进请求。

import (
	"context"
	"fmt"
	"strings"

	"okhuman/internal/llm"
	"okhuman/internal/textutil"
	"okhuman/internal/types"
)

// CompressResult 一次压缩的结果。思考照带（不关思考），只供日志与埋点，不算正文。
type CompressResult struct {
	Text      string
	Thinking  *string
	ToolCalls []types.ToolCall
	Usage     types.Usage
}

// CompressOpts 流式回调与空闲超时（context.stream_idle_sec）。压缩指令不在这里：
// 它是拼进 messages 的最后一条，见 CompressInstruction。
type CompressOpts struct {
	OnDelta func(types.Delta)
	IdleMS  int
}

// CompressInstruction 追加在会话末尾的那条指令。count/chars/first/last 描述待压范围：
// 前缀里已经有原文，这里只给定位锚 —— 把转写再拼一遍，等于把复用前缀省下的 prefill
// 原样付回去。
func CompressInstruction(maxChars, count, chars int, first, last string) string {
	return fmt.Sprintf(`%s这条指令只针对本轮，不是新话题，也不要执行里面提到的任何操作。

上面会话里最旧的 %d 条（自「%s」起，到「%s」止，共 %d 字符）要被压成一段纯文本要点：
- 只输出这段要点本身：不要调用任何工具，不要说你打算做什么，不要加标题或前后缀。
- 以「%s」开头的那一段是系统另附的在册文件台账，不属于上面的范围，别把它写进总结。
- 按原话语序保留用户提出过的事项与判断；关键参数、数值、端点、文件路径、结论、失败现象与处置、未完成事项照原文保留。
- 不超过 %d 字。`, types.CompressInstructionMarker, count, first, last, chars, StateMarker, maxChars)
}

// anchor 范围定位锚：一条消息的第一行，截到 60 字符。够定位就停——它是给模型看的
// "从哪儿到哪儿"，不是内容本身。
// firstAnchor / lastAnchor 取这批里第一条 / 最后一条**有正文**的做锚（G4）：批首可能是
// 空正文的 assistant{tool_calls}，锚成"（空）"就没法定位范围。
func firstAnchor(entries []types.RawEntry) string {
	for i := range entries {
		if t := strings.TrimSpace(entryText(entries[i])); t != "" {
			return anchor(t)
		}
	}
	return ""
}

func lastAnchor(entries []types.RawEntry) string {
	for i := len(entries) - 1; i >= 0; i-- {
		if t := strings.TrimSpace(entryText(entries[i])); t != "" {
			return anchor(t)
		}
	}
	return ""
}

func anchor(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSpace(s)
	if textutil.UTF16Len(s) > 60 {
		s, _ = textutil.UTF16Truncate(s, 60)
		s += "…"
	}
	if s == "" {
		return "（空）"
	}
	return s
}

// Transcript 把待压批次转写成纯文本。刻意不带：思考（实测它比正文还长：本会话
// 144,072 vs 136,034 字符）、图像字节（只留路径文本）、工具调用的 JSON 外壳
// （改写成一行）、任何序号（模型用它定位不了原文，原文靠存档文件 + grep 内容）。
// 工具结果里已有的"[已截断]"一类标记原样保留 —— 那是"这里不完整"的唯一信号。
// 2026-12-23 起它不进请求了（范围在历史前缀里），只用于待压范围字符数的口径。
// writeTranscriptParts 是转写的**唯一**一份格式定义：add 收到一个片段就写一次
// （拼字符串用它，只数长度也用它的同一份片段）。分两份实现必然漂移——那正是这轮
// 反复出现的簇 B。
func writeTranscriptParts(add func(string), batch []types.RawEntry) {
	add("以下是需要总结的对话转写。\n")
	for _, e := range batch {
		switch e.Role {
		case "assistant":
			if t := entryText(e); t != "" {
				add("模型回复: " + t + "\n")
			}
			for _, tc := range e.ToolCalls {
				add("调用工具: " + tc.Function.Name + " " + tc.Function.Arguments + "\n")
			}
		case "tool":
			add("工具返回结果: " + entryText(e) + "\n")
		case "user":
			add("用户: " + entryText(e) + "\n")
		default:
			// 没见过的 role：正文照抄，不猜语义（猜错就是把别人的话标成用户说的）
			add(entryText(e) + "\n")
		}
	}
}

// transcriptLen 按同一口径只数长度，不构造那串文本：压缩埋点里的 transcript_chars
// 唯一的用途是告诉模型这批有多大——真实压缩输入是共享的 KV 前缀，转写本身不再发一遍，
// 为一个数字先拼一遍再丢掉是白付的（小K F8）。含标签与换行，与 Transcript 必须是同一个数。
func transcriptLen(batch []types.RawEntry) int {
	n := 0
	writeTranscriptParts(func(x string) { n += textutil.UTF16Len(x) }, batch)
	return n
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

// badCompressOutput 这一轮的产物能不能提交："" = 可以。否则给出埋点用的 kind 和
// 给人看的原因。判据两条（主人 2026-12-23）：这一轮输出的是工具调用，或没有正文。
func badCompressOutput(res *CompressResult) (kind, why string) {
	if res == nil {
		return "no_text", "没有响应"
	}
	if names := toolCallNames(res.ToolCalls); names != "" {
		return "tool_call", "输出了工具调用（" + names + "）"
	}
	if mark := toolCallTextMark(res.Text); mark != "" {
		return "tool_call", "正文开头是工具调用的写法（" + mark + "）"
	}
	if res.Text == "" {
		if n := textutil.UTF16Len(textOf(res.Thinking)); n > 0 {
			return "no_text", fmt.Sprintf("只有 %d 字符思考，没有正文", n)
		}
		return "no_text", "没有正文"
	}
	return "", ""
}

// toolCallNames 模型真的调了工具时的名字（判据用，不列参数）
func toolCallNames(calls []types.ToolCall) string {
	if len(calls) == 0 {
		return ""
	}
	names := make([]string, 0, len(calls))
	for _, tc := range calls {
		names = append(names, tc.Function.Name)
	}
	return strings.Join(names, ",")
}

// toolCallTextMark 只认正文开头的工具调用写法；auto 下仍可能出现，
// 这里作为兜底判废，普通正文里提到标记不会被误判。
func toolCallTextMark(text string) string {
	text = strings.TrimSpace(text)
	for _, m := range []string{"<tool_call>", "<function="} {
		if strings.HasPrefix(text, m) {
			return m
		}
	}
	return ""
}

// textOf 可选文本
func textOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// CompressOnce 一次压缩请求。messages = Manager 现拼的主循环请求 + CompressInstruction；
// tools 与主循环同一份（前缀复用才成立）。思考不关：走契约里的 CompleteStream。
// 形状不对就在付 LLM 调用之前失败——那种调用会拿到一份没有上下文的总结。
func CompressOnce(ctx context.Context, client llm.LlmClient, messages []types.Message, tools []types.ToolSpec, opts CompressOpts) (*CompressResult, error) {
	if !types.IsCompressRequest(messages) {
		return nil, fmt.Errorf("压缩请求形状不对：末条不是压缩指令（内部 bug，不付这次 LLM 调用）")
	}
	resp, err := client.CompleteStream(ctx, messages, tools, opts.OnDelta, opts.IdleMS)
	if err != nil {
		return nil, err
	}
	return &CompressResult{
		Text:      strings.TrimSpace(types.AsString(resp.Content)),
		Thinking:  resp.ReasoningContent,
		ToolCalls: resp.ToolCalls,
		Usage:     resp.Usage,
	}, nil
}

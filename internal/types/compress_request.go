// 压缩轮请求的共享字面量与判据。放这里的原因和原先的压缩标记一样：生成方在
// internal/context，识别方在 internal/llm（FakeLLM 要按形状分流），两边必须同一份。
package types

// CompressSystemPrompt 压缩轮的 system，整段只有这一句（2026-12-13 主人定）。
// 为什么不复用主循环那套 system：这个引擎把工具说明与 <tool_call> 的写法渲染在
// system 块里（serve/chat_template.jinja），带着它们做压缩，模型就会去模仿那个形状 —
// 实测产出过一条"总结"其实就是写成正文的一次工具调用（2026-12-13 07:39 那次）。
const CompressSystemPrompt = "你是一个文本总结大师。"

// IsCompressRequest 这次请求是不是压缩轮。判据取 system 正文：它唯一，且不出现在任何
// 历史消息里。主循环也发 system（那份很长），靠整段相等区分。
// 只有测试侧用它（llm.FakeLLM 按形状分流、context 的压缩输入守卫）：生产路径不看请求
// 形状，走的是"能不能关思考"那条接口判定（llm.NoThinkStreamer）。
func IsCompressRequest(messages []Message) bool {
	if len(messages) == 0 || messages[0].Role != "system" {
		return false
	}
	s, ok := messages[0].Content.(string)
	return ok && s == CompressSystemPrompt
}

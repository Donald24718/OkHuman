// 压缩轮请求的识别判据。放这里的原因不变：生成方在 internal/context，识别方在
// internal/llm（FakeLLM 按形状分流），两边必须同一份。
package types

import "strings"

// CompressInstructionMarker 压缩轮那条追加指令的开头。
//
// 2026-12-23 请求形状重做（主人定）：压缩轮**复用主循环那份请求**——同一个 system、
// 同样的工具声明、同样的历史，只在末尾追加这一条 user 指令（G7 起；曾经是 assistant）。原因是前缀：旧形状自带
// 一句 system、不带工具、不带历史，与主循环没有共同前缀，实测 30 次压缩
// cached_tokens 全为 0，每次都是约 7 万 token 的冷读（compress-trace 全量）。
const CompressInstructionMarker = "（压缩轮）"

// IsCompressRequest 这次请求是不是压缩轮。判据取末条 **user** 正文的开头（压缩指令是
// user，见 G7）：主循环不会发以它开头的用户消息；压缩指令用专用前缀。
// 生产路径（llm.buildBody）与测试侧（llm.FakeLLM）都用它。
func IsCompressRequest(messages []Message) bool {
	if len(messages) == 0 {
		return false
	}
	last := messages[len(messages)-1]
	if last.Role != "user" {
		return false
	}
	s, ok := last.Content.(string)
	return ok && strings.HasPrefix(s, CompressInstructionMarker)
}

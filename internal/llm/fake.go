// FakeLLM：测试用确定性 LLM（不烧 token）。
// 行为由脚本化步骤队列驱动：
//
//	step {Type:"text", Text}            → 普通回复
//	step {Type:"tool", Name, Args}      → 发起工具调用
//	step {Type:"compress", Text}        → 压缩请求的总结输出：按末条 user 的「（压缩轮）」前缀分流，
//	                                       按调用顺序取走下一个压缩步骤；没有压缩步骤时用默认正文。
package llm

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"okhuman/internal/textutil"
	"sync"
	"time"

	"okhuman/internal/types"
)

// FakeStep 脚本化步骤
type FakeStep struct {
	Type      string                 // text | tool | compress
	Text      string                 // text: 回复正文；compress: 总结（"" = 用默认模板）
	Tool      string                 // compress: 只调这个工具、不写正文（判废用例用）
	Reasoning *string                // 思考增量（可选）
	Name      string                 // tool: 工具名
	Args      map[string]interface{} // tool: 工具参数
	Deltas    []types.Delta          // compress: 流式增量（断言压缩事件流用；nil = 不流式）
}

// FakeLLM 确定性 LLM（实现 LlmClient 接口）
type FakeLLM struct {
	mu       sync.Mutex
	steps    []FakeStep
	Requests [][]types.Message // 所有收到的请求（深拷贝，断言用）
	// ToolsSeen 每次请求收到的工具声明条数（按调用顺序）。压缩轮必须与主循环同一份
	// 工具表——前缀复用才成立，这条计数就是证据（2026-12-23）。
	ToolsSeen    []int
	ChunkDelayMS int // 流式增量间隔 ms（测试可调，默认 0 = 立即）
	PreDelayMS   int // 首块前延迟 ms（模拟真实 LLM prefill/思考耗时，测试可调，默认 0）
	// lastCompress：压缩步骤用完时重复它（见 findCompressStep）
	lastCompress    FakeStep
	hasLastCompress bool
}

// NewFakeLLM 新建
func NewFakeLLM(steps []FakeStep) *FakeLLM {
	return &FakeLLM{steps: steps, Requests: [][]types.Message{}}
}

// isCompress 这次请求是不是压缩轮（判据见 types.IsCompressRequest：末条 user 指令的开头）。
// 2026-12-13 那版按 system 分流，2026-12-23 形状改成"复用主循环请求 + 追加一条指令"，
// system 与主循环相同、不能再当判据。
func (f *FakeLLM) isCompress(messages []types.Message) bool {
	return types.IsCompressRequest(messages)
}

func fakeUsage() types.Usage {
	return types.Usage{PromptTokens: 10, CompletionTokens: 5, CachedTokens: 0}
}

// newFakeID 工具调用 id（fake_<6 位随机>，对应 TS Math.random().toString(36).slice(2, 8)）
func newFakeID() string {
	b := make([]byte, 3)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("fake_fb%x", time.Now().UnixNano())
	}
	return "fake_" + hex.EncodeToString(b)
}

func deepCopyMessages(ms []types.Message) []types.Message {
	b, _ := json.Marshal(ms)
	var out []types.Message
	_ = json.Unmarshal(b, &out)
	if out == nil {
		out = []types.Message{}
	}
	return out
}

// nextStep 消费一个主循环步骤（耗尽 → 交一个纯文本步，不带 tool_calls）。
// 为什么这样就能收笔：run 循环是"模型不再要工具就结束"，纯文本步 → 本轮自然结束。
// 旧的"必须带停止指令"要求（2026-10-17）已随停止指令机制同日整体移除，那段
// "无限追问 + OOM"的推理不再成立；夹具少给步骤现在表现为断言失败，而不是挂死。
func (f *FakeLLM) nextStep() FakeStep {
	if len(f.steps) == 0 {
		return FakeStep{Type: "text", Text: "（FakeLLM 步骤耗尽）"}
	}
	s := f.steps[0]
	f.steps = f.steps[1:]
	return s
}

// buildResponse 步骤 → 聚合响应
func (f *FakeLLM) buildResponse(step FakeStep) *types.Response {
	switch step.Type {
	case "text":
		return &types.Response{Content: step.Text, ReasoningContent: step.Reasoning, FinishReason: types.StringPtr("stop"), Usage: fakeUsage()}
	case "tool":
		args, _ := json.Marshal(step.Args)
		return &types.Response{
			Content:          "",
			ReasoningContent: step.Reasoning,
			FinishReason:     types.StringPtr("tool_calls"),
			ToolCalls: []types.ToolCall{
				{ID: newFakeID(), Type: "function", Function: types.Function{Name: step.Name, Arguments: string(args)}},
			},
			Usage: fakeUsage(),
		}
	default:
		return &types.Response{Content: "（FakeLLM compress 步骤被主循环消费）", FinishReason: types.StringPtr("stop"), Usage: fakeUsage()}
	}
}

// compressResponse 压缩轮响应。步骤带 Tool 就只回工具调用、不写正文——那是压缩侧
// 必须判废重试的形状（模型在"照带工具声明"的请求里会模仿它，2026-12-23 主人定判据）。
func (f *FakeLLM) compressResponse() *types.Response {
	step, ok := f.findCompressStep()
	if ok && step.Tool != "" {
		return f.buildResponse(FakeStep{Type: "tool", Name: step.Tool, Args: step.Args, Reasoning: step.Reasoning})
	}
	text := "FakeLLM 压缩总结（保留关键信息，长度可控）"
	if ok && step.Text != "" {
		text = step.Text
	}
	// Reasoning 带上只为那几条"思考不算正文"的守卫测试；正常步骤不给。
	return &types.Response{Content: text, ReasoningContent: step.Reasoning,
		FinishReason: types.StringPtr("stop"), Usage: fakeUsage()}
}

// findCompressStep 按调用顺序取**下一个**压缩步骤（2026-12-13 小黑：原来恒取第一个，
// 于是"每次压缩返回不同正文"的夹具其实每次都产同一句，摘要窗口把丢弃方向做反了也测不出）。
// 取走的语义与 nextStep 一致：用过就没了；没有压缩步骤时调用方用默认正文（非空）。
func (f *FakeLLM) findCompressStep() (FakeStep, bool) {
	for i, st := range f.steps {
		if st.Type == "compress" {
			f.steps = append(f.steps[:i:i], f.steps[i+1:]...)
			f.lastCompress, f.hasLastCompress = st, true
			return st, true
		}
	}
	// 步骤用完：重复最后一步，而不是退回通用占位正文。旧夹具大多只给一条压缩步骤，
	// 而一次测试里往往压不止一次 —— 换掉正文会让它们测的不是自己写的那个正文。
	if f.hasLastCompress {
		return f.lastCompress, true
	}
	return FakeStep{}, false
}

// peekCompressStep 同上不取走：流式增量要先用这一步吐出去，响应仍由 Complete 出，
// 一次请求只能消耗一个步骤（否则第二次就拿到默认正文了）。
func (f *FakeLLM) peekCompressStep() (FakeStep, bool) {
	for _, s := range f.steps {
		if s.Type == "compress" {
			return s, true
		}
	}
	return FakeStep{}, false
}

// sleepCtx 带 ctx 检查的睡眠（cancel → 立即返回 ctx.Err()，模拟客户端断连）
func sleepCtx(ctx context.Context, ms int) error {
	if ms <= 0 {
		return nil
	}
	t := time.NewTimer(time.Duration(ms) * time.Millisecond)
	defer t.Stop()
	select {
	case <-t.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Complete 是 fake 自己的非流式出口：也有测试直接调。它**不是 LlmClient 契约的一部分**
// （契约只有 CompleteStream），压缩轮生产路径走的就是契约那条。
func (f *FakeLLM) Complete(ctx context.Context, messages []types.Message, tools []types.ToolSpec) (*types.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.Requests = append(f.Requests, deepCopyMessages(messages))
	f.ToolsSeen = append(f.ToolsSeen, len(tools))
	if f.isCompress(messages) {
		return f.compressResponse(), nil
	}
	return f.buildResponse(f.nextStep()), nil
}

// CompleteStream 流式：按 4 字符一块发 reasoning → content 增量（模拟 llama.cpp 行为），
// 返回与 Complete 一致的聚合响应。ctx cancel → 立即抛错（模拟客户端断连）。
// 压缩轮 2026-12-23 起也走这里（不再有关思考那条支线）。
func (f *FakeLLM) CompleteStream(ctx context.Context, messages []types.Message, tools []types.ToolSpec, onDelta func(types.Delta), idleMs int) (*types.Response, error) {
	// 压缩请求委托给 Complete（保持既有 FakeLLM 压缩行为 + 单次记录）。
	// 判断放在 Requests 记录之前：压缩请求只由 Complete 记一次，避免 CompleteStream
	// 与 Complete 各记一次 → 破坏 Requests 长度断言（2026-09-01，压缩改流式后）。
	if f.isCompress(messages) {
		// 压缩请求也走流式：按脚本吐增量（OnDelta → 压缩事件流），响应仍由 Complete 出
		// （Requests 仍只记一次，既有断言不破）。
		if step, ok2 := f.peekCompressStep(); ok2 && onDelta != nil {
			// 与主循环那条增量同一规则：每块之前查 ctx、块间按 ChunkDelayMS 可被取消
			// （2026-12-30 六项之 6）。旧实现这里完全不看 ctx，于是"压缩流被 /stop 打断"
			// 在夹具里根本不可能发生——相关测试只会假通过。
			for _, d := range step.Deltas {
				if ctx.Err() != nil {
					return nil, ctx.Err()
				}
				onDelta(d)
				if err := sleepCtx(ctx, f.ChunkDelayMS); err != nil {
					return nil, err
				}
			}
		}
		return f.Complete(ctx, messages, tools)
	}
	f.mu.Lock()
	f.Requests = append(f.Requests, deepCopyMessages(messages))
	f.ToolsSeen = append(f.ToolsSeen, len(tools)) // 与 Requests 同下标
	step := f.nextStep()
	f.mu.Unlock()

	if err := sleepCtx(ctx, f.PreDelayMS); err != nil { // prefill 模拟（测试用）
		return nil, err
	}
	think := ""
	if step.Reasoning != nil {
		think = *step.Reasoning
	}
	text := ""
	if step.Type == "text" {
		text = step.Text
	}
	// 逐块（4 字符）增量，块间 sleep ChunkDelayMS（模拟生成耗时，/stop 测试用）
	emit := func(s string, asText bool) error {
		// 按 UTF-16 code units 切 4 单元一块（全系统统一口径；按 rune 切时 emoji 只算 1，
		// 块长与真实客户端看到的长度不一致）。代理对不会被切断。
		for _, chunk := range textutil.UTF16Chunks(s, 4) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if asText {
				onDelta(types.Delta{Text: chunk})
			} else {
				onDelta(types.Delta{Thinking: chunk})
			}
			if err := sleepCtx(ctx, f.ChunkDelayMS); err != nil {
				return err
			}
		}
		return nil
	}
	if think != "" {
		if err := emit(think, false); err != nil {
			return nil, err
		}
	}
	if text != "" {
		if err := emit(text, true); err != nil {
			return nil, err
		}
	}
	return f.buildResponse(step), nil
}

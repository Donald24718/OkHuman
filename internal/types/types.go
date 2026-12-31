package types

// OkHuman 核心类型（对应 TS src/types.ts + compose.ts 的会话类型）。
// 单一共享类型层：llm / context / persist / agent / server 全依赖本包，
// 与 TS 版"types.ts 是唯一类型源"同构。

import (
	"encoding/json"
	"fmt"
)

// ---------- LLM wire 格式（OpenAI 兼容 / llama.cpp /v1/chat/completions） ----------

// ToolCall 工具调用（arguments 双向 JSON 字符串）
type ToolCall struct {
	ID       string   `json:"id"`
	Type     string   `json:"type"`
	Function Function `json:"function"`
}

type Function struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// ContentPart 三型：text | image_url | inject_ref。
// inject_ref 仅存于会话；组装请求时解析成真实 parts（侧车文件），永不上 wire。
// ContentPart 内容 part：主进程=透传管道（2026-09-20 解耦重构）。
// 只认"带非空 type 字段的 JSON 对象"，负载原样转发给 LLM 端点（part 语义属于
// LLM，如 llama-server 的 input_video / image_url / 未来新类型，主程序零感知）；
// 附件出问题的处置不再自动降级（2026-10-18 删 4xx 阶梯）：由人显式 POST
// /strip-injects，把侧车永久回写成文本存根（inject.StripSidecar）。
// Type/Text/Ref 是解析时提取的便捷字段（inject_ref 识别、降级、字符统计、
// /history 展示用），不参与序列化。
type ContentPart struct {
	Type string          `json:"-"`
	Raw  json.RawMessage `json:"-"`
	Text string          `json:"-"` // text part 的正文
	Ref  string          `json:"-"` // inject_ref part 的引用 id
}

// MarshalJSON 原对象原样输出（KV 前缀逐字节稳定）
func (p ContentPart) MarshalJSON() ([]byte, error) {
	if len(p.Raw) == 0 {
		return nil, fmt.Errorf("ContentPart.Raw 为空（须经 TextPart/RefPart/FromPartMap 或 JSON 反序列化构造）")
	}
	return p.Raw, nil
}

// UnmarshalJSON 原字节原样保留，提取 type/text/ref
func (p *ContentPart) UnmarshalJSON(b []byte) error {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return fmt.Errorf("part 须为 JSON 对象: %w", err)
	}
	var t string
	if err := json.Unmarshal(m["type"], &t); err != nil || t == "" {
		return fmt.Errorf("part 须带非空 type 字段")
	}
	p.Type = t
	// text/ref 与上面的 type 同一口径：类型不对就报错。以前 _ = 把错误丢掉，
	// {"text":123} 会被解析成空文本 → 这条消息按 0 字符计预算、拼给模型的正文里
	// 这段直接消失，且与保留下来的 Raw 字节不一致（2026-11-13 第四轮审计）。
	for name, dst := range map[string]*string{"text": &p.Text, "ref": &p.Ref} {
		if v, ok := m[name]; ok {
			if err := json.Unmarshal(v, dst); err != nil {
				return fmt.Errorf("part.%s 字段类型非法: %w", name, err)
			}
		}
	}
	p.Raw = append(json.RawMessage(nil), b...)
	return nil
}

// TextPart 构造 text part
func TextPart(text string) ContentPart {
	raw, _ := json.Marshal(map[string]string{"type": "text", "text": text})
	return ContentPart{Type: "text", Text: text, Raw: raw}
}

// RefPart 构造 inject_ref part
func RefPart(id string) ContentPart {
	raw, _ := json.Marshal(map[string]string{"type": "inject_ref", "ref": id})
	return ContentPart{Type: "inject_ref", Ref: id, Raw: raw}
}

// FromPartMap 从通用 map 构造（server/persist 解析路径；map marshal 键序归一，
// FromPartMap 从已解码的 map 构造 part。规则只有一份实现：转成 JSON 后走
// ContentPart.UnmarshalJSON（2026-11-13 第四轮 A5：这里曾自己实现一遍，对非字符串的
// text/ref 静默当空串，与 UnmarshalJSON 的报错口径分叉——同一个坏形状一边拒一边收）。
func FromPartMap(m map[string]interface{}) (ContentPart, error) {
	b, err := json.Marshal(m)
	if err != nil {
		return ContentPart{}, err
	}
	var p ContentPart
	if err := p.UnmarshalJSON(b); err != nil {
		return ContentPart{}, err
	}
	return p, nil
}

// Content 消息内容：纯文本(string) 或 content parts([]ContentPart)
type Content any

// Message LLM 请求消息
type Message struct {
	Role             string     `json:"role"`
	Content          Content    `json:"content"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       *string    `json:"tool_call_id,omitempty"`
	ReasoningContent *string    `json:"reasoning_content,omitempty"`
}

// Usage token 用量
type Usage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	CachedTokens     int `json:"cached_tokens"`
}

// Response 一轮请求的聚合响应
type Response struct {
	Content          string     `json:"content"`
	ReasoningContent *string    `json:"reasoning_content,omitempty"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	FinishReason     *string    `json:"finish_reason,omitempty"`
	Usage            Usage      `json:"usage"`
	// BadFrames：流式响应里解析不出来的帧数（2026-10-18 复查修 2）。旧实现把畸形帧
	// 直接跳过、不留任何痕迹 → 回复少了一截无从查起。现在计数随响应带出，并在
	// 客户端日志里留痕；超阈值直接报错终止本轮（见 llm.MalformedStreamError）。
	// 生产代码不读它：日志里的汇总行用的是流内累计的局部计数，不读这个字段；它只是把计数
	// 暴露出来供测试断言。不回填给模型：上游故障变成会话内容没有对应动作。
	BadFrames int `json:"bad_frames,omitempty"`
}

// Delta 流式增量
type Delta struct {
	Thinking string
	Text     string
}

// ToolSpec 内部工具定义（静态注入，数组永远不变 → KV 前缀稳定）
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  ToolParameters `json:"parameters"`
}

type ToolParameters struct {
	Type       string                 `json:"type"`
	Properties map[string]interface{} `json:"properties"`
	Required   []string               `json:"required"`
}

// ---------- 会话状态（2026-09-07 简化：单滚动总结 + 近期原文） ----------

// RawEntry 会话内一条逻辑消息
type RawEntry struct {
	Role             string     `json:"role"`
	Content          Content    `json:"content"`
	ToolCalls        []ToolCall `json:"tool_calls,omitempty"`
	ToolCallID       *string    `json:"tool_call_id,omitempty"`
	ReasoningContent *string    `json:"reasoning_content,omitempty"`
}

// SummaryEntry 一条历史总结（滑动窗口里的一条）。Content 只存正文：表头、
// 硬截断提醒、原文指针都在 compose 注入时渲染 —— 正文长度是唯一的计量口径
// （压缩轮的思考不计入，见 context.CompressOnce）。
type SummaryEntry struct {
	Content     string `json:"content"`
	CreatedAt   int64  `json:"created_at"`
	Count       int    `json:"count"`        // 本条覆盖了几个条目（0=旧数据里没这个信息）
	OrigChars   int    `json:"orig_chars"`   // 截断前正文字符数（utf16）
	Truncated   bool   `json:"truncated"`    // 正文超 context.summary_max_chars 被硬截断
	SummaryFile string `json:"summary_file"` // 本文落盘路径
	RecordFile  string `json:"record_file"`  // 被压掉的原文存档路径
}

// SessionState 会话运行态（旧→新）：[system] → [summaries ×N（旧→新）] → [messages]
// Summaries 是滑动窗口：超过 context.keep_summaries 直接从头部丢弃，不做级联合并。
type SessionState struct {
	ID        int            `json:"id"`
	Summaries []SummaryEntry `json:"summaries"`
	Messages  []RawEntry     `json:"messages"`
	// 状态层（2026-11-29 主人定）：被注入上下文的文本文件注册表 + 压缩后重建的快照块。
	// StateRefs 是唯一的真相（注册/取消只改它），压缩不清它、重启从盘上恢复。
	// StateSnapshot 只在压缩那一刻按注册表重建，注入位置在全部历史之前；
	// 未压缩过时为空——那时状态项以增量形式混在 Messages 里（见 context.StateMarker）。
	StateRefs     []StateRef `json:"state_refs,omitempty"`
	StateSnapshot string     `json:"state_snapshot,omitempty"`
}

// StateRef 状态层里一个在册文件。注册表是唯一真相：压缩按它重建快照，重启也从盘上
// 读回它（读侧在 persist.LoadSessionFile——只改写侧会让特性重启即失效）。
// 只存三个字段。Hash 的含义是「上下文里此刻有的是哪一版」：注入成功、或快照带进正文时
// 写当前哈希；读不到 / 超上限 / 从未注入时为**空**（= 上下文里没有它的正文）。重启时用它
// 接上「上下文里已有什么」的内存台账。这个语义是小邻第二轮掰正的——原先只按「进过快照」
// 维护，没压缩过的会话一重启就白注一份全文（那是常态，不是边角）。
// 不存 size/mtime：变化只认内容哈希，多存两个字段只是把边角 bug 写进持久化格式。
type StateRef struct {
	Path string `json:"path"`
	Hash string `json:"hash"`
}

// ---------- 事件流 ----------

// AgentEvent 事件（JSON 对象；map 形态保证与 TS 版逐字段同形）
type AgentEvent map[string]interface{}

// ---------- 工具执行结果 ----------

// ToolOutcome 元工具一次执行的结构化结果（2026-10-25）。
//
// Text = 回填给模型的完整文本：失败时**仍然带 tools.ToolFailPrefix 前缀**，
// 模型侧看到的字符串与旧实现逐字相同（KV 缓存前缀、既有认知都不变）。
// OK   = 工具层是否成功（参数合法、工具存在、未 panic）。
//
// OK 的语义边界（刻意与旧 HasPrefix 判定一致，不改）：bash 命令**退出码非 0
// 仍是 OK=true** —— 命令失败是正常输出，不是工具层故障。要不要把退出码纳入
// 失败，是另一个待裁定的决定，不由本类型偷偷改变。
//
// 为什么要这个类型：旧实现把成败编进文本前缀，消费方用
// strings.HasPrefix(result, ToolFailPrefix) 反推 → 结果正文恰好以那句话开头
// 就被误判（成功报成失败 → agent 重跑命令 → 重复副作用）。判定改走字段，
// 文本前缀退化为纯展示。
type ToolOutcome struct {
	Text string
	OK   bool
	// InjectRefs 由 agent 并入同一 tool 消息的 content parts。
	InjectRefs []string
}

// ---------- 实例消息队列 ----------
const (
	QueueKindUser      = "user"
	QueueKindBGNotice  = "bg_notice"
	QueueKindHeartbeat = "heartbeat"
)

// IsNoticeKind：队列里属于「系统写进来的话」的那几类。它们不写成 user/assistant 消息，
// 而是成对写进 system_notice 容器（见 SystemNoticePair）——assistant 只装模型自己写的正文。
// 第三方与系统的提示一律走 tool 信封。

// system_notice 容器：kind 词表只在这里定义（WebUI 与测试按它断言，G3）。
const SystemNoticeTool = "system_notice"

const (
	NoticeHeartbeat = QueueKindHeartbeat
	NoticeBGNotice  = QueueKindBGNotice
	NoticeDoomWarn  = "doom_warn"
	NoticeDoomStop  = "doom_stop"
	NoticeOrphan    = "orphan_tool"
	// 注入型（不是队列项，不经 IsNoticeKind）：历史摘要与状态层内容也走同一对容器，
	// 于是载荷里除开头那条提示词外不再有任何 role=system（严格的 chat template 只允许一条）。
	NoticeSummary = "summary"
	NoticeState   = "state_snapshot"
)

// IsNoticeKind 队列项是否属于通知类（落会话时写容器，不写 user 消息）。
func IsNoticeKind(kind string) bool {
	return kind == NoticeHeartbeat || kind == NoticeBGNotice
}

func SystemNoticeArgs(kind string) string { return `{"kind":"` + kind + `"}` }

// SystemNoticePair 一对容器消息：assistant{tool_calls:[system_notice]} + tool 结果。
// id 由调用方给（Manager 的 sys-* 计数器；孤儿结果复用 result 自带的 tool_call_id）。
func SystemNoticePair(id, kind string, content Content) []RawEntry {
	cid := id
	return []RawEntry{
		// Content 必须是空串而不是缺省：落盘时缺省会写成 "content": null，而载入侧的校验
		// 只接受字符串或数组 → 整份会话被拒、从空会话开始（丢的不是这一条，是整条）。
		{Role: "assistant", Content: "", ToolCalls: []ToolCall{{ID: cid, Type: "function",
			Function: Function{Name: SystemNoticeTool, Arguments: SystemNoticeArgs(kind)}}}},
		{Role: "tool", ToolCallID: &cid, Content: content},
	}
}

type QueuedMessage struct {
	Text string `json:"text"`
	Kind string `json:"kind"`
}

// ---------- 后台任务 ----------

// PendingBackgroundTask 后台任务（settle 前字段未定）
type PendingBackgroundTask struct {
	CallID     string
	ToolName   string
	StartedAt  int64
	Settled    bool
	DurationMs int64
	OK         bool
	Result     string
}

// BackgroundStartArgs 工具转后台时的回调参数
type BackgroundStartArgs struct {
	CallID    string
	ToolName  string
	Args      interface{}
	StartedAt int64
	Promise   chan ToolOutcome // 结果通道（永不关闭，恰好一个值）
	// OnSettled settle 时的回调（2026-09-14）：编排器在任务 settle 后调用，
	// 由调用方（server.runOpt）实现：格式化通知 → 入消息队列 + 唤醒 drain
	OnSettled func(*PendingBackgroundTask)
}

// ---------- 小工具 ----------

// StringPtr 字符串指针（JSON omitempty 可空字段用）
func StringPtr(s string) *string { return &s }

// AsParts 取 parts（非数组返回 nil）
func AsParts(c Content) []ContentPart {
	if p, ok := c.([]ContentPart); ok {
		return p
	}
	// 从磁盘/请求解码回来的 content 是 []interface{}（Go 不知道我们要 ContentPart）。
	// 只认第一种会让重启后的附件消息静默变成空正文：按 0 字符计预算、拼给模型时
	// 整段消失，而且没有任何报错（2026-11-13 第四轮审计）。
	if arr, ok := c.([]interface{}); ok {
		ps := make([]ContentPart, 0, len(arr))
		for i, elem := range arr {
			var p ContentPart
			b, merr := json.Marshal(elem)
			var err error = merr
			if merr == nil {
				err = json.Unmarshal(b, &p)
			}
			if err != nil {
				// 单个坏元素不拖垮整段（2026-12-30 审计：旧式整段静默变 nil，
				// 消息按 0 字符计预算、拼给模型时整段消失）。对齐 persist 的
				// entryFromJSON 口径：保数据、降级成文本存根。
				ps = append(ps, TextPart(fmt.Sprintf("（内容元素 %d 解析失败：%v）", i, err)))
				continue
			}
			ps = append(ps, p)
		}
		return ps
	}
	return nil
}

// AsString 取字符串（非 string 返回 ""）
func AsString(c Content) string {
	if s, ok := c.(string); ok {
		return s
	}
	return ""
}

// ToolCallIDOrUnknown tool 消息的 call id（缺失时 "unknown"，会话记录用）
func (e *RawEntry) ToolCallIDOrUnknown() string {
	if e.ToolCallID != nil && *e.ToolCallID != "" {
		return *e.ToolCallID
	}
	return "unknown"
}

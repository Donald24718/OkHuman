package context

// 请求组装（2026-08-18）：把会话状态转成发给 LLM 的请求。
// - 状态层快照（只在压缩后存在）→ 紧跟 system，在所有历史之前（见 state.go 语义 3）
// - summary → 快照之后的第一条 user 消息（marker 前缀），保持 role 交替合法
// - 孤儿 tool（无对应 assistant.tool_calls）→ 降级 user 文本
// - inject_ref → 经全局侧车解析器换成真实 parts（compose 时读文件 + 缓存）
//
// 上下文注入（2026-09-11）：/inject 的 base64 parts 存侧车文件，会话只存
// 轻量 inject_ref。本模块是唯一的"引用→真实 parts"解析点：LLM 永远看不到
// 引用，只见真实附件；侧车写入后不可变 → 解析确定性 → KV 前缀逐 token 稳定。
// 附件降级（2026-09-13 的"4xx 请求级降级"）已于 2026-10-18 随三级回退阶梯一并
// 删除：触发条件写死 400/413/415 是按 llama.cpp 行为定的，换后端不成立。
// 现在附件的剥离只有显式路径：WebUI「剥离全部注入附件」→ POST /strip-injects
// → inject.StripSidecar 永久回写侧车（见 server.handleStripInjects）。

import (
	"fmt"
	"math"
	"okhuman/internal/textutil"
	"strings"
	"sync/atomic"
	"time"

	"okhuman/internal/inject"
	"okhuman/internal/types"
)

// SummaryMarker 历史总结消息的 role:user 前缀（/history 与压缩存档共用识别）
const SummaryMarker = "[历史总结]"

// coverPhrase 摘要条目里"覆盖 N 条"那一段。Count 为 0 就是没有这个数字（11-30 版落的盘
// 没这个键；硬截断的占位条目也不填），此时整段不写 —— 写"未裁任何消息"对那些真摘要是
// 假话（2026-12-13 小K 中危 1）。三个读者（注入头 / 压缩事件 / 会话存档）都走这里，
// 标点与前后缀由调用方给（各处句子不同），判断只此一处。
func coverPhrase(count int, format string) string {
	if count <= 0 {
		return ""
	}
	return fmt.Sprintf(format, count)
}

// RenderSummary 把一条总结渲染成注入上下文的 user 消息：
// 表头（第几条/覆盖条数/时间）→ 硬截断提醒（若有，放在正文之前，模型先读到）
// → 正文 → 两条原文指针（总结文本 + 被压掉的完整存档）。
// 正文与指针分开存：正文是唯一计量口径（见 Manager 的 summary_max_chars），
// 指针永不截断 —— 截断了更要去读原文。
func RenderSummary(idx, total int, sm types.SummaryEntry) string {
	var b []string
	cover := coverPhrase(sm.Count, " · 覆盖 %d 条")
	b = append(b, fmt.Sprintf("%s %d/%d%s · 生成于 %s",
		SummaryMarker, idx+1, total, cover,
		time.UnixMilli(sm.CreatedAt).UTC().Format("2006-01-02 15:04 UTC")))
	if sm.Truncated {
		b = append(b, fmt.Sprintf("⚠️ 本条总结是硬截断的：正文原有 %d 字符，只保留了前面一部分，"+
			"更早的内容不在这里 —— 需要时按下面的原文路径去读。", sm.OrigChars))
	}
	b = append(b, sm.Content)
	if sm.SummaryFile != "" {
		b = append(b, "[本条总结文本："+sm.SummaryFile+" —— 回忆任务轨迹先看这里（时间线/关键实体/完成状态）]")
	}
	if sm.RecordFile != "" {
		b = append(b, "[本条覆盖的完整原文已存档："+sm.RecordFile+" —— 需要被压掉的细节时用 bash cat/grep 按需抓回]")
	}
	return strings.Join(b, "\n")
}

// ToolResultMarker 孤儿 tool 降级 user 文本的前缀（与旧 TS 版一致，供对比）
const ToolResultMarker = "[工具结果"

// 全局注入解析器（server 包启动时 ConfigureInjectResolver；/reset 重建）。
// 原子指针（2026-09-14 审计修：旧裸指针在 /inject 触发的压缩（读）与 /reset
// 重建（写）并发时数据竞争）
var resolveInject atomic.Pointer[inject.Resolver]

// ConfigureInjectResolver 启动/重置时设置全局侧车解析器
func ConfigureInjectResolver(r *inject.Resolver) { resolveInject.Store(r) }

// ClearResolverCacheEntry 清全局解析器的指定 id 缓存——侧车文件被改写后必须调
// （/strip-injects 手动剥离（/drop 已删）），否则解析器内存缓存继续返回旧 parts，
// "已剥离/已删"的附件下一轮照样发出去。
func ClearResolverCacheEntry(id string) {
	if r := resolveInject.Load(); r != nil {
		r.ClearCache(id)
	}
}

// ComposeMessages 会话状态 → LLM 请求（纯函数）
func ComposeMessages(session *types.SessionState, systemPrompt string) []types.Message {
	// 孤儿 tool 判定：tool_call_id 不在任何 assistant.tool_calls 里
	callIds := map[string]bool{}
	for i := range session.Messages {
		for _, tc := range session.Messages[i].ToolCalls {
			callIds[tc.ID] = true
		}
	}
	out := []types.Message{{Role: "system", Content: systemPrompt}}
	// 状态层快照（只在压缩后存在）插在**全部历史之前**。正文自带 StateMarker 前缀，
	// 压缩输入按该前缀排除它。注册后未经压缩的状态项不走这里 —— 那时它们是消息流里
	// 的增量项（见 state.go），位置就是发生时刻。
	if session.StateSnapshot != "" {
		out = append(out, types.Message{Role: "user", Content: session.StateSnapshot})
	}
	for i, sm := range session.Summaries {
		out = append(out, types.Message{Role: "user", Content: RenderSummary(i, len(session.Summaries), sm)})
	}
	for _, e := range session.Messages {
		if e.Role == "tool" {
			tcid := ""
			if e.ToolCallID != nil {
				tcid = *e.ToolCallID
			}
			if callIds[tcid] {
				out = append(out, types.Message{Role: "tool", ToolCallID: &tcid, Content: e.Content})
			} else {
				// 孤儿 tool → 降级 user 文本，保证 role 交替合法
				label := tcid
				if label == "" {
					label = "unknown"
				}
				out = append(out, types.Message{Role: "user", Content: fmt.Sprintf("%s %s]\n%s", ToolResultMarker, label, types.AsString(e.Content))})
			}
		} else {
			m := types.Message{Role: e.Role, Content: e.Content}
			if parts := types.AsParts(e.Content); parts != nil {
				m.Content = resolveContentParts(parts)
			}
			if e.Role == "assistant" && len(e.ToolCalls) > 0 {
				m.ToolCalls = e.ToolCalls
			}
			if e.Role == "assistant" && e.ReasoningContent != nil {
				m.ReasoningContent = e.ReasoningContent
			}
			out = append(out, m)
		}
	}
	return out
}

// resolveContentParts 把 content parts 里的 inject_ref 解析成真实 parts（带缓存）。
// 侧车已被剥离（/strip-injects）→ 解析出来就是文本提示；侧车丢失 → 丢失存根。
func resolveContentParts(parts []types.ContentPart) []types.ContentPart {
	out := []types.ContentPart{}
	for _, p := range parts {
		if p.Type == "inject_ref" {
			resolved := []types.ContentPart(nil)
			if r := resolveInject.Load(); r != nil {
				resolved = r.Resolve(p.Ref)
			}
			if resolved != nil {
				out = append(out, resolved...)
			} else {
				out = append(out, types.TextPart(fmt.Sprintf("（附件 %s 已清理或丢失）", p.Ref)))
			}
		} else {
			out = append(out, p)
		}
	}
	return out
}

// Est 估算口径：字符↔token 比例 + 单个附件的 token 成本。
// 附件成本在配置里就是按 token 写的（context.attachment_tokens），这里换算成字符
// 只是为了和"字符预算"（keep_recent_chars / hard_trunc_chars）同一把尺子。
type Est struct {
	Cpl          float64
	AttachTokens int
}

// NewEst 从配置造估算口径（cpl<=0 退回 1.5，负附件按 0）。
func NewEst(cpl float64, attachTokens int) Est {
	if cpl <= 0 {
		cpl = 1.5
	}
	if attachTokens < 0 {
		attachTokens = 0
	}
	return Est{Cpl: cpl, AttachTokens: attachTokens}
}

// attachChars 一个非文本 part 折算成多少字符。
func (e Est) attachChars() int {
	return int(math.Ceil(float64(e.AttachTokens) * e.Cpl))
}

// contentChars 内容字符数（string=长度；parts=文本总长 + 每个非文本 part 按配置折算）
func contentChars(c types.Content, e Est) int {
	if s, ok := c.(string); ok {
		return textutil.UTF16Len(s)
	}
	n := 0
	for _, p := range types.AsParts(c) {
		if p.Type == "text" {
			n += textutil.UTF16Len(p.Text)
		} else {
			n += e.attachChars()
		}
	}
	return n
}

// MessageChars 单条消息的字符数——对外也只这一把尺子。
// 曾经展示层（/status 的 raw_tail）自己另算一遍、附件按写死的 1000 字符计，
// 而这里按配置 context.attachment_tokens 换算：同一次响应里两个数就漂移了
// （2026-11-12 审查）。要字符数就调这个，别再在调用方拼一遍。
func (e Est) MessageChars(m types.RawEntry) int { return messageChars(m, e) }

// messageChars 消息字符数（content + tool_calls name+args + reasoning）
func messageChars(m types.RawEntry, e Est) int {
	n := contentChars(m.Content, e)
	for _, tc := range m.ToolCalls {
		n += textutil.UTF16Len(tc.Function.Name) + textutil.UTF16Len(tc.Function.Arguments)
	}
	if m.ReasoningContent != nil {
		n += textutil.UTF16Len(*m.ReasoningContent)
	}
	return n
}

// sessionChars 会话总字符数（全部消息，含 summary）
func sessionChars(session *types.SessionState, est Est) int {
	// 状态层快照也是常驻内容，必须计入：漏了它，压缩报告里的"压缩前 N 字符"与节省值
	// 都系统性偏小（2026-11-29 四方审计 A4；驱动压缩阈值的 estimateTotalLocked 已经算它）。
	n := textutil.UTF16Len(session.StateSnapshot)
	for _, e := range session.Messages {
		n += messageChars(e, est)
	}
	for _, sm := range session.Summaries {
		n += textutil.UTF16Len(sm.Content)
	}
	return n
}

// EstimateTokens 字符数估算 token（token≈chars/chars_per_token，向上取整）
func EstimateTokens(text string, cpl float64) int {
	if cpl <= 0 {
		cpl = 1.5
	}
	return int(math.Ceil(float64(textutil.UTF16Len(text)) / cpl))
}

// EstimateMessageTokens 单条消息估算 token = 字符数 / cpl。
// 字符计数一律走 messageChars —— 同一个口径只留一处。此前这里自己又写了一遍，
// 且只在 role=="assistant" 时计 tool_calls/reasoning、tool_calls 还按字节计（2026-11-12
// 四方审查发现）：两条路径已经漂移，压缩预算循环走的那条会把中文参数多算 3 倍。
// 现在非 assistant 却带 tool_calls 的条目也会被计入 —— 宁可多算也不少算。
func EstimateMessageTokens(m types.RawEntry, e Est) int {
	cpl := e.Cpl
	if cpl <= 0 {
		cpl = 1.5
	}
	return int(math.Ceil(float64(messageChars(m, e)) / cpl))
}

// ContextStats /health 的上下文统计
// SummaryStat 单条摘要在状态页上的展示项
type SummaryStat struct {
	Count      int    `json:"count"`
	CreatedAt  int64  `json:"created_at"`
	Chars      int    `json:"chars"`
	OrigChars  int    `json:"orig_chars"`
	Truncated  bool   `json:"truncated"`
	RecordFile string `json:"record_file"`
}

type ContextStats struct {
	Messages        int           `json:"messages"`
	SummaryCount    int           `json:"summary_count"`
	SummaryLimit    int           `json:"summary_limit"`     // context.keep_summaries
	SummaryMaxChars int           `json:"summary_max_chars"` // 单条正文硬上限
	SummaryTruncCnt int           `json:"summary_truncated"` // 其中被硬截断的条数
	SummaryStats    []SummaryStat `json:"summaries"`
	MsgTokens       int           `json:"msg_tokens"`
	SummaryTokens   int           `json:"summary_tokens"`
	TotalTokens     int           `json:"total_tokens"`
	MsgChars        int           `json:"msg_chars"`
	SummaryChars    int           `json:"summary_chars"`
	// 状态层明细（2026-11-30）。两组**不能混加**：
	//   StateItem* = 上下文里那些状态注入项，已经算在 Msg* 里（它们就是消息）；
	//   StateSnapshot* = 压缩后按注册表重建的那份快照，不是消息，是 TotalTokens 的第三项。
	// 不列出来，那两个上限花掉多少就没人能核对；列成一个相加的数就会算错，故分开命名。
	StateFiles          int `json:"state_files"`
	StateItems          int `json:"state_items"`
	StateItemChars      int `json:"state_item_chars"`     // ⊆ MsgChars
	StateItemTokens     int `json:"state_item_tokens"`    // ⊆ MsgTokens
	StateSnapshotChars  int `json:"state_snapshot_chars"` // 计入 TotalTokens 的第三项
	StateSnapshotTokens int `json:"state_snapshot_tokens"`
}

// ContextStatsOf 会话状态 → /health 统计
func ContextStatsOf(session *types.SessionState, cpl float64, attachTokens int, keepSummaries, summaryMaxChars int) ContextStats {
	est := NewEst(cpl, attachTokens)
	msgTokens := 0
	msgChars := 0
	for _, e := range session.Messages {
		msgTokens += EstimateMessageTokens(e, est)
		msgChars += messageChars(e, est)
	}
	var summaryTokens, summaryChars, truncCnt int
	stats := make([]SummaryStat, 0, len(session.Summaries))
	for _, sm := range session.Summaries {
		ch := textutil.UTF16Len(sm.Content)
		summaryChars += ch
		summaryTokens += EstimateTokens(sm.Content, cpl)
		if sm.Truncated {
			truncCnt++
		}
		stats = append(stats, SummaryStat{Count: sm.Count, CreatedAt: sm.CreatedAt,
			Chars: ch, OrigChars: sm.OrigChars, Truncated: sm.Truncated, RecordFile: sm.RecordFile})
	}
	// 快照也在上下文里，TotalTokens 不带它就是虚低（小影 A6）。它既不是消息也不是摘要，
	// 所以只进总数，不并进 MsgTokens / SummaryTokens 任何一项。
	snapChars := textutil.UTF16Len(session.StateSnapshot)
	snapTokens := EstimateTokens(session.StateSnapshot, cpl)
	stateItems, itemChars, itemTokens := 0, 0, 0
	for _, e := range session.Messages {
		if !isStateEntry(e) {
			continue
		}
		stateItems++
		itemChars += messageChars(e, est)
		itemTokens += EstimateMessageTokens(e, est)
	}
	return ContextStats{
		Messages: len(session.Messages), SummaryCount: len(session.Summaries),
		SummaryLimit: keepSummaries, SummaryMaxChars: summaryMaxChars,
		SummaryTruncCnt: truncCnt, SummaryStats: stats,
		MsgTokens: msgTokens, SummaryTokens: summaryTokens,
		TotalTokens: msgTokens + summaryTokens + snapTokens,
		MsgChars:    msgChars, SummaryChars: summaryChars,
		StateFiles: len(session.StateRefs), StateItems: stateItems,
		StateItemChars: itemChars, StateItemTokens: itemTokens,
		StateSnapshotChars: snapChars, StateSnapshotTokens: snapTokens,
	}
}

package context

// 请求组装：状态快照和历史 summaries 为 system；孤儿 tool 结果补一个 system_notice
// 调用接成完整 pair（不再降级成 assistant 正文）。
// inject_ref 在组装时解析；工具结果的 refs 已并入 tool content parts。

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

// SummaryMarker 历史总结的标记（组装为 system_notice 容器对，见 noticePair）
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

// RenderSummary 把一条总结渲染成注入上下文的容器正文：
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

// noticePair 合成一对发往 LLM 的 system_notice 容器（不落会话）。id 用 cstate-/csum- 前缀：
// 不能与会话里持久登记的 sys-<n> 撞（同一请求里两套并存，严格服务端会把 result 配到同名
// tool_call 的第一个上）；也不用 ctx- —— 那是落盘归档文件名前缀（session-records/ctx-…），
// 摘要正文里就写着那些路径，同一载荷里两种 ctx- 会让人和模型都读混。
func noticePair(id, kind string, content string) []types.Message {
	return []types.Message{
		{Role: "assistant", ToolCalls: []types.ToolCall{{ID: id, Type: "function",
			Function: types.Function{Name: types.SystemNoticeTool, Arguments: types.SystemNoticeArgs(kind)}}}},
		{Role: "tool", ToolCallID: &id, Content: types.Content(content)},
	}
}

// ComposeMessages 会话状态 → LLM 请求（纯函数）。sendThinkingBack=false 时历史 assistant 的
// reasoning_content 不进载荷（会话记录里仍在）；判据全在 config.ContextCfg.SendThinkingBack。
func ComposeMessages(session *types.SessionState, systemPrompt string, sendThinkingBack bool) []types.Message {
	// 孤儿 tool 判定：tool_call_id 不在任何 assistant.tool_calls 里
	callIds := map[string]bool{}
	for i := range session.Messages {
		if session.Messages[i].Role != "assistant" {
			continue // 上面写的就是 assistant.tool_calls；别的 role 上挂 ToolCalls 不算数（二轮 D-3）
		}
		for _, tc := range session.Messages[i].ToolCalls {
			callIds[tc.ID] = true
		}
	}
	// 整个载荷里 role=system 只有这一条：严格的 chat template（qwen3.8 一族载的
	// chat_template.jinja）对第二条 system 直接抛 "System message must be at the beginning"
	// （2026-12-25 小影在 .3:8081 上 400）。其余注入内容一律走 system_notice 容器对。
	out := []types.Message{{Role: "system", Content: systemPrompt}}
	// 状态层快照（只在压缩后存在）插在**全部历史之前**。正文自带 StateMarker 前缀，
	// 压缩输入按该前缀排除它。注册后未经压缩的状态项不走这里 —— 那时它们是消息流里
	// 的增量项（见 state.go），位置就是发生时刻。
	if session.StateSnapshot != "" {
		out = append(out, noticePair("cstate-0", types.NoticeState, session.StateSnapshot)...)
	}
	for i, sm := range session.Summaries {
		out = append(out, noticePair(fmt.Sprintf("csum-%d", i+1), types.NoticeSummary,
			RenderSummary(i, len(session.Summaries), sm))...)
	}
	for _, e := range session.Messages {
		if e.Role == "tool" {
			tcid := ""
			if e.ToolCallID != nil {
				tcid = *e.ToolCallID
			}
			if callIds[tcid] {
				content := e.Content
				if parts := types.AsParts(content); parts != nil {
					content = resolveContentParts(parts)
				}
				out = append(out, types.Message{Role: "tool", ToolCallID: &tcid, Content: content})
			} else {
				// 裁窗切散的孤儿结果：补一个 system_notice 调用把它接成完整 pair（复用
				// result 自带的 tool_call_id，不消耗 sys-* 计数）。协议不破，也不再需要
				// "孤儿降级成 assistant 正文"这条特殊路径。
				content := e.Content
				if parts := types.AsParts(content); parts != nil {
					content = resolveContentParts(parts)
				}
				out = append(out,
					types.Message{Role: "assistant", ToolCalls: []types.ToolCall{{ID: tcid, Type: "function",
						Function: types.Function{Name: types.SystemNoticeTool, Arguments: types.SystemNoticeArgs(types.NoticeOrphan)}}}},
					types.Message{Role: "tool", ToolCallID: &tcid, Content: content})
			}
			continue
		}
		content := e.Content
		if parts := types.AsParts(content); parts != nil {
			content = resolveContentParts(parts)
		}
		m := types.Message{Role: e.Role, Content: content}
		if e.Role == "assistant" && len(e.ToolCalls) > 0 {
			m.ToolCalls = e.ToolCalls
		}
		if e.Role == "assistant" && e.ReasoningContent != nil && sendThinkingBack {
			m.ReasoningContent = e.ReasoningContent
		}
		out = append(out, m)
	}
	// 严格的 chat template（qwen 一族载的 chat_template.jinja：
	// raise_exception('No user query found in messages.')）要求请求里至少有一条 user 轮，
	// 有些变体还要求第一条非 system 的就是 user。被注入驱动的会话里可能一条 user 都没有
	// （别人的派活、心跳、后台通知都成 system_notice 容器对），压缩完就成了 400
	// invalid_prompt（2026-12-26 副本实例上撞到；同族另一条：第二条 system 会抛
	// "System message must be at the beginning"，2026-12-25 已治）。
	// 做法：**无条件**紧跟 system 插一条形状占位（主人定的）。不判断"有没有 user"——
	// 那个条件本身是复杂度，而无条件插让每次载荷的开头完全一致（前缀缓存稳定，
	// 也不会出现"某轮突然出现一条 user"的另一种奇怪）。
	// 代价：每份载荷多一条 user，内容是一个句点（一个 token）；换实例的那一刻前缀变了，会重算一次。
	// **不**把注入项改成 user 角色：那会把"只遵循 user 的指令"这条边界糊掉。
	out = insertAt(out, 1, types.Message{Role: "user", Content: types.Content(ShapeOnlyUserPlaceholder)})
	return out
}

// ShapeOnlyUserPlaceholder：紧跟 system 的那条形状占位。主人 2026-12-30 定：**就是一个句点**。
// 原来那条自述句（"这一条是系统补的形状占位…不含任何指令，也不必回应"）约 40 token，
// 每份载荷都要带；它解释的是实现细节，模型不需要。主人自己起会话用的也是单个句点（故意的）。
// 仍然只说形状、不对会话内容作任何断言（"至今没有用户消息""按你正在做的事继续"这类
// 会把模型往额外结论上带——主人 2026-12-26 否掉过）。
const ShapeOnlyUserPlaceholder = "."

func insertAt(msgs []types.Message, i int, m types.Message) []types.Message {
	if i > len(msgs) {
		i = len(msgs)
	}
	out := make([]types.Message, 0, len(msgs)+1)
	out = append(out, msgs[:i]...)
	out = append(out, m)
	return append(out, msgs[i:]...)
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
	// SendThinkingBack：与载荷同口径的开关，取 context.send_thinking_back。false 时思考不进
	// 载荷，也就不计入这里的字符数——这把尺子量的必须是"实际发出去多少"。
	SendThinkingBack bool
}

// NewEst 从配置造估算口径（cpl<=0 退回 1.5，负附件按 0）。sendThinkingBack 必须从配置传进来：
// 关了回传还按思考计费，就是压缩提前触发 + /status 的 msg_chars 说谎，两头都偏。
func NewEst(cpl float64, attachTokens int, sendThinkingBack bool) Est {
	if cpl <= 0 {
		cpl = 1.5
	}
	if attachTokens < 0 {
		attachTokens = 0
	}
	return Est{Cpl: cpl, AttachTokens: attachTokens, SendThinkingBack: sendThinkingBack}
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

// MessageChars 单条消息的字符数——对外也只这一把尺子。口径＝**实际发出去的载荷**：
// 不回传的思考不计（开关在 Est 上，来自 context.send_thinking_back）。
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
	// 只在回传时才计思考：context.send_thinking_back=false 时它不进载荷，计进来就是虚高。
	if m.ReasoningContent != nil && e.SendThinkingBack {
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
	// cpl 已由 NewEst 归一（全仓没有第二个构造 Est 的地方），这里不再兜底。
	return int(math.Ceil(float64(messageChars(m, e)) / e.Cpl))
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
func ContextStatsOf(session *types.SessionState, cpl float64, attachTokens int, sendThinkingBack bool, keepSummaries, summaryMaxChars int) ContextStats {
	est := NewEst(cpl, attachTokens, sendThinkingBack)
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
	// 口径（小邻 F3 一轮写死）：TotalTokens = 会话内容三项之和，**不是真实载荷**——不含系统
	// 提示词、[生命] 动态块、工具声明与各类容器。判断"该不该压"用的是 Manager.estimateTotalLocked
	// （含系统提示词并补实测缺口），两个数不同是有意的，别当同一个数读。把系统提示词与缺口也
	// 报进 /health 要动 server 侧的调用，下一轮。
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

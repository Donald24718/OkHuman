package server

import (
	"fmt"
	"net/http"
	"okhuman/internal/textutil"
	"strings"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/types"
)

// ---------- /stop：中断当前 LLM 输出（2026-08-29） ----------
// 语义：cancel 当前 LLM 请求（HTTP 断开 → llama.cpp 检测客户端断连取消生成）；
// 若正处工具执行中，本轮跑完工具后在下次 LLM 调用前强停。已生成的增量内容
// 保留进会话（partial 收尾），不会丢。
func (ap *App) handleStop(w http.ResponseWriter, r *http.Request) {
	ap.state.Agent.Agent().Stop()
	writeJSON(w, 200, map[string]interface{}{"ok": true})
}

// ---------- 提示词（WebUI 提示词页，2026-08-29） ----------

// ---------- 手动压缩 / 手动剥离附件（2026-10-18，取代旧"LLM 4xx 三级回退"）----
//
// 旧阶梯靠硬编码 400/413/415 猜"请求体被拒"，是按 llama.cpp 行为定的，换后端
// 就不成立（strata 同一件事可能报别的码）。现在机器不猜，两个动作都由人按按钮。

// runningOrDraining "忙不忙"这条判定的唯一写法：只测 Lock.Running() 不够——runDrain
// 每批各取一次 RunLock，批与批之间锁是瞬空的，ActiveDrain 才是"还在排空"的信号
// （2026-09-19 给 /enqueue 写的那条）。
// 调用前提：**当前不持 state.mu**（Go 的 Mutex 不可重入，持锁处调用 = 自死锁）。
// 同一段锁里还要读 RoundBuf 等别的 state 字段的站点（/history、/events、/queue、runq）
// 必须自己持锁内联写，别换成这个 helper（2026-12-14 小K 第 1、2 条就是这么踩出来的）。
func (ap *App) runningOrDraining() bool {
	ap.state.mu.Lock()
	defer ap.state.mu.Unlock()
	return ap.state.Agent.Lock.Running() || ap.state.ActiveDrain != nil
}

// handleCompressNow 手动压缩上下文：不等 token 阈值，按常规分批口径立刻压最旧一批。
// 忙（run 在跑或 drain 在排空）时拒绝（409）——压缩会换掉会话结构（旧消息出列 +
// summary 替换），与在飞 run 交错只会让下一轮看到意外的上下文。本请求会阻塞到压缩 LLM
// 调用结束（可能几十秒到几分钟）；进度经 SSE 的 compress_delta 实时可见。
func (ap *App) handleCompressNow(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	if ap.runningOrDraining() {
		writeJSON(w, 409, map[string]interface{}{"error": "run 或排空进行中：等它结束再手动压缩"})
		return
	}
	// 压缩期间持 RunLock：防新 run 与压缩并发改会话结构（409 与取锁之间仍有窗口，
	// 互斥由 RunLock 本身保证；drain 排空中的批次间隙也算忙）。
	// 事件广播到 /events：前端聊天区出现与自动压缩一样的"压缩中"流式活卡 + 最终压缩卡
	// （2026-10-18 修：此前手动压缩没人订阅压缩事件，点按钮后界面全程无输出）。
	// 注：手动压缩不造 run_start/run_end 帧（不占轮次缓冲）→ 压缩途中刷新页面看不到
	// 已流出的部分，压完的卡片由 /status 的 compress 日志与 /history 兜住。
	var detail string
	var did bool
	a.Lock.Run(func() error {
		detail, did = a.Agent().CompressNowWithEvents(func(e types.AgentEvent) {
			broadcastEvent(ap.state, e)
		})
		return nil
	})
	// detail 里带两个落盘路径（全文存档 / 总结文本），UI 直接显示
	// 只回 ok：曾经的 "did" 与它同值、无人读（2026-11-12 审查）
	writeJSON(w, 200, map[string]interface{}{"ok": did, "detail": detail})
}

// handleHardTruncateNow 手动「直接丢弃」（2026-12-14 主人定 C）：一次做两件事，都不问模型 ——
// ① 剥掉全部外部注入附件（与 POST /strip-injects 同一个动作）② 按 context.hard_trunc_chars
// 硬截断裁掉最旧一批（原文先落盘 session-records/，不生成总结）。要的就是"直接丢"的效果：
// 坏附件不再每轮重发，同时把上下文腾下来。忙（run 在跑或 drain 在排空）时拒绝（409）——
// 它会换掉会话结构，与 /compress 同一个理由。顺序是先剥后裁：裁掉的条目里若带附件，侧车
// 也已被回写，留下窗内的附件不会再发原内容，不会出现"裁了一半、附件还在发"的中间态。
// 副作用要说清：剥侧车是永久的，而 session-records 存档只转写消息（inject_ref 不展开）——
// 被裁条目里的附件原文两处都不再存在，界面不许暗示"附件还能从存档 grep 回来"。
func (ap *App) handleHardTruncateNow(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	if ap.runningOrDraining() {
		writeJSON(w, 409, map[string]interface{}{"error": "run 或排空进行中：等它结束再直接丢弃"})
		return
	}
	var detail string
	var did bool
	var stripped, failed []string // 闭包外还要读 stripped（ok 的语义要用）
	a.Lock.Run(func() error {
		stripped, failed = ap.stripAllInjects()
		detail, did = a.Agent().ForceTruncateWithEvents(func(e types.AgentEvent) {
			broadcastEvent(ap.state, e)
		})
		// 首行按"剥掉了 / 全失败 / 本来就没有"分开说：全失败时说"0 个"会和下面的失败
		// 清单自相矛盾（2026-12-14 小和 低 3）。
		head := fmt.Sprintf("已剥离 %d 个注入附件（换成文本存根，之后的调用不再发原内容）", len(stripped))
		switch {
		case len(stripped) == 0 && len(failed) > 0:
			head = fmt.Sprintf("注入附件一个都没剥掉（%d 个剥离失败，明细见末尾）", len(failed))
		case len(stripped) == 0:
			head = "会话里没有注入附件可剥离"
		}
		detail = head + "\n" + detail
		if len(failed) > 0 {
			detail += "\n附件剥离失败：" + strings.Join(failed, "; ")
		}
		return nil
	})
	// ok = 两半里有没有做成任何一件**永久**变更。只报截断那半，会把已经做成的"附件已
	// 永久剥离"报成"未丢弃"（2026-12-14 四位同伴独立报的同一条）。
	writeJSON(w, 200, map[string]interface{}{"ok": did || len(stripped) > 0, "detail": detail})
}

// ---------- /enqueue ----------

func (ap *App) handleEnqueue(w http.ResponseWriter, r *http.Request) {
	b := tryReadJSON(r)
	message, _ := b["message"].(string)
	if message == "" {
		writeJSON(w, 400, map[string]interface{}{"error": `body 需为 { "message": "..." }`})
		return
	}
	a := ap.state.Agent
	// handle 不接：done 是被 close 的（不是 send），没人等也不会卡住写的一方；等它读 res 的
	// 路径是 /run 那条。这里原有一句 go func(){ <-h.done }()，注释写着「防 unhandledRejection
	// 等价」——那是 TS 移植残留，Go 里没有未处理拒绝这个概念，2026-12-20 审计删掉。
	_, queuedBefore := enqueueAndWake(ap.state, a, message, types.QueueKindUser, makeOnEvent(ap.state, a))
	// running 必须在入队**之后**读：本条入队若正是叫醒 drain 的那条，入队前读回是
	// 过期的 running=false（run 其实已启动）。
	running := ap.runningOrDraining()
	position := queuedBefore + 1
	broadcastEvent(ap.state, types.AgentEvent{"type": "enqueued", "message": message, "position": position, "running": running})
	writeJSON(w, 200, map[string]interface{}{"ok": true, "queued": queuedBefore, "position": position, "running": running})
}

func (ap *App) handleHistory(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	sess := a.CM().Session()
	entries := make([]map[string]interface{}, 0, len(sess.Messages))
	for i := range sess.Messages {
		e := &sess.Messages[i]
		m := map[string]interface{}{"role": e.Role, "content": e.Content}
		if e.ToolCallID != nil {
			m["tool_call_id"] = *e.ToolCallID
		}
		if len(e.ToolCalls) > 0 {
			m["tool_calls"] = e.ToolCalls
		}
		if e.ReasoningContent != nil {
			m["reasoning_content"] = *e.ReasoningContent
		}
		entries = append(entries, m)
	}
	// 2026-09-19：本轮正在跑时，当前轮的条目（run_start 之后持久化的）不进 /history——
	// 它们由 /events 重放整轮重建（重放含 run_msg/delta/tool_* 全部帧）。两边给同一条目
	// 会让前端重复渲染（history 画一份 + 重放流一份）。条件与 /events 重放完全一致。
	// 必须与 RoundBuf 在同一次持锁里读：分开读会读到锁外的 RoundBuf，与 broadcastEvent
	// 的写竞争（2026-12-14 小K 用 -race 复现）。所以这一处不能用上面的 helper。
	ap.state.mu.Lock()
	runningNow := ap.state.Agent.Lock.Running() || ap.state.ActiveDrain != nil
	buf := ap.state.RoundBuf
	ap.state.mu.Unlock()
	if runningNow && buf != nil && buf.Round == int(a.SessionNo.Load()) && buf.StartLen < len(entries) {
		entries = entries[:buf.StartLen]
	}
	summaries := make([]map[string]interface{}, 0, len(sess.Summaries))
	for _, sm := range sess.Summaries {
		summaries = append(summaries, map[string]interface{}{
			"content":      sm.Content,
			"count":        sm.Count,
			"created_at":   sm.CreatedAt,
			"chars":        textutil.UTF16Len(sm.Content),
			"orig_chars":   sm.OrigChars,
			"truncated":    sm.Truncated,
			"summary_file": sm.SummaryFile,
			"record_file":  sm.RecordFile,
		})
	}
	writeJSON(w, 200, map[string]interface{}{"session": int(a.SessionNo.Load()), "summaries": summaries, "entries": entries})
}

func (ap *App) handleStatus(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	running := ap.runningOrDraining()
	cfg := a.Cfg()
	sess := a.CM().Session()
	a.logMu.Lock()
	compress := lastN(a.CompressLog, 20)
	doom := lastN(a.DoomLog, 10)
	a.logMu.Unlock()

	// 曾经这里还自己拼一份顶层 "summaries"（chars/preview/…）。前端读的是 context.summaries
	// （由 ctxmgr.ContextStatsOf 生成，键更全、含 record_file），这份没人读 → 删
	// （2026-12-13 第六轮；同一份形状两处各拼一遍迟早漂移）。
	// raw_tail：末 5 条消息（chars/preview 口径与 TS 一致）
	msgs := sess.Messages
	from := len(msgs) - 5
	if from < 0 {
		from = 0
	}
	// 字符数走 context 那把尺子（attachment_tokens 可配、tool_calls/reasoning 也计入），
	// 与同一次响应里的 msg_chars 同口径。旧写法在这里自己算一遍、附件按写死的 1000 计，
	// 两处数对不上（2026-11-12 归并）。预览仍只取文本 parts。
	est := ctxmgr.NewEst(cfg.Context.CharsPerToken, cfg.Context.AttachmentTokens, cfg.Context.SendThinkingBack)
	rawTail := make([]map[string]interface{}, 0, len(msgs)-from)
	for i := from; i < len(msgs); i++ {
		e := &msgs[i]
		var text strings.Builder
		if s, ok := e.Content.(string); ok {
			text.WriteString(s)
		} else {
			for _, p := range types.AsParts(e.Content) {
				if p.Type == "text" {
					text.WriteString(p.Text)
				}
			}
		}
		rawTail = append(rawTail, map[string]interface{}{
			"role":    e.Role,
			"chars":   est.MessageChars(*e),
			"preview": textutil.UTF16Slice(text.String(), 120),
		})
	}

	bgs := make([]map[string]interface{}, 0)
	for _, t := range a.BG().Snapshot() {
		bgs = append(bgs, map[string]interface{}{
			"call_id":     t.CallID,
			"tool":        t.ToolName,
			"started_at":  t.StartedAt,
			"settled":     t.Settled,
			"ok":          t.OK,
			"duration_ms": t.DurationMs,
		})
	}

	a.promptMu.Lock()
	fallback := a.PromptFallback
	files := append([]PromptFileInfo(nil), a.PromptFiles...)
	spChars := textutil.UTF16Len(a.SystemPrompt)
	a.promptMu.Unlock()

	writeJSON(w, 200, map[string]interface{}{
		"session":   int(a.SessionNo.Load()),
		"running":   running,
		"heartbeat": heartbeatStatus(cfg.Heartbeat, ap.state.LastRunEnd.Load(), running),
		"system_prompt": map[string]interface{}{
			"fallback": fallback,
			"files":    files,
			"chars":    spChars,
		},
		"context":     ctxmgr.ContextStatsOf(sess, cfg.Context.CharsPerToken, cfg.Context.AttachmentTokens, cfg.Context.SendThinkingBack, cfg.Context.KeepSummaries, cfg.Context.SummaryMaxChars),
		"compress":    compress,
		"doom":        doom,
		"backgrounds": bgs,
		"raw_tail":    rawTail,
	})
}

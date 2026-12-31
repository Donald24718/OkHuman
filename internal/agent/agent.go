package agent

// Agent 主循环：一轮消息内的 LLM 迭代 + 工具执行 + 死循环检测（§8）
// + 前台超时转后台（§7.3）。
//
// 一轮流程：
//   消息 → [LLM → (工具调用 → 执行 → 结果回填 → 再 LLM)*] → 文本回复
//
// 前台超时默认转后台；view_image 超时直接回 tool 错误，不注册后台任务。
// 后台 settle 的通知按队列来源入会话，role 由 QueueKind 统一映射。
//   所有 run（用户消息 / 后台通知 / 定时任务触发 §9）由该 agent 的运行锁
//   串行，避免并发写上下文。
//
// 死循环（§8）：连续 doomWarnAfter 次（默认 3）完全相同（工具名+参数逐字段，
//   稳定序列化比较）→ 注入警告；警告后仍重复 → 强停本轮。例外：system_notice
//   按名字计数、不看参数——模型换 args 复读容器也必须被接住（设计稿 §5）。

import (
	"context"
	"encoding/json"
	"fmt"
	"okhuman/internal/textutil"
	"path/filepath"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/llm"
	"okhuman/internal/persist"
	"okhuman/internal/tools"
	"okhuman/internal/types"
)

// RunOptions 一轮 run 的参数
type RunOptions struct {
	// 落盘根目录：截断工具结果写 <dataDir>/tool-results/<时间戳>.log
	DataDir string
	// 工具结果回填上限（字符）：超出截断 + 全文落文件。默认值不写在这里——出厂在 config.Default()，
	// config/default.json 覆盖它；要看实际生效值用 GET /config（这里写死过一次，成了 5 倍差）
	ResultLimit   int
	DoomWarnAfter int
	// 前台执行超时（毫秒）；view_image 超时直接回错误
	FgTimeoutMS int
	// 轮内搭车（2026-09-14 统一）：工具循环中每次 LLM 调用前调用，取走运行期间
	// 入队的全部消息——用户追加消息与已 settle 后台任务的通知（同一消息队列、
	// 同一 splice 逻辑、取走即消费；纯追加，不加 LLM 调用）
	TakePendingUsers func() []types.QueuedMessage
	// 工具转后台时回调（由 server.runOpt 实现：注册任务 + 挂 settle 回调；
	// settle 时通知自动入消息队列，2026-09-14）
	OnBackgroundStart func(types.BackgroundStartArgs)
	OnEvent           func(types.AgentEvent)
	// 本轮来源：user / bg_notice / heartbeat。user 写成 user 消息；后两类是系统写的
	// 通知，成对写进 system_notice 容器（见 emitSystemNotice），不占 assistant。
	Kind string
}

// TokenTotals 一轮 run 的 token 累计（done 事件 usage 字段）
type TokenTotals struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	CachedTokens     int `json:"cached_tokens"`
}

// PartialContent 中断时 LLM 已生成的增量内容（可能为空 = 中断发生在 LLM 调用前）
type PartialContent struct {
	Thinking string
	Text     string
}

// AgentStoppedError 用户 /stop 中断（2026-08-29）：runUserMessage 顶层捕获后收尾
type AgentStoppedError struct {
	Partial PartialContent
}

func (e *AgentStoppedError) Error() string { return "agent stopped by user" }

// Agent 单实例 agent（运行锁在 server 层持有；同 agent 内 run 串行）
type Agent struct {
	mu            sync.Mutex
	llm           llm.LlmClient
	cm            *ctxmgr.Manager
	lastCalls     []callRec
	warned        bool
	stopRequested atomic.Bool
	callCancel    context.CancelFunc // 当前 LLM 请求的中断（/stop → fetch 断开）
	runCancel     context.CancelFunc // run 级中止（主循环 + 压缩流整体）
}

type callRec struct {
	Name string
	Key  string
}

// New 新建 agent。系统提示词不在这里传：它的唯一读点是 context.Manager 组装请求时
// （compose 只认 Manager 那份），Agent 里再存一份就成了只写不读的副本（小影/小黑 核过
// 的两个同名符号都不是这一份）。
func New(client llm.LlmClient, cm *ctxmgr.Manager) *Agent {
	return &Agent{llm: client, cm: cm}
}

// SetLLM 运行时热更新 LLM 客户端（WebUI 配置页改 llm 段后）
func (a *Agent) SetLLM(client llm.LlmClient) {
	a.mu.Lock()
	a.llm = client
	a.mu.Unlock()
}

// Stop /stop 入口：中断当前 LLM 输出（含 llama.cpp 侧生成）；工具执行完后的下一次 LLM 前强停
func (a *Agent) Stop() {
	a.stopRequested.Store(true)
	a.mu.Lock()
	cancel := a.callCancel
	a.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	// run 级中止（2026-09-01，压缩改流式后）：中断进行中的压缩流（覆盖整轮）。
	a.mu.Lock()
	runCancel := a.runCancel
	a.mu.Unlock()
	if runCancel != nil {
		runCancel()
	}
}

// wireCompressEvents 把压缩过程的增量与结果转成前端事件，返回一次性注销函数。
// 两条入口（手动压缩 / 正常 run 内的自动压缩）接的是同一组事件，此前整块抄了两遍
// （2026-11-13 四方审计 C1）：以后加字段只改一处，不会漏掉另一条路径。
// skippedToolText 排在触发强停那个调用**之后**的 tool_call：它们根本没被执行，
// 不能沿用"重复调用已停止"那句话——那会让模型以为自己也重复了，因果是假的
// （2026-11-13 四方审计）。
func skippedToolText(name string) string {
	// 措辞两条约束（小邻）：不写「完全相同」（§8 对 system_notice 按名字计数，参数可以
	// 不同）；不写「同名」（被跳过的是同批排在其后的调用，名字可以和触发项不同，说「同名」
	// 会把因果讲错）。要说清的只有：没执行，责任在前面那一次。
	return "[本轮已因重复调用而停止，这个调用未执行，没有结果。工具名：" + name + "] 触发本轮停止的是它前面那一个调用。"
}

func (a *Agent) wireCompressEvents(emit func(types.AgentEvent)) func() {
	offDelta := a.cm.AddCompressDeltaListener(func(scope string, d types.Delta) {
		if d.Thinking != "" || d.Text != "" {
			ev := types.AgentEvent{"type": "compress_delta", "scope": scope}
			if d.Thinking != "" {
				ev["thinking"] = d.Thinking
			}
			if d.Text != "" {
				ev["text"] = d.Text
			}
			emit(ev)
		}
	})
	offCompress := a.cm.AddCompressListener(func(e ctxmgr.CompressEvent) {
		ev := types.AgentEvent{
			"type":         "compress",
			"scope":        e.Scope,
			"detail":       e.Detail,
			"before_chars": e.BeforeChars,
			"after_chars":  e.AfterChars,
			"truncated":    e.Truncated, // 正文超 summary_max_chars 被硬截断
			"text":         e.Text,
			// 曾发过 sum_window（keep_summaries）：前端没人读，整条链已删（2026-12-13 第六轮，
			// 小K 的 N4 证明删掉行为不变；那个数字在 detail 文本里本来就有）。
		}
		if e.Thinking != nil {
			ev["thinking"] = *e.Thinking
		}
		emit(ev)
	})
	return func() { offDelta(); offCompress() }
}

// CompressNowWithEvents 手动压缩（WebUI「手动压缩上下文」按钮 / POST /compress，
// 2026-10-18）。与 run 内自动压缩的差别只在"谁触发"：压缩事件走与 run 同一条 emit
// 通道（compress_delta / compress）→ 前端聊天区能看到压缩思考与正文的流式活卡。
// 此前只有 run 注册了压缩监听（run 结束即注销），手动压缩时没人订阅 → 主人点完按钮
// 界面全程无输出，只能等 HTTP 响应（主人 2026-10-18 指出）。
// 压缩流挂新建的 runCtx 并登记 a.runCancel → /stop 能中断它（与 run 内压缩同一条中止
// 路径；中断后 session 不变）。调用方须持 RunLock（server 侧 a.Lock.Run），否则新 run
// 会与压缩并发改会话结构。
func (a *Agent) CompressNowWithEvents(emit func(types.AgentEvent)) (string, bool) {
	if emit == nil {
		emit = func(types.AgentEvent) {}
	}
	runCtx, runCancel := context.WithCancel(context.Background())
	a.mu.Lock()
	a.runCancel = runCancel
	a.mu.Unlock()
	a.cm.SetRunSignal(&runCtx)

	offCompress := a.wireCompressEvents(emit)
	defer func() {
		offCompress()
		a.cm.SetRunSignal(nil)
		a.mu.Lock()
		a.runCancel = nil
		a.mu.Unlock()
		runCancel()
	}()
	return a.cm.CompressNow()
}

// ForceTruncateWithEvents 手动硬截断（WebUI「直接丢弃」/ POST /hard-truncate，2026-12-14）。
// 与 CompressNowWithEvents 的差别只有"没有 LLM 往返"：不需要 runCtx，也就没有 /stop 中断这一说。
// 事件接线复用同一条 wireCompressEvents —— 硬截断那条 history 事件要能在聊天区看见，
// 否则人点了按钮只知道 HTTP 返回、不知道裁掉了什么（2026-10-18 的教训，同一条）。
// 调用方同样须持 RunLock（它会换掉会话结构）。
func (a *Agent) ForceTruncateWithEvents(emit func(types.AgentEvent)) (string, bool) {
	if emit == nil {
		emit = func(types.AgentEvent) {}
	}
	off := a.wireCompressEvents(emit)
	defer off()
	return a.cm.ForceTruncate()
}

// Run 处理一条用户消息（HTTP /enqueue 入口）：跑完整轮工具循环，返回最终文本。
// 调用方必须持有运行锁（同 agent 内串行）。
func (a *Agent) Run(ctx context.Context, userText string, opt RunOptions) (string, error) {
	return a.runUserMessage(ctx, userText, opt)
}

// runUserMessage 通用 run 内核：按来源注入一条消息 → LLM 迭代 → 最终文本
func (a *Agent) runUserMessage(ctx context.Context, userText string, opt RunOptions) (string, error) {
	emit := opt.OnEvent
	if emit == nil {
		emit = func(types.AgentEvent) {}
	}
	kind := opt.Kind
	if kind == "" {
		kind = "user"
	}

	a.mu.Lock()
	a.lastCalls = nil
	a.warned = false
	a.mu.Unlock()
	a.stopRequested.Store(false)
	totals := TokenTotals{}

	// run 级中止（2026-09-01，压缩改流式后 /stop 可中断压缩流）：覆盖整轮（主循环 +
	// 滚动 summary 压缩）。主循环的 llmCall 另有 callCancel（只管单次调用），runCancel
	// 经 cm.SetRunSignal 传给压缩流，两者都挂在 /stop 上。
	runCtx, runCancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.runCancel = runCancel
	a.mu.Unlock()
	a.cm.SetRunSignal(&runCtx)

	offCompress := a.wireCompressEvents(emit)

	defer func() {
		// 正常/中断/出错统一收尾（defer 保证恰好一次）
		emit(types.AgentEvent{"type": "run_end"})
		offCompress()
		a.cm.SetRunSignal(nil)
		a.mu.Lock()
		a.runCancel = nil
		a.mu.Unlock()
		runCancel()
		a.stopRequested.Store(false)
	}()

	// run 生命周期标记（2026-08-31 事件广播用）：前端据 run_start 建流式占位、
	// run_end 定型——刷新/重开页面后从 /events 续接也能正确对齐轮次。
	start := types.AgentEvent{
		"type":          "run_start",
		"kind":          kind,
		"message_chars": textutil.UTF16Len(userText),
	}
	emit(start)

	if types.IsNoticeKind(kind) {
		// 空会话不发起本轮：那对容器会成为会话首条 assistant{tool_calls}，而只有 system
		// 前缀的请求严格后端也会拒（顺带消掉现网 quirk：空会话首条是 assistant 心跳）。
		// 判据是"会话为空"，不是"没有 user 消息"——保留窗按字符划，末段全是工具输出时
		// 窗里可以一条 user 都没有（更早的在 summary 里），那时通知照常写（小邻 ①）。
		if len(a.cm.Session().Messages) == 0 {
			return "", nil
		}
		a.emitSystemNotice(kind, userText, emit)
	} else {
		a.cm.AddMessage(&types.RawEntry{Role: "user", Content: userText})
		// 广播本轮实际消息文本与 role，供事件重放和历史对齐。
		emit(types.AgentEvent{"type": "run_msg", "message": userText, "kind": kind, "role": "user"})
	}

	resp, err := a.llmCall(runCtx, emit, &totals)
	if err != nil {
		return a.finishRunError(err, runCtx, emit, &totals)
	}
	// 收笔路径统一走 runLoop：纯文本回复即收笔（无工具调用 → finishText），
	// 工具调用进工具循环。
	// 有 thinking 但无正文也无工具调用（旧"异常截断"独立分支，2026-10-13 撤）同样
	// 走 finishText：那条响应连同 reasoning_content 一起进历史
	// 正文即可，不必重想；不给次数上限，模型要能一直跑。
	// 注意：必须等 runLoop 完成后再 return（Go 无 JS 的 return-promise 陷阱，
	// defer 顺序天然正确）
	return a.runLoop(runCtx, resp, emit, &totals, opt)
}

// emitSystemNotice 写入一对 system_notice 容器并发出 tool_call/tool_result 事件对：
// 不发消息进会话就不算告诉模型，不发事件对活页就看不见（只能靠重载）。
func (a *Agent) emitSystemNotice(kind, text string, emit func(types.AgentEvent)) string {
	id := a.cm.AppendSystemNotice(kind, text)
	emit(types.AgentEvent{"type": "tool_call", "name": types.SystemNoticeTool, "args": map[string]interface{}{"kind": kind}, "call_id": id})
	emit(types.AgentEvent{"type": "tool_result", "name": types.SystemNoticeTool, "call_id": id, "truncated": false, "total_chars": textutil.UTF16Len(text), "content": text})
	return id
}

// finishRunError runUserMessage 顶层错误收尾：AgentStoppedError → partial 收尾；
// runCtx 已取消（压缩流被 /stop 中断等）→ 空 partial 收尾；其他 → 上抛
func (a *Agent) finishRunError(err error, runCtx context.Context, emit func(types.AgentEvent), totals *TokenTotals) (string, error) {
	if s, ok := err.(*AgentStoppedError); ok {
		return a.finishStopped(s.Partial, emit, totals), nil
	}
	if runCtx.Err() != nil {
		// 压缩流被 /stop 中断（非 AgentStoppedError）→ 按"用户停止"收尾（空 partial），
		// 不当系统错误抛（否则 drain 会广播 error 卡）
		a.finishStopped(PartialContent{}, emit, totals)
		return "", nil
	}
	return "", err
}

// 三类「没完整收到」的 assistant 输出，各自那句说明。共同点：都带"中断/截断"字样——
// 人和下一轮的模型都不能把这半截当成完整回复。
const (
	noteStopped     = "（已中断：用户手动停止）"
	noteInterrupted = "（以上为本轮中断前已生成的部分：调用在此中断，未收到完整回复）"
	noteTruncated   = "（以上未完成：这条输出被 max_tokens 截断，没说完）"
)

// keepPartial 把一次没完整收到的 assistant 输出入账（2026-12-30 六项之 2）。
// /stop、LLM 调用中途报错、finish_reason=length 三条路共用这一份规则——此前前两条
// 各写一套：一个连思考一起入账、另一个不入；注释还写着"与另一处口径一致"，而实现相反。
//
//	note      说明：有正文时追加在正文之后
//	event     对应事件类型（stopped / partial_kept / truncated），前端据此标注这轮没收尾
//	keepEmpty 没有任何已生成内容时是否仍留一条说明。只有用户主动停止留：那一轮在会话里
//	          必须看得见是被人停的；报错/截断时没内容就什么都不写（空 assistant 只污染会话）
//
// 思考与正文是否入账无关，一律带出：它对下一轮的模型有用（/stop 路径一直就是这么做的）。
// 正文已由 delta 逐块推给前端，这里不重发全量。返回入账的正文，上层把它当本轮文本交出去。
func (a *Agent) keepPartial(partial PartialContent, note, event string, keepEmpty bool, emit func(types.AgentEvent)) string {
	body := partial.Text
	switch {
	case body != "":
		body += "\n\n" + note
	case partial.Thinking != "" || keepEmpty:
		body = note
	default:
		return ""
	}
	var rc *string
	if partial.Thinking != "" {
		rc = &partial.Thinking
	}
	a.cm.AddMessage(&types.RawEntry{Role: "assistant", Content: body, ReasoningContent: rc})
	emit(types.AgentEvent{"type": event, "chars": textutil.UTF16Len(partial.Text)})
	return body
}

// finishStopped /stop 中断收尾：半截输出按 keepPartial 的统一规则入账 + stopped 事件 + done。
func (a *Agent) finishStopped(partial PartialContent, emit func(types.AgentEvent), totals *TokenTotals) string {
	body := a.keepPartial(partial, noteStopped, "stopped", true, emit)
	emit(types.AgentEvent{"type": "done", "usage": totals})
	return body
}

// 后台完成通知的固定开头；语义由 QueueKind 判断，不靠文案。
const bgNoticePrefix = "（系统通知：后台任务完成"

// FormatBackgroundNotice 后台完成通知的格式化（settle 入队与轮内搭车共用，
// 2026-09-14：settle 时由 server 回调调用，结果 push 进消息队列）：
// 头部一行状态（工具名 + 成功/失败 + 耗时），正文为完整结果；超 ResultLimit
// 时截断 + 全文落 <dataDir>/tool-results（与工具结果同一机制）。
func (a *Agent) FormatBackgroundNotice(task *types.PendingBackgroundTask, opt RunOptions) string {
	result := task.Result
	durSec := fmt.Sprintf("%.1f", float64(task.DurationMs)/1000)
	status := "已成功"
	if !task.OK {
		status = "已失败"
	}
	status = fmt.Sprintf("%s（耗时 %ss）", status, durSec)
	head := fmt.Sprintf("%s——你此前调用 %s 时前台等待超时，已转入后台继续执行，现%s。结果如下：\n", bgNoticePrefix, task.ToolName, status)
	if textutil.UTF16Len(result) > opt.ResultLimit {
		logPath := a.writeToolLog(opt, result)
		tail := fmt.Sprintf("\n[已截断：完整结果 %d 字符在 %s，用 bash 的 cat / grep / tail 查看。]", textutil.UTF16Len(result), logPath)
		budget := opt.ResultLimit - textutil.UTF16Len(head) - textutil.UTF16Len(tail)
		if budget < 0 {
			budget = 0
		}
		return head + textutil.UTF16Slice(result, budget) + tail
	}
	return head + result
}

// toolLogSeq 工具结果文件名序号（2026-09-14 审计修：旧文件名仅秒精度，同一秒
// 两次截断——后台通知（独立 goroutine）与轮内结果可并发——撞名互相覆盖，
// 前一条消息里的 log 路径会指向后一条的内容）
var toolLogSeq atomic.Uint64

// writeToolLog 被截断的工具结果全文落文件
// （<dataDir>/tool-results/tool-<时间戳>-<序号>.log），返回绝对路径。
// 文件名秒精度 + 单调序号（tool- 前缀，与 session-records 的 ctx- 区分）。
func (a *Agent) writeToolLog(opt RunOptions, full string) string {
	dir := filepath.Join(opt.DataDir, "tool-results")
	ts := time.Now().UTC().Format("2006-01-02_15-04-05")
	path := filepath.Join(dir, fmt.Sprintf("tool-%s-%d.log", ts, toolLogSeq.Add(1)))
	// 原子写（C2）：半截的工具全文 = 事后 cat 读到断的，正是排查时最需要完整的时候
	if err := persist.WritePath(path, full); err != nil {
		// 要把真实错误带出去：这条字符串会进会话与 LLM 上下文，只写"写入失败"等于
		// 让人去猜是权限、磁盘满还是路径问题（2026-11-12 审查）。
		return fmt.Sprintf("[文件写入失败：%v]", err)
	}
	return path
}

// llmCall 一次 LLM 调用（记 token 统计）。流式：delta 实时 emit（WebUI 边生成边显示）；
// /stop 时 cancel → fetch 断开 → llama.cpp 取消生成；本方法把已收的增量包成
// AgentStoppedError 抛出（由 runUserMessage 收尾）。
//
// 2026-10-18：删掉"LLM 4xx 三级回退阶梯"（4xx→降级最近附件→全部附件→硬截断）。
// 理由：触发条件写死 400/413/415，是按 llama.cpp 的行为定的；换后端（现 strata）
// 同一件事可能报 503/500/别的码，阶梯既不触发也拦不住，等于把猜测固化进控制流。
// 现在 LLM 报错就原样抛出、本轮终止。附件出问题的处置改由人显式做：
// WebUI「剥离全部注入附件」按钮（POST /strip-injects，永久回写侧车）+
// 「手动压缩上下文」按钮（POST /compress）。
func (a *Agent) llmCall(ctx context.Context, emit func(types.AgentEvent), totals *TokenTotals) (*types.Response, error) {
	// 上一轮 /stop 挂起后若本轮已重置（stopRequested=false 说明新 run），这里正常走
	if a.stopRequested.Load() {
		// 工具执行完后回到 LLM 调用前用户已 /stop → 直接强停本轮
		return nil, &AgentStoppedError{Partial: PartialContent{}}
	}
	a.mu.Lock()
	client := a.llm
	a.mu.Unlock()
	callCtx, callCancel := context.WithCancel(ctx)
	a.mu.Lock()
	a.callCancel = callCancel
	a.mu.Unlock()

	partial := PartialContent{}
	onDelta := func(d types.Delta) {
		if d.Thinking != "" {
			partial.Thinking += d.Thinking
			emit(types.AgentEvent{"type": "delta", "thinking": d.Thinking})
		}
		if d.Text != "" {
			partial.Text += d.Text
			emit(types.AgentEvent{"type": "delta", "text": d.Text})
		}
	}

	var resp *types.Response
	// 状态层变化检测只在真要发 LLM 请求之前做：没人思考时不做无用功，被唤醒后思考
	// 之前就先拿到新内容。压缩请求走 cm 内部、不经过这里 —— 压缩不制造新内容。
	a.cm.SyncState()
	err := a.streamOnce(callCtx, client, a.cm.Compose(), onDelta, &resp)

	a.mu.Lock()
	a.callCancel = nil
	a.mu.Unlock()

	if err != nil {
		if a.stopRequested.Load() || callCtx.Err() != nil {
			return nil, &AgentStoppedError{Partial: partial}
		}
		// 非停止类错误（空闲超时 / 畸形帧达上限 / 网络断 / 上游 5xx）：
		// 已逐块推给前端的正文不能丢（2026-10-19：delta 推过、会话里却没有 → 刷新后那半截
		// 消失，模型下一轮也不知道自己写过什么，已用测试复现）。收尾规则只有一份，见 keepPartial。
		// 错误照原样上抛，本轮仍终止。
		a.keepPartial(partial, noteInterrupted, "partial_kept", false, emit)
		return nil, err // 不猜、不降级、不重试：原样抛出，本轮终止
	}
	if resp == nil {
		return nil, fmt.Errorf("llmCall: 流式调用无响应（内部异常）")
	}
	totals.PromptTokens += resp.Usage.PromptTokens
	totals.CompletionTokens += resp.Usage.CompletionTokens
	totals.CachedTokens += resp.Usage.CachedTokens
	return resp, nil
}

// streamOnce 一次流式调用（idleMs=0 → 客户端用自己的 StreamIdleMS，来自
// llm.stream_idle_sec；未配置时客户端仍回落 max(llm.timeout_sec,10min)）
func (a *Agent) streamOnce(ctx context.Context, client llm.LlmClient, messages []types.Message, onDelta func(types.Delta), respOut **types.Response) error {
	r, err := client.CompleteStream(ctx, messages, tools.Specs(), onDelta, 0)
	if err == nil {
		*respOut = r
	}
	return err
}

// isMaxTokensCut 上游把这条输出掐在了 max_tokens 上（finish_reason=length）。
// 客户端已经为它记一行日志（llm/client.go），但日志只到运维：会话、本轮、前端都不受
// 影响，半截输出看起来跟模型自己收笔一模一样。
func isMaxTokensCut(resp *types.Response) bool {
	return resp != nil && resp.FinishReason != nil && *resp.FinishReason == "length"
}

// isRawArgs 这条 arguments 是 parseArgs 认不出来的形状（解析不出的整串被塞进 {"_raw":…}）。
// 被 max_tokens 截断时正是这个形状——半截 JSON。只在"这条响应已判定被截断"时用它，
// 所以最坏的边角是把一个真名叫 _raw 的参数也算作截断：代价是让模型重发一次，不是错执行。
func isRawArgs(args map[string]interface{}) bool {
	if len(args) != 1 {
		return false
	}
	_, ok := args["_raw"]
	return ok
}

// truncatedArgsToolText 被截断的 tool_call 回填给模型的话。要它重发，而不是我们猜参数。
const truncatedArgsToolText = "（这个调用未执行：它的 arguments 被 max_tokens 截断，不完整的参数不喂给工具——工具会照猜出来的参数做不可逆的事。请重新调用（说短一点），或基于已有信息直接回答。）"

// finishResp 收笔（无工具调用的响应）：被 max_tokens 掐断的按 keepPartial 入账并带可见
// 说明，其余走 finishText。不重问也不续写——那是另一层兜底（2026-10-17 已撤收笔追问）。
func (a *Agent) finishResp(resp *types.Response, emit func(types.AgentEvent), totals *TokenTotals) (string, error) {
	if isMaxTokensCut(resp) {
		p := PartialContent{Text: resp.Content}
		if resp.ReasoningContent != nil {
			p.Thinking = *resp.ReasoningContent
		}
		body := a.keepPartial(p, noteTruncated, "truncated", false, emit)
		emit(types.AgentEvent{"type": "done", "usage": totals})
		return body, nil
	}
	return a.finishText(resp, emit, totals)
}

// finishText 纯文本收尾：存 assistant 消息 + 发事件。流式下正文/思考已由 delta
// 逐块发出，这里不再重发全量 text/thinking（避免 WebUI 重复渲染）。
func (a *Agent) finishText(resp *types.Response, emit func(types.AgentEvent), totals *TokenTotals) (string, error) {
	a.cm.AddMessage(&types.RawEntry{Role: "assistant", Content: resp.Content, ReasoningContent: resp.ReasoningContent})
	emit(types.AgentEvent{"type": "done", "usage": totals})
	return resp.Content, nil
}

// bgStartedNotice 前台超时转后台时回填给模型的 tool 消息。
//
// 2026-10-16 曾在此嵌停止指令指引，2026-10-17 撤掉：这条通知是 tool 角色消息，
// 系统追问痕迹的清痕逻辑不认它、compose 出口剥标记只作用于 assistant → 标记会
// 永久滞留上下文并进 KV 前缀。2026-10-17 进一步删掉整套收笔追问机制，本通知
// 只陈述"已转后台、完成会自动通知、不必守着"这一事实。
func bgStartedNotice(fgSec int) string {
	return fmt.Sprintf("（系统：此调用前台等待超过 %d 秒未完成，已自动转入后台继续执行。无需等待，可继续其他工作或直接基于已有信息回复；任务完成后系统会自动通知结果——通知到达会自动开启新一轮，你不必守着。）", fgSec)
}

// runLoop 工具循环：从一次 LLM 响应开始，带 tool_calls → 逐个执行工具并回填 →
// 再 LLM；无工具调用 → 收笔（finishResp：被 max_tokens 掐断的那条按半截输出处理，
// 不当完整回复）。工具循环本身不设迭代上限：
// 靠 §8 死循环检测兜底。
//
// 收笔不再需要停止指令（2026-10-17 用户定，删掉 stopLoop 追问机制）：无工具调用
// 即视为本轮结束。此前的"正文必须含停止标记，否则无上限注入提示词重问"已整体移除。
func (a *Agent) runLoop(ctx context.Context, resp *types.Response, emit func(types.AgentEvent), totals *TokenTotals, opt RunOptions) (string, error) {
	for {
		calls := resp.ToolCalls
		if len(calls) == 0 {
			// 无工具调用即收笔（2026-10-17 删掉收笔追问机制后，这是唯一路径）：
			// 不要求正文含停止标记，也不对"只有思考、无正文无工具"做重试或追问
			// ——用户明确不要这两种兜底。代价照此承担：模型若半途只出思考就断，
			// 本轮静默结束，由下一轮的用户消息或后台完成通知重新开启。
			return a.finishResp(resp, emit, totals)
		}
		cutOff := isMaxTokensCut(resp)
		// 先存 assistant 消息（带 tool_calls，原样回传）
		a.cm.AddMessage(&types.RawEntry{Role: "assistant", Content: resp.Content, ReasoningContent: resp.ReasoningContent, ToolCalls: calls})

		// 逐个执行（并行工具调用也按序回填，保持 tool 消息与 tool_calls 一一对应）
		// 死循环（§8）：连续 N 次完全相同 → 注入警告；警告后仍重复 → 强停。
		// system_notice 例外：只按名字计数（下面 key=""）。
		// 警告/强停消息都在本批 tool 结果之后插入，保证 assistant.tool_calls 与 tool 消息严格配对。
		stopped := false
		doomWarnPending := false
		warnName := "" // 触发重复的那条调用的工具名（不是批次末位，见下方警告处）
		for idx, tc := range calls {
			args := parseArgs(tc.Function.Arguments)
			a.mu.Lock()
			key := stableKey(tc.Function.Name, args)
			if tc.Function.Name == types.SystemNoticeTool {
				key = "" // 按名字计数：模型换 args 复读容器也必须被接住
			}
			a.lastCalls = append(a.lastCalls, callRec{Name: tc.Function.Name, Key: key})
			sameRun := a.isSameRunLocked(opt.DoomWarnAfter)
			warned := a.warned
			a.mu.Unlock()

			if warned && sameRun {
				// 警告后仍重复 → 强停：不执行，补合成 tool 结果保持协议完整
				syn := "（此调用已被系统强停：连续同类调用，见随后系统消息）"
				a.cm.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: &tc.ID, Content: syn})
				emit(types.AgentEvent{"type": "tool_result", "name": tc.Function.Name, "call_id": tc.ID, "truncated": false, "total_chars": 0, "content": syn})
				emit(types.AgentEvent{"type": "doom_stop", "detail": fmt.Sprintf("警告后仍连续调用 %s，强停本轮", tc.Function.Name)})
				// 批次里排在其后的调用同样不执行，但**也必须**各有一条 tool 消息：
				// 只补当前这条会留下 assistant.tool_calls 与 tool 消息不配对的残缺轮，
				// 它之后每轮都跟着会话发给模型（2026-11-13 四方审计；旧实现只补一条）。
				// 不给它们发 tool_call/tool_result 事件——前端从没见过这些调用。
				for _, rest := range calls[idx+1:] {
					a.cm.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: &rest.ID,
						Content: skippedToolText(rest.Function.Name)})
				}
				stopped = true
				break
			}
			if sameRun && !warned {
				doomWarnPending = true // 先执行，整批结束后再警告
				warnName = tc.Function.Name
			}

			if cutOff && isRawArgs(args) {
				// 参数是被 max_tokens 切断的半截 JSON：不喂工具（六项之 1）。回填一条"未执行"
				// 的 tool 消息保持 assistant.tool_calls 与 tool 消息配对，模型看到它自己重发；
				// 同批里参数完整的那条照常执行，正文不再另加标记——因果写在那条 tool 消息里。
				// 不发 tool_call/tool_result 事件——前端从没见过这个调用（与 doom 强停跳过的
				// 同批调用同一处理）。模型反复交同一条截断调用，会被上面的死循环检测接住。
				a.cm.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: &tc.ID, Content: truncatedArgsToolText})
				continue
			}
			emit(types.AgentEvent{"type": "tool_call", "name": tc.Function.Name, "args": args, "call_id": tc.ID})
			execDone := make(chan types.ToolOutcome, 1)
			go func() { execDone <- execToolSafe(tc.Function.Name, args) }()
			// 前台赛跑；view_image 超时直接错误，其他工具转后台。
			select {
			case outcome := <-execDone:
				raw := outcome.Text
				totalChars := textutil.UTF16Len(raw)
				truncated := false
				if totalChars > opt.ResultLimit {
					// 截断：全文落 log 文件，正文留前 resultLimit 字符 + 一句 log 路径提示（模型用 bash 抓回）
					logPath := a.writeToolLog(opt, raw)
					truncated = true
					raw = textutil.UTF16Slice(raw, opt.ResultLimit) + fmt.Sprintf("\n[已截断：完整结果 %d 字符在 %s，用 bash 的 cat / grep / tail 查看。]", totalChars, logPath)
				}
				a.cm.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: &tc.ID, Content: toolContent(raw, outcome.InjectRefs)})
				for _, ref := range outcome.InjectRefs {
					tools.SettleInject(ref)
				}
				// content = 截断后 agent 实际回填给模型的内容（超长时 = 前 resultLimit 字符 + log 路径提示）
				emit(types.AgentEvent{"type": "tool_result", "name": tc.Function.Name, "call_id": tc.ID, "truncated": truncated, "total_chars": totalChars, "content": raw, "inject_refs": outcome.InjectRefs})
			case <-time.After(time.Duration(opt.FgTimeoutMS) * time.Millisecond):
				if tc.Function.Name == "view_image" {
					msg := tools.ToolFailPrefix + fmt.Sprintf("看图前台等待超过 %d 秒，已停止等待", opt.FgTimeoutMS/1000)
					a.cm.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: &tc.ID, Content: msg})
					emit(types.AgentEvent{"type": "tool_result", "name": tc.Function.Name, "call_id": tc.ID, "truncated": false, "total_chars": 0, "content": msg})
					go func(done <-chan types.ToolOutcome) {
						outcome := <-done
						for _, ref := range outcome.InjectRefs {
							tools.DiscardInject(ref)
						}
					}(execDone)
					continue
				}
				// 其他工具转后台（不取消）：立即回填通知，模型不必傻等。
				startedAt := time.Now().UnixMilli()
				bgNotice := bgStartedNotice(opt.FgTimeoutMS / 1000)
				a.cm.AddMessage(&types.RawEntry{Role: "tool", ToolCallID: &tc.ID, Content: bgNotice})
				emit(types.AgentEvent{"type": "tool_result", "name": tc.Function.Name, "call_id": tc.ID, "truncated": false, "total_chars": 0, "backgrounded": true, "content": bgNotice})
				emit(types.AgentEvent{"type": "bg_start", "call_id": tc.ID, "tool_name": tc.Function.Name, "timeout_ms": opt.FgTimeoutMS})
				if opt.OnBackgroundStart != nil {
					opt.OnBackgroundStart(types.BackgroundStartArgs{
						CallID:    tc.ID,
						ToolName:  tc.Function.Name,
						Args:      args,
						Promise:   execDone,
						StartedAt: startedAt,
					})
				}
			}
		}

		// 轮内搭车：user 项仍是 user 消息（带【用户追加】前缀）；通知类成对写进容器，
		// 不再发 user_piggyback（G1a：容器对没有单一 role，前端按 tool 帧渲染）。
		if opt.TakePendingUsers != nil {
			for _, m := range opt.TakePendingUsers() {
				if types.IsNoticeKind(m.Kind) {
					a.emitSystemNotice(m.Kind, m.Text, emit)
					continue
				}
				a.cm.AddMessage(&types.RawEntry{Role: "user", Content: "【用户追加】" + m.Text})
				// msg_kind / role 供前端对齐气泡。
				emit(types.AgentEvent{"type": "user_piggyback", "message": m.Text, "msg_kind": m.Kind, "role": "user"})
			}
		}

		a.mu.Lock()
		needWarn := !stopped && doomWarnPending
		if needWarn {
			// 警告要指名**触发重复的那条**（上面记下的 warnName）。旧写法取
			// lastCalls 末位：混合批 [A,A,B] 会说"你连续 N 次调用 B"，而 B 只调过一次
			// （2026-11-13 四方审计 R5）。
			a.warned = true
		}
		sequenceBroken := !a.isSameRunLocked(opt.DoomWarnAfter)
		a.mu.Unlock()
		if needWarn {
			// 文案不写"完全相同的参数"：§8 对 system_notice 按名字计数，参数可以不同（设计稿 §5）
			warn := fmt.Sprintf("（系统警告：你已连续 %d 次调用 %s。请改变策略：换工具、换参数，或基于已有信息直接回答。）", opt.DoomWarnAfter, warnName)
			a.emitSystemNotice(types.NoticeDoomWarn, warn, emit) // doom_warn 事件废弃：tool 帧是唯一渲染面（G1c）
		}
		if sequenceBroken {
			a.mu.Lock()
			a.warned = false
			a.mu.Unlock()
		}

		if stopped {
			stopMsg := "（系统：检测到重复工具调用，已强制停止本轮。请基于已有信息直接回答用户。）"
			a.emitSystemNotice(types.NoticeDoomStop, stopMsg, emit)
			// 强停后再给模型一次机会收尾
			tail, err := a.llmCall(ctx, emit, totals)
			if err != nil {
				return a.finishRunError(err, ctx, emit, totals)
			}
			return a.finishResp(tail, emit, totals)
		}

		// 下一轮 LLM 调用
		next, err := a.llmCall(ctx, emit, totals)
		if err != nil {
			return a.finishRunError(err, ctx, emit, totals)
		}
		resp = next // 下一圈顶部重新判定：有工具调用继续做，无工具调用即收笔
	}
}

// isSameRunLocked §8：最近 doomWarnAfter 次调用是否完全相同（持锁调用；工具名+参数，
// 稳定序列化比较）。system_notice 那类在调用侧把 key 置空，退化成「只比名字」。
func (a *Agent) isSameRunLocked(n int) bool {
	// n < 2 没有"连续相同"可言：0 让下面切出空切片、tail[0] 越界；1 恒等于"任何第二次调用
	// 都算重复"。配置侧两个入口已拦（/config 按 ≥2 拒绝、手改文件在 config.Load 兜回默认），
	// 这道是纵深：RunOptions 由调用方现搭，DeepMerge 那条热更路径本身不夹值。摔在这里不是
	// "那一轮白跑"：本函数持 a.mu 调用，panic 展开到 runUserMessage 的清理 defer 时要再锁同一把
	// mu → 那一轮永不收尾，之后每个 run 都排在同一把锁上（去掉守卫实测如此，recover 走不到）。
	if n < 2 || len(a.lastCalls) < n {
		return false
	}
	tail := a.lastCalls[len(a.lastCalls)-n:]
	first := tail[0].Key
	for _, c := range tail {
		if c.Key != first {
			return false
		}
	}
	return true
}

// ---------- 辅助 ----------

func toolContent(text string, refs []string) types.Content {
	if len(refs) == 0 {
		return text
	}
	parts := []types.ContentPart{types.TextPart(text)}
	for _, ref := range refs {
		parts = append(parts, types.RefPart(ref))
	}
	return parts
}

// execToolSafe 执行元工具并把内部 panic 兜住。
//
// 为什么要兜（2026-10-19）：工具跑在**独立 goroutine** 里，而 drain 层的 panic
// 隔离只覆盖它自己那条调用链——抓不到别的 goroutine 的 panic。Go 里未 recover 的
// panic 在任何 goroutine 都会终止整个进程 → 工具内部一次意外出错 = 整个实例当场暴毙
// （不是本轮失败，是进程死、要重启）。这里兜住，转成工具失败字符串回填给模型，
// 实例继续活着。当前工具路径没有已知可 panic 的分支，这是纯预防的保险。
func execToolSafe(name string, args map[string]interface{}) types.ToolOutcome {
	var refs []string
	out := guardToolPanic(name, func() (string, error) {
		text, r, err := tools.ExecuteToolWithAttaches(name, args)
		refs = r
		return text, err
	})
	out.InjectRefs = refs // 由工具循环并入同一 tool 消息
	return out
}

// guardToolPanic 兜 panic（抽出来便于测试：夹具直接喂一个会摔的 fn），并把
// error / panic 统一转成 ToolOutcome。
//
// 这里是 OK 的**唯一出处**（2026-10-25）：工具层出错 → OK=false 且 Text 带
// ToolFailPrefix；正常返回 → OK=true。前缀只用于给模型看，任何内部判定都不
// 再回头看文本。
func guardToolPanic(name string, fn func() (string, error)) (out types.ToolOutcome) {
	defer func() {
		if r := recover(); r != nil {
			fmt.Printf("[agent] 工具 %s 内部 panic（已隔离，实例未崩）：%v\n%s\n", name, r, debug.Stack())
			out = types.ToolOutcome{
				Text: tools.ToolFailPrefix + fmt.Sprintf("工具内部错误（已隔离，实例未崩）：%v", r),
				OK:   false,
			}
		}
	}()
	r, err := fn()
	if err != nil {
		return types.ToolOutcome{Text: tools.ToolFailPrefix + err.Error(), OK: false}
	}
	return types.ToolOutcome{Text: r, OK: true}
}

// parseArgs arguments JSON 字符串 → 对象；解析失败兜底为原始字符串
func parseArgs(s string) map[string]interface{} {
	var v interface{}
	if err := json.Unmarshal([]byte(s), &v); err == nil {
		if m, ok := v.(map[string]interface{}); ok {
			return m
		}
	}
	return map[string]interface{}{"_raw": s}
}

// stableKey 稳定序列化（Go map JSON 序列化自动键排序）→ 逐字符比较（§8 参数比较口径）
func stableKey(name string, args map[string]interface{}) string {
	b, err := json.Marshal(args)
	if err != nil {
		return name + sJSON(args)
	}
	return name + string(b)
}

func sJSON(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

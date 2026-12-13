package context

// ContextManager：会话状态 + 压缩编排（2026-08-24）
// - 每次 AddMessage 后检查总 token（system+summary+全部消息）：超 context.max_tokens
//   → 保留集 = 最近 keep_recent_chars 字符预算内的原文（至少最新 1 条），
//   保留集外（含旧 summary）交给 LLM 滚动压缩成 1 条 summary
// - 压缩批次原文先写存档文件（data.dir/session-records/）再压缩 → 细节零丢失，
//   压缩后总结文本另存 data.dir/session-summaries/（与存档同名基座、不同文件夹配对，
//   2026-09-25）；新 summary 附两行指针：总结文本文件 + 存档文件
//   （回忆轨迹先看总结，被压掉的细节按需 cat/grep 存档抓回）
// - 失败兜底：空闲超时重试 3 次仍失败 → 硬截断到 hard_trunc_chars；
//   其他错误（含 /stop 中断）→ 不重试、session 不变（下轮消息再试）
// - 硬截断只有一个触发点：上面那条 3 次空闲超时（2026-10-18 删 4xx 回退阶梯后，
//   原先经阶梯调用的 forceHardTruncate 入口已不存在）
//
// 热更新（2026-09-03）：SetCfg/SetLLM/SetSystemPrompt 支持 POST /config 即时生效。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"okhuman/internal/textutil"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"okhuman/internal/llm"
	"okhuman/internal/persist"
	"okhuman/internal/types"
)

// CompressEvent 压缩事件（compress 事件广播与 /status 日志共用形状；
// JSON 字段名与 TS 版一致）
type CompressEvent struct {
	Scope       string
	Detail      string
	BeforeChars int
	AfterChars  int
	Truncated   bool // 正文超 context.summary_max_chars 被硬截断
	Window      int  // 当时生效的 context.keep_summaries
	Text        string
	Thinking    *string
}

// Cfg 压缩参数（POST /config 热更新，对应 config.context）
type Cfg struct {
	MaxTokens        int
	KeepRecentChars  int
	HardTruncChars   int
	StreamIdleMS     int
	CharsPerToken    float64
	AttachmentTokens int // 一个附件按多少 token 计（0=不计）
	// KeepSummaries：上下文里保留几条总结（滑动窗口，超出从头部丢弃，不级联合并）。
	KeepSummaries int
	// SummaryMaxChars：单条总结正文的硬上限（utf16 计数；压缩轮的思考不计入正文）。
	// 超出直接截断，并在注入时提醒模型这条是硬截断的。
	SummaryMaxChars int
	// 状态层（见 state.go）：在册文件个数上限 / 单文件字符上限（utf16 计数，与
	// SummaryMaxChars 同一把尺）。两个都是**报错**口径：满了要调用方显式 remove，
	// 超了不截断。非法值（<1）在 NormalizeCfg 里退回默认，不静默变成"不限制"。
	StateMaxFiles int
	StateMaxChars int
}

// NormalizeCfg 兜底归一：窗口条数或摘要上限取到非法值时退回安全默认。
// 为什么要在这里兜，而不只靠 /config 的校验：config/user.json 直接改文件会绕过
// numChecks，而 keep_summaries=0 会让"窗口"变成不限制、summary_max_chars=0
// 会让 textutil.UTF16Truncate 变成不截断 —— 两个都是静默失效。
func NormalizeCfg(c Cfg) Cfg {
	if c.KeepSummaries < 1 {
		c.KeepSummaries = 5
	}
	if c.SummaryMaxChars < 1000 {
		c.SummaryMaxChars = 30000
	}
	if c.StateMaxFiles < 1 {
		c.StateMaxFiles = 10
	}
	// 只兜退化值（0/负数 = 谁都进不来），不做"看着小就改写"：手改配置文件写 500
	// 是明确意图，按 500 生效；合理的用户区间由 /config 的 numChecks 挡（≥100）。
	if c.StateMaxChars < 1 {
		c.StateMaxChars = 10000
	}
	return c
}

// Manager 会话状态 + 压缩编排
type Manager struct {
	mu       sync.Mutex
	changeMu sync.Mutex // 审计 H2 修（2026-09-14）：串行化"变更全程"
	//（AddMessage 的 append+压缩+落盘、CompressNow）。/inject 与在飞 run
	// 并发 AddMessage 时，旧代码两个压缩并行、各自按压缩前下标切 batch → 陈旧
	// 下标切错位置可能丢错消息；持锁后压缩串行、下标始终有效。
	llm          llm.LlmClient
	cfg          Cfg
	est          Est // cfg 的估算口径快照（SetCfg 时重算）
	systemPrompt string
	session      *types.SessionState
	sessionNo    int
	recordDir    string
	runCtx       *context.Context // 当前 run 的中止信号（压缩流用；/stop 时连压缩一起中止）
	compressL    []listener[func(CompressEvent)]
	deltaL       []listener[func(string, types.Delta)]
	persistL     []listener[func(*types.SessionState)]
	listenSeq    int      // 监听器编号（按 id 注销，不按函数指针）
	selfInfo     SelfInfo // 自我生命感知输入（动态注入 2026-09-20）
	// 状态层的"上下文里已经有什么"台账：路径 → 已注入内容的哈希（或 stateSync* 哨兵）。
	// 只在内存：旧的状态项跨重启本就不在上下文，Restore 里按注册表"进过快照"的哈希接上。
	synced map[string]string
}

// NewManager 新建（空会话）
func NewManager(client llm.LlmClient, cfg Cfg, systemPrompt string, recordDir string) *Manager {
	cfg = NormalizeCfg(cfg)
	return &Manager{
		llm:          client,
		cfg:          cfg,
		est:          NewEst(cfg.CharsPerToken, cfg.AttachmentTokens),
		systemPrompt: systemPrompt,
		session:      &types.SessionState{Messages: []types.RawEntry{}},
		synced:       map[string]string{},
		recordDir:    recordDir,
	}
}

// SetCfg 热更新压缩参数
func (m *Manager) SetCfg(cfg Cfg) {
	cfg = NormalizeCfg(cfg)
	m.mu.Lock()
	m.cfg = cfg
	m.est = NewEst(cfg.CharsPerToken, cfg.AttachmentTokens)
	m.mu.Unlock()
}

// SetLLM 热更新 LLM 客户端
func (m *Manager) SetLLM(client llm.LlmClient) {
	m.mu.Lock()
	m.llm = client
	m.mu.Unlock()
}

// SetSystemPrompt 热更新系统提示词
func (m *Manager) SetSystemPrompt(p string) {
	m.mu.Lock()
	m.systemPrompt = p
	m.mu.Unlock()
}

// snapshotLocked 当前会话的深快照（持锁调用）：Messages 为新切片（元素拷贝），
// Summary 共享指针（TEntry 一经创建不再原地修改）。调用方可长期持有快照并发
// 读取——与 AddMessage 的 append / 压缩的切片重切互不干扰（无共享可变结构）。
func (m *Manager) snapshotLocked() *types.SessionState {
	snap := &types.SessionState{ID: m.session.ID}
	// Summaries 元素值拷贝（条目一经创建不再原地改，切片本身会被窗口重切）
	snap.Summaries = append([]types.SummaryEntry(nil), m.session.Summaries...)
	// 状态层同样要进快照：persist 走的就是这条路径，漏了等于每次落盘都把注册表和
	// 快照丢掉，重启后状态层为空。（StateRef 全是值字段，元素拷贝即可）
	snap.StateRefs = append([]types.StateRef(nil), m.session.StateRefs...)
	snap.StateSnapshot = m.session.StateSnapshot
	snap.Messages = make([]types.RawEntry, len(m.session.Messages))
	copy(snap.Messages, m.session.Messages)
	return snap
}

// Session 当前会话状态（深快照；2026-09-14 审计修：旧实现返回活引用，
// /status /history 等只读端点无锁遍历 Messages 时与 AddMessage 的 append
// 竞态——-race 必报，撕裂的 slice header 极端情况下越界 panic）
func (m *Manager) Session() *types.SessionState {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

// SetSessionNo 会话号（/reset 后由 main 更新；会话记录文件名用）
func (m *Manager) SetSessionNo(n int) {
	m.mu.Lock()
	m.sessionNo = n
	m.mu.Unlock()
}

// Restore 从落盘快照恢复会话状态（启动时）
func (m *Manager) Restore(state *types.SessionState) {
	m.mu.Lock()
	m.session = state
	if state.Messages == nil {
		m.session.Messages = []types.RawEntry{}
	}
	// 台账按注册表接上：ref.Hash 的语义是「上下文里此刻有的是哪一版」，非空就说明这份
	// 全文还在恢复出来的历史里，不必重注。这里**不看有没有快照**——没压缩过的会话（新会话、
	// 轻会话，常态）重启后同样不该把全文再注第二遍（小邻 A1 实测：原实现只在有快照时接，
	// 于是那条主路径不成立）。哈希为空的（读不到/超上限、或从未注入过）照常走注入流程。
	m.synced = map[string]string{}
	for _, r := range state.StateRefs {
		if r.Hash != "" {
			m.synced[r.Path] = r.Hash
		}
	}
	m.mu.Unlock()
}

// SetRunSignal 设置当前 run 的中止信号（压缩流用它；run 结束置 nil）
func (m *Manager) SetRunSignal(ctx *context.Context) {
	m.mu.Lock()
	m.runCtx = ctx
	m.mu.Unlock()
}

// AddCompressListener 订阅压缩事件；返回注销函数
func (m *Manager) AddCompressListener(fn func(CompressEvent)) func() {
	return subscribe(m, &m.compressL, fn)
}

// AddCompressDeltaListener 订阅压缩思考流（compress_delta 事件）；返回注销函数
func (m *Manager) AddCompressDeltaListener(fn func(string, types.Delta)) func() {
	return subscribe(m, &m.deltaL, fn)
}

// AddPersistListener 订阅会话变更（落盘监听）；返回注销函数
func (m *Manager) AddPersistListener(fn func(*types.SessionState)) func() {
	return subscribe(m, &m.persistL, fn)
}

// listener 一条订阅（带编号）。
type listener[T any] struct {
	id int
	fn T
}

// subscribe 追加一条订阅，返回只注销这一条的函数。
// 为什么按 id、不按旧实现的 reflect 函数代码指针比对：那是"函数能比较"的假象。
// 实测（本机 go1.24，2026-11-12）：同一个字面量产生的闭包会被编译器克隆、代码指针**不同**
// （所以本仓库现有注册点没被咬到），但**同一个 func 值注册两次**、以及**同一个方法的两次
// 方法值**（x.H）指针**相同** → 注销其一会把另一条一起删掉。按 id 注销没有这类歧义，
// 也不依赖编译器的克隆行为。
func subscribe[T any](m *Manager, l *[]listener[T], fn T) func() {
	m.mu.Lock()
	m.listenSeq++
	id := m.listenSeq
	*l = append(*l, listener[T]{id: id, fn: fn})
	m.mu.Unlock()
	return func() {
		m.mu.Lock()
		*l = unsubscribeByID(*l, id)
		m.mu.Unlock()
	}
}

func unsubscribeByID[T any](l []listener[T], id int) []listener[T] {
	out := make([]listener[T], 0, len(l))
	for _, e := range l {
		if e.id != id {
			out = append(out, e)
		}
	}
	return out
}

// Compose 组装发给 LLM 的消息（主循环与压缩请求共用 → 前缀逐 token 一致）
func (m *Manager) Compose() []types.Message {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.composeLocked()
}

// composeLocked = 基础组装 + 动态注入（2026-09-20，持锁调用）：系统提示词首
// prepend 自我生命感知块（本实例端口/pid + LLM 端口/pid，每次调用现算 →
// 端口/pid 变化实时更新）。消息本体不再注入任何东西（时间戳功能同日砍掉），
// 会话前缀跨 run 逐 token 稳定 → KV 前缀可复用。
func (m *Manager) composeLocked() []types.Message {
	msgs := ComposeMessages(m.session, m.systemPrompt)
	if sb := m.selfBlockLocked(); sb != "" {
		if sp, ok := msgs[0].Content.(string); ok {
			msgs[0].Content = sb + "\n\n" + sp
		}
	}
	return msgs
}

// AddMessage 追加一条消息（user/assistant/tool）；追加后检查总 token 超阈值
// → 压最旧一批为 summary。压缩内部错误已自行兜底（硬截断/下轮再试），不返回 error。
func (m *Manager) AddMessage(e *types.RawEntry) {
	m.changeMu.Lock()
	defer m.changeMu.Unlock()
	m.mu.Lock()
	m.session.Messages = append(m.session.Messages, *e)
	m.mu.Unlock()

	m.maybeCompress()
	m.emitPersist()
}

// maybeCompress 压缩触发：总 token（含 system + summary）> max_tokens → 压最旧一批。
// 保留集 = 最近 keep_recent_chars 字符预算内的原文（至少保留最新 1 条）；
// 保留集外全在预算内且无 summary → 无可压（return）。
func (m *Manager) maybeCompress() {
	m.mu.Lock()
	if m.estimateTotalLocked() <= m.cfg.MaxTokens {
		m.mu.Unlock()
		return
	}
	n := len(m.session.Messages)
	if n == 0 {
		m.mu.Unlock()
		return // 只有 system → 超阈值不可能（system 固定）
	}
	if n == 1 {
		// 只剩最新一条消息：最新一条永不压。没有原文可压就什么都不做 ——
		// 真超了模型窗口，请求按既有规则原样报错，处置交给人。（2026-11-05：
		// 旧的"再压一遍 summary"杠杆随迭代压缩一起删掉，不用"丢摘要"去替代它。）
		m.mu.Unlock()
		return
	}
	// 字符预算：从最新往前累积 ≤ keep_recent_chars 的最大条数（至少 1）
	batch := m.session.Messages[:n-m.keepWindowLocked()]
	m.mu.Unlock()

	if len(batch) == 0 {
		// 全部消息都在保留预算内 → 没有原文可压，什么都不做。
		// 摘要只在超出 keep_summaries 条数时才丢（见 doCompress），别无第二条丢弃路径。
		return
	}
	m.doCompress(batch)
}

// DumpSessionRecord 把当前会话全文落盘到 session-records/（与压缩存档同一命名口径
// ctx-<会话号>-<时间戳>.txt），返回 (路径, 消息条数)；空会话不落盘返回 ("", 0)。
// 用途：重置会话前保住旧会话原文——重置整体换掉 Manager，除压缩存档外旧会话无处可寻。
// 只读会话不改结构，故与任何路径都安全（持 mu 快照写文件）。
// 返回第三个值 = 写失败原因：那是旧会话原文除压缩存档外**唯一**的全文存档，
// 静默失败 = 事后无处可寻（2026-11-13 小影/小黑复审指出，旧版至少响应里还看得见占位串）。
func (m *Manager) DumpSessionRecord(reason string) (string, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := len(m.session.Messages)
	if n == 0 && len(m.session.Summaries) == 0 {
		return "", 0, nil
	}
	p, err := m.writeSessionRecordLocked(m.recordTsLocked(), reason)
	if err != nil {
		return "", n, err
	}
	return p, n, nil
}

// estimateTotalLocked 估算总 token（持锁调用）
func (m *Manager) estimateTotalLocked() int {
	t := EstimateTokens(m.systemPrompt, m.cfg.CharsPerToken)
	for _, sm := range m.session.Summaries {
		t += EstimateTokens(sm.Content, m.cfg.CharsPerToken)
	}
	for _, e := range m.session.Messages {
		t += EstimateMessageTokens(e, m.est)
	}
	// 状态层快照真在上下文里（由 ComposeMessages 注入），必须计入总量：漏了它，
	// 10×10000 字符的状态层会让 estimate 少算几万 token，该压的时候不压。
	t += EstimateTokens(m.session.StateSnapshot, m.cfg.CharsPerToken)
	return t
}

// doCompress 一次压缩的完整流程（选批 → 转写 → 请求 → 提交）。
// 2026-11-05 语义：一次压缩只覆盖 batch（已有摘要与保留的最近原文不进新摘要，
// 指令里明确划定范围），产出正文按 cfg.SummaryMaxChars 硬截断，然后 append 进
// 摘要窗口；窗口超过 cfg.KeepSummaries 就从头部丢弃（不级联合并）。
// 请求形状与判据见 compress.go：专用 system + 纯文本转写 + 末尾要求；不带工具、
// 思考、附件、已有摘要。判据只有一条 —— 有没有正文。没有就重试，共 3 次；
// 3 次都没有正文 → hardTruncate（2026-12-13 主人定）。
// 代价照实写：这条请求与主循环没有任何共同前缀，所以每次压缩都付全量 prefill；
// 重试之间前缀完全相同，第二、三次基本落在引擎的前缀缓存上（实测 3 秒级）。
// compressOutcome 一次压缩的真实结果。CompressNow 据此决定返回给用户的 ok 与文案：
// 旧实现无条件回 true，模型报错/空输出时用户看到"已提交压缩…新增 1 条总结"，
// 而会话其实一点没变（2026-11-13 四方审计：小影 R2、小黑 #11）。
type compressOutcome struct {
	// transcribed = 被这次总结覆盖的条数（不含状态注入项），与 SummaryEntry.Count 同口径。
	// keepWin 是锁内取到的窗口配置。出锁后拼 detail 若直接读 m.cfg，会与 SetCfg 的写
	// 构成 data race（2026-11-13 第四轮 A1，-race 实抓：SetCfg 写 / CompressNow 读）。
	keepWin     int
	transcribed int
	// 这次压缩落盘的两个文件与写失败的原因。走返回值而不是 Manager 字段：唯一读者是
	// CompressNow（2026-12-13 第六轮），藏在共享状态里要多两把锁，还会读到上次的残留。
	recordPath, summaryPath string
	recordErr, summaryErr   error
	Changed                 bool   // 会话是否真的被改动（含硬截断这种降级）
	Summarized              bool   // 是否由模型生成了总结（硬截断只放占位 stub，不算）
	Note                    string // 失败或降级的原因（可为空）
}

// doCompress 用具名返回值 out：存档路径在函数开头就写好了，后面六个出口都带着它走，
// 不必每个 return 重新拼一遍（也不必把结果藏在 Manager 字段里）。
// maxNoTextAttempts 主人定的口径：连续拿不到正文多少次就放弃 LLM 压缩改硬截断。
// 文案里那个数字也用它，别处不许再写死（2026-12-13 第六轮）。
const maxNoTextAttempts = 3

func (m *Manager) doCompress(batch []types.RawEntry) (out compressOutcome) {
	m.mu.Lock()
	keepWin := m.cfg.KeepSummaries // 锁内取一次；出锁后拼文案若再读 m.cfg 会与 SetCfg 竞态
	out.keepWin = keepWin
	ts := m.recordTsLocked()
	recordPath, recErr := m.writeSessionRecordLocked(ts, "压缩")
	out.recordPath, out.recordErr = recordPath, recErr
	beforeChars := sessionChars(m.session, m.est)
	// 状态层不进压缩输入（2026-11-29 主人定）：压缩轮既不看状态内容、也不因压缩追加
	// 状态项。状态项本身随 batch 一起被删；删完按注册表重建快照（见下面提交处）。
	// 新形状下这是自动的：转写只由 batch 生成，快照根本不在输入里。
	// 小影 2026-11-29 A2：批次里若只剩状态注入项，滤完就没有任何可总结的正文——
	// 那时不该付一次 LLM 往返、更不该提交一条空总结（它照样占 keep_summaries 一格）。
	// 直接裁掉并刷新快照；走"降级"口径（改了会话、没有总结），不谎报成压缩成功。
	if len(withoutStateEntries(batch)) == 0 {
		n := len(batch)
		// 保留窗里若有状态项也一并裁掉：这里同样刷新了快照，留着就是同一文件两份全文
		// （小邻 A3）。
		m.session.Messages = withoutStateEntries(m.session.Messages[n:])
		m.refreshStateSnapshotLocked()
		note := fmt.Sprintf("待压的 %d 条全是状态层注入项，没有正文可总结：已直接丢弃（保留窗里的状态项也一并裁掉，免得与快照重复）并按注册表刷新快照，未生成总结", n)
		m.emitLocked("history", note, "", false, beforeChars, nil)
		m.mu.Unlock()
		m.emitPersist()
		out.Note, out.Changed = note, true
		return out
	}
	// 转写条目取一次并留名：Count 与所有"N 条"文案都用它，不用 len(batch)。状态注入项
	// 确实也被这次移出了会话，但它的内容由快照承载、不在这条总结里 —— 注入头"覆盖 N 条
	// 早期对话"把状态项算进去就是高报（2026-12-13 小鲸 低危 4 / 小黑 低危 7；
	// state_test.go 里对 Count 的断言口径也是"正文那条"）。
	transcriptEntries := withoutStateEntries(batch)
	transcript := Transcript(transcriptEntries)
	transcriptChars := textutil.UTF16Len(transcript)
	sessionNo := m.sessionNo
	streamIdleMS := m.cfg.StreamIdleMS
	maxChars := m.cfg.SummaryMaxChars
	instruction := compressInstruction(maxChars)
	m.mu.Unlock()

	const scope = "history"
	// 三类失败必须分开（2026-12-13 小K 指出我把旧契约合并错了）：
	//   没有正文（空输出 / 空闲超时）= 主人定的"3 次都拿不到正文"→ 硬截断；
	//   被 /stop 取消、连不上引擎 = 模型根本没被问到 → 立刻停，会话与摘要窗都不动。
	//   这两种都不重试（第六轮按主人"别为罕见情况加代码"把"传输重试一次"删了）：自动路径
	//   下一条消息本来就会再来一次，手动路径把原因说清就够。
	const maxNoText = maxNoTextAttempts
	var res *CompressResult
	var noText int
	// 埋点自己写失败也得被说出来，而且要能数出有几轮失败（小鲸 低危 6c：原来前几轮的
	// 错误被下一轮覆盖，只有最后一次进 note）。
	var traceFails int
	var traceLast error
	// 埋点写失败要挂在返回给调用方的那句 note 上。挂在出口一次，不在每个出口各包一层：
	// 少四处噪音，也不会出现"以后新加的出口忘了包"（2026-12-13 第六轮）。
	defer func() {
		if traceFails > 0 {
			out.Note += fmt.Sprintf("；%d 次埋点写入失败（最后一次：%v）", traceFails, traceLast)
		}
	}()
	// attempt 在循环外声明：成功那一轮的轮号要写进埋点（第 1 成就写 1，第 3 成才写 3）。
	attempt := 0
	for attempt = 1; ; attempt++ {
		var callErr error
		res, callErr = CompressOnce(m.runContext(), m.llmLocked(), transcript, CompressOpts{
			Instruction: instruction,
			OnDelta:     func(d types.Delta) { m.emitCompressDelta(scope, d) },
			IdleMS:      streamIdleMS,
		})
		if callErr == nil && res.Text != "" {
			break // 有正文就算成。判据只有这一条（2026-12-13 主人定）：不识别工具调用文本、
			// 不看结构 —— 请求里已经没有任何工具形状可模仿，那种失败没有产生机制。
		}
		why := "模型没有产出正文"
		if callErr != nil {
			why = callErr.Error()
		}
		kind := "no_text"
		if m.runContext().Err() != nil {
			kind = "cancelled"
		} else if callErr != nil && !isIdleTimeout(callErr) {
			kind = "transport"
		}
		if e := m.writeCompressTrace(attempt, kind, sessionNo, len(batch), transcriptChars, res, callErr); e != nil {
			traceFails++
			traceLast = e
		}
		switch kind {
		case "cancelled":
			// /stop、/reset 或上一轮已收：这一轮不该再动任何东西。
			out.Note = "本轮已被停止/取消：压缩中止，会话未改动"
			return out
		case "transport":
			// 不重试：连不上 = 这一轮根本没问到模型。自动路径下一条消息还会再来一次，
			// 手动路径直接把话说明白 —— 为一次抖动加一层重试，读者要多理解一个计数器
			// 和一个上限（2026-12-13 第六轮按主人的"别为罕见情况加代码"删掉）。
			out.Note = "压缩请求连不上（" + why + "）：会话未改动，下一轮再试"
			return out
		default:
			noText++
			if noText >= maxNoText {
				m.mu.Lock()
				changed := m.hardTruncateLocked(recordPath, keepWin)
				m.mu.Unlock()
				note := fmt.Sprintf("连续 %d 次没有正文（最后一次：%s）：已放弃 LLM 压缩，改为硬截断（没有生成总结）", maxNoText, why)
				if !changed {
					// 数字在压缩事件里（那条带会话条数与字符数），这里不重复取快照
					note = fmt.Sprintf("连续 %d 次没有正文，但按 context.hard_trunc_chars 已裁无可裁：会话与摘要窗都未改动", maxNoText)
				}
				if changed {
					// Z-2/Z-3：会话被裁短了，盘上得跟上（SyncState 那条路径是先落盘后压缩，
					// 整个 LLM 往返期间成果都裸着，这里补一次就盖住两条路）。
					m.emitPersist()
					// 降级要能直接数出来：以前只能靠"数第三条 no_text"反推（小和 L-6）。
					// 这一行不是模型尝试：attempt 位填尝试次数，outcome 说明真实动作。
					if terr := m.writeCompressTrace(noText, "hard_truncate", sessionNo, len(batch), transcriptChars, res, nil); terr != nil {
						traceFails++
						traceLast = terr
					}
				}
				out.Changed, out.Summarized, out.Note = changed, false, note
				return out
			}
		}
		m.emit(scope, fmt.Sprintf("压缩第 %d 次未拿到正文（%s，%s）：重试", attempt, kind, why), "", false, beforeChars, nil)
	}
	m.mu.Lock()
	// 到这里不校验 batch 与会话的对应关系：batch 是调用方在 changeMu 下从同一份 Messages
	// 切出来的，而本文件里所有对 Messages 的追加（AddMessage、appendStateItemLocked 的
	// 调用方）都在 changeMu 下，Restore 只在启动时用（那时还没有压缩在飞）。
	// 2026-11-13 四方审计曾在这里加过一道"batch 比会话长就退出"的守卫，那个条件按上面的
	// 不变式永不成立（第六轮按主人"别为罕见情况写代码"删掉；真被破坏时下面那行切片会
	// 直接 panic，比静默改错更容易发现）。
	// 落在保留窗里的状态注入项也删掉：keepWindowLocked 只按字符划窗，不会替我删它，
	// 留着就是同一份文件两份全文（快照已经把最新版带上了）。纯 append 只在压缩前成立，
	// 压缩点是全链路唯一允许改写已存在消息的地方。
	m.session.Messages = withoutStateEntries(m.session.Messages[len(batch):])
	// 压缩后刷新状态层：被删掉的状态增量项换成一份按当前文件重建的全文快照，
	// 注入位置在全部历史之前（见 ComposeMessages）。前缀此刻已断，重写它免费。
	m.refreshStateSnapshotLocked()
	origChars := textutil.UTF16Len(res.Text)
	// 提醒行本身也计入上限：先算出提醒，再按 剩余空间 截正文 ——
	// 保证"注入的这条正文"始终 ≤ summary_max_chars，不靠事后超一点。
	note := ""
	truncated := origChars > maxChars
	if truncated {
		note = fmt.Sprintf("\n（正文已按 %d 字符上限硬截断，截断前 %d 字符）", maxChars, origChars)
	}
	room := maxChars
	if n2 := maxChars - textutil.UTF16Len(note); truncated && n2 > 0 {
		room = n2
	}
	body, _ := textutil.UTF16Truncate(res.Text, room)
	if truncated {
		body = strings.TrimSpace(body) + note
	}
	// 总结正文落盘 session-summaries/（与 records 存档同名基座配对）；写失败不阻断压缩
	var summaryPath string
	// 每轮先复位再尝试：只在出错时赋值的话，任何一次历史写失败会一直挂在
	// CompressNow 的 detail 上（对照 lastRecordErr 每轮必赋值）。2026-11-13 小影指出。
	out.summaryErr = nil
	if recErr == nil {
		var sumErr error
		summaryPath, sumErr = m.writeSummaryFileLocked(ts, body, origChars, truncated, beforeChars, recordPath)
		if sumErr != nil {
			summaryPath = ""
			out.summaryErr = sumErr
		}
	}
	out.summaryPath = summaryPath
	entry := types.SummaryEntry{Content: body, CreatedAt: time.Now().UnixMilli(),
		// Count = 这条总结覆盖的条数 = 进转写的条数，不含被滤掉的状态注入项（它们的内容
		// 由快照承载，不在这条总结里）。TestCompressCountExcludesStateEntries 钉着这个方向。
		Count: len(transcriptEntries), OrigChars: origChars, Truncated: truncated,
		SummaryFile: summaryPath, RecordFile: recordPath}
	dropped := m.appendSummaryLocked(entry, keepWin)
	m.mu.Unlock()

	truncNote := ""
	if truncated {
		truncNote = fmt.Sprintf("（超 %d 上限已硬截断，原 %d 字符）", maxChars, origChars)
	}
	detail := fmt.Sprintf("%d 条最早消息 → 新 1 条总结，正文 %d 字符%s；摘要窗口保留 %d 条",
		len(transcriptEntries), textutil.UTF16Len(body), truncNote, keepWin)
	if summaryPath != "" {
		detail += "，总结文本已落盘"
	}
	for _, d := range dropped {
		// 没有 Count（11-30 版落的盘里没这个键）就不写这段：写"未裁任何消息"对那些真摘要
		// 是假话（2026-12-13 小K 中危 1）。口径与注入头 RenderSummary、前端一致。
		cover := ""
		if d.Count > 0 {
			cover = fmt.Sprintf("覆盖 %d 条、", d.Count)
		}
		detail += fmt.Sprintf("\n丢弃最旧一条（超出窗口）：%s%d 字符，文本 %s，原文 %s",
			cover, d.OrigChars, d.SummaryFile, d.RecordFile)
	}
	if e := m.writeCompressTrace(attempt, "ok", sessionNo, len(batch), transcriptChars, res, nil); e != nil {
		detail += "；埋点写入失败：" + e.Error()
	}
	m.emit(scope, detail, body, truncated, beforeChars, res.Thinking)
	// 会话已被改写（旧原文移出、总结进窗口），必须立刻通知落盘（2026-12-13 小影/小和 Z-2）：
	// emitPersist 原本只在 AddMessage / 状态层路径上有，手动 /compress 之后没有任何写入，
	// 盘上仍是压缩前的会话 —— 这时重启，这次压缩白做（旧会话原样恢复，原文不丢）。
	m.emitPersist()
	out.transcribed, out.Changed, out.Summarized = len(transcriptEntries), true, true
	return out
}

// emitCompressDelta 广播压缩流增量（WebUI "压缩中" 实时显示）
func (m *Manager) emitCompressDelta(scope string, d types.Delta) {
	m.mu.Lock()
	l := m.deltaL
	m.mu.Unlock()
	for _, e := range l {
		e.fn(scope, d)
	}
}

// runContext 当前 run 的中止信号（无活跃 run 时用 Background）
func (m *Manager) runContext() context.Context {
	m.mu.Lock()
	ctx := m.runCtx
	m.mu.Unlock()
	if ctx != nil {
		return *ctx
	}
	return context.Background()
}

func (m *Manager) llmLocked() llm.LlmClient {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.llm
}

// CompressNow 手动压缩（WebUI「手动压缩上下文」按钮）：不等 token 阈值，按
// keep_recent_chars 预算把最旧一批交给 LLM 压成 summary——与 maybeCompress 同
// 一套分批口径与同一条压缩路径，只是触发由人做。返回 (说明, 是否真的压了)。
// keepWindowLocked 从最新往前累积、不超过 keep_recent_chars 的最大条数（至少 1 条）。
// 调用方需持 m.mu。自动压缩与手动 /compress 原本各写一遍同样的循环，两处边界一改
// 就会只改一边（2026-11-12 归并）。
func (m *Manager) keepWindowLocked() int {
	n := len(m.session.Messages)
	if n == 0 {
		return 0
	}
	keep := 1
	acc := messageChars(m.session.Messages[n-1], m.est)
	for i := n - 2; i >= 0; i-- {
		c := messageChars(m.session.Messages[i], m.est)
		if acc+c > m.cfg.KeepRecentChars {
			break
		}
		acc += c
		keep++
	}
	return keep
}

// 持 changeMu 与在飞 run 的 AddMessage 串行；server 侧另有一道"run 进行中拒绝"
// 的闸（避免在 run 中途换掉会话结构）。
func (m *Manager) CompressNow() (string, bool) {
	m.changeMu.Lock()
	defer m.changeMu.Unlock()
	m.mu.Lock()
	n := len(m.session.Messages)
	if n == 0 {
		m.mu.Unlock()
		return "会话为空，没有可压缩的内容", false
	}
	batch := m.session.Messages[:n-m.keepWindowLocked()]
	before := sessionChars(m.session, m.est)
	m.mu.Unlock()
	if len(batch) == 0 {
		return fmt.Sprintf("无可压内容（全部 %d 条都在保留预算内）；要腾出空间只能缩摘要窗口，请用 /reset 或调 context.keep_summaries", n), false
	}
	res := m.doCompress(batch)
	if !res.Changed {
		return "压缩未完成：" + res.Note + "（会话未改变，没有新增总结）", false
	}
	// 落盘位置（或写失败的原因）拼一次，两条路径共用 —— 原来同样的三分支写了两遍。
	archive := ""
	if res.recordPath != "" {
		archive = "\n全文存档：" + res.recordPath
	} else if res.recordErr != nil {
		archive = "\n全文存档写入失败：" + res.recordErr.Error()
	}
	if !res.Summarized {
		// 降级路径（硬截断）：改了会话但没有总结，不能按"已压缩"说话
		return res.Note + archive, true
	}
	files := archive
	if res.summaryPath != "" {
		files += "\n总结文本：" + res.summaryPath
	} else if res.summaryErr != nil {
		files += "\n总结文本写入失败：" + res.summaryErr.Error()
	}
	return fmt.Sprintf("已提交压缩：%d 条最旧消息 → 新增 1 条总结（压缩前 %d 字符，窗口保留 %d 条）%s",
		res.transcribed, before, res.keepWin, files), true
}

// isIdleTimeout 这条错误是不是"模型在窗口里没出声"（llm 自己的哨兵）。只有这一类连同
// 空输出算"没有正文"；连不上、被取消都不算 —— 那是没问到，不是没答。
func isIdleTimeout(err error) bool {
	var idle *llm.IdleTimeoutError
	return errors.As(err, &idle)
}

// hardTruncateLocked 硬截断（持锁）：压缩 3 次重试都没有正文（空输出 / 空闲超时）→
// 放弃 LLM 压缩，直接保留最近 hard_trunc_chars 字符预算内的原文，其余丢弃
// （完整内容已在 session-records/ 落盘，数据不丢）。summary 置为记录文件路径引用。
// 返回值 = 有没有真的改动会话。裁不动（hard_trunc_chars 比整个会话还宽）时返回 false：
// 那种情况以前也会追加一条占位摘要，等于把 keep_summaries 的格子换成一条"啥也没裁"的
// 条目，把真摘要挤出去（2026-12-13 小K 的 D2）。
// appendSummaryLocked 追加一条摘要并按窗口丢弃最旧的。两条压缩路径都走这里：窗口策略
// 只该有一处（原来硬截断里另写了一份，还带一个永不失败的 k>0 —— normalize 保证
// KeepSummaries ≥ 1）。返回被挤掉的条目，调用方要在事件里说清丢了什么（2026-12-13 第六轮）。
func (m *Manager) appendSummaryLocked(entry types.SummaryEntry, keepWin int) []types.SummaryEntry {
	m.session.Summaries = append(m.session.Summaries, entry)
	if len(m.session.Summaries) <= keepWin {
		return nil
	}
	k := len(m.session.Summaries) - keepWin
	dropped := m.session.Summaries[:k]
	m.session.Summaries = m.session.Summaries[k:]
	return dropped
}

func (m *Manager) hardTruncateLocked(recordPath string, keepWin int) bool {
	before := sessionChars(m.session, m.est)
	n := len(m.session.Messages)
	keep := 1
	acc := 0
	if n > 0 {
		acc = messageChars(m.session.Messages[n-1], m.est)
	}
	for i := n - 2; i >= 0; i-- {
		c := messageChars(m.session.Messages[i], m.est)
		if acc+c > m.cfg.HardTruncChars {
			break
		}
		acc += c
		keep++
	}
	if n-keep <= 0 {
		m.emitLocked("history", fmt.Sprintf("压缩无正文可退，但按 context.hard_trunc_chars=%d 已裁无可裁（会话 %d 条 / %d 字符）：会话与摘要窗都未改动",
			m.cfg.HardTruncChars, n, sessionChars(m.session, m.est)), "", false, before, nil)
		return false
	}
	m.session.Messages = m.session.Messages[n-keep:]
	ref := "[上下文压缩失败已硬截断。完整会话原文已存档：" + recordPath + " —— 需要被裁掉的细节时用 bash cat/grep 抓回]"
	if recordPath == "" {
		// 连存档都没写成功（磁盘满/只读）：这里不能说"已存档"，否则下一个模型会去读一个
		// 不存在的路径（2026-12-13 小K 低危 3）。人那侧有 CompressNow 的"全文存档写入失败"。
		ref = "[上下文压缩失败已硬截断。原文存档也没写成功：被裁掉的原文在盘上没有]"
	}
	// 兜底不产生正文（没有 LLM 总结），只留一条带存档指针的条目；它同样受窗口约束。
	dropped := m.appendSummaryLocked(types.SummaryEntry{
		// Count 不填：同一个字段两处口径不同必然漂移（那条填的是进转写的条数）。占位条目
		// 的覆盖范围由上面的存档路径说，不需要一个还把状态注入项算进去的数字
		// （2026-12-13 小K 低危 2）。Count=0 时各处一律不写"覆盖 N 条"。
		Content: ref, CreatedAt: time.Now().UnixMilli(),
		Truncated: false, RecordFile: recordPath}, keepWin)
	sumLost := ""
	if len(dropped) > 0 {
		sumLost = fmt.Sprintf("，并挤出 %d 条最旧摘要（窗口只留 %d 条）", len(dropped), keepWin)
	}
	m.session.Messages = withoutStateEntries(m.session.Messages) // 同上：留下的状态项会与快照重复
	m.refreshStateSnapshotLocked()                               // 硬截断同样裁掉了状态项：按注册表补回快照
	m.emitLocked("history", fmt.Sprintf("连续 %d 次无正文 → 硬截断保留最近 %d 字符（丢弃 %d 条，完整记录 %s）%s", maxNoTextAttempts, acc, n-keep, recordPath, sumLost), ref, false, before, nil)
	return true
}

// recordTsLocked 当前 UTC 毫秒精度时间戳（总结/存档文件名同名基座配对用，持锁调用）
func (m *Manager) recordTsLocked() string {
	return time.Now().UTC().Format("2006-01-02_15-04-05-000") + "Z"
}

// writeSummaryFileLocked 压缩后总结文本落盘（2026-09-25）：
// recordDir/session-summaries/<同名基座>.summary.txt（持锁调用）。与 session-records/
// 存档不同文件夹、同名基座成对：总结供快速回忆任务轨迹（时间线/关键实体/完成状态），
// 存档供按需抓回被压掉的细节。文件头带会话号/生成时间/触发原因，已有的每条历史总结另起一段。
func (m *Manager) writeSummaryFileLocked(ts, text string, origChars int, truncated bool, beforeChars int, recordPath string) (string, error) {
	iso := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	truncNote := "否"
	if truncated {
		truncNote = fmt.Sprintf("是（原 %d 字符 → 保留 %d 字符，上限 %d）", origChars, textutil.UTF16Len(text), m.cfg.SummaryMaxChars)
	}
	lines := []string{
		fmt.Sprintf("# 压缩后总结 会话号=%d 生成=%s 硬截断=%s", m.sessionNo, iso, truncNote),
		fmt.Sprintf("压缩前会话字符数=%d 本条正文字符数=%d（单实例：agent 由落盘目录 okhuman-<port>/ 标识）", beforeChars, textutil.UTF16Len(text)),
		"配对完整存档：" + recordPath,
		"",
		text,
	}
	dir := filepath.Join(m.recordDir, "session-summaries")
	path := filepath.Join(dir, fmt.Sprintf("ctx-%d-%s.summary.txt", m.sessionNo, ts))
	if err := persist.WritePath(path, strings.Join(lines, "\n")); err != nil {
		return "", err
	}
	return path, nil
}

// writeCompressTrace 压缩埋点：每次尝试一行 JSONL，落 recordDir/compress-trace.jsonl
// （2026-12-13 随新压缩轮装回）。新实现只有一条判据（有没有正文），于是质量与花费
// 只能从这里看：每一轮各记一行（含 prompt/cached/completion 与 thinking_off），
// 不然"要不要加兜底""重试到底贵不贵"这种判断又只能靠嘴。
// 失败不改变压缩结果，只把错误带回给调用方写进 detail。
func (m *Manager) writeCompressTrace(attempt int, outcome string, sessionNo, batchMsgs, batchChars int, res *CompressResult, callErr error) error {
	rec := map[string]interface{}{
		"at": time.Now().UnixMilli(), "session": sessionNo, "attempt": attempt,
		"outcome": outcome, "batch_msgs": batchMsgs, "transcript_chars": batchChars,
	}
	if res != nil {
		rec["text_chars"] = textutil.UTF16Len(res.Text)
		rec["thinking_off"] = res.ThinkingOff
		rec["prompt_tokens"] = res.Usage.PromptTokens
		rec["cached_tokens"] = res.Usage.CachedTokens
		rec["completion_tokens"] = res.Usage.CompletionTokens
	}
	if callErr != nil {
		rec["err"] = callErr.Error()
	}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(m.recordDir, "compress-trace.jsonl"),
		os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		return err
	}
	defer f.Close()
	if _, err := f.Write(append(b, '\n')); err != nil {
		return err
	}
	return nil
}

// writeSessionRecordLocked 生成会话完整记录（recordDir/session-records/
// ctx-<会话号>-<时间戳>.txt，持锁调用）。内容 = 落盘时刻的完整会话
// （system 提示词 + summary + 全部消息原文）。
// reason 只进文件头标明触发场景："压缩"（自动/手动压缩前，防细节丢失）与
// "重置会话"（2026-10-18：重置会整体换掉 Manager，旧会话原文除压缩存档外无处可寻
// → 重置前无条件先存一份全文，主人要的就是这个）。
// 人类可读的纯文本；结构固定：压缩后总结置顶 → system 提示词 → 消息按时间序。
// 文件名毫秒精度（2026-12-13 去掉 seq 后缀：两次存档相隔几秒，毫秒戳本身不会撞）。ts 由调用方生成（doCompress 把同一 ts
// 传给本函数与 writeSummaryFileLocked → 存档/总结同名基座配对）。
func (m *Manager) writeSessionRecordLocked(ts, reason string) (string, error) {
	iso := time.Now().UTC().Format("2006-01-02T15:04:05.000Z")
	var lines []string
	lines = append(lines, fmt.Sprintf("# 会话完整记录 会话号=%d 生成=%s 触发=%s（单实例：agent 由落盘目录 okhuman-<port>/ 标识）", m.sessionNo, iso, reason))
	for i, sm := range m.session.Summaries {
		// Count 为 0 就没有这个信息（11-30 版落的盘没这个键；硬截断的占位也不填）。
		// 与注入头/前端同一口径：缺就不写这段，别写"未裁任何消息"这种对真摘要的假话
		// （2026-12-13 小K 中危 1；原先这句是照小和 L-4 写的，方向对、措辞是断言式的）。
		cover := ""
		if sm.Count > 0 {
			cover = fmt.Sprintf("覆盖 %d 条，", sm.Count)
		}
		lines = append(lines, "", fmt.Sprintf("## 历史总结 %d/%d（%s生成于 %s，硬截断=%v）",
			i+1, len(m.session.Summaries), cover,
			time.UnixMilli(sm.CreatedAt).UTC().Format("2006-01-02 15:04 UTC"), sm.Truncated), "", sm.Content, "")
	}
	lines = append(lines, "## 系统提示词", "", m.systemPrompt, "")
	lines = append(lines, "## 消息（按时间序，落盘时刻的完整会话）")
	for _, e := range m.session.Messages {
		role := e.Role
		if e.Role == "tool" {
			role = "工具结果(" + e.ToolCallIDOrUnknown() + ")"
		}
		lines = append(lines, "", "### ["+role+"]")
		if e.ReasoningContent != nil {
			lines = append(lines, "（思考）", *e.ReasoningContent)
		}
		if s, ok := e.Content.(string); ok {
			lines = append(lines, s)
		} else if parts := types.AsParts(e.Content); parts != nil {
			nImg := 0
			refs := []string{}
			texts := []string{}
			for _, p := range parts {
				switch p.Type {
				case "image_url":
					nImg++
				case "inject_ref":
					refs = append(refs, p.Ref)
				case "text":
					texts = append(texts, p.Text)
				}
			}
			line := fmt.Sprintf("（附件 %s%s）", joinNonEmpty(refs), imgSuffix(nImg))
			if len(texts) > 0 {
				line += "\n" + strings.Join(texts, "\n")
			}
			lines = append(lines, line)
		}
		for _, tc := range e.ToolCalls {
			lines = append(lines, "（调用 "+tc.Function.Name+"）", tc.Function.Arguments)
		}
	}
	dir := filepath.Join(m.recordDir, "session-records")
	path := filepath.Join(dir, fmt.Sprintf("ctx-%d-%s.txt", m.sessionNo, ts))
	if err := persist.WritePath(path, strings.Join(lines, "\n")); err != nil {
		return "", err
	}
	return path, nil
}

func joinNonEmpty(refs []string) string {
	if len(refs) == 0 {
		return "×0"
	}
	return strings.Join(refs, ",")
}

func imgSuffix(nImg int) string {
	if nImg > 0 {
		return fmt.Sprintf("，图片 ×%d", nImg)
	}
	return ""
}

// emit 广播压缩事件。AfterChars 是**压缩后会话的字符总数**（持锁现算），不是总结正文
// 长度 —— 两处读者（WebUI 徽章、/status 卡片）显示的都是"before → after"，用正文长度
// 就会画出"500KB → 100B"这种像上下文被清空的东西（2026-12-13 小黑 低危 6）。
// 没改动会话的路径（重试/取消）before==after，这才是实话。thinking 可空。
// emit 广播压缩事件（非持锁路径调用）
func (m *Manager) emit(scope, detail, text string, truncated bool, beforeChars int, thinking *string) {
	m.mu.Lock()
	m.emitLocked(scope, detail, text, truncated, beforeChars, thinking)
	m.mu.Unlock()
}

// emitLocked 广播压缩事件（持锁路径调用——sync.Mutex 非重入，持锁时禁用 emit）
func (m *Manager) emitLocked(scope, detail, text string, truncated bool, beforeChars int, thinking *string) {
	e := CompressEvent{
		Scope:       scope,
		Detail:      detail,
		BeforeChars: beforeChars,
		AfterChars:  sessionChars(m.session, m.est),
		Truncated:   truncated,
		Window:      m.cfg.KeepSummaries,
		Text:        text,
		Thinking:    thinking,
	}
	l := m.compressL
	for _, sub := range l {
		sub.fn(e)
	}
}

// emitPersist 广播会话变更（落盘）。传深快照（2026-09-14 审计修：旧实现传
// 活指针，落盘监听器 json.Marshal 时与并发 AddMessage 的 append 竞态）
func (m *Manager) emitPersist() {
	m.mu.Lock()
	l := m.persistL
	state := m.snapshotLocked()
	m.mu.Unlock()
	for _, e := range l {
		e.fn(state)
	}
}

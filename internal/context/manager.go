package context

// ContextManager：会话状态 + 压缩编排（2026-08-24）
// - 每次 AddMessage 后检查总 token（system+summary+全部消息）：超 context.max_tokens
//   → 保留集 = 最近 keep_recent_chars 字符预算内的原文（至少最新 1 条），
//   保留集外（含旧 summary）交给 LLM 滚动压缩成 1 条 summary
// - 压缩批次原文先写 data.dir/session-records，总结另存 data.dir/session-summaries，两条指针（总结文本 + 完整存档）同名基座配对，按需 cat/grep 抓回细节。
// - 失败分类：拿不到可提交的产物（没有正文，或这一轮输出的是工具调用；累计 5 次，中途不清零）
//   → 硬截断到 hard_trunc_chars；/stop 与传输错误立即停止，空闲超时计入 no_text。
// - 硬截断有两个触发点：累计 5 次废产物或显式「直接丢弃」（2026-12-14 主人定）；不产生总结，保留预算按“还容得下多少”定，不按“尽量少留”定（默认 150000 字符）。
//
// 热更新（2026-09-03）：SetCfg/SetLLM/SetSystemPrompt 支持 POST /config 即时生效。

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"okhuman/internal/textutil"
	"okhuman/internal/tools"
	"os"
	"path/filepath"
	"strconv"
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
	Text        string
	Thinking    *string
}

// Cfg 压缩参数（POST /config 热更新，对应 config.context）
type Cfg struct {
	MaxTokens       int
	KeepRecentChars int // 正常压缩：从最新往回保留这么多字符的原文
	// HardTruncChars：硬截断（没有正文可退时）的保留预算，单位字符，从最新往收到这个数就停。
	// 默认值在 internal/config 的 Default() 里（150000）。这条路上没有总结来替代被丢的上下文，别往小里改。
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
	// SendThinkingBack：思考回传。定义与默认值只在 config.ContextCfg 那一处，这里只承接。
	SendThinkingBack bool
}

// NormalizeCfg 兜底归一：窗口条数或摘要上限取到非法值时退回安全默认。
// 为什么要在这里兜，而不只靠 /config 的校验：config/user.json 直接改文件会绕过
// numChecks，而 keep_summaries=0 会让"窗口"变成不限制、summary_max_chars=0
// 会让 textutil.UTF16Truncate 变成不截断 —— 两个都是静默失效。
func NormalizeCfg(c Cfg) Cfg {
	if c.KeepSummaries < 1 {
		c.KeepSummaries = 5
	}
	// 只兜退化值，和下面 state_max_chars 同一条判据（小邻 F9：这两个相邻字段原本一个
	// "看着小就改写"、一个"按用户值生效"，同一个问题两个答案）。合理但偏小的值是手改
	// 文件的人明确的意图，不改写；越界值由 /config 的 numChecks 拒绝，那条闸的判据
	// 不在这里重复一遍。
	if c.SummaryMaxChars < 1 {
		c.SummaryMaxChars = 30000
	}
	if c.StateMaxFiles < 1 {
		c.StateMaxFiles = DefaultStateMaxFiles
	}
	// 只兜退化值（0/负数 = 谁都进不来），不做"看着小就改写"：手改配置文件写 500
	// 是明确意图，按 500 生效；合理的用户区间由 /config 的 numChecks 挡（≥100）。
	if c.StateMaxChars < 1 {
		c.StateMaxChars = DefaultStateMaxChars
	}
	return c
}

// Manager 会话状态 + 压缩编排
type Manager struct {
	mu       sync.Mutex
	changeMu sync.Mutex // 审计 H2 修（2026-09-14）：串行化"变更全程"
	//（AddMessage 的 append+压缩+落盘、CompressNow）。/inject（该端点已删）与在飞 run 并发 AddMessage 时，旧代码两个压缩并行、
	// 各自按压缩前下标切 batch → 陈旧下标切错位置可能丢错消息；持锁后压缩串行、下标始终有效。
	llm llm.LlmClient
	cfg Cfg
	est Est
	// payloadGapTokens 真实载荷与结构化估算的差（token），每次发主循环请求时由 notePayloadGapLocked 更新；只在持 m.mu 时读写。
	payloadGapTokens int // cfg 的估算口径快照（SetCfg 时重算）
	systemPrompt     string
	session          *types.SessionState
	sessionNo        int
	recordDir        string
	runCtx           *context.Context // 当前 run 的中止信号（压缩流用；/stop 时连压缩一起中止）
	compressL        []listener[func(CompressEvent)]
	deltaL           []listener[func(string, types.Delta)]
	persistL         []listener[func(*types.SessionState)]
	listenSeq        int      // 监听器编号（按 id 注销，不按函数指针）
	selfInfo         SelfInfo // 自我生命感知输入（动态注入 2026-09-20）
	// 状态层的"上下文里已经有什么"台账：路径 → 已注入内容的哈希（或 stateSync* 哨兵）。
	// 只在内存：旧的状态项跨重启本就不在上下文，Restore 里按注册表"进过快照"的哈希接上。
	synced map[string]string
	// everInjected 是**单调**事实：这份文件有没有真的把正文注入过上下文。synced 每个路径只留
	// 最后一条（它管去重与前缀），拿它当"注入过吗"的判据会在「先注入过 → 后来超限/读不到 →
	// 取消」这条序列上读成"从来没注入过"——那是假话（小邻 第二次复核实测到，我上一版的测试
	// 还把那句错话钉成了契约）。
	everInjected map[string]bool
	// system_notice 容器的 call id 计数器（sys-<n>）。Restore 时扫会话取 max+1
	//（与 InjectSeq 同一判例：落进 session.json 的 id 从 0 起会撞号）。/reset 新建
	// Manager、从 0 起——那是空会话，不会与旧会话的 id 相遇（小邻 ②）。
	sysSeq int
}

// NewManager 新建（空会话）
func NewManager(client llm.LlmClient, cfg Cfg, systemPrompt string, recordDir string) *Manager {
	cfg = NormalizeCfg(cfg)
	return &Manager{
		llm:          client,
		cfg:          cfg,
		est:          NewEst(cfg.CharsPerToken, cfg.AttachmentTokens, cfg.SendThinkingBack),
		systemPrompt: systemPrompt,
		session:      &types.SessionState{Messages: []types.RawEntry{}},
		synced:       map[string]string{},
		everInjected: map[string]bool{},
		recordDir:    recordDir,
	}
}

// SetCfg 热更新压缩参数
func (m *Manager) SetCfg(cfg Cfg) {
	cfg = NormalizeCfg(cfg)
	m.mu.Lock()
	m.cfg = cfg
	m.est = NewEst(cfg.CharsPerToken, cfg.AttachmentTokens, cfg.SendThinkingBack)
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
	// 与 Compose / doCompress 同形状：生命块在取 m.mu 之前算好（F4）。
	sb := selfBlock(m.selfInfoSnapshot())
	m.mu.Lock()
	m.session = state
	if state.Messages == nil {
		m.session.Messages = []types.RawEntry{}
	}
	// 台账按注册表接上：ref.Hash 的语义是「上下文里此刻有的是哪一版」，非空就说明这份
	// 全文还在恢复出来的历史里，不必重注。这里**不看有没有快照**——没压缩过的会话（新会话、
	// 轻会话，常态）重启后同样不该把全文再注第二遍（小邻 A1 实测：原实现只在有快照时接，
	// 于是那条主路径不成立）。哈希为空的（读不到/超上限、或从未注入过）照常走注入流程。
	m.sysSeq = maxSysNotice(state.Messages)
	m.synced = map[string]string{}
	m.everInjected = map[string]bool{} // 由下面扫历史重建（单调事实不能靠内存留在跨进程之间）
	for _, r := range state.StateRefs {
		if r.Hash != "" {
			m.synced[r.Path] = r.Hash
		}
	}
	// 欠着的「已取消注入」也要接回来（小邻 N1）：那句作废声明原本只由内存台账与注册表的
	// 差集产生，而台账是按注册表现状重建的——于是「取消之后还没跑过任何一轮就重启」这条
	// 路径上，历史里留着旧全文，模型却永远不会看到一句作废。作废意图不必另存字段：
	// 历史本身就是「曾经注入过什么」的持久记录，扫一遍就能把它认出来。
	// 播种判据是 everInjected（真注入过正文），不是"历史最后一条是什么"——后者在
	// 「注入过 → 后来长大到超限/读不到 → 取消」这条序列上会把该说的作废漏掉（小邻 第二次复核）。
	// lastState 只留一个用途：那句作废已经说过的不再重复——每次重启再说一遍就是噪音。
	lastState := map[string]string{}
	for _, e := range state.Messages {
		if !isStateEntry(e) {
			continue
		}
		what, path := stateEntryHead(types.AsString(e.Content))
		if path == "" {
			continue
		}
		lastState[path] = what
		if what == "正文" {
			m.everInjected[path] = true // 判据是"注入过"，不是"历史最后一条是正文"
		}
	}
	for path := range m.everInjected {
		if lastState[path] == "已取消注入" { // 那句作废已经说过一次了，别再每重启说一遍
			continue
		}
		if _, ok := m.synced[path]; ok {
			continue // 仍在注册表上（已按哈希接上）
		}
		registered := false
		for _, r := range state.StateRefs {
			if r.Path == path {
				registered = true
				break
			}
		}
		if registered {
			continue
		}
		m.synced[path] = stateSyncPendingVoid
	}
	// 载荷缺口也要在恢复时量一次（小邻 复核）：否则重启后到第一次 Compose 之前
	// maybeCompress 看到的是 gap=0 —— 工具声明那一段（本机实测 ~3k token）这段时间不算数，
	// 贴近上限的会话会晚一轮才压，可能就是"该压的那轮没压 → 请求超后端窗口"。
	m.notePayloadGapLocked(m.composeLocked(sb))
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

// Compose 组装主循环请求；压缩请求复用 composeLocked 的同一份前缀，
// 只在末尾追加压缩指令，因此两次请求可共享 KV 前缀。
func (m *Manager) Compose() []types.Message {
	sb := selfBlock(m.selfInfoSnapshot()) // 扫 /proc 在锁外（F4）
	m.mu.Lock()
	defer m.mu.Unlock()
	msgs := m.composeLocked(sb)
	m.notePayloadGapLocked(msgs)
	return msgs
}

// notePayloadGapLocked 在真要发请求的地方量一次「结构化估算够不着的那部分」：
// 工具声明、prepend 在系统提示词前的 [生命] 动态块、摘要表头与两条文件指针、
// notice/状态容器、紧跟 system 的形状占位——这些每轮都在载荷里，estimateTotalLocked
// 却只按 system+摘要+消息+快照累加，于是压缩总比真实载荷晚触发（小邻 F3：我原本只按
// 工具声明一项估，他指出漏的不止那一项）。所以补一个**测出来的差值**而不是逐项列清单：
// 以后新增任何结构性片段都不必回头改估算，缺口自己会变大。
// 只测主循环请求：压缩请求不带工具声明，混进来会把缺口算大。
func (m *Manager) notePayloadGapLocked(msgs []types.Message) {
	payload := 0
	for _, msg := range msgs {
		payload += EstimateMessageTokens(types.RawEntry{Role: msg.Role, Content: msg.Content,
			ToolCalls: msg.ToolCalls, ToolCallID: msg.ToolCallID, ReasoningContent: msg.ReasoningContent}, m.est)
	}
	// 每轮由 agent 附在请求里（agent.streamOnce）。按 types.ToolSpec 的序列化长度算，比
	// 线上形状多一段 "required":null（llm.wrapTools 已改成整键省略）——多算的方向是保守的
	// （压缩只会提早不会推迟），不为这个差再引一份 wire 形状。
	if b, err := json.Marshal(tools.Specs()); err == nil {
		payload += EstimateTokens(string(b), m.cfg.CharsPerToken)
	}
	gap := payload - m.estimateTotalLocked()
	if gap < 0 {
		gap = 0 // 估算本来就比载荷大（例如上一轮之后消息被压掉了）：不拿负数去抵消
	}
	m.payloadGapTokens = gap
}

// composeLocked = 基础组装 + 动态注入（2026-09-20，持锁调用）：系统提示词首
// prepend 自我生命感知块（本实例端口/pid + LLM 端口/pid，每次调用现算 →
// 端口/pid 变化实时更新）。消息本体不再注入任何东西（时间戳功能同日砍掉），
// 会话前缀跨 run 逐 token 稳定 → KV 前缀可复用。
// composeLocked 的 selfBlock 由调用方在**锁外**算好传进来（见 selfBlock 那段理由）：
// 持锁时唯一该碰的是会话，不是 /proc。
func (m *Manager) composeLocked(selfBlock string) []types.Message {
	// {{DATA_DIR}}：提示词文件里可以写这个占位，出网前换成真实数据目录（与 [文件落点] 配套；
	// 落盘与计量用的仍是原文，见 SetSystemPrompt / EstimateTokens）。
	msgs := ComposeMessages(m.session, strings.ReplaceAll(m.systemPrompt, "{{DATA_DIR}}", m.recordDir), m.cfg.SendThinkingBack)
	if selfBlock != "" {
		if sp, ok := msgs[0].Content.(string); ok {
			msgs[0].Content = selfBlock + "\n\n" + sp
		}
	}
	return msgs
}

// AddMessage 追加一条消息（user/assistant/tool）；追加后检查总 token 超阈值
// → 压最旧一批为 summary。压缩内部错误已自行兜底（硬截断/下轮再试），不返回 error。
// maxSysNoticeSeq 扫已有会话里的 sys-<n>，取最大 n（Restore 用）。
func maxSysNotice(msgs []types.RawEntry) int {
	max := 0
	for i := range msgs {
		for _, tc := range msgs[i].ToolCalls {
			if !strings.HasPrefix(tc.ID, "sys-") {
				continue
			}
			if n, err := strconv.Atoi(tc.ID[4:]); err == nil && n > max {
				max = n
			}
		}
	}
	return max
}

// AppendSystemNotice 写入一对 system_notice 容器，返回这对的 call id。
// 每对约 60 量级 token，按心跳频率可忽略（设计稿 §7）；正文在上游已按
// ResultLimit 截过（FormatBackgroundNotice / 轮内路径），这里不做二次截断。
// appendNoticePairLocked 在**已持 m.mu** 的调用路径上追加一对容器并返回 call id。
// 与 AppendSystemNotice 的区别只在加锁方式：那条走 AddMessage（它自己取 changeMu→mu），
// 这里调用方已持 mu，直接 append —— Go 的 Mutex 不可重入，别在持锁时套 AddMessage。
func (m *Manager) appendNoticePairLocked(kind string, content types.Content) string {
	m.sysSeq++
	id := "sys-" + strconv.Itoa(m.sysSeq)
	m.session.Messages = append(m.session.Messages, types.SystemNoticePair(id, kind, content)...)
	return id
}

func (m *Manager) AppendSystemNotice(kind string, content types.Content) string {
	m.mu.Lock()
	m.sysSeq++
	id := "sys-" + strconv.Itoa(m.sysSeq)
	m.mu.Unlock()
	pair := types.SystemNoticePair(id, kind, content)
	for i := range pair {
		m.AddMessage(&pair[i])
	}
	return id
}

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
	// 字符预算：从最新往前累积 ≤ keep_recent_chars 的最大条数。keepWindowLocked 的返回值
	// **从不超过消息条数**（n==0 给 0，有消息时至少 1），所以 n-keep 不会为负；条数 ≤1 时
	// batch 即为空，不需要另加条数守卫（2026-11-05 起旧的"再压一遍 summary"杠杆已删，不用"丢摘要"替代它）。
	keep, _ := m.keepWindowLocked(m.cfg.KeepRecentChars)
	batch := m.session.Messages[:n-keep]
	m.mu.Unlock()

	if len(batch) == 0 {
		// 全部消息都在保留预算内（条数 ≤1 时必然如此，更多条数也可能）→ 没有原文可压，什么都不做；
		// 真超了模型窗口，请求按既有规则原样报错，处置交给人。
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
	// 上一次真发请求时量出来的结构性缺口（见 notePayloadGapLocked）。它不是精确值，
	// 是"最近一次真实载荷比这个式子多出多少"——用它是因为它自己会跟着代码变。
	return t + m.payloadGapTokens
}

// doCompress 一次压缩的完整流程（选批 → 转写 → 请求 → 提交）。
// 2026-11-05 语义：一次压缩只覆盖 batch（已有摘要与保留的最近原文不进新摘要，
// 指令里明确划定范围），产出正文按 cfg.SummaryMaxChars 硬截断，然后 append 进
// 摘要窗口；窗口超过 cfg.KeepSummaries 就从头部丢弃（不级联合并）。
// 请求形状与判据见 compress.go：复用主循环请求 + 末尾压缩指令，tool_choice="auto"；
// 无正文或工具调用判废重试，共 5 次后硬截断。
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
// maxCompressAttempts：累计拿不到可提交产物 5 次后硬截断；文案用累计口径。
// 一次压缩最多试几轮（2026-12-23 主人定 5，旧值 3）。"废产物"两条判据见
// context.badCompressOutput：没有正文，或这一轮输出的是工具调用。
const maxCompressAttempts = 5

func (m *Manager) doCompress(batch []types.RawEntry) (out compressOutcome) {
	// self block 在取 m.mu **之前**算：portToPID 要扫 /proc，不能拿这把锁去做（F4）；
	// 放在锁内还会自死锁——doCompress 自己就持着这把锁。
	sb := selfBlock(m.selfInfoSnapshot())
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
	// 只是"这批多大"的口径：按 Transcript 的同一份片段数长度，不把转写拼出来再丢掉（F8）
	transcriptChars := transcriptLen(transcriptEntries)
	sessionNo := m.sessionNo
	streamIdleMS := m.cfg.StreamIdleMS
	maxChars := m.cfg.SummaryMaxChars
	// 请求 = 主循环此刻那份（同一个 system、摘要窗、历史——待压的这批还在里面、状态层
	// 快照）+ 末尾一条压缩指令，工具声明照带（2026-12-23 主人定）。为的是前缀：与主循环
	// 同一份请求，引擎的 KV 前缀缓存才还在；旧形状自带一句 system、不带工具也不带历史，
	// 实测 30 次压缩 cached_tokens 全为 0、单次 prompt 中位 69,655 token。范围只给首尾
	// 锚点定位，不再拼一份转写（拼一遍等于把省下的 prefill 原样付回去）。
	// 压缩指令用 user（G7）：它是给模型的"要求"，不该落在被说成"信息"的信封里；压缩是侧
	// 请求、不落会话，所以不违反"user 只由队列产生"。
	req := append(m.composeLocked(sb), types.Message{Role: "user",
		Content: CompressInstruction(maxChars, len(transcriptEntries), transcriptChars,
			firstAnchor(transcriptEntries), lastAnchor(transcriptEntries))})
	toolSpecs := tools.Specs()
	m.mu.Unlock()

	const scope = "history"
	// 三类失败必须分开（2026-12-13 小K 指出我把旧契约合并错了）：
	//   没有正文（空输出 / 空闲超时）= 主人定的"5 次都拿不到正文"→ 硬截断；
	//   被 /stop 取消、连不上引擎 = 模型根本没被问到 → 立刻停，会话与摘要窗都不动。
	//   这两种都不重试（第六轮按主人"别为罕见情况加代码"把"传输重试一次"删了）：自动路径
	//   下一条消息本来就会再来一次，手动路径把原因说清就够。
	var res *CompressResult
	// noText 是**累计**计数：传输失败/取消不把它清零（三种失败各算各的账，见上面的分类）。
	// 所以给人看的文案一律说"累计"、不说"连续"（2026-12-13 小黑 低危 5）。
	var noText int
	// attempt 在循环外声明：成功那一轮的轮号要写进埋点（第 1 成就写 1，第 3 成才写 3）。
	attempt := 0
	for attempt = 1; ; attempt++ {
		var callErr error
		res, callErr = CompressOnce(m.runContext(), m.llmClient(), req, toolSpecs, CompressOpts{
			OnDelta: func(d types.Delta) { m.emitCompressDelta(scope, d) },
			IdleMS:  streamIdleMS,
		})
		badKind, badWhy := "", ""
		if callErr == nil {
			badKind, badWhy = badCompressOutput(res)
		}
		if callErr == nil && badKind == "" {
			break // 有正文、且没有工具调用才算成（2026-12-23 主人定两条判据）
		}
		why, kind := "模型没有产出正文", "no_text"
		if callErr != nil {
			why = callErr.Error()
		} else {
			why, kind = badWhy, badKind
		}
		if m.runContext().Err() != nil {
			kind = "cancelled"
		} else if callErr != nil && !isIdleTimeout(callErr) {
			kind = "transport"
		}
		m.writeCompressTrace(attempt, kind, sessionNo, len(batch), transcriptChars, res, callErr, why)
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
			noText++ // 没有正文与输出工具调用共用这一个计数器（主人：五次不行才硬截断）
			if noText >= maxCompressAttempts {
				m.mu.Lock()
				// 自动路径那一份在几次 LLM 尝试之前就已写过（作用是"哪怕没裁也先保住
				// 原文"），所以这里只把现成值递进去。
				changed := m.hardTruncateLocked(func() (string, error) { return recordPath, recErr }, keepWin, false)
				m.mu.Unlock()
				note := fmt.Sprintf("累计 %d 次拿不到可提交的产物（最后一次：%s）：已放弃 LLM 压缩，改为硬截断（没有生成总结）", maxCompressAttempts, why)
				if !changed {
					// 数字在压缩事件里（那条带会话条数与字符数），这里不重复取快照
					note = fmt.Sprintf("累计 %d 次拿不到可提交的产物（最后一次：%s），但按 context.hard_trunc_chars 已裁无可裁：会话与摘要窗都未改动", maxCompressAttempts, why)
				}
				if changed {
					// Z-2/Z-3：会话被裁短了，盘上得跟上（SyncState 那条路径是先落盘后压缩，
					// 整个 LLM 往返期间成果都裸着，这里补一次就盖住两条路）。
					m.emitPersist()
					// 降级要能直接数出来：以前只能靠"数第三条 no_text"反推（小和 L-6）。
					// 这一行不是模型尝试，outcome 说明真实动作；attempt 位填循环轮号
					// （到这里它与 noText 必然相等：取消/连不上都在上面直接 return 了）。
					// 埋点自己写失败在这里不另外声张：同一次压缩里存档/总结的写失败会照原样
					// 报给调用方，磁盘真坏了信号更响（2026-12-13 第六轮按主人"别为罕见情况
					// 加代码"删掉那套计数，小K 的 N3 也证明没有任何测试钉它）。
					m.writeCompressTrace(attempt, "hard_truncate", sessionNo, len(batch), transcriptChars, res, nil, why)
				}
				out.Changed, out.Summarized, out.Note = changed, false, note
				return out
			}
		}
		m.emit(scope, fmt.Sprintf("本轮第 %d 次尝试：废产物（%s），丢掉这次输出重试（它不入会话、也不进下一次请求）", attempt, why), "", false, beforeChars, nil)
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
	// 后面每一次 CompressNow 的 detail 上（2026-11-13 小影 指出的正是这个粘滞）。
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
		cover := coverPhrase(d.Count, "覆盖 %d 条、")
		detail += fmt.Sprintf("\n丢弃最旧一条（超出窗口）：%s%d 字符，文本 %s，原文 %s",
			cover, d.OrigChars, d.SummaryFile, d.RecordFile)
	}
	if e := m.writeCompressTrace(attempt, "ok", sessionNo, len(batch), transcriptChars, res, nil, ""); e != nil {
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

// runContext 当前 run 的中止信号（无活跃 run 时用 Background）。
// 自己取 m.mu（读一个字段就走）——名字不带 -Locked：本仓的 -Locked 后缀一律指
// "调用方必须已持 m.mu"（见 keepWindowLocked / isSameRunLocked），这两个取值器相反，
// 所以不能带那个后缀（小黑 2026-12-30 命名观察）。
func (m *Manager) runContext() context.Context {
	m.mu.Lock()
	ctx := m.runCtx
	m.mu.Unlock()
	if ctx != nil {
		return *ctx
	}
	return context.Background()
}

// llmClient 当前接的后端。同样自取 m.mu（SetLLM 会在跑请求途中换它，所以要锁内读）。
func (m *Manager) llmClient() llm.LlmClient {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.llm
}

// keepWindowLocked 从最新往前累积、不超过**调用方给的预算**的最大条数（至少 1 条；n==0 返 0）。
// 返回 (保留条数, 保留窗字符数)。切分规则全仓只有这一份：自动压缩与手动 /compress 传 context.keep_recent_chars，硬截断传
// context.hard_trunc_chars。2026-11-12 归并过一次，2026-12-14 加硬截断时又写成第二份（只差
// 预算字段），2026-12-21 二轮审计发现后重新并回——规则一改改一处才对。调用方需持 m.mu。
func (m *Manager) keepWindowLocked(budget int) (keep int, acc int) {
	n := len(m.session.Messages)
	if n == 0 {
		return 0, 0
	}
	keep = 1
	acc = messageChars(m.session.Messages[n-1], m.est)
	for i := n - 2; i >= 0; i-- {
		c := messageChars(m.session.Messages[i], m.est)
		if acc+c > budget {
			break
		}
		acc += c
		keep++
	}
	// pair 原子（设计稿 §6）：切点不能落在 assistant{tool_calls} 与它的 tool 结果之间。
	// 开窗处是孤儿结果时把它那次调用一起纳入（调用在前，最多跨一个工具批次）。
	// 扩窗后 acc 必须重算：调用侧也算字符，报小了硬截断的文案就不实。
	if start := n - keep; start > 0 && m.orphanResultAt(start, n) {
		for ; start > 0 && m.orphanResultAt(start, n); start-- {
			keep++
		}
		acc = 0
		for i := n - keep; i < n; i++ {
			acc += messageChars(m.session.Messages[i], m.est)
		}
	}
	return keep, acc // acc = 保留窗实际字符数（硬截断的事件文案要报这个数）
}

// orphanResultAt [start,n) 的开窗处是否是一条在本窗口里找不到对应调用的 tool 结果。
func (m *Manager) orphanResultAt(start, n int) bool {
	e := m.session.Messages[start]
	if e.Role != "tool" || e.ToolCallID == nil {
		return false
	}
	for i := start; i < n; i++ {
		for _, tc := range m.session.Messages[i].ToolCalls {
			if tc.ID == *e.ToolCallID {
				return false
			}
		}
	}
	return true
}

// CompressNow 手动压缩（WebUI「手动压缩上下文」按钮）：不等 token 阈值，按
// keep_recent_chars 预算把最旧一批交给 LLM 压成 summary——与 maybeCompress 同一套
// 分批口径与同一条压缩路径，只是触发由人做。返回 (说明, 是否真的压了)。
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
	keep, _ := m.keepWindowLocked(m.cfg.KeepRecentChars)
	batch := m.session.Messages[:n-keep]
	before := sessionChars(m.session, m.est)
	m.mu.Unlock()
	if len(batch) == 0 {
		return fmt.Sprintf("无可压内容（全部 %d 条都在保留预算内）；要腾出空间只能缩摘要窗口，请用 /reset 或调 context.keep_summaries", n), false
	}
	res := m.doCompress(batch)
	if !res.Changed {
		return "压缩未完成：" + res.Note, false
	}
	// 落盘位置（或写失败的原因）拼一次，两条路径共用 —— 原来同样的三分支写了两遍。
	archive := archiveNote(res.recordPath, res.recordErr)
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

// archiveNote 拼"全文存档"那一段（两条手动路径共用）：写成功给路径，写失败说清原因 ——
// 不能说"已存档"却又没有路径（2026-12-13 小K 低危 3 同一条理由）。
func archiveNote(recordPath string, recordErr error) string {
	if recordPath != "" {
		return "\n全文存档：" + recordPath
	}
	if recordErr != nil {
		return "\n全文存档写入失败：" + recordErr.Error()
	}
	return ""
}

// ForceTruncate 人显式请求的硬截断（POST /hard-truncate / WebUI「直接丢弃」，2026-12-14 主人定）：
// 不调 LLM、不生成总结，走与自动降级完全同一条路径（hardTruncateLocked）——先把当前会话全文
// 要裁才把当前会话全文落盘（session-records/，被裁掉的**文本**细节还能 cat/grep 抓回——
// 调用方先剥侧车，附件原文在存档里也没有），再保留最近 context.hard_trunc_chars
// 字符内的原文，其余整条丢弃。返回值 = 给人看的说明 + 有没有真的改动会话。
// 与 CompressNow 的差别只有"要不要问模型"：分批口径、落盘、摘要窗、快照刷新全共用那一份实现。
func (m *Manager) ForceTruncate() (string, bool) {
	m.changeMu.Lock()
	defer m.changeMu.Unlock()
	m.mu.Lock()
	if len(m.session.Messages) == 0 {
		m.mu.Unlock()
		return "会话为空，没有可丢弃的内容", false
	}
	hardChars, keepWin := m.cfg.HardTruncChars, m.cfg.KeepSummaries // 锁内取一次，出锁后不再读 m.cfg
	ts := m.recordTsLocked()
	// 存档是"确定要裁才写"的：先写后判会留一份没人引用的快照（手动路径下裁不动是常态），
	// 同毫秒连点还会覆盖/删掉上一条摘要正引用的那一份（2026-12-14 小和 复现）。
	var recordPath string
	var recErr error
	changed := m.hardTruncateLocked(func() (string, error) {
		recordPath, recErr = m.writeSessionRecordLocked(ts, "手动硬截断")
		return recordPath, recErr
	}, keepWin, true)
	m.mu.Unlock()
	if !changed {
		// 这里不提存档：什么都没丢，也确实没写。
		// 不说"比整个会话还宽""：n=1 且那条本身超阈值时同样是 changed=false，那句话就假了
		// （2026-12-14 小影）。"没有可丢弃的更旧条目"两种情形都真。
		return fmt.Sprintf("已裁无可裁：按 context.hard_trunc_chars=%d 没有可丢弃的更旧条目，会话与摘要窗都未改动", hardChars), false
	}
	m.emitPersist() // 与会动会话的降级路径同样：裁短了就得跟上落盘（Z-2/Z-3 那条理由在这里成立）
	return fmt.Sprintf("已直接丢弃最旧一批：保留最近 %d 字符内的原文（context.hard_trunc_chars），未生成总结；条数与字符数见压缩卡片", hardChars) + archiveNote(recordPath, recErr), true
}

// isIdleTimeout 这条错误是不是"模型在窗口里没出声"（llm 自己的哨兵）。只有这一类连同
// 空输出算"没有正文"；连不上、被取消都不算 —— 那是没问到，不是没答。
func isIdleTimeout(err error) bool {
	var idle *llm.IdleTimeoutError
	return errors.As(err, &idle)
}

// hardTruncateLocked 硬截断（持锁）：自动是压缩 5 次废产物（空输出/空闲超时/工具调用）后触发，
// 手动是人显式请求（ForceTruncate，manual=true）。两者都做同一件事：
// 保留最近 hard_trunc_chars 字符预算内的原文，其余丢弃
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

// record 只在**确定要裁**时才被调用（裁不动一律不写，见 ForceTruncate 那条理由）；
// 自动路径传的是它早先已经写好的那份现成值。
func (m *Manager) hardTruncateLocked(record func() (string, error), keepWin int, manual bool) bool {
	// 只有"谁触发"不同 → 给人看的文案必须分开：不能把手动请求写成模型失败，也不能反过来
	// （2026-12-14 主人定 C 时明确：这条要能在事件里认出是手点的）。
	whyRef, whyLog, noRoom := "上下文压缩失败已硬截断", fmt.Sprintf("累计 %d 次拿不到可提交的产物", maxCompressAttempts), "压缩没有可提交的产物可退，但按"
	if manual {
		whyRef, whyLog, noRoom = "手动请求直接丢弃", "手动请求", "手动请求，但按"
	}
	before := sessionChars(m.session, m.est)
	n := len(m.session.Messages)
	keep, acc := m.keepWindowLocked(m.cfg.HardTruncChars) // 与压缩同一条切分规则，只是预算不同
	if n-keep <= 0 {
		m.emitLocked("history", fmt.Sprintf("%s context.hard_trunc_chars=%d 已裁无可裁（会话 %d 条 / %d 字符）：会话与摘要窗都未改动", noRoom,
			m.cfg.HardTruncChars, n, sessionChars(m.session, m.est)), "", false, before, nil)
		return false
	}
	recordPath, _ := record()
	m.session.Messages = m.session.Messages[n-keep:]
	ref := "[" + whyRef + "。完整会话原文已存档：" + recordPath + " —— 需要被裁掉的细节时用 bash cat/grep 抓回]"
	if recordPath == "" {
		// 连存档都没写成功（磁盘满/只读）：这里不能说"已存档"，否则下一个模型会去读一个
		// 不存在的路径（2026-12-13 小K 低危 3）。人那侧有 CompressNow 的"全文存档写入失败"。
		ref = "[" + whyRef + "。原文存档也没写成功：被裁掉的原文在盘上没有]"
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
	m.emitLocked("history", fmt.Sprintf("%s → 硬截断保留最近 %d 字符（丢弃 %d 条，完整记录 %s）%s", whyLog, acc, n-keep, recordPath, sumLost), ref, false, before, nil)
	return true
}

// recordTsLocked 当前 UTC 毫秒精度时间戳（总结/存档文件名同名基座配对用，持锁调用）
func (m *Manager) recordTsLocked() string {
	return time.Now().UTC().Format("2006-01-02_15-04-05-000") + "Z"
}

// writeSummaryFileLocked 压缩后总结文本落盘（2026-09-25）：
// recordDir/session-summaries/<同名基座>.summary.txt（持锁调用）。与 session-records/
// 存档不同文件夹、同名基座成对：总结供快速回忆任务轨迹（时间线/关键实体/完成状态），
// 存档供按需抓回被压掉的细节。文件头带会话号/生成时间/是否硬截断（含原始字符数）/压缩前
// 会话字符数/配对的存档路径；正文原样跟在后面，不再拼其它东西。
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
// 判废为“无正文或输出工具调用”，累计 5 次后硬截断；思考不再关闭。
// 每轮记 prompt/cached/completion 和 tool_calls，便于评估重试成本。
// 失败不改变压缩结果，只把错误带回给调用方写进 detail。
// why：这一轮为什么被拒（没有正文 / 调了哪个工具）。降级时人要能在埋点里看见它，
// 不该只有 outcome 一个词。
func (m *Manager) writeCompressTrace(attempt int, outcome string, sessionNo, batchMsgs, batchChars int, res *CompressResult, callErr error, why string) error {
	rec := map[string]interface{}{
		"at": time.Now().UnixMilli(), "session": sessionNo, "attempt": attempt,
		"outcome": outcome, "batch_msgs": batchMsgs, "transcript_chars": batchChars,
	}
	if res != nil {
		rec["text_chars"] = textutil.UTF16Len(res.Text)
		rec["tool_calls"] = len(res.ToolCalls) // 供判废与重试成本统计
		rec["prompt_tokens"] = res.Usage.PromptTokens
		rec["cached_tokens"] = res.Usage.CachedTokens
		rec["completion_tokens"] = res.Usage.CompletionTokens
	}
	if callErr != nil {
		rec["err"] = callErr.Error()
	}
	if why != "" {
		rec["why"] = why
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
		cover := coverPhrase(sm.Count, "覆盖 %d 条，")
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
// 本函数自己取锁；持锁路径要用 emitLocked（sync.Mutex 非重入）。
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

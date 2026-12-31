// Package server HTTP 服务（移植自 TS src/server.ts）：
// 端点全集与 TS 逐字段同形（插件 qq-channel/cron 依赖的协议不变）：
//
//	GET  /health /status /queue /history /attachments
//	GET  /events (SSE 常驻广播) /prompts /prompts/file /config
//	GET  / /favicon.ico /marked.min.js (WebUI 静态)
//	POST /enqueue /reset /stop
//	POST /prompts/file /prompts/reload /config
//
// 单实例模型（§11）：一个进程 = 一个 agent；事件广播集 + 消息队列 +
// 活动 drain + 轮次缓冲集中在 AppState，上行入口（/enqueue）
// 共享同一 drain（splice 队列不并发）。
//
// 文件划分（2026-11-12 拆分，纯搬动、不改逻辑）：本文件只留路由与安全边界；
// state.go = 状态类型与装配；runq.go = 队列/跑轮/心跳；configpatch.go = 配置补丁
// 与提示词热重载；sse.go = SSE 连接与事件帧；handlers_*.go = 各类端点；
// httputil.go = JSON/名称校验等小工具。
package server

import (
	"bytes"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"okhuman/internal/agent"
	"okhuman/internal/background"
	"okhuman/internal/config"
	ctxmgr "okhuman/internal/context"
	"okhuman/internal/inject"
	"okhuman/internal/tools"
	"okhuman/webui"
)

// noisyCounter 单个高频端点的计数与上次汇总时刻。
type noisyCounter struct {
	count    int64     // 累计次数
	loggedAt int64     // 上次打汇总时的 count
	lastLog  time.Time // 上次打汇总的时刻
}

func (noFlusher) Flush() {}

func (ap *App) handleFavicon(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "image/svg+xml")
	w.WriteHeader(200)
	_, _ = io.WriteString(w, faviconSVG)
}

// ---------- /reset：新会话 ----------

func (ap *App) handleReset(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	// 审计 H1 修（2026-09-14）：旧代码不持运行锁直接换 CM/Agent/BG——run 在飞时
	// 会留一个 zombie run 继续在旧 CM 上跑完，其落盘闭包读到已 +1 的 SessionNo →
	// 旧会话内容以新会话号写进 session.json（污染）。现在：先 Stop() 中断在飞
	// LLM 流（partial 保留、本轮立即收尾），重建整体包进 Lock.Run——与在飞 run
	// 互斥，等当前轮完全结束后才原子换运行时（在飞的是长工具时最长等其结束）。
	a.Agent().Stop()
	recordPath, recordedMsgs, recordErr := "", 0, error(nil)
	injErr := error(nil)
	a.Lock.Run(func() error {
		// 重置前先把旧会话全文落盘（2026-10-18 用户定）：下面整体换掉 Manager，
		// 旧会话原文除压缩存档外就无处可寻了。放在换入之前 → 文件名带的还是旧会话号。
		recordPath, recordedMsgs, recordErr = a.CM().DumpSessionRecord("重置会话")
		// 收件目录随会话清空，删除失败必须看得见；成功也**不**归零 InjectSeq：序号跨 reset
		// 单调，迟到的清理才不会删掉新会话同号侧车（2026-11-13 四方审计 #16 与 2026-12-24
		// 五方复审同一口径）。启动时仍会抬到磁盘最大序号。
		injErr = os.RemoveAll(ap.injectDirOf())
		a.SessionNo.Add(1)
		ap.state.mu.Lock()
		ap.state.MessageQueue = nil // 未发消息随会话清除（2026-08-31）
		ap.state.Injects = nil      // 上下文注入附件随会话清除（2026-09-11）
		ap.state.RoundBuf = nil     // 轮次事件缓冲随会话清除（重放不再带旧轮）
		ap.state.RunSeq = 0         // 会话内轮次计数随会话清除（新会话从 1 重新计）
		ap.state.mu.Unlock()
		a.logMu.Lock()
		a.CompressLog = nil
		a.DoomLog = nil
		a.logMu.Unlock()
		a.BG().Clear() // 未完成后台任务随会话清除（旧编排器随后整体废弃）
		if res := ap.resolver.Load(); res != nil {
			res.ClearCache("")
		}
		ap.reconfigureResolver()
		// 重建三件套并整体原子换入（2026-09-14 审计修：附件登记等不持运行锁的
		// 路径经 CM()/Agent()/BG() 访问器取当前运行时，换入后自动指向新会话）
		a.llmMu.Lock()
		client := a.LLM
		a.llmMu.Unlock()
		newCM := makeCm(a) // 它自己按 promptMu 读系统提示词；这里不必再取一份
		a.rt.Store(&agentRuntime{CM: newCM, Agent: agent.New(client, newCM), BG: background.NewOrchestrator()})
		if ap.hooks != nil && ap.hooks.OnSessionRebuilt != nil {
			ap.hooks.OnSessionRebuilt(a)
		}
		return nil
	})
	if injErr != nil {
		ap.state.logf("[reset] 收件目录清空失败：%v（附件计数保持递增，避免新附件盖住残留侧车）", injErr)
	}
	if recordPath != "" {
		ap.state.logf("[reset] 旧会话全文已落盘：%s（%d 条消息）", recordPath, recordedMsgs)
	} else if recordErr != nil {
		// 那是旧会话除压缩存档外唯一的全文存档，写失败必须留痕（2026-11-13 复审）
		ap.state.logf("[reset] 旧会话全文存档**失败**（%d 条消息未落盘）：%v", recordedMsgs, recordErr)
	}
	writeJSON(w, 200, map[string]interface{}{
		"ok":          true,
		"session":     int(a.SessionNo.Load()),
		"record":      recordPath, // 旧会话全文文件（空会话为 ""；写失败见 record_error）
		"record_msgs": recordedMsgs,
		"record_error": func() string { // 旧会话全文存档写失败必须看得见（2026-11-13）
			if recordErr == nil {
				return ""
			}
			return recordErr.Error()
		}(),
		"inject_error": func() string { // 收件目录没清干净也必须看得见
			if injErr == nil {
				return ""
			}
			return injErr.Error()
		}(),
	})
}

// Hooks /reset 重建会话后回调（重挂落盘监听）；配置页保存后回调（入口落盘 config/user.json 用）
type Hooks struct {
	OnSessionRebuilt func(a *AgentState)
	OnConfigSaved    func(patch map[string]interface{}) error // 返回 error = 内存已生效但落盘失败
}

// App HTTP 应用（实现 http.Handler）

// ---------- WebUI 静态页面（2026-08-29） ----------

// favicon（浏览器自动请求；无文件时返回内联 SVG，消除 404 噪音）
const faviconSVG = `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 100 100"><circle cx="50" cy="50" r="46" fill="#0e0e12"/><circle cx="38" cy="44" r="9" fill="#e05252"/><circle cx="64" cy="58" r="7" fill="#4a9eff"/><text x="50" y="88" font-size="28" text-anchor="middle" fill="#ddd">Ok</text></svg>`

// ---------- 上下文注入（2026-09-11，厄运定：内核只给接口，识别/格式是插件的事） ----------

// INJECT_MAX 预算软上限（2026-09-12 修复）：活跃附件不再强制清（清最旧会断
// KV 前缀匹配）；侧车只在"会话引用已消失（被压缩吃掉）"时清；超此数只警告。
const INJECT_MAX = 8

// ---------- 只读端点 ----------

func (ap *App) handleHealth(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	cfg := a.Cfg()
	sess := a.CM().Session()
	writeJSON(w, 200, map[string]interface{}{
		"ok":      true,
		"session": int(a.SessionNo.Load()),
		"context": ctxmgr.ContextStatsOf(sess, cfg.Context.CharsPerToken, cfg.Context.AttachmentTokens, cfg.Context.SendThinkingBack, cfg.Context.KeepSummaries, cfg.Context.SummaryMaxChars),
		"llm":     cfg.LLM.BaseURL,
	})
}

// ---------- 工具函数 ----------

var safeNameRe = regexp.MustCompile(`^[\w.\-]+$`)

// ---------- 运行时配置热更新（WebUI 配置页，2026-08-29，2026-09-09 单实例化） ----------

var hotSections = []string{"llm", "context", "tools", "search", "doom", "heartbeat"}

func (ap *App) handleConfigGet(w http.ResponseWriter, r *http.Request) {
	cfg := ap.state.Agent.Cfg() // COW 读：不可变对象，直接序列化
	buf, _ := json.Marshal(cfg)
	var global map[string]interface{}
	_ = json.Unmarshal(buf, &global)
	restart := make([]string, 0, len(restartSections))
	for _, s := range restartSections {
		if s == "server" {
			// server 段是混合生效面（2026-12-30）：auth_token 即时，host/port 要重启——
			// 整段标「需重启」会把换令牌也说成不生效，与 applyConfigPatch 的口径保持一致。
			restart = append(restart, "server.host/port（改后需重启进程；server.auth_token 即时生效）")
			continue
		}
		restart = append(restart, fmt.Sprintf("%s（改后需重启进程）", s))
	}
	// global 是本 handler 刚 Unmarshal 出来的、没人共享 → 直接加键。原来调 mergeMaps
	// 复制一份，而那个包级函数全仓只有这一处用、名字却像公用工具（2026-11-12：删掉它，
	// 别让后来人以为包里有公用 map 合并，去依赖一个只服务这里的拼接）。
	global["restart_required"] = restart
	writeJSON(w, 200, map[string]interface{}{
		"global":       global,
		"hot_sections": hotSections,
		"effective":    cfg,
		"llm_client":   llmCfgOf(cfg.LLM),
	})
}

// App HTTP 应用（实现 http.Handler）
type App struct {
	state    *AppState
	hooks    *Hooks
	resolver atomic.Pointer[inject.Resolver] // /strip-injects 清缓存（读）与 /reset 重建（写）并发时原子安全（2026-09-14 审计修）
	// dispatch = "METHOD /path" → handler，由 routeTable 编出来（New 里建一次，之后只读）。
	dispatch map[string]http.HandlerFunc
}

// New 构建单实例应用。
func New(state *AppState, hooks *Hooks) *App {
	ap := &App{state: state, hooks: hooks}
	// 上下文注入（2026-09-11）：组装请求时把 inject_ref 解析成真实 parts
	// 载入回退（2026-09-13）：侧车载入失败 → 移除附件 + 报错文字存根回传 LLM
	ap.reconfigureResolver()
	// 看图元工具接到本实例的侧车登记（2026-12-20；与内部附件生命周期共用 registerInject）
	wireImageView(ap)
	// 路由分派与"本实例自己有哪些接口"的自述同源（见 buildDispatch）：注入放在这里，
	// 两者必然同一份，不存在"跑着 A 却自述 B"的运行路径。
	ap.dispatch = ap.buildDispatch()
	return ap
}

// ServeHTTP 访问日志（2026-10-18 复查修 3，同日补两条实测缺陷）：以前实例根本不
// 记请求路径，"有没有人在用某个端点"永远无法回答（判断 /chat/stream 能不能删、
// 外部插件有没有按已发出去的旧文档调用，都卡在这）。只记 method/path/status/耗时，
// **绝不记 body 与 query**：body 里是会话内容与附件路径，query 里也无必要信息。
//
// 逐条记：所有非 GET（写操作、队列、重置、注入、配置改动）、任何非 2xx（404/400
// 正是"有人在调我们不知道的东西"的信号）、以及不在轮询清单里的 GET。
// 只计数：轮询类 GET 且状态正常（见 noisyGetPaths）。
// /events（SSE）特殊：建立与结束各记一行——只在 handler 返回后记的话，一条活着
// 的连接在日志里完全不存在（实测 QQ 桥明明连着，/events 却是 0 条，只能靠 ss 确认）。
func (ap *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	path := r.URL.Path
	// 数据端点一律要令牌（见 authOK）；/health 不例外，它只回"在"。唯一的例外是页面
	// 渲染本身要发出去的那几个 GET —— 浏览器对它们带不上自定义头（webuiOpenPaths）。
	if code, why := ap.authOK(r); code != 0 {
		ap.state.logf("[http] %s %s → %d 拒绝（鉴权）：%s", r.Method, path, code, why)
		writeJSON(w, code, map[string]interface{}{"error": why})
		return
	}
	if path == "/events" {
		ap.state.logf("[http] %s %s → 连接建立", r.Method, path)
		start := time.Now()
		rec := &statusRecorder{ResponseWriter: w, status: 200}
		ap.route(rec, r)
		ap.state.logf("[http] %s %s → 连接结束 %d (%dms)", r.Method, path, rec.status, time.Since(start).Milliseconds())
		return
	}
	start := time.Now()
	rec := &statusRecorder{ResponseWriter: w, status: 200}
	ap.route(rec, r)
	if r.Method == http.MethodGet && rec.status < 400 && noisyGetPaths[path] {
		ap.countNoisyReq(path)
		return
	}
	ap.state.logf("[http] %s %s → %d (%dms)", r.Method, path, rec.status, time.Since(start).Milliseconds())
}

// broadcastEvent 广播一条事件给所有 SSE 订阅者（/events 常驻通道）。
// 每个订阅者独立隔离——某个慢客户端写失败不影响其他订阅者。
// 同时维护"轮次缓冲"（roundBuf）：run_start→run_end 的帧逐条记录，
// 新订阅者连上且正在跑时重放（见 /events），刷新后不丢已流出内容。
// maxRoundFrames 轮次缓冲帧数上限（2026-09-14 审计修：旧实现无界，超长 run
// 的 delta 帧可把内存撑大；超限后停止追加——实时流不受影响，仅新连接重放
// 不完整）
const maxRoundFrames = 100000

// countNoisyReq 累计一次高频请求；距上次汇总满 noisyLogWindow 才打一行。
// 新建计数时把 lastLog 记为当下：启动后第一小时内不打（既然不逐条记，
// 开机那行也没有诊断价值），之后每小时最多一行。
func (ap *App) countNoisyReq(path string) {
	ap.state.reqMu.Lock()
	c := ap.state.reqCounts[path]
	if c == nil {
		c = &noisyCounter{lastLog: time.Now()}
		ap.state.reqCounts[path] = c
	}
	c.count++
	due := time.Since(c.lastLog) >= noisyLogWindow
	var inWindow, total int64
	if due {
		inWindow, total = c.count-c.loggedAt, c.count
		c.loggedAt = c.count
		c.lastLog = time.Now()
	}
	ap.state.reqMu.Unlock()
	if due {
		ap.state.logf("[http] GET %s 近 %v 被调 %d 次（累计 %d；高频轮询，不逐条记）", path, noisyLogWindow, inWindow, total)
	}
}

// eventPollTick 消费者从缓冲取批次的节奏（SSE 与 WebUI 短轮询同一口径）
const eventPollTick = 200 * time.Millisecond

// handleEventsPoll WebUI 短轮询取事件（2026-10-18 修 B：发车 + 前端自己取）。
// since=-1（或缺省）= 新客户端：有轮在跑就从本轮开头给（界面不空白），否则只报
// 最新号（已完成轮的历史由 /history 给）。since=N = 取 N 之后的批次。
// gap>0 = 客户端落后超过缓冲窗口，中间 gap 批已被挤掉 → 前端必须提示并走 /history 补。

// heartbeatTickMS 心跳巡检粒度：30s 一次。间隔本身以分钟配置，30s 粒度足够，
// 且空转成本可忽略（一次配置读 + 两次原子读）。
const heartbeatTickMS = 30000

// logf 落盘日志（Log 未注入时静默，不 panic）
func (st *AppState) logf(format string, args ...interface{}) {
	if st.Log == nil {
		return
	}
	st.Log(fmt.Sprintf(format, args...))
}

// maxBodyBytes 请求体上限（2026-09-14 审计修：旧实现无上限，恶意/失控客户端
// 可灌 GB 级 JSON 撑爆内存；256MB 已远大于任何正常请求）
const maxBodyBytes = 256 << 20

// noisyGetPaths 高频轮询的只读端点：WebUI / QQ 桥 / 语音每秒甚至每 200ms 打一次，
// 逐条记会把日志刷爆（实测启动 4 分钟就 196 行访问日志，把真正要查的东西冲掉）
// —— 这类只按端点累计次数，每 noisyLogWindow（1 小时）一行汇总。
var noisyGetPaths = map[string]bool{
	"/queue": true, "/status": true, "/health": true, "/history": true, "/events/poll": true,
	"/state": true, // 外部插件会按轮查在册清单（小邻 A10）
}

// noisyLogWindow 高频端点汇总行的最小间隔（2026-10-19 主人定：一小时一行）。
// 按时间窗而不是按次数：按次数（曾定 3000）依赖速率恒定，WebUI 多开一个标签页
// 或关掉，换算就失真；按时间窗则与速率无关，且每行报的是这一小时内的次数，
// 速率涨跌一眼能看出来。每个端点独立计时，互不影响。
// 权衡：一小时一行意味着"某端点被异常高频调用"最晚一小时后才留痕——真要查异常，
// 靠的是逐条记的写操作与非 2xx，不是这些汇总行。
const noisyLogWindow = time.Hour

// numChecks 数值段基础校验（与 TS 表一致）
// 时间类配置统一以**秒**为单位。上限是防"把毫秒数值填进秒键"——timeout_sec=300000
// 就是 3.5 天，必须挡在门外；旧 *_ms 别名已取消，发过来就是未知键。
// knownList 当前可提交的段（写进 400 文案，不再手写枚举——2026-12-21 二轮：加 search 时
// 那份手写清单差点没跟上）
func knownList() []string { return append(append([]string{}, hotSections...), restartSections...) }

var numChecks = map[string]func(interface{}) bool{
	"port":               func(v interface{}) bool { n, ok := v.(float64); return ok && n > 0 && n < 65536 },
	"timeout_sec":        func(v interface{}) bool { n, ok := v.(float64); return ok && n > 0 && n <= 86400 }, // ≤24h（秒）
	"keep_recent_chars":  func(v interface{}) bool { n, ok := v.(float64); return ok && n > 0 },
	"hard_trunc_chars":   func(v interface{}) bool { n, ok := v.(float64); return ok && n > 0 },
	"stream_idle_sec":    func(v interface{}) bool { n, ok := v.(float64); return ok && n > 0 && n <= 3600 },      // ≤1h（秒）
	"max_response_bytes": func(v interface{}) bool { n, ok := v.(float64); return ok && n >= 1024 && n <= 4<<30 }, // 1KB–4GiB（字节）
	"max_tokens":         func(v interface{}) bool { n, ok := v.(float64); return ok && n > 100 },
	// keep_summaries：摘要窗口条数。下限 1：0/负值在语义上是"压掉原文却一条摘要都不留"，这个组合
	// 没人要，而且会被 context.NormalizeCfg 静默兜成 5 —— 所以直接拒绝，不接受后再偷偷改写。
	// 上限 20：摘要本身也吃上下文，更多只会成倍挤掉原文。
	"keep_summaries": func(v interface{}) bool { n, ok := v.(float64); return ok && n >= 1 && n <= 20 },
	// summary_max_chars：单条摘要正文硬上限。过小（<1000）会把摘要压成索引，
	// 过大（>200k）则"摘要比原文预算还长"，自相矛盾。
	"summary_max_chars": func(v interface{}) bool { n, ok := v.(float64); return ok && n >= 1000 && n <= 200000 },
	// chars_per_token：0/负数 → 估算 Infinity/恒超阈（每条消息白压一次）；过大 →
	// 严重低估 → 永不压缩 → 撑爆模型上下文。英文 ~4 字符/token，20 已极宽松。
	"chars_per_token": func(v interface{}) bool { n, ok := v.(float64); return ok && n > 0 && n <= 20 },
	// 状态层两个上限（见 context/state.go）。两个都是报错口径、不会被偷偷改写，所以取值
	// 直接定死：个数 >50 是"把整个目录挂上来"的误用；单文件 <100 字符没有意义，
	// >200k 则一个文件就吃掉大部分上下文预算。
	"state_max_files": func(v interface{}) bool { n, ok := v.(float64); return ok && n >= 1 && n <= 50 },
	"state_max_chars": func(v interface{}) bool { n, ok := v.(float64); return ok && n >= 100 && n <= 200000 },
	"result_limit":    func(v interface{}) bool { n, ok := v.(float64); return ok && n > 1000 },
	// search.max_words / search.top（capabilities 的组词数上限与每词返回条数）：越界值会被
	// normalizeSearch 夹到内置上限，那就是"文件写 999、GET /config 说 999、行为是 10"三处
	// 漂移。判据同 keep_summaries：直接拒绝，不接受后再偷偷改写。0 = 用内置默认（WebUI 的
	// note 就是这么写的）。上限直接取 tools 的常量，不抄字面量——字面量已经在 webui 的 note
	// 里成了第二份，改常量时必然不同步（2026-12-21 三轮）。
	"max_words": func(v interface{}) bool {
		n, ok := v.(float64)
		return ok && n >= 0 && n <= float64(tools.MaxSearchMaxWords)
	},
	"top": func(v interface{}) bool {
		n, ok := v.(float64)
		return ok && n >= 0 && n <= float64(tools.MaxSearchTop)
	},
	"fg_timeout_sec": func(v interface{}) bool { n, ok := v.(float64); return ok && n > 0 && n <= 86400 }, // ≤24h（秒）
	"warn_after":     func(v interface{}) bool { n, ok := v.(float64); return ok && n >= 2 },
	// interval_min：0/负 → 每 30s 巡检都会触发（等于把 agent 变成自循环）；上限
	// 1440 分钟（24h）防手滑写成天级。
	"interval_min": func(v interface{}) bool { n, ok := v.(float64); return ok && n >= 1 && n <= 1440 },
}

// reconfigureResolver 建（或重建）inject 解析器并注入 context 包全局
func (ap *App) reconfigureResolver() {
	onFail := func(id, reason string) {
		ap.state.mu.Lock()
		kept := ap.state.Injects[:0]
		for _, x := range ap.state.Injects {
			if x.ID != id {
				kept = append(kept, x)
			}
		}
		ap.state.Injects = kept
		ap.state.mu.Unlock()
		ap.state.logf("[inject] 附件 %s 载入失败（%s）→ 已从附件列表摘除，报错存根回传 LLM", id, reason)
	}
	res := inject.NewResolver(ap.injectDirOf(), onFail)
	ap.resolver.Store(res)
	ctxmgr.ConfigureInjectResolver(res)
}

// apiRoute 一条对外接口：分派用的 handler 与自述用的元信息放在一起。
//
// 这是**唯一**一份接口清单：分派照它，capabilities(self=true) 也读它（见 tools.SetAPIDesc）。
// 加一条接口 = 只在 routeTable 加一行，自述自动多一条——不存在第二份要同步的拷贝
// （2026-12-31 主人定的做法；动机：清洗过的运行目录里只剩二进制，agent 连 grep 源码都做不到）。
type apiRoute struct {
	meta    tools.APIRoute
	handler http.HandlerFunc
}

// routeTable 路由全集（与 TS 端点全集一一对应）。
//
// Summary 只写"干什么"，不写字段/参数/端口/数字：那些以实际返回为准，写进自述就会漂。
// Auth 与 Mutates 故意不在这里手写——由 buildDispatch 从 webuiOpenPaths 和 method 推出来，
// 免得哪天鉴权门改了而清单还说着旧规则。
func (ap *App) routeTable() []apiRoute {
	return []apiRoute{
		{tools.APIRoute{Method: http.MethodGet, Path: "/health", Summary: "在不在；会话与压缩概况"}, ap.handleHealth},
		{tools.APIRoute{Method: http.MethodGet, Path: "/status", Summary: "运行时概况：在飞的轮、上下文占用、各计数器"}, ap.handleStatus},
		{tools.APIRoute{Method: http.MethodGet, Path: "/queue", Summary: "排队中的消息与是否在跑"}, ap.handleQueue},
		{tools.APIRoute{Method: http.MethodGet, Path: "/history", Summary: "历史消息（含中断/截断/压缩的标记）"}, ap.handleHistory},
		{tools.APIRoute{Method: http.MethodPost, Path: "/enqueue", Summary: "投一条消息进队列"}, ap.handleEnqueue},
		{tools.APIRoute{Method: http.MethodGet, Path: "/events", Summary: "SSE 长连接：本轮事件流"}, ap.handleEvents},
		{tools.APIRoute{Method: http.MethodGet, Path: "/events/poll", Summary: "轮询取事件批次（SSE 连不上时的替代）"}, ap.handleEventsPoll},
		{tools.APIRoute{Method: http.MethodGet, Path: "/state", Summary: "状态层在册文件与上限"}, ap.handleStateList},
		{tools.APIRoute{Method: http.MethodPost, Path: "/strip-injects", Summary: "剥离附件注入的内容"}, ap.handleStripInjects},
		{tools.APIRoute{Method: http.MethodGet, Path: "/attachments", Summary: "当前登记的附件"}, ap.handleAttachments},
		{tools.APIRoute{Method: http.MethodPost, Path: "/compress", Summary: "立即压缩；在跑时 409"}, ap.handleCompressNow},
		{tools.APIRoute{Method: http.MethodPost, Path: "/hard-truncate", Summary: "直接丢弃旧消息；在跑时 409"}, ap.handleHardTruncateNow},
		{tools.APIRoute{Method: http.MethodPost, Path: "/reset", Summary: "起新会话（先中断在飞轮）"}, ap.handleReset},
		{tools.APIRoute{Method: http.MethodPost, Path: "/stop", Summary: "中断当前一轮"}, ap.handleStop},
		{tools.APIRoute{Method: http.MethodGet, Path: "/prompts", Summary: "提示词文件清单"}, ap.handlePrompts},
		{tools.APIRoute{Method: http.MethodGet, Path: "/prompts/file", Summary: "读一个提示词文件"}, ap.handlePromptsFileGet},
		{tools.APIRoute{Method: http.MethodPost, Path: "/prompts/file", Summary: "写一个提示词文件"}, ap.handlePromptsFilePost},
		{tools.APIRoute{Method: http.MethodPost, Path: "/prompts/reload", Summary: "重读提示词目录"}, ap.handlePromptsReload},
		{tools.APIRoute{Method: http.MethodGet, Path: "/config", Summary: "全部生效配置（合并后的值）"}, ap.handleConfigGet},
		{tools.APIRoute{Method: http.MethodPost, Path: "/config", Summary: "改配置；越界值被拒，不兜默认"}, ap.handleConfigPost},
		{tools.APIRoute{Method: http.MethodGet, Path: "/favicon.ico", Summary: "页面图标（内联 SVG，无文件）"}, ap.handleFavicon},
		{tools.APIRoute{Method: http.MethodGet, Path: "/", Summary: "页面本身（已嵌进二进制）"}, ap.handleIndex},
		{tools.APIRoute{Method: http.MethodGet, Path: "/marked.min.js", Summary: "页面用的 markdown 渲染（本地，不走 CDN）"}, func(w http.ResponseWriter, r *http.Request) { ap.handleWebuiAsset(w, r, "marked.min.js") }},
		{tools.APIRoute{Method: http.MethodGet, Path: "/sanitize.js", Summary: "页面用的净化库（本地）"}, func(w http.ResponseWriter, r *http.Request) { ap.handleWebuiAsset(w, r, "sanitize.js") }},
	}
}

// buildDispatch 把 routeTable 编成查表，并把同一份元信息注入 tools 供 self=true 自述。
//
// 重复的 (method,path) 直接 panic：旧 switch 会让第一条静默盖掉第二条，那种错法在运行期
// 查不出来。空 summary 不在这里挡——那种形状由 TestRouteTableShape 报，一个事实只留一处强制。
func (ap *App) buildDispatch() map[string]http.HandlerFunc {
	tbl := ap.routeTable()
	m := make(map[string]http.HandlerFunc, len(tbl))
	metas := make([]tools.APIRoute, 0, len(tbl))
	for i := range tbl {
		r := tbl[i]
		r.meta.Auth = !webuiOpenPaths[r.meta.Path]
		r.meta.Mutates = r.meta.Method != http.MethodGet
		key := r.meta.Method + " " + r.meta.Path
		if _, dup := m[key]; dup {
			panic("routeTable 重复：" + key)
		}
		m[key] = r.handler
		metas = append(metas, r.meta)
	}
	tools.SetAPIDesc(metas)
	return m
}

// route 按表分派；表里没有就是 404（与旧 switch 的 default 一致）。
func (ap *App) route(w http.ResponseWriter, r *http.Request) {
	if h, ok := ap.dispatch[r.Method+" "+r.URL.Path]; ok {
		h(w, r)
		return
	}
	http.NotFound(w, r)
}

// ---------- 只读端点 ----------

// statusRecorder 只为拿到响应状态码。**必须显式转发 Flush**：SSE 端点里
// newSSE 做 w.(http.Flusher) 断言，内嵌 ResponseWriter 不会自动实现 Flusher，
// 忘了转发 → 断言失败 → 事件流不再 flush（表现为"连上了但收不到东西"）。
type statusRecorder struct {
	http.ResponseWriter
	status int
}

// typeChecks 布尔/字符串键的类型校验（2026-10-18）：applyMap 走 json.Unmarshal，
// 类型不符的键会被**静默跳过**、落回 Default() 的值——enabled 写成 "yes" 等于
// 把心跳悄悄关掉（Default 是 false），prompt 写成数字等于把自定义提示词换回出厂词。
// 这类补丁现在多由 agent 自己 curl 发出，手滑概率远高于人填表单，必须 400 明说，
// 不能"接受但改错"。
var typeChecks = map[string]struct {
	chk  func(interface{}) bool
	want string
}{
	"enabled": {func(v interface{}) bool { _, ok := v.(bool); return ok }, "布尔 true/false"},
	"prompt":  {func(v interface{}) bool { _, ok := v.(string); return ok }, "字符串"},
	// send_thinking_back 写成 "false"（字符串）会被 applyMap 丢掉该键、落回 Default() 的 true——
	// 正是 typeChecks 要挡的"接受但改错"。
	"send_thinking_back": {func(v interface{}) bool { _, ok := v.(bool); return ok }, "布尔 true/false"},
	// search.roots：类型错会被 applyMap 丢掉该键、静默回落默认根，只有 stderr 一行警告——
	// 与"接受后再偷偷改写"同类（配置里写字符串，生效的是**默认根**——applyMap 以 Default()
	// 为底，类型错只丢这一个键），所以当场拒绝。
	"roots": {func(v interface{}) bool {
		l, ok := v.([]interface{})
		if !ok {
			return false
		}
		for _, x := range l {
			if _, ok := x.(string); !ok {
				return false
			}
		}
		return true
	}, "字符串数组（每行一个绝对路径）"},
}

// webui 静态脚本（2026-09-09 marked；2026-10-19 加 sanitize；2026-12-31 改为嵌入二进制）：
// 本地化，不依赖 CDN。404 只在构建漏了嵌（新增资源没进 //go:embed）时出现，
// 前端 md() 会回退纯文本，页面不崩。
func (ap *App) handleWebuiAsset(w http.ResponseWriter, r *http.Request, name string) {
	// name 是代码里的常量（不是请求参数），不存在穿越；safeName 再挡一道以防将来改成动态
	if !safeName(name) {
		http.NotFound(w, r)
		return
	}
	data, err := webui.FS.ReadFile(name)
	if err != nil {
		w.WriteHeader(404)
		_, _ = io.WriteString(w, name+" 未嵌入（构建漏了 //go:embed）")
		return
	}
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

// ---------- 工具函数 ----------

// authOK API 访问校验（2026-12-24，主人定：Host 白名单换成 token，不留双通道）：
// 所有端点都要 `Authorization: Bearer <server.auth_token>`，恒定时间比较。
//
// 为什么这比原来的 Host/Origin 两道更强，而不只是换个写法：原来只拦写请求，GET 完全
// 不设防——任意网页用轮询/SSE 就能读走本机活动；而跨站脚本发不出带 Authorization 的
// 请求（自定义头要先过 preflight，我们不发 CORS 头就过不了）。
// 没有 TLS：token 在局域网明文跑，它把"能连上就能调"变成"知道令牌才能调"，不是加密。
// webuiOpenPaths：浏览器渲染页面本身要发出去的 GET —— 页面、图标、页面加载的两个 JS。
// 浏览器对导航/子资源请求不会带自定义头，所以它们要不了令牌；发的是代码，不含会话内容。
// 数据端点一个都不在这里（含 /health）。新增 WebUI 静态资源要同时加这里：
// TestWebuiPathsStayOpen 会扫真页里的 src/href 引用，逐个要求无头可达，
// 漏登记就在对应那条上红（图片类同样是 401，只是页面上不报错）。
var webuiOpenPaths = map[string]bool{
	"/":              true, // 页面本身：令牌由服务端注入页面，再由页面带给数据端点
	"/favicon.ico":   true,
	"/marked.min.js": true,
	"/sanitize.js":   true,
}

func (ap *App) authOK(r *http.Request) (int, string) {
	// 例外见 webuiOpenPaths：页面和它要加载的静态资源要能无头取到（浏览器对导航与子资源
	// 请求带不上自定义头）。第三方页面偷不走页面里的令牌：全仓不发 CORS 头，跨源既读不到
	// 响应正文、也发不出带 Authorization 的请求（preflight 就过不了）。
	// 除此之外一律要令牌，包括 /health。
	if r.Method == http.MethodGet && webuiOpenPaths[r.URL.Path] {
		return 0, ""
	}
	want := ap.state.Agent.Cfg().Server.AuthToken
	if want == "" {
		return 500, "server.auth_token 未配置（启动时应已生成并写入 config/user.json）"
	}
	got := strings.TrimSpace(r.Header.Get("Authorization"))
	if !strings.HasPrefix(got, "Bearer ") {
		return 401, "缺少 Authorization: Bearer <server.auth_token>"
	}
	if subtle.ConstantTimeCompare([]byte(strings.TrimSpace(got[len("Bearer "):])), []byte(want)) != 1 {
		return 401, "令牌不对"
	}
	return 0, ""
}

func (ap *App) handleConfigPost(w http.ResponseWriter, r *http.Request) {
	b := tryReadJSON(r)
	var patch map[string]interface{}
	if b != nil {
		patch, _ = b["patch"].(map[string]interface{})
	}
	if patch == nil || len(patch) == 0 {
		writeJSON(w, 400, map[string]interface{}{"error": `body 需为 { "patch": { "llm": {...}, ... } }`})
		return
	}
	// 段校验：只接受已知段
	known := map[string]bool{}
	for _, s := range append(append([]string{}, hotSections...), restartSections...) {
		known[s] = true
	}
	for k := range patch {
		if !known[k] {
			writeJSON(w, 400, map[string]interface{}{"error": fmt.Sprintf("未知配置段：%s（允许：%s）", k, strings.Join(knownList(), " / "))})
			return
		}
	}
	// 数值段基础校验
	for section, secVal := range patch {
		sec, ok := secVal.(map[string]interface{})
		if !ok {
			writeJSON(w, 400, map[string]interface{}{"error": fmt.Sprintf("段 %s 需为 JSON 对象", section)})
			return
		}
		for k, v := range sec {
			if tc, ok := typeChecks[k]; ok && !tc.chk(v) {
				vb, _ := json.Marshal(v)
				writeJSON(w, 400, map[string]interface{}{"error": fmt.Sprintf("%s.%s 类型非法：%s（需 %s）", section, k, string(vb), tc.want)})
				return
			}
			if kk := config.KnownKeys(section); len(kk) > 0 && !kk[k] {
				names := make([]string, 0, len(kk))
				for n := range kk {
					names = append(names, n)
				}
				sort.Strings(names)
				writeJSON(w, 400, map[string]interface{}{"error": fmt.Sprintf(
					"未知配置键：%s.%s（这一段可写：%s）", section, k, strings.Join(names, ", "))})
				return
			}
			if chk, ok := numChecks[k]; ok && !chk(v) {
				vb, _ := json.Marshal(v)
				writeJSON(w, 400, map[string]interface{}{"error": fmt.Sprintf("%s.%s 数值非法：%s", section, k, string(vb))})
				return
			}
			if section == "server" && k == "auth_token" {
				// 空令牌是单程门：运行时清空后所有请求 500，且改不回来（只能改文件重启）。
				s2, ok2 := v.(string)
				if !ok2 || s2 == "" {
					writeJSON(w, 400, map[string]interface{}{"error": "server.auth_token 需为非空字符串；清空会让本实例所有请求 500"})
					return
				}
			}
			if section == "llm" && k == "base_url" {
				s, ok2 := v.(string)
				if !ok2 || !strings.HasPrefix(s, "http") {
					writeJSON(w, 400, map[string]interface{}{"error": "llm.base_url 需为 http(s) 地址"})
					return
				}
			}
			if section == "llm" && (k == "model" || k == "api_key") {
				if _, ok2 := v.(string); !ok2 {
					writeJSON(w, 400, map[string]interface{}{"error": fmt.Sprintf("llm.%s 需为字符串", k)})
					return
				}
			}
		}
	}
	// 应用（单实例：全局 = 本实例）
	rl := applyConfigPatch(ap.state.Agent, patch, ap.state.logf)
	if rl.Reject != "" {
		writeJSON(w, 400, map[string]interface{}{"error": rl.Reject})
		return
	}
	// 落盘结果必须如实上报（2026-10-18 复查修 1）：旧实现把 AtomicWriteFile 的错误
	// 吞掉，无论成败都打"已保存并即时生效"并回 ok:true → 盘满/只读/权限变了时，
	// 用户以为改动扛得住重启，实际重启后回到旧值，且日志里查不到失败痕迹。
	// 现在：内存里确实生效了（applyConfigPatch 已做），但 saved 单独表态。
	saved := true
	var saveErr string
	if ap.hooks != nil && ap.hooks.OnConfigSaved != nil {
		if err := ap.hooks.OnConfigSaved(patch); err != nil {
			saved = false
			saveErr = err.Error()
			ap.state.logf("[config] ⚠ 配置已在内存生效，但落盘 config/user.json 失败：%s —— 重启后会回到旧值", saveErr)
		}
	}
	if saved {
		keys := make([]string, 0, len(patch))
		for k := range patch {
			keys = append(keys, k)
		}
		ap.state.logf("[config] 全局配置已保存并即时生效（落盘 config/user.json）：%s", strings.Join(keys, ", "))
	}
	resp := map[string]interface{}{"ok": true, "scope": "global", "saved": saved,
		"applied": rl.Applied, "restart": rl.Restart}
	if !saved {
		resp["save_error"] = saveErr
		resp["warning"] = "配置已在本次运行生效，但未能写入 config/user.json —— 重启后会回到旧值（原因见 save_error）"
	}
	writeJSON(w, 200, resp)
}

func (ap *App) handleIndex(w http.ResponseWriter, r *http.Request) {
	data, err := webui.FS.ReadFile("index.html")
	if err != nil {
		w.WriteHeader(503)
		_, _ = io.WriteString(w, "OkHuman WebUI 未嵌入（构建漏了 //go:embed index.html）")
		return
	}
	// 页面里的 __AUTH_TOKEN__ 换成本实例令牌：WebUI 因此零交互，而第三方网页仍然打不进来
	// （它读不到本页的令牌，也发不出带 Authorization 的跨站请求）。
	data = bytes.ReplaceAll(data, []byte("__AUTH_TOKEN__"), []byte(ap.state.Agent.Cfg().Server.AuthToken))
	// 页面里带着实例令牌，所以不许缓存：换过令牌后浏览器拿着旧页面会一路 401。
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(200)
	_, _ = w.Write(data)
}

func (ap *App) handlePromptsFileGet(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	name := r.URL.Query().Get("name")
	if a.PromptDir == "" || !safeName(name) {
		writeJSON(w, 400, map[string]interface{}{"error": "无提示词目录或文件名非法"})
		return
	}
	s, err := os.ReadFile(filepath.Join(a.PromptDir, name))
	if err != nil {
		writeJSON(w, 404, map[string]interface{}{"error": "文件不存在"})
		return
	}
	writeJSON(w, 200, map[string]interface{}{"name": name, "content": string(s)})
}

func (ap *App) handleQueue(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	ap.state.mu.Lock()
	queued := queuedTexts(ap.state.MessageQueue)
	qItems := copyQueue(ap.state.MessageQueue) // 同一把锁内取快照（锁外读队列 = 竞态）
	running := a.Lock.Running() || ap.state.ActiveDrain != nil
	ap.state.mu.Unlock()
	// 快照取一次（2026-09-14 审计修：旧代码每次迭代都调 Session() 取活引用，
	// 两次取值可能不一致——压缩删消息时索引越界 panic）
	sess := a.CM().Session()
	userSeq := 0
	for i := range sess.Messages {
		if sess.Messages[i].Role == "user" {
			userSeq++
		}
	}
	writeJSON(w, 200, map[string]interface{}{"running": running, "user_seq": userSeq,
		"queued": queued, "queued_items": qItems})
}

func (s *statusRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *statusRecorder) WriteHeader(code int) {
	s.status = code
	s.ResponseWriter.WriteHeader(code)
}

var injIDRe = regexp.MustCompile(`^inj-\d+$`)

var restartSections = []string{"server", "data", "system_prompt"} // 改后需重启进程

package server

import (
	"context"
	"fmt"
	"path/filepath"
	"time"

	"okhuman/internal/agent"
	"okhuman/internal/config"
	"okhuman/internal/types"
)

func broadcastEvent(state *AppState, e types.AgentEvent) {
	if e["type"] == "run_start" {
		state.mu.Lock()
		idx := state.RunSeq + 1
		state.RunSeq = idx
		session := int(state.Agent.SessionNo.Load())
		e["session"] = session
		e["index"] = idx
		state.mu.Unlock()
	}
	payload := fmt.Sprintf("event: %s\ndata: %s\n\n", strOf(e["type"]), jsonStr(e))
	// StartLen 必须在**取 state.mu 之前**读会话（2026-11-13 四方审计 R1）：另一条路径
	// （Manager.Compose 持 cm.mu → inject 解析失败 → onFail）要取 state.mu，两边各持一半
	// 就是死锁环，且没有超时可救。这里允许微竞：run_start 广播紧在 AddMessage(user)
	// 之前，此刻的消息数就是"本轮之前的历史长度"，与原来在锁内读的语义一致。
	startLen := 0
	if e["type"] == "run_start" && state.Agent != nil {
		startLen = len(state.Agent.CM().Session().Messages)
	}
	state.mu.Lock()
	// 轮次缓冲（重放用）：run_start 起新缓冲（round=当前 session），其间逐帧追加；
	// run_end 保留（结束后才连上的订阅者仍能重放该轮）。/reset 使 session 变化后
	// 旧缓冲因 round 不匹配自动失效。
	if e["type"] == "run_start" {
		// 注：run_msg 帧（本轮 user 消息文本）天然进缓冲——重放时随帧补发，
		// 刷新后"在跑那轮"的 user 气泡不丢，无需额外重建。
		// StartLen：run_start 广播在 AddMessage(user) 之前（agent.run 顺序），
		// 此刻的消息数即"当前轮之前的历史长度"——/history 据此截断（2026-09-19 修复：
		// 旧实现刷新时 /history 已含本轮已完成 LLM 调用的条目，重放又整轮重流 → 重复渲染）。
		state.RoundBuf = &roundBuf{Round: int(state.Agent.SessionNo.Load()), Frames: []string{payload}, StartLen: startLen}
	} else if e["type"] == "run_end" {
		// 轮次结束清缓冲（2026-09-19）：重放条件是 running，run_end 后 running=false，
		// 保留旧缓冲只会让"刚结束瞬间"的 /history 截断与无重放错配（条目丢失）。
		// run_end 帧本身已进各订阅者，清空不影响已连客户端。
		state.RoundBuf = nil
	} else if state.RoundBuf != nil && len(state.RoundBuf.Frames) < maxRoundFrames {
		state.RoundBuf.Frames = append(state.RoundBuf.Frames, payload)
	}
	state.mu.Unlock()
	// 只进内存缓冲（2026-10-18 修 B）：写 socket 由各消费者自己的 goroutine 做，
	// run 的 emit 路径上没有任何网络动作——慢客户端卡不到 run。
	state.Evt.add(payload, strOf(e["type"]))
}

// heartbeatDue 触发判定（纯函数，可测）：开关关或正在 run → 不触发；
// 距上次 run 结束 ≥ interval → 触发。interval <=0 退回默认值。
func heartbeatDue(nowMs, lastRunEndMs int64, cfg config.HeartbeatCfg, running bool) bool {
	if !cfg.Enabled || running {
		return false
	}
	mins := cfg.IntervalMinOrDefault()
	if lastRunEndMs <= 0 {
		return false // 计时基准未初始化（防御）
	}
	return nowMs-lastRunEndMs >= int64(mins)*60000
}

// runOpt 本实例的 run 选项（用户消息 / 插件经 POST /enqueue 投递共用；每轮现取最新配置）
func runOpt(a *AgentState, state *AppState) agent.RunOptions {
	cfg := a.Cfg()
	return agent.RunOptions{
		DataDir:       cfg.Data.Dir,
		ResultLimit:   cfg.Tools.ResultLimit,
		DoomWarnAfter: cfg.Doom.WarnAfter,
		FgTimeoutMS:   cfg.Tools.FgTimeoutSec * 1000,
		// 轮内搭车（2026-09-14 统一）：与 drain（runDrain）共享同一队列、splice 原子取走，
		// 携带用户追加消息 + 已 settle 后台任务的通知（同一队列、同一逻辑）。
		// 安全：本回调只在 lock.Run 内被调用（runLoop 持锁），drain 的下一轮
		// splice 只会在本轮结束后执行 → 无并发竞态。
		TakePendingUsers: func() []types.QueuedMessage {
			state.mu.Lock()
			defer state.mu.Unlock()
			q := state.MessageQueue
			state.MessageQueue = nil
			return q
		},
		OnBackgroundStart: func(bg types.BackgroundStartArgs) {
			// settle → 格式化通知 → push 进消息队列 + 唤醒 drain（2026-09-14：
			// 与用户追加消息同一队列、同一逻辑）。闭包按引用捕获 a/state，
			// /reset 后自然指向新 agent/配置。
			bg.OnSettled = func(t *types.PendingBackgroundTask) {
				cfg := a.Cfg()
				notice := a.Agent().FormatBackgroundNotice(t, agent.RunOptions{
					ResultLimit: cfg.Tools.ResultLimit,
					DataDir:     cfg.Data.Dir,
				})
				_, _ = enqueueAndWake(state, a, notice, types.QueueKindBGNotice, makeOnEvent(state, a))
			}
			a.BG().OnBackgroundStart(bg)
		},
	}
}

// ---------- 空闲心跳（2026-10-17 用户定） ----------

// heartbeatStatus /status 里的心跳可观测字段：开关、阈值、上次 run 结束时刻、
// 当前已空闲多久、下次预计触发时刻（running 时 next_due 按"正在 run 不计时"
// 语义给 null——真实下次取决于本轮何时结束）。
func heartbeatStatus(cfg config.HeartbeatCfg, lastRunEndMs int64, running bool) map[string]interface{} {
	mins := cfg.IntervalMinOrDefault()
	out := map[string]interface{}{
		"enabled":         cfg.Enabled,
		"interval_min":    mins,
		"last_run_end_ms": lastRunEndMs,
		"idle_ms":         time.Now().UnixMilli() - lastRunEndMs,
	}
	if running || !cfg.Enabled {
		out["next_due_ms"] = nil
	} else {
		out["next_due_ms"] = lastRunEndMs + int64(mins)*60000
	}
	return out
}

// StartHeartbeat 起空闲心跳巡检：每 heartbeatTickMS 检查一次，满足 heartbeatDue
// → 把心跳提示词经 enqueueAndWake 入队并唤醒 drain——与后台完成通知、/enqueue
// 完全同一条路径（串行锁 / 事件广播 / 落盘 / 压缩全部复用，不另起 run 通道）。
//
// 触发即把 LastRunEnd 置为当前时刻：同一空闲期不会反复入队；随后本轮 run 结束时
// runDrain 再刷新为结束时刻。配置每 tick 现取（COW）→ WebUI 改开关/间隔/提示词
// 无需重启进程。返回 stop 停表（进程常驻，一般不调用）。
func StartHeartbeat(state *AppState, a *AgentState) func() {
	return startHeartbeat(state, a, heartbeatTickMS)
}

// startDrain 启动（或取现有）drain：「查 ActiveDrain + 置位 + 起 goroutine」
// 在 state.mu 内原子完成。enqueueAndWake 入队后调用它；runDrain 的错误恢复路径
// 也直接调它（不追加新消息）——否则一条消息失败，其余的就会一直等到下一次
// /enqueue / 心跳 / 后台 settle 才被取走（心跳出厂关 → 可能没人取）。
func startDrain(state *AppState, a *AgentState, onEvent func(types.AgentEvent)) *drainHandle {
	state.mu.Lock()
	if state.ActiveDrain != nil {
		h := state.ActiveDrain
		state.mu.Unlock()
		return h
	}
	h := &drainHandle{done: make(chan struct{})}
	state.ActiveDrain = h
	state.mu.Unlock()
	go func() {
		defer close(h.done)
		// run panic 隔离：运行前恢复当前消息，运行后不重放；ActiveDrain 总会摘除。
		_, _, err := runDrain(state, a, h, onEvent)
		if err != nil {
			// 错误广播只在此处发生一次（drain 层，2026-08-31 修）：多个入口
			// 共享同一 drain，若各自广播 → 错误卡重复出现。
			broadcastEvent(state, types.AgentEvent{"type": "error", "message": "队列处理失败：" + err.Error()})
		}
	}()
	return h
}

// enqueueAndWake 入队，再唤醒（或取现有）drain。
// kind 决定入会话角色；空 kind 按普通用户消息处理。
func enqueueAndWake(state *AppState, a *AgentState, msg string, kind string, onEvent func(types.AgentEvent)) (*drainHandle, int) {
	if kind == "" {
		kind = types.QueueKindUser
	}
	state.mu.Lock()
	queuedBefore := len(state.MessageQueue)
	state.MessageQueue = append(state.MessageQueue, types.QueuedMessage{Text: msg, Kind: kind})
	state.mu.Unlock()
	return startDrain(state, a, onEvent), queuedBefore
}

// injectDir 附件侧车目录（<data.dir>/inject）。此前七处各自拼一遍这个布局，
// 换目录名就得改七处（2026-11-12 归并）。
func injectDir(dataDir string) string {
	return filepath.Join(dataDir, "inject")
}

// injectDirOf 取当前生效配置下的侧车目录（COW：读到的永远是完整一致的快照）。
func (ap *App) injectDirOf() string {
	return injectDir(ap.state.Agent.Cfg().Data.Dir)
}

// logRunEvent run 事件里的 doom/bg 记录（所有入口统一）
func logRunEvent(a *AgentState, e types.AgentEvent) {
	switch e["type"] {
	// doom_warn 事件已随容器化废弃（警告正文在 system_notice 的 tool 侧，聊天里看得见）。
	// 强停仍记日志：会话里虽然也有那对容器，但这条事件带**被停的工具名与时刻**，
	// /status 的 DoomLog 要的是本会话内可统计、且不依赖前端渲染（/reset 会清 DoomLog，
	// 所以它不是跨会话的历史）。warn 不改变本轮状态、正文又已在会话侧，故只留会话那一份（小邻）。
	case "doom_stop":
		a.logMu.Lock()
		a.DoomLog = append(a.DoomLog, DoomLogEntry{At: time.Now().UnixMilli(), Kind: "stop", Detail: strOf(e["detail"])})
		a.logMu.Unlock()
	case "bg_start":
		a.logMu.Lock()
		a.DoomLog = append(a.DoomLog, DoomLogEntry{At: time.Now().UnixMilli(), Kind: "warn", Detail: fmt.Sprintf("工具 %s 前台超时转后台（call %s）", strOf(e["tool_name"]), strOf(e["call_id"]))})
		a.logMu.Unlock()
	}
}

// makeOnEvent 本实例的统一事件回调：记日志（doom/bg）+ 广播给所有 /events 订阅者。
// 所有 run 入口（/enqueue 排空 / 定时任务触发）共用。
func makeOnEvent(state *AppState, a *AgentState) func(types.AgentEvent) {
	return func(e types.AgentEvent) {
		logRunEvent(a, e)
		broadcastEvent(state, e)
	}
}

// copyQueue 复制队列快照，避免与后续 append 共享底层数组。
func copyQueue(qs []types.QueuedMessage) []types.QueuedMessage {
	if len(qs) == 0 {
		return nil
	}
	return append([]types.QueuedMessage(nil), qs...)
}

// queuedTexts 队列条目的正文投影：对外 JSON（/queue、/events hello）里的
// queued 一直是字符串数组，这里把内部结构挡住——qq-channel / voice-chat /
// webui 读到的字节不变。空队列返回 nil（与旧 append([]string(nil), ...) 同
// 行为，JSON 里是 null 不是 []）。
func queuedTexts(qs []types.QueuedMessage) []string {
	if len(qs) == 0 {
		return nil
	}
	out := make([]string, 0, len(qs))
	for _, q := range qs {
		out = append(out, q.Text)
	}
	return out
}

// runBatch 在运行锁内执行一条队列消息。
func runBatch(a *AgentState, opt agent.RunOptions, m types.QueuedMessage, onEvent func(types.AgentEvent)) (string, error) {
	opt.OnEvent = onEvent
	opt.Kind = m.Kind
	return a.Agent().Run(context.Background(), m.Text, opt)
}

// runDrain 逐条排空队列；运行前 panic 恢复当前消息，运行后错误不重放。
func runDrain(state *AppState, a *AgentState, h *drainHandle, onEvent func(types.AgentEvent)) (reply string, elapsed int64, err error) {
	started := time.Now()
	msgRestored := false
	defer func() {
		if r := recover(); r != nil {
			state.mu.Lock()
			if state.ActiveDrain == h {
				state.ActiveDrain = nil
			}
			rest := len(state.MessageQueue) > 0
			state.mu.Unlock()
			// 运行前 panic 把原消息恢复回了队列头：再唤醒会在同一条上死转
			//（确定性 panic 重试也修不好），留给下一个外部入口；已消费则剩余消息仍需有人取。
			if rest && !msgRestored {
				startDrain(state, a, onEvent)
			}
			err = fmt.Errorf("run panic（已隔离）：%v", r)
		}
	}()
	for {
		var m types.QueuedMessage
		var hasMsg bool
		var runErr error
		runStarted := false
		a.Lock.Run(func() error {
			defer func() {
				if r := recover(); r != nil {
					state.mu.Lock()
					if hasMsg && !runStarted {
						state.MessageQueue = append([]types.QueuedMessage{m}, state.MessageQueue...)
						msgRestored = true
					}
					state.mu.Unlock()
					panic(r)
				}
			}()
			state.mu.Lock()
			if len(state.MessageQueue) == 0 {
				if state.ActiveDrain == h {
					state.ActiveDrain = nil
				}
				state.mu.Unlock()
				return nil
			}
			m = state.MessageQueue[0]
			state.MessageQueue = state.MessageQueue[1:]
			hasMsg = true
			state.mu.Unlock()
			opt := runOpt(a, state)
			runStarted = true
			r, err := runBatch(a, opt, m, onEvent)
			if err == nil {
				reply = r
			}
			runErr = err
			return err
		})
		state.LastRunEnd.Store(time.Now().UnixMilli())
		if !hasMsg {
			break
		}
		if runErr != nil {
			state.mu.Lock()
			if state.ActiveDrain == h {
				state.ActiveDrain = nil
			}
			rest := len(state.MessageQueue) > 0
			state.mu.Unlock()
			// 失败的消息已消费（不重放），但剩下的不该等下一个入口：
			// 再醒一个 drain（若别处刚醒了一个，startDrain 返回现有的）。
			if rest {
				startDrain(state, a, onEvent)
			}
			return reply, time.Since(started).Milliseconds(), runErr
		}
	}
	return reply, time.Since(started).Milliseconds(), nil
}

// startHeartbeat 实现体（tickMS 可注入：生产 30000，测试用毫秒级以便断言）。
func startHeartbeat(state *AppState, a *AgentState, tickMS int) func() {
	if tickMS <= 0 {
		tickMS = heartbeatTickMS
	}
	t := time.NewTicker(time.Duration(tickMS) * time.Millisecond)
	go func() {
		for range t.C {
			hb := a.Cfg().Heartbeat
			if !hb.Enabled {
				continue
			}
			now := time.Now().UnixMilli()
			state.mu.Lock()
			running := a.Lock.Running() || state.ActiveDrain != nil
			last := state.LastRunEnd.Load()
			state.mu.Unlock()
			if !heartbeatDue(now, last, hb, running) {
				continue
			}
			state.LastRunEnd.Store(now)
			state.logf("[heartbeat] 空闲 %d 分钟无 run → 主动开启一轮（阈值 %d 分钟）",
				(now-last)/60000, hb.IntervalMinOrDefault()) // 走 logf：只进 stderr 的话，"为什么突然自己动起来"在 okhuman.log 里查不到（二轮 B3）
			// 心跳是 assistant 来源，只在空闲时起新轮。
			enqueueAndWake(state, a, hb.Prompt, types.QueueKindHeartbeat, makeOnEvent(state, a))
		}
	}()
	return t.Stop
}

package background

// 后台工具任务编排（§7.3，2026-08-25 定；2026-09-14 统一：与用户追加消息同一队列、
// 同一逻辑；2026-08-31 的"纯搭车不自唤醒"被取代——没车时作为新消息发下一轮）。
//
// 与运行锁（RunLock）配合：所有 run（用户消息 / 后台通知 / 定时任务）串行执行，
// 避免并发写上下文。双向通知：
//   - 转后台时：agent 已立即回填"已转后台"的 tool 消息（模型不必傻等）；
//   - 后台 settle 时：调 OnSettled 回调（server.runOpt 接线）→ 格式化成
//     "（系统通知：后台任务完成…）"→ push 进实例消息队列（与用户追加消息
//     同一条队列）+ 唤醒 drain。两条消费路径，均不抢 LLM：
//       1) 有车（本轮在跑）：轮内搭车——工具循环中每次 LLM 调用之前被
//          takePendingUsers 取走，与当批工具结果同车注入，纯追加：不加
//          LLM 调用、不加 KV 缓存代价（已缓存前缀不变）；
//       2) 没车：drain 逐条发新轮，role 由 QueueKind 映射。
//   - 任务表保留已 settle 任务直到 /reset（/backgrounds 可见性）；入库
//     Result 截到 256KB 封顶，防长会话堆大结果。
//   RunLock 的 running 保留（运行串行 + 事件广播判 running 用）。等空闲那套机制已删：
//   真做优雅退出时，drain 要与它第一个消费者（带时限的 SIGTERM 接线）进同一个 diff（小和）。

import (
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"okhuman/internal/types"
)

// RunLock 运行锁：串行执行 run（同 agent 内互斥，避免并发写上下文）
// RunLock 串行化 agent 轮。语义备注：不是 FIFO——新来者在 mu 内看到
// running==false 就直接拿走，已 park 的等待者醒来还要再判；某个等待者要饿死
// 需要源源不断的新来者，实际不可达（2026-12-30 交叉复核）。
type RunLock struct {
	mu      sync.Mutex
	running bool
	wait    chan struct{} // 容量 1 的令牌：持锁者释放后交给下一个等待者
}

// NewRunLock 新建运行锁
func NewRunLock() *RunLock {
	return &RunLock{wait: make(chan struct{}, 1)}
}

// Running 是否有 run 在执行。与取/还锁同一把锁：不存在「令牌已到手、标志未置位」
// 的观察窗（2026-12-30 审计：旧实现在两动作之间，Running() 会读成 false，
// /status 与 drain 的「有车/没车」判定可能误判）。
func (l *RunLock) Running() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.running
}

// Run 排队执行 fn；返回 fn 的结果/错误，排队本身永不丢（上一个 run 即使失败也继续）。
//
// 置位与取锁在同一把锁内原子完成；释放动作全部在 defer 内（2026-10-18 健壮性修：
// 旧实现把「running=false + 归还令牌」写在 fn() 之后，fn panic 时整段被跳过 →
// 令牌永久占住、running 恒 true，此后所有 run 永久阻塞，实例只能重启）。
// fn 执行期间**不持有** l.mu：fn 内部会拿 state.mu（takePendingUsers），而
// /queue handler 是 state.mu→l.mu 的锁序，两边交错就死锁。
// 这里不 recover——保持「panic 由上层统一隔离并报错」的既有语义，只保证锁一定归还。
func (l *RunLock) Run(fn func() error) error {
	for {
		l.mu.Lock()
		if !l.running {
			l.running = true
			l.mu.Unlock()
			break
		}
		l.mu.Unlock()
		<-l.wait // 令牌只由释放者发出（且带缓冲），不会丢唤醒
	}
	defer func() {
		l.mu.Lock()
		l.running = false
		if len(l.wait) == 0 {
			l.wait <- struct{}{}
		}
		l.mu.Unlock()
	}()
	return fn()
}

// BackgroundOrchestrator 后台任务编排：注册任务 + settle 检测 + 通知入队。
// settle 时经任务自带的 OnSettled 回调（runOpt 接线）把通知 push 进消息
// 队列——本结构体只管任务状态，不碰队列（队列属 server 层）。
type BackgroundOrchestrator struct {
	mu    sync.Mutex
	tasks map[string]*types.PendingBackgroundTask
}

// NewOrchestrator 新建编排器
func NewOrchestrator() *BackgroundOrchestrator {
	return &BackgroundOrchestrator{tasks: map[string]*types.PendingBackgroundTask{}}
}

// maxStoredResultBytes 任务表内 Result 的存储上限（256KB）：通知入队用的是
// 完整结果（由 server 格式化），表里只留截断副本供 /backgrounds 查看。
const maxStoredResultBytes = 256 * 1024

// OnBackgroundStart 注册任务并挂 settle 检测；结果到达后调 a.OnSettled 通知入队。
func (o *BackgroundOrchestrator) OnBackgroundStart(a types.BackgroundStartArgs) {
	t := &types.PendingBackgroundTask{
		CallID:     a.CallID,
		ToolName:   a.ToolName,
		StartedAt:  a.StartedAt,
		DurationMs: 0,
		OK:         false,
		Result:     "",
	}
	o.mu.Lock()
	o.tasks[a.CallID] = t
	o.mu.Unlock()
	go func() {
		outcome := <-a.Promise
		now := time.Now().UnixMilli()
		o.mu.Lock()
		cur, exists := o.tasks[a.CallID]
		if exists {
			cur.Settled = true
			// 成败看字段，不看文本（2026-10-25）：旧实现是
			// !strings.HasPrefix(result, tools.ToolFailPrefix)，等于把成败编进
			// 文案再反推——后台命令的输出恰好以"工具执行失败: "开头（grep 日志、
			// sed 取首行、脚本自己打印这句话）就被判成失败，通知写"已失败"而正文
			// 其实是好结果，agent 于是重跑同一条命令（重复下载/重启/覆盖文件）。
			// OK 的语义边界不变：bash 退出码非 0 仍是 OK=true（工具层没炸）。
			cur.OK = outcome.OK
			cur.Result = outcome.Text
			cur.DurationMs = now - a.StartedAt
		}
		o.mu.Unlock()
		if !exists {
			return
		}
		// settle → 通知入队（2026-09-14：与用户追加同一队列、同一逻辑）。
		// 回调在 o.mu 外调用——回调链是 入队→drain→lock.Run，避免重入死锁。
		if a.OnSettled != nil {
			a.OnSettled(cur)
		}
		o.mu.Lock()
		if len(cur.Result) > maxStoredResultBytes {
			cur.Result = capBytes(cur.Result, maxStoredResultBytes) + "\n[已截断]"
		}
		o.mu.Unlock()
	}()
}

// capBytes 截到 n 字节并保证合法 UTF-8；非法字节直接删除，别退回逐字节剥（O(n²)）。
func capBytes(s string, n int) string {
	if len(s) > n {
		s = s[:n]
	}
	if utf8.ValidString(s) {
		return s
	}
	return strings.ToValidUTF8(s, "")
}

// Snapshot 全部任务（含未完成）—— /backgrounds 端点用
func (o *BackgroundOrchestrator) Snapshot() []types.PendingBackgroundTask {
	o.mu.Lock()
	defer o.mu.Unlock()
	out := make([]types.PendingBackgroundTask, 0, len(o.tasks))
	for _, t := range o.tasks {
		out = append(out, *t)
	}
	return out
}

// Count 任务总数（含未完成）
func (o *BackgroundOrchestrator) Count() int {
	o.mu.Lock()
	defer o.mu.Unlock()
	return len(o.tasks)
}

// Clear 清空（会话重置时调用）
func (o *BackgroundOrchestrator) Clear() {
	o.mu.Lock()
	o.tasks = map[string]*types.PendingBackgroundTask{}
	o.mu.Unlock()
}

package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/inject"
	"okhuman/internal/persist"
	"okhuman/internal/types"
)

func (ap *App) handleEventsPoll(w http.ResponseWriter, r *http.Request) {
	s := -1
	if q := r.URL.Query().Get("since"); q != "" {
		if n, err := strconv.Atoi(q); err == nil {
			s = n
		}
	}
	bs, latest, gap, _ := ap.state.Evt.takeSince(s, maxPollBatches)
	if bs == nil {
		bs = []eventBatch{}
	}
	ap.state.mu.Lock()
	running := ap.state.Agent.Lock.Running() || ap.state.ActiveDrain != nil
	ap.state.mu.Unlock()
	writeJSON(w, 200, map[string]interface{}{
		"batches": bs, "latest": latest, "gap": gap, "running": running,
	})
}

// ---------- /events：常驻事件广播（2026-08-31 方案A） ----------
// 订阅本实例的全部 run 事件（run_start/delta/tool_*/done/…）。前端一个常驻
// EventSource，刷新/重开页面后续接——不再丢"刷新瞬间正在流式那轮"的显示。
// handleEvents SSE 常驻事件流（QQ 桥 / voice-chat 等外部消费者的通道，
// **协议字节级不变**：同样的 event:/data: 帧、同样的 hello 与本轮重放）。
//
// 2026-10-18 健壮性修 B：写 socket 从 run 的 goroutine 挪到**本 handler 自己的
// goroutine**——run 只把帧放进 state.Evt 内存缓冲，这里按节奏从缓冲取、往本连接
// 写。慢客户端只会卡住自己这个 handler，卡不到 run（旧实现里 run 直接写 socket：
// 一个挂起的标签页能让本轮被判空闲超时；压缩更会被连累——累计 5 次空闲重试后触发
// 硬截断，最老一批上下文没有 summary 就没了）。
// 不踢客户端：本连接落后超过缓冲窗口时，缺口由 /history 兜底（QQ 桥本来就有
// /history 兜底轮询）。
func (ap *App) handleEvents(w http.ResponseWriter, r *http.Request) {
	a := ap.state.Agent
	conn := newSSE(w)
	if !conn.flushable {
		ap.state.logf("[sse] 响应不支持 Flush（中间件未转发？）：事件可能延迟送达")
	}
	ap.state.mu.Lock()
	queued := queuedTexts(ap.state.MessageQueue)
	qItems := copyQueue(ap.state.MessageQueue)
	running := a.Lock.Running() || ap.state.ActiveDrain != nil
	session := int(a.SessionNo.Load())
	bgPending := a.BG().Count()
	var roundFrames []string
	if running && ap.state.RoundBuf != nil && ap.state.RoundBuf.Round == session {
		roundFrames = append([]string(nil), ap.state.RoundBuf.Frames...)
	}
	ap.state.mu.Unlock()
	conn.write(fmt.Sprintf("event: hello\ndata: %s\n\n", jsonStr(map[string]interface{}{
		"session":      session,
		"running":      running,
		"queued":       queued,
		"queued_items": qItems,
		"bg_pending":   bgPending,
	})))
	// 重放：优先走事件缓冲（原子、含尚未发车的帧）；本轮开头已被窗口挤掉时
	// 回退 RoundBuf 整轮重放（保住"长轮中途重订也能补全本轮"的旧语义）。
	// 重放内容与游标起点必须同一次上锁：takeSince 已把最新发车号随批次一起返回
	// （同一临界区）；若另调 latestSeq，两次取锁之间发车的批次会被本连接跳过
	// （游标已越过它，内容却没重放）。
	bs, cur, _, fromRoundStart := ap.state.Evt.takeSince(-1, 0)
	if len(bs) > 0 && fromRoundStart {
		conn.write(joinFrames(bs))
	} else {
		for _, f := range roundFrames {
			conn.write(f)
		}
	}
	tick := time.NewTicker(eventPollTick)
	defer tick.Stop()
	ping := time.NewTicker(5 * time.Second)
	defer ping.Stop()
	for {
		select {
		case <-r.Context().Done():
			conn.close()
			return
		case <-ping.C:
			conn.write(": ping\n\n") // 保活：外部消费者靠周期性数据判活
			continue
		case <-tick.C:
		}
		got, _, _, _ := ap.state.Evt.takeSince(cur, 0)
		if len(got) == 0 {
			continue
		}
		conn.write(joinFrames(got))
		cur = got[len(got)-1].Seq
	}
}

// stripAllInjects 剥掉全部外部注入附件：逐个把侧车永久回写成文本提示 + 清解析器缓存
// + 同步侧栏字节数。两个入口共用：POST /strip-injects（只剥附件）与 POST /hard-truncate
// （2026-12-14 主人定 C：一次点完"附件卡住我"和"上下文太长"两件）。
func (ap *App) stripAllInjects() (stripped, failed []string) {
	dir := ap.injectDirOf()
	files, _ := filepath.Glob(filepath.Join(dir, "inj-*.json"))
	stripped = make([]string, 0, len(files))
	failed = make([]string, 0)
	for _, f := range files {
		id := strings.TrimSuffix(filepath.Base(f), ".json")
		if !injIDRe.MatchString(id) {
			continue
		}
		ok, err := inject.StripSidecar(dir, id)
		if err != nil {
			failed = append(failed, id+": "+err.Error())
		} else if ok {
			stripped = append(stripped, id)
		}
		ctxmgr.ClearResolverCacheEntry(id)
	}
	// 侧车字节变了，附件列表同步（否则侧栏显示的还是原图大小）
	ap.state.mu.Lock()
	for i := range ap.state.Injects {
		if ap.state.Injects[i].Bytes > 0 {
			ap.state.Injects[i].Bytes = inject.InjectFileSize(dir, ap.state.Injects[i].ID)
		}
	}
	n := len(ap.state.Injects)
	ap.state.mu.Unlock()
	if len(failed) > 0 {
		ap.state.logf("[inject] 手动剥离附件：成功 %d 个，失败 %d 个：%s", len(stripped), len(failed), strings.Join(failed, "; "))
	} else {
		ap.state.logf("[inject] 手动剥离附件 %d 个（会话登记 %d 个）→ 侧车回写文本提示，后续调用不再发原内容", len(stripped), n)
	}
	return stripped, failed
}

// handleStripInjects 手动剥离全部注入附件：逐个把侧车永久回写成文本提示 +
// 清解析器缓存 → 后续 compose 不再发原附件内容（永久，不是本轮请求级）。
// run 进行中**允许**：坏附件卡住 run 时这正是自救路径，且它只改"引用解析出什么"，
// 不动会话结构（不增删消息 → 无索引漂移）。
func (ap *App) handleStripInjects(w http.ResponseWriter, r *http.Request) {
	stripped, failed := ap.stripAllInjects()
	writeJSON(w, 200, map[string]interface{}{"ok": true, "stripped": stripped, "count": len(stripped), "failed": failed})
}

// ---------- /reset：新会话 ----------

func (ap *App) injectInFlight(id string) bool {
	ap.state.mu.Lock()
	defer ap.state.mu.Unlock()
	return ap.state.injectInFlight[id]
}

// registerInject 登记一个附件：清掉"会话里已无引用"的旧侧车 → 分配 id → 写侧车 → 记入附件列表。
// 它**不碰会话**：谁插消息由调用方决定。外部 HTTP `/inject` 已取消；
// 看图工具把 id 交回 agent，由工具循环并入同一条 tool 消息的 content parts。
func (ap *App) registerInject(parts []types.ContentPart, note string) (string, error) {
	dir := ap.injectDirOf()
	// 先无锁扫描（2026-09-14 审计修：旧实现在 state.mu 内调 sessionHasInjectRef
	// （取 cm.mu）→ 锁序 state.mu→cm.mu；而 compose 侧 resolve 失败回调是
	// cm.mu→state.mu → 反向锁序，并发附件登记与在飞 run 可死锁。现在扫描
	// 全程不持 state.mu，两个方向都断）
	ap.state.mu.Lock()
	pending := append([]InjectInfo(nil), ap.state.Injects...)
	ap.state.mu.Unlock()
	// 只记下要摘除的 ID，不回写快照：并发的另一次附件登记 可能在这中间加过附件，
	// 回写快照会把别人刚加的那条抹掉（2026-11-13 第四轮 A2：16 路并发只剩 8 条）。
	dropped := make(map[string]bool)
	for _, x := range pending {
		if ap.injectInFlight(x.ID) || sessionHasInjectRef(ap.state.Agent.CM(), x.ID) {
			continue
		}
		// 预算修复（2026-09-12 破案）：只清"会话里已无引用"的侧车（被压缩吃掉的附件留着就是永久占用）
		inject.DropInjectFile(dir, x.ID)
		dropped[x.ID] = true
	}
	ap.state.mu.Lock()
	ap.state.InjectSeq++ // 序号只增；列表的摘除按 ID 在同一次锁里做（A2）
	id := fmt.Sprintf("inj-%d", ap.state.InjectSeq)
	if ap.state.injectInFlight == nil {
		ap.state.injectInFlight = map[string]bool{}
	}
	ap.state.injectInFlight[id] = true // 在飞：别的并发请求这一轮不许扫掉它
	n := len(ap.state.Injects)
	overLimit := n > INJECT_MAX
	ap.state.mu.Unlock()
	if overLimit {
		ap.state.logf("[inject] 活跃附件 %d 超软上限 %d（引用仍在会话，保留不清）", n, INJECT_MAX) // 走 state.logf：只写 stderr 的话，生产上查 okhuman.log 看不到这条
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		ap.settleInject(id) // 三条失败路径都要撤在飞标记：留着它，这个 id 永远不会被清扫（一轮 C1 的"修它要加东西"已不成立，二轮 A3）
		return "", fmt.Errorf("inject 目录创建失败：%w", err)
	}
	// 侧车保持紧凑 JSON（compose 会读它，且下面要记字节数），但序列化错误不再吞掉。
	payload, err := json.Marshal(parts)
	if err != nil {
		ap.settleInject(id)
		return "", fmt.Errorf("侧车序列化失败：%w", err)
	}
	if err := persist.WritePath(filepath.Join(dir, id+".json"), string(payload)); err != nil {
		ap.settleInject(id)
		return "", fmt.Errorf("侧车写入失败：%w", err)
	}
	var notePtr *string
	if note != "" {
		notePtr = &note
	}
	ap.state.mu.Lock()
	cur := ap.state.Injects
	if len(dropped) > 0 {
		next := make([]InjectInfo, 0, len(cur))
		for _, x := range cur {
			if !dropped[x.ID] {
				next = append(next, x)
			}
		}
		cur = next
	}
	ap.state.Injects = append(cur, InjectInfo{ID: id, Bytes: len(payload), CreatedAt: time.Now().UnixMilli(), Note: notePtr})
	ap.state.mu.Unlock()
	// 在飞标记**不在这里**撤。2026-12-20 我把它挪到过这里，结果 TestConcurrentInjectKeepsAll
	// 三次挂两次（12 路并发只剩 10–11 条）：并发的另一路扫描会落在"本条已登记、引用还没进会话"
	// 的窗口里把它当垃圾扫掉。撤的时机必须是"引用已进会话"，见 settleInject。
	return id, nil
}

// settleInject 在引用已经写进会话之后撤下在飞保护：此后这条侧车按“会话里是否还有引用”判清扫，
// 被压缩吃掉的会被回收，不会永久占着。内置 view_image 由 agent 经 tools.SettleInject 回来。
func (ap *App) settleInject(id string) {
	ap.state.mu.Lock()
	delete(ap.state.injectInFlight, id)
	ap.state.mu.Unlock()
}

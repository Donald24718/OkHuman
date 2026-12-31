package context

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"okhuman/internal/textutil"
	"okhuman/internal/types"
)

// 状态层：把若干文本文件注册进上下文，让「文档本身」而不是「我某一次读它的输出」
// 成为长期在场的事实。与附件（内部侧车登记）的根本区别：附件是一次性快照、进压缩输入；
// 状态层是被管理的长期项，由本模块决定它在上下文里的表示。
//
// 三条语义（规格由 xhy 定，2026-11-29）：
//  1. 注册表是唯一真相，随会话落盘（读侧在 persist，别只改写侧）。上限：同时
//     StateMaxFiles 个、单文件 StateMaxChars 字符，超了就报错，不隐式淘汰也不截断。
//  2. 压缩之前一切变化都只是往消息流**追加**：新增注入全文、改动注入新全文、
//     取消注入只追加一条「作废」。绝不回写历史消息——纯 append 才保得住 KV 前缀。
//     旧版本因此仍在历史里（付着 token），新注入的那份自己声明优先。
//  3. 压缩时状态注入项**不进压缩输入**（它是外部文件的内容，不是本次会话的经历），
//     并随被压批次删除；压完按注册表重建一份全文快照，位置在所有历史之前。
//     之后再改动，又回到 2 的增量语义——压缩点之后快照会过期，直到下次压缩。
//
// 「上下文里已经有什么」只由内存里的 synced 记（路径 → 已注入内容的哈希，或下面三个
// 哨兵）。它不持久化：重启后由注册表里「进过快照」的那版哈希接上，欠着的「已取消注入」
// 由历史本身认回来（见 Restore）。
//
// ref.Hash 的语义（小邻 A2 第二轮把它掰正了）：「上下文里此刻有的是哪一版」，空串 =
// 上下文里没有它的正文。所以三处都要写它：注入成功 = 当前哈希；读不到 / 超上限 = 空；
// 快照重建带进正文 = 当前哈希，没带 = 空。重启时按它接上内存台账（见 Restore），
// 于是"没压过缩的新会话重启"不会把同一份全文再注一遍——那是常态，不是边角。
//
// 一条边界：在册文件必须在本地盘上。SyncState 与快照重建要在锁内读文件，挂死的路径会把
// 整条会话变更路径卡住（小影 A3）。真要跨机器，先把文件同步到本地再注册。
// list / GET /state 不在锁内读盘（上限放大后锁内读几个 MB 会卡住消息路径，小邻 B2）。

// 状态层两个上限的默认值。生产路径上 cfg 来自 server 读配置，config.Load 已按
// config.Default() 填过；这里的兜底只服务手工构造 Cfg 的调用方。两包各留一份是分层选择
// （不是被迫：config→persist→types 不回指 context，真 import 也不成环）——不让 context 依赖
// 配置包；代价是数字有两份，一致性由 state_defaults_test.go 钉死。
const (
	DefaultStateMaxFiles = 10
	DefaultStateMaxChars = 10000
)

// StateMarker 标记一条「状态层注入项」消息。与 SummaryMarker 同族：前缀即身份，
// 不做额外标记字段。
const StateMarker = "[状态层]"

// synced 的两个哨兵值（不是合法哈希，哈希是 64 位十六进制）。
const (
	stateSyncUnreadable = "#unreadable"
	stateSyncOversize   = "#oversize"
)

func stateHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// stateSyncPendingVoid 第三个台账哨兵：这条路径的正文还在（重启前）历史里，但它已不在
// 注册表上，欠一句「已取消注入」。Restore 按历史把它接回来（见那里），SyncState 的
// gone 分支负责还——台账不持久化，作废意图也不能只活在内存里（小邻 N2 一轮）。
const stateSyncPendingVoid = "#void-pending"

// readStateCapped 有界读取：只为了「这份能不能进上下文」这个判断，最多读
// 4*maxChars+1 字节。判据（小邻 实测纠正了我原先写反的那句）：一个 UTF-16 code unit
// 最多对应 **3** 个 UTF-8 字节——ASCII 1、拉丁扩展 2、CJK 3，4 字节的那点是星平面、
// 在 UTF-16 里算 **两个** unit（emoji 4 字节 / 2 unit = 每 unit 2 字节）。所以紧界是
// 3*maxChars+1；这里取 4 是留一份余量，多读三分之一，换来的是"字节数 ≥ 闸 ⟹ 字符数
// 一定 > maxChars"这个方向不会因编码判断出错而失效。小黑 的边界实测也确认结论是**精确**
// 的：unit 数 ≤ maxChars 的输入字节数必 ≤ 4*maxChars < 闸，所以 complete=true 时报的是
// 准确字符数，只有真超限才落到下界措辞。
// 为什么要有界（小邻 N1）：上限原本只拦「注入」，拦不住「读与计数」本身——误注册几十 MB
// 会把整份读进内存再判。complete=false 表示没读全（此时结论只有「超上限」这一种，
// 报不出确切字符数，调用方据此措辞；StateList 的 Chars 在这种情形下是**下界**）。
func readStateCapped(path string, maxChars int) (data []byte, complete bool, err error) {
	limit := int64(maxChars)*4 + 1
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	data, err = io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return nil, false, err
	}
	return data, int64(len(data)) < limit, nil
}

// stateEntryHead 从一条状态注入项的第一行拆出「哪种变化」与「说的是哪个文件」。
// 第一行的固定形状由 stateItemText 拼出：`[状态层] <变化> · <路径>`。拆不出来就返回
// 空——宁可少认一个文件，不要把路径认错。取**第一个** ` · `：变化名是固定短词，
// 而路径里可能出现 ` · `。
func stateEntryHead(content string) (what, path string) {
	if !strings.HasPrefix(content, StateMarker+" ") {
		return "", ""
	}
	line, _, _ := strings.Cut(content, "\n")
	i := strings.Index(line, " · ")
	if i <= len(StateMarker)+1 {
		return "", ""
	}
	return line[len(StateMarker)+1 : i], strings.TrimSpace(line[i+3:])
}

// isStateContent 认状态注入项：正文以 StateMarker 开头，且只可能落在 system_notice 容器对的
// tool 半边。role 必须验 tool —— 用户正文或摘要正文恰好以这个前缀开头时不能被误认。
func isStateContent(role string, c types.Content) bool {
	return role == "tool" && strings.HasPrefix(types.AsString(c), StateMarker)
}

func isStateEntry(e types.RawEntry) bool { return isStateContent(e.Role, e.Content) }

// withoutStateEntries 把状态注入项从压缩批次里摘掉：压缩不看外部文件的内容（那是背景，
// 不是本次会话的经历）。[]types.Message 版已于 2026-12-20 审计删掉；当前只服务 RawEntry 批次。
func withoutStateEntries(msgs []types.RawEntry) []types.RawEntry {
	// 先收状态项的 call id，再把两侧一起摘：只删 tool 半边会在载荷里留下孤儿 tool 调用
	// （v10 那类 400），只删 assistant 半边会留下没有头的 result。
	ids := map[string]bool{}
	for _, e := range msgs {
		if e.Role == "tool" && isStateEntry(e) && e.ToolCallID != nil {
			ids[*e.ToolCallID] = true
		}
	}
	out := make([]types.RawEntry, 0, len(msgs))
	for _, e := range msgs {
		if e.Role == "tool" && e.ToolCallID != nil && ids[*e.ToolCallID] {
			continue
		}
		if e.Role == "assistant" && len(e.ToolCalls) > 0 {
			all := true
			for _, tc := range e.ToolCalls {
				if !ids[tc.ID] {
					all = false
					break
				}
			}
			if all {
				continue
			}
		}
		out = append(out, e)
	}
	return out
}

// normStatePath 只接受绝对路径：状态层要跨重启存活，相对路径换工作目录就找不着。
// 只做 Clean，不跟随软链——注册的是什么路径，注入时就按什么路径读、清单上也这么写。
func normStatePath(p string) (string, error) {
	if p == "" {
		return "", fmt.Errorf("path 必填（绝对路径）")
	}
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("path 必须是绝对路径（状态层要跨重启存活），得到 %q", p)
	}
	return filepath.Clean(p), nil
}

// stateHeaderOf 是一条状态注入项的第一行：让模型知道这段话是什么、以哪一版为准，
// 并且**要看的仍然是磁盘上的文件本身**（不因此就不去 cat）。
// 按 xhy 定的不加时间戳——「我手里这份是不是最新」这个判断只能靠 cat，
// 标了时间反而像个保证。
func stateHeaderOf(path string) string {
	return fmt.Sprintf("%s · %s（以下是此刻的内容）", StateMarker, path)
}

func stateSectionHeader(path string) string {
	return fmt.Sprintf("%s · %s（注册表当前内容）", StateMarker, path)
}

func stateItemText(path, what, body string) string {
	return fmt.Sprintf("%s %s · %s\n%s\n", StateMarker, what, path, body)
}

// appendStateItemLocked 往消息流末尾追加一对状态注入项（持锁调用）。同一个文件再注入
// 时也是追加新的一对，只在头部写明"这份替换此前注入的所有版本"（SyncState 按内容哈希
// 决定注不换注），并把旧的那对留在上下文里：落盘由调用方在
// 出锁后 emitPersist，压缩由 SyncState 自己决定。形状 = 一对 system_notice 容器
// （kind=state_snapshot）——会话与载荷里都不该有第二条 role=system。
func (m *Manager) appendStateItemLocked(path, what, body string) {
	m.appendNoticePairLocked(types.NoticeState, stateItemText(path, what, body))
}

// StateInfo 状态层查看结果的对外形状（工具 list / GET /state 共用）。
// Chars 每次按磁盘当前内容现算，不缓存——注册表里存哈希就够，字符数缓存会撒谎。
type StateInfo struct {
	Path    string `json:"path"`
	Chars   int    `json:"chars"`
	Missing bool   `json:"missing,omitempty"`
	// OverLimit=true 时 Chars 只是「读到上限附近为止」的下界，不是整份文件的字符数：
	// 判定超上限不需要读完（readStateCapped）。
	OverLimit bool `json:"over_limit,omitempty"`
}

// StateLimits 两个上限。cfg 一定已经被 NormalizeCfg 填过（NewManager 与 SetCfg 都走它），
// 所以这里不再二次兜底——多一处兜底就多一处默认值可能不同的地方。
// 必须持锁读：SetCfg 在 m.mu 下整struct 换掉 cfg，不持锁读就是数据竞争（同一模式在
// doCompress 的 keepWin 上 2026-11-13 A1 被 -race 抓到过一次，这是漏网）。已持锁的调用方
// （refreshStateSnapshotLocked）走 stateLimitsLocked，自己再锁一次就是死锁。
func (m *Manager) StateLimits() (files, chars int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.stateLimitsLocked()
}

func (m *Manager) stateLimitsLocked() (files, chars int) {
	return m.cfg.StateMaxFiles, m.cfg.StateMaxChars
}

// StateList 在册清单。锁内只抄注册表，读盘在锁外：上限允许 10 个 × 1 万字符（/config
// 还能调到 50 × 20 万），一次 list 最坏要读几 MB，而消息路径也要拿这把锁（小邻 B2）。
// Chars = 实际读到的字符数：超上限的文件只读到闸，Chars 是下界——消费方按 OverLimit 措辞。
func (m *Manager) StateList() []StateInfo {
	m.mu.Lock()
	refs := append([]types.StateRef(nil), m.session.StateRefs...)
	_, maxChars := m.stateLimitsLocked()
	m.mu.Unlock()
	out := make([]StateInfo, 0, len(refs))
	for _, r := range refs {
		info := StateInfo{Path: r.Path}
		b, complete, err := readStateCapped(r.Path, maxChars)
		if err != nil {
			info.Missing = true
		} else {
			info.Chars = textutil.UTF16Len(string(b))
			info.OverLimit = !complete
		}
		out = append(out, info)
	}
	return out
}

// StateAdd 只做一件事：登记。注入动作统一发生在 SyncState（每次 LLM 请求之前），
// 那里是唯一安全点——在那里追加不会插进 assistant.tool_calls 与它的 tool 结果之间。
// 也因此：我调 state add 这一轮看不到文件正文（下一轮起在上下文里）；要看内容用 bash cat。
func (m *Manager) StateAdd(path string) (string, error) {
	path, err := normStatePath(path)
	if err != nil {
		return "", err
	}
	maxFiles, maxChars := m.StateLimits() // 默认值它已经兜过，这里不再兜第二遍
	b, complete, err := readStateCapped(path, maxChars)
	if err != nil {
		return "", fmt.Errorf("读不到 %s：%w", path, err)
	}
	if bytes.IndexByte(b, 0) >= 0 {
		return "", fmt.Errorf("%s 含 NUL 字节，不像文本文件（状态层只收文本；要看内容用 bash）", path)
	}
	n := textutil.UTF16Len(string(b))
	if n > maxChars || !complete {
		atLeast := ""
		if !complete {
			atLeast = "至少 "
		}
		return "", fmt.Errorf("字符数超出限制：%s 有 %s%d 字符，单文件上限 %d。要么拆文件，要么改 context.state_max_chars", path, atLeast, n, maxChars)
	}
	m.changeMu.Lock()
	defer m.changeMu.Unlock()
	m.mu.Lock()
	for _, r := range m.session.StateRefs {
		if r.Path == path {
			m.mu.Unlock()
			return "", fmt.Errorf("%s 已在状态层中", path)
		}
	}
	if len(m.session.StateRefs) >= maxFiles {
		m.mu.Unlock()
		return "", fmt.Errorf("状态层最多同时注入 %d 个文件（context.state_max_files），当前已满：先 remove 掉不要的再加", maxFiles)
	}
	m.session.StateRefs = append(m.session.StateRefs, types.StateRef{Path: path})
	inList := len(m.session.StateRefs) // 出锁后不许再读受 m.mu 保护的切片（同形状 2026-11-13 A1）
	m.mu.Unlock()
	m.emitPersist()
	return fmt.Sprintf("已注册进状态层：%s（%d 字符，在册 %d/%d）。正文会在下一次 LLM 请求前作为状态项进上下文；要看内容现在直接用 bash cat。",
		path, n, inList, maxFiles), nil
}

// StateRemove 同样只改注册表；「此前那份作废」这条声明由 SyncState 追加。
func (m *Manager) StateRemove(path string) (string, error) {
	path, err := normStatePath(path)
	if err != nil {
		return "", err
	}
	m.changeMu.Lock()
	defer m.changeMu.Unlock()
	m.mu.Lock()
	idx := -1
	for i, r := range m.session.StateRefs {
		if r.Path == path {
			idx = i
			break
		}
	}
	if idx < 0 {
		m.mu.Unlock()
		return "", fmt.Errorf("%s 不在状态层中", path)
	}
	m.session.StateRefs = append(m.session.StateRefs[:idx], m.session.StateRefs[idx+1:]...)
	if m.session.StateSnapshot != "" {
		// 小影 2026-11-29 A1：不重建的话，快照里被取消文件的全文会一直挂到下次压缩，
		// 而快照头声称"优先于任何旧版本"，和紧随其后的"已取消"声明互相矛盾。
		// 取消注入是罕见操作，付一次前缀重算换掉这处矛盾与无用的全文。
		m.refreshStateSnapshotLocked()
	}
	left := len(m.session.StateRefs) // 同上：出锁后只读局部值
	m.mu.Unlock()
	m.emitPersist()
	return fmt.Sprintf("已从状态层取消注入：%s（此前注入的那份会在下一次请求前被声明作废；剩下的 %d 个不变）",
		path, left), nil
}

// SyncState 在每次真要发 LLM 请求之前调用：把注册表与「已注入台账」的差集补进消息流。
// 返回值只给测试断言本轮注入了什么；生产路径不另记日志——状态项本身就在会话里，
// /history 看得到，再抄一份到日志只会多一行重复。
// 注册、取消、文件改动、读不到、超上限——五种变化都在这一个地方处理；每个变化的文件最多一条。
// 不比较 mtime/size：只认内容哈希（touch、复制、checkout 都不算改动），读一个几百 KB
// 的文件换一次 sha256 是微秒级，换来的是「文件恢复可读时提醒会自己消掉」。
func (m *Manager) SyncState() []string {
	m.changeMu.Lock()
	defer m.changeMu.Unlock()
	m.mu.Lock()
	if len(m.session.StateRefs) == 0 && len(m.synced) == 0 {
		m.mu.Unlock()
		return nil
	}
	var notes []string
	seen := make(map[string]bool, len(m.session.StateRefs))
	for i := range m.session.StateRefs {
		ref := &m.session.StateRefs[i]
		seen[ref.Path] = true
		prev := m.synced[ref.Path]
		b, complete, err := readStateCapped(ref.Path, m.cfg.StateMaxChars)
		if err != nil {
			if prev != stateSyncUnreadable {
				m.appendStateItemLocked(ref.Path, "读不到",
					fmt.Sprintf("这个状态层文件现在读不到（%v）。此前注入的那份可能已过期——要确认磁盘上的实际内容用 bash cat。\n", err))
				m.synced[ref.Path] = stateSyncUnreadable // 留哨兵只为不重复刷提醒
				ref.Hash = ""                            // 上下文里已经没有它的正文
				notes = append(notes, ref.Path+" unreadable")
			}
			continue
		}
		n := textutil.UTF16Len(string(b))
		if n > m.cfg.StateMaxChars || !complete {
			if prev != stateSyncOversize {
				atLeast := ""
				if !complete {
					atLeast = "至少 "
				}
				m.appendStateItemLocked(ref.Path, "超上限未注入",
					fmt.Sprintf("这个状态层文件当前 %s%d 字符，超过单文件上限 %d：本次未注入，压缩后的快照里也不会带它。要继续参照就先拆小文件或改 context.state_max_chars。\n", atLeast, n, m.cfg.StateMaxChars))
				m.synced[ref.Path] = stateSyncOversize
				ref.Hash = "" // 同上：这份没进上下文，声明不能留着
				notes = append(notes, ref.Path+" oversize")
			}
			continue
		}
		h := stateHash(b)
		if h == prev {
			continue
		}
		replaced := len(prev) == hex.EncodedLen(sha256.Size)
		head := "已注入状态层，以下是该文件此刻的内容："
		if replaced {
			head = "状态层文件已改动，下面这份替换此前注入的所有版本（旧版本仍留在上下文里，以这份为准）："
		}
		m.appendStateItemLocked(ref.Path, "正文", head+"\n"+stateHeaderOf(ref.Path)+"\n"+string(b)+"\n")
		m.everInjected[ref.Path] = true // 单调：这份正文进过上下文（取消时要说的是作废，不是撤提醒）
		m.synced[ref.Path] = h
		ref.Hash = h // 注册表也要记下"上下文里有的是这一版"：重启后不必重注（小邻 A1）
		if replaced {
			notes = append(notes, ref.Path+" updated")
		} else {
			notes = append(notes, ref.Path+" injected")
		}
	}
	// 被取消注入的：留一条作废声明，免得模型继续按旧内容回答。顺序排序，保证前缀确定。
	var gone []string
	for p := range m.synced {
		if !seen[p] {
			gone = append(gone, p)
		}
	}
	sort.Strings(gone)
	for _, p := range gone {
		// 文案分两种（小邻 复核）：判据是 everInjected——那份正文真进过上下文，要作废的是它；
		// 从没注入过（只提醒过"超上限未注入"/"读不到"），要撤的是**提醒**，说作废会把模型指到
		// 一个不存在的正文上。不能用 synced 的最后一条判：「注入过 → 后来超限」那条会反过来说错。
		if !m.everInjected[p] {
			m.appendStateItemLocked(p, "已取消注入",
				"此前关于这份文件的提醒作废：它已不在注册表上，也从来没有内容进过上下文。\n")
		} else {
			m.appendStateItemLocked(p, "已取消注入",
				"此前注入的这份内容作废：不再作为背景参照。需要它请重新注册，或直接 bash cat 看当前文件。\n")
		}
		delete(m.synced, p)
		notes = append(notes, p+" removed")
	}
	if len(notes) == 0 {
		m.mu.Unlock()
		return nil
	}
	m.mu.Unlock()
	m.emitPersist()
	m.maybeCompress()
	return notes
}

// refreshStateSnapshotLocked 重建压缩后的全文快照：按注册表把当前内容拼一份，
// 插在所有历史之前（见 ComposeMessages）。单文件超上限的只写一行说明、不带正文——
// 与 SyncState 的「超上限未注入」保持同一句话，否则上下文里会出现三份互相矛盾的表述。
// 顺带把 ref.Hash 记成「这一版内容进过快照」：重启后用它接上已注入台账。
// 调用方必须持 m.mu（压缩提交与硬截断路径都在持锁处）。
// dropStateVersionLocked 记下了"这一版进过上下文"的哈希，而它其实没进/已被丢掉：必须
// 同时清掉注册表里的哈希与内存台账，只清一处都会撒谎——留着哈希，文件恰好恢复成那一版时
// 重启就永远不注入（小黑 N1：内容静默缺席，连提醒都没有）。
func (m *Manager) dropStateVersionLocked(ref *types.StateRef) {
	ref.Hash = ""
	delete(m.synced, ref.Path)
}

func (m *Manager) refreshStateSnapshotLocked() {
	if len(m.session.StateRefs) == 0 {
		m.session.StateSnapshot = ""
		return
	}
	var b strings.Builder
	b.WriteString(StateMarker + " 状态层快照：下列文件在册，以下是**本次压缩时**的内容，优先于上下文里任何更早的注入项。\n")
	b.WriteString("它不是实时视图：要确认文件现在的实际内容，仍然要 bash cat 原文件。\n\n")
	_, maxChars := m.stateLimitsLocked() // 调用方持着 m.mu
	for i := range m.session.StateRefs {
		ref := &m.session.StateRefs[i]
		prev := m.synced[ref.Path] // 只用来判断"这条已经提醒过了没有"（见下面两个分支）
		b.WriteString(stateSectionHeader(ref.Path) + "\n")
		data, complete, err := readStateCapped(ref.Path, maxChars)
		if err != nil {
			b.WriteString("（读不到：" + err.Error() + "）\n\n")
			m.dropStateVersionLocked(ref) // 这一版没进快照，声明不能留着（小黑 N1）
			if prev == stateSyncUnreadable {
				m.synced[ref.Path] = stateSyncUnreadable // 已经提醒过：保持哨兵，别按压缩次数重刷同一条（三轮 R3-1）
			}
			// 还没提醒过（prev 是旧版哈希或空）就**不**补哨兵：那条"这个文件现在读不到了"
			// 必须由 SyncState 说一次，不能因为快照里有一行说明就当已经说过（小邻 A3）。
			continue
		}
		if !complete || textutil.UTF16Len(string(data)) > maxChars {
			b.WriteString(fmt.Sprintf("（超过单文件上限 %d 字符，未纳入本快照）\n\n", maxChars))
			m.dropStateVersionLocked(ref)
			if prev == stateSyncOversize {
				m.synced[ref.Path] = stateSyncOversize // 同上：已经提醒过就不再刷（三轮 R3-1）
			}
			continue
		}
		ref.Hash = stateHash(data)
		// 快照本身就是"这一版已进上下文"：台账必须同步跟上。不跟的话下一次 SyncState
		// 看到 ref.Hash 与台账不一致，会把同一版全文再注一条增量项——同一次请求里出现两份，
		// 两个"以这份为准"互相打架（2026-12-21 二轮 D-1，探针复现）。
		m.synced[ref.Path] = ref.Hash
		b.Write(data)
		b.WriteString("\n\n")
	}
	m.session.StateSnapshot = strings.TrimRight(b.String(), "\n")
}

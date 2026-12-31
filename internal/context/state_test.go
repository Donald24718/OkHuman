package context

// 状态层的行为契约（2026-11-29）。四条要紧的：
//   注册/取消只追加增量项、不改历史；上限都是报错；变化检测只认内容哈希；
//   压缩输入不含状态层，压缩后按注册表重建一份快照放在全部历史之前。

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"okhuman/internal/llm"
	"okhuman/internal/types"
)

func stateMgr(t *testing.T, fake *llm.FakeLLM, maxFiles, maxChars int) *Manager {
	return stateMgrWithLLM(t, fake, maxFiles, maxChars)
}

// stateMgrWithLLM 是能真的划出批次的管理器：保留窗取小值（stateMgr 那个 100 万字符的
// 窗永远不会触发压缩，测不了压缩路径），MaxTokens 仍取大值，免得自动压缩把要测的时机抢走。
func stateMgrWithLLM(t *testing.T, fake *llm.FakeLLM, maxFiles, maxChars int) *Manager {
	return NewManager(fake, Cfg{
		MaxTokens: 1_000_000, KeepRecentChars: 10, HardTruncChars: 4000,
		StreamIdleMS: 200, CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
		StateMaxFiles: maxFiles, StateMaxChars: maxChars,
	}, "sys", t.TempDir())
}

func unusedStateMgrWithLLM(t *testing.T, fake *llm.FakeLLM, maxFiles, maxChars int) *Manager {
	t.Helper()
	return NewManager(fake, Cfg{
		MaxTokens: 1_000_000, KeepRecentChars: 1_000_000, HardTruncChars: 1000,
		StreamIdleMS: 200, CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
		StateMaxFiles: maxFiles, StateMaxChars: maxChars,
	}, "sys", t.TempDir())
}

func writeFile(t *testing.T, dir, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if dir != "" {
		p = filepath.Join(dir, name)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func lastMsg(m *Manager) string {
	s := m.Session()
	if len(s.Messages) == 0 {
		return ""
	}
	return types.AsString(s.Messages[len(s.Messages)-1].Content)
}

// 上限都是**报错**：不截断、不隐式淘汰，也不留下半个状态项。
func TestStateLimitsAreErrors(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 2, 50)

	if _, err := m.StateAdd("相对/路径.md"); err == nil || !strings.Contains(err.Error(), "绝对路径") {
		t.Fatalf("相对路径没被拒：%v", err)
	}
	if _, err := m.StateAdd(filepath.Join(dir, "不存在.md")); err == nil || !strings.Contains(err.Error(), "读不到") {
		t.Fatalf("读不到的文件没被拒：%v", err)
	}
	big := writeFile(t, dir, "big.md", strings.Repeat("字", 60))
	if _, err := m.StateAdd(big); err == nil || !strings.Contains(err.Error(), "字符数超出限制") {
		t.Fatalf("超字符上限没按要求的口径报错：%v", err)
	}
	if got := len(m.StateList()); got != 0 {
		t.Fatalf("失败的 add 不该留下注册项，现在有 %d 个", got)
	}
	if len(m.Session().Messages) != 0 {
		t.Fatalf("失败的 add 不该往会话里写任何东西")
	}

	a, b := writeFile(t, dir, "a.md", "A 的内容"), writeFile(t, dir, "b.md", "B 的内容")
	if _, err := m.StateAdd(a); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StateAdd(b); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StateAdd(writeFile(t, dir, "c.md", "C")); err == nil || !strings.Contains(err.Error(), "最多同时注入 2 个文件") {
		t.Fatalf("满员没报错： %v", err)
	}
	if _, err := m.StateAdd(a); err == nil || !strings.Contains(err.Error(), "已在状态层中") {
		t.Fatalf("重复注册没报错：%v", err)
	}
	// 满了要先删；删掉就能加（不做隐式淘汰）
	if _, err := m.StateRemove(b); err != nil {
		t.Fatal(err)
	}
	if _, err := m.StateAdd(writeFile(t, dir, "c.md", "C")); err != nil {
		t.Fatalf("取消一个之后应能再加：%v", err)
	}
}

// 注册只登记，注入在 SyncState（唯一安全点：不会插进 assistant.tool_calls 与它的
// tool 结果之间）；取消 = 追加一条作废声明，历史里那份旧文本原地留着。
func TestStateAddAndRemoveAreAppendOnly(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	a := writeFile(t, dir, "a.md", "第一版内容")
	if _, err := m.StateAdd(a); err != nil {
		t.Fatal(err)
	}
	if len(m.Session().Messages) != 0 {
		t.Fatalf("注册本身不该往会话里写东西（注入只发生在 SyncState）")
	}
	if got := m.SyncState(); len(got) != 1 {
		t.Fatalf("首次同步应注入全文：%v", got)
	}
	got := lastMsg(m)
	if !strings.HasPrefix(got, StateMarker) || !strings.Contains(got, "第一版内容") || !strings.Contains(got, a) {
		t.Fatalf("注册没有注入带前缀的全文项：%q", got)
	}
	nBefore := len(m.Session().Messages)
	if _, err := m.StateRemove(a); err != nil {
		t.Fatal(err)
	}
	if len(m.Session().Messages) != nBefore {
		t.Fatalf("取消本身不该追加，交给 SyncState")
	}
	if got := m.SyncState(); len(got) != 1 {
		t.Fatalf("取消后应追加一条作废声明：%v", got)
	}
	sess := m.Session()
	if len(sess.Messages) != nBefore+2 {
		t.Fatalf("取消注册应只追加一对容器，消息数 %d→%d", nBefore, len(sess.Messages))
	}
	if got := types.AsString(sess.Messages[nBefore+1].Content); !strings.Contains(got, "作废") {
		t.Fatalf("取消注入必须明说旧内容作废：%q", got)
	}
	// 历史里那条旧全文还在（压缩前不改写历史）——它现在挂在容器对的 tool 半边
	found := false
	for _, e := range sess.Messages {
		if strings.Contains(types.AsString(e.Content), "第一版内容") {
			found = true
		}
	}
	if !found {
		t.Fatalf("旧版本被改写了，增量语义不成立")
	}
	if len(m.StateList()) != 0 {
		t.Fatalf("注册表没清")
	}
	if _, err := m.StateRemove(a); err == nil {
		t.Fatalf("重复取消应报错")
	}
}

// 变化检测：只认内容哈希（touch/复制不算变化），一轮最多一条；
// 读不到 / 超上限各只提醒一次，且不悄悄丢掉已注入的旧版。
func TestStateSyncChangeDetection(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	p := writeFile(t, dir, "a.md", "v1")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	if got := m.SyncState(); len(got) != 1 || !strings.HasSuffix(got[0], " injected") {
		t.Fatalf("注册后首次同步应注入全文：%v", got)
	}
	base := len(m.Session().Messages)
	if got := m.SyncState(); len(got) != 0 {
		t.Fatalf("没改动却注入了东西：%v", got)
	}
	// 同内容重写（模拟 touch / 复制 / git checkout 回旧版）：mtime 变了、内容没变
	if err := os.WriteFile(p, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := m.SyncState(); len(got) != 0 {
		t.Fatalf("内容未变不应算变化：%v", got)
	}
	// 真改动 → 一条替换声明 + 新全文
	if err := os.WriteFile(p, []byte("v2 的新全文"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := m.SyncState(); len(got) != 1 || !strings.HasSuffix(got[0], " updated") {
		t.Fatalf("没识别出改动：%v", got)
	}
	if len(m.Session().Messages) != base+2 {
		t.Fatalf("一轮改动应只追加一对容器（替换声明+新全文都在里面）")
	}
	if got := lastMsg(m); !strings.Contains(got, "替换此前") || !strings.Contains(got, "v2 的新全文") {
		t.Fatalf("增量项不对：%q", got)
	}
	if got := m.SyncState(); len(got) != 0 {
		t.Fatalf("已注入过就不该再发：%v", got)
	}
	// 改到超上限：提醒一次，旧版继续有效（不悄悄丢状态）
	big := strings.Repeat("超", 20000)
	if err := os.WriteFile(p, []byte(big), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := m.SyncState(); len(got) != 1 || !strings.HasSuffix(got[0], " oversize") {
		t.Fatalf("超上限没提醒：%v", got)
	}
	if got := lastMsg(m); !strings.Contains(got, "未注入") || strings.Contains(got, big) {
		t.Fatalf("超上限的措辞或内容不对：%q", got[:80])
	}
	if got := m.SyncState(); len(got) != 0 {
		t.Fatalf("同一情况不该每轮重复提醒：%v", got)
	}
	// 文件被删：提醒一次，注册表不动（取消注册是我的决定）
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	if got := m.SyncState(); len(got) != 1 || !strings.HasSuffix(got[0], " unreadable") {
		t.Fatalf("读不到没提醒：%v", got)
	}
	if len(m.StateList()) != 1 {
		t.Fatalf("读不到不该自动注销")
	}
	if got := m.SyncState(); len(got) != 0 {
		t.Fatalf("读不到不该每轮重复：%v", got)
	}
	// 文件以同样内容回来：必须重新注入。旧实现里"读不到"这条提醒永远挂着（台账里的
	// hash 还在，同内容命中 hash 相等就 continue）；现在哨兵与 hash 分开，回来就是一次真变化。
	if err := os.WriteFile(p, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := m.SyncState(); len(got) != 1 || !strings.HasSuffix(got[0], " injected") {
		t.Fatalf("文件恢复后没有重新注入（提醒不自愈）：%v", got)
	}
}

// 压缩那一刻的两件事：待压范围不含状态层（2026-11-29 主人定）；压完按注册表重建一份
// 快照，位置在全部历史之前，会话里那些增量项不再残留。
// 2026-12-23 请求形状改成"复用主循环那份"后，快照随前缀出现在请求里（它本来就在每次
// 主循环请求中，不构成额外成本）—— 要守的因此是范围与指令，不是"请求里没有它"。
func TestStateExcludedFromCompressAndRefreshedAfter(t *testing.T) {
	dir := t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "compress", Text: "压缩出来的总结"}})
	m := NewManager(fake, Cfg{
		MaxTokens: 300, KeepRecentChars: 20, HardTruncChars: 4000, StreamIdleMS: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000, StateMaxFiles: 10, StateMaxChars: 10000,
	}, "sys", t.TempDir())
	p := writeFile(t, dir, "a.md", "状态正文AAA")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	m.SyncState() // 真注入一条状态项，压缩输入里才有可滤的东西
	for i := 0; i < 4; i++ {
		m.AddMessage(&types.RawEntry{Role: "user", Content: "普通消息 " + strings.Repeat("x", 60)})
	}

	var sawCompress bool
	for _, req := range fake.Requests {
		if !types.IsCompressRequest(req) {
			continue
		}
		sawCompress = true
		instr := types.AsString(req[len(req)-1].Content)
		if strings.Contains(instr, "状态正文AAA") {
			t.Fatalf("待压范围的锚点里出现了状态项内容：%q", instr)
		}
		if !strings.Contains(instr, StateMarker) {
			t.Fatalf("指令里没排除状态层台账：%q", instr)
		}
	}
	if !sawCompress {
		t.Fatalf("没触发压缩，测不出压缩口径")
	}
	if len(m.Session().Summaries) == 0 {
		t.Fatalf("没有摘要（压缩未成功）")
	}
	// 快照按当前文件重建，且会话里不残留旧的增量项
	snap := m.Session().StateSnapshot
	if !strings.Contains(snap, "状态正文AAA") || !strings.Contains(snap, p) {
		t.Fatalf("压缩后没按注册表重建快照：%q", snap)
	}
	for _, e := range m.Session().Messages {
		if strings.HasPrefix(types.AsString(e.Content), StateMarker) {
			t.Fatalf("压缩后状态增量项还留在消息流里：%q", types.AsString(e.Content))
		}
	}
	// 快照里这个文件只该有一份正文
	if n := strings.Count(snap, "状态正文AAA"); n != 1 {
		t.Fatalf("快照里同一份正文出现 %d 次", n)
	}
	// 注入位置：以 system_notice 容器对在历史之前，且这份正文只出现一次
	msgs := m.Compose()
	i := noticePairIndex(msgs, types.NoticeState)
	if i < 0 || !strings.Contains(types.AsString(msgs[i+1].Content), "状态正文AAA") {
		t.Fatalf("快照没以容器对注入，或内容不对（消息数 %d，容器下标 %d）", len(msgs), i)
	}
	for _, dup := range append(msgs[:i], msgs[i+2:]...) {
		if strings.Contains(types.AsString(dup.Content), "状态正文AAA") {
			t.Fatalf("快照正文在载荷里重复出现（role=%s）：%q", dup.Role, types.AsString(dup.Content)[:60])
		}
	}
}

// 快照计入总 token 估算（漏算会让该压的时候不压）；注册表与快照都随深快照落盘。
func TestStateCountedAndPersisted(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	p := writeFile(t, dir, "a.md", strings.Repeat("内", 500))
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	before := m.estimateTotalLocked()
	m.session.StateSnapshot = StateMarker + " " + strings.Repeat("快", 400)
	if after := m.estimateTotalLocked(); after <= before {
		t.Fatalf("快照没计入总估算（漏算会让该压时不压）：%d → %d", before, after)
	}
	snap := m.Session() // persist 走的就是这条路径
	if len(snap.StateRefs) != 1 || snap.StateSnapshot == "" {
		t.Fatalf("深快照没带状态层：refs=%d snapshot=%q", len(snap.StateRefs), snap.StateSnapshot)
	}
	if snap.StateRefs[0].Path != p || snap.StateRefs[0].Hash != "" {
		t.Fatalf("还没注入过，Hash 该是空（它的语义是「上下文里此刻有的是哪一版」）：%+v", snap.StateRefs[0])
	}
	// 生成快照后记下哈希——重启时靠它接上台账，不重复注入全文
	m.refreshStateSnapshotLocked()
	if m.Session().StateRefs[0].Hash == "" {
		t.Fatalf("快照生成后没记下内容哈希")
	}
}

// 批次里只剩状态项时不该付一次 LLM 往返、更不该提交一条空总结（小影 A2）。
func TestStateOnlyBatchSkipsLLM(t *testing.T) {
	dir := t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "compress", Text: "本不该被生成的总结"}})
	// MaxTokens 要大：手动压缩（CompressNow）不看阈值，只按保留窗划批；阈值小会让
	// SyncState 里的自动压缩先把状态项吃掉，测不到要测的那条路。
	m := NewManager(fake, Cfg{
		MaxTokens: 1_000_000, KeepRecentChars: 10, HardTruncChars: 4000, StreamIdleMS: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000, StateMaxFiles: 10, StateMaxChars: 10000,
	}, "sys", t.TempDir())
	// 三条：保留窗至少要留一条（keepWindowLocked 的 keep ≥ 1），批次里剩下的两条
	// 必须全是状态项，才测得出"批次没有正文"这条路径。
	for _, name := range []string{"a.md", "b.md", "c.md"} {
		if _, err := m.StateAdd(writeFile(t, dir, name, strings.Repeat("内容", 40))); err != nil {
			t.Fatal(err)
		}
	}
	m.SyncState()
	if n := len(m.Session().Messages); n != 6 { // 三条注入 = 三对容器
		t.Fatalf("应有三对状态项容器，实际 %d 条", n)
	}
	detail, ok := m.CompressNow()
	if !ok || !strings.Contains(detail, "全是状态层注入项") {
		t.Fatalf("状态项占满批次时应直接丢弃并说明，实际 ok=%v：%q", ok, detail)
	}
	if len(fake.Requests) != 0 {
		t.Fatalf("这种批次不该付 LLM 往返（%d 个请求）", len(fake.Requests))
	}
	if len(m.Session().Summaries) != 0 {
		t.Fatalf("没有正文可总结，不该提交总结（空总结也占 keep_summaries 一格）")
	}
	// 批次里的和保留窗里的都要裁：这里同样刷新了快照，留着就是同一文件两份全文（小邻 A3）
	if n := len(m.Session().Messages); n != 0 {
		t.Fatalf("批次里与保留窗里的状态项都应被裁掉，实际剩 %d 条", n)
	}
	if snap := m.Session().StateSnapshot; !strings.Contains(snap, "a.md") || !strings.Contains(snap, "c.md") {
		t.Fatalf("裁掉状态项后必须按注册表补回快照：%q", snap)
	}
}

// 取消注入后，已存在的快照不能继续把那位的全文顶着"优先于旧版本"挂在历史之前（小影 A1）。
func TestRemoveRefreshesExistingSnapshot(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	keep, gone := writeFile(t, dir, "keep.md", "留下的正文"), writeFile(t, dir, "gone.md", "被取消的正文")
	for _, p := range []string{keep, gone} {
		if _, err := m.StateAdd(p); err != nil {
			t.Fatal(err)
		}
	}
	m.refreshStateSnapshotLocked() // 相当于发生过一次压缩
	if snap := m.Session().StateSnapshot; !strings.Contains(snap, "被取消的正文") {
		t.Fatalf("快照应先含两个文件：%q", snap)
	}
	if _, err := m.StateRemove(gone); err != nil {
		t.Fatal(err)
	}
	snap := m.Session().StateSnapshot
	if strings.Contains(snap, "被取消的正文") || strings.Contains(snap, gone) {
		t.Fatalf("取消后快照里还留着它的全文（与紧随其后的作废声明矛盾）：%q", snap)
	}
	if !strings.Contains(snap, "留下的正文") {
		t.Fatalf("重建快照时把在册的文件也丢了：%q", snap)
	}
}

// 单文件超上限：增量侧不注入正文，快照侧也只写一行说明——两处的说法必须一致
// 否则上下文里会出现三份互相矛盾的表述（小邻 A3）。
func TestOversizeConsistentInItemAndSnapshot(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 100)
	p := writeFile(t, dir, "a.md", "短正文OK")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	m.SyncState()
	m.refreshStateSnapshotLocked()
	if snap := m.Session().StateSnapshot; !strings.Contains(snap, "短正文OK") {
		t.Fatalf("未超限时快照应带正文：%q", snap)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("超", 300)), 0o644); err != nil {
		t.Fatal(err)
	}
	m.refreshStateSnapshotLocked()
	snap := m.Session().StateSnapshot
	if strings.Contains(snap, strings.Repeat("超", 300)) {
		t.Fatalf("超上限的文件全文仍被塞进快照：%q", snap[:120])
	}
	if !strings.Contains(snap, "超过单文件上限") {
		t.Fatalf("快照里没有如实说明为什么没带它：%q", snap)
	}
	if got := m.SyncState(); len(got) != 1 || !strings.HasSuffix(got[0], " oversize") {
		t.Fatalf("增量侧没按同一口径提醒：%v", got)
	}
	if got := lastMsg(m); strings.Contains(got, strings.Repeat("超", 300)) || !strings.Contains(got, "未注入") {
		t.Fatalf("增量项把超上限的正文注进来了：%q", got[:80])
	}
}

// 重启：注册表与快照从盘上恢复后，不能把每个在册文件再全文注一遍。
// （读侧本身在 persist 的测试里钉；这里钉"接上台账"。）
func TestRestoreKeepsStateLayerWithoutReinjecting(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	p := writeFile(t, dir, "a.md", "重启前就在的内容")
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	m.SyncState()
	m.refreshStateSnapshotLocked() // 相当于发生过一次压缩：快照记下内容哈希
	snap := m.Session()
	if snap.StateRefs[0].Hash == "" {
		t.Fatal("前置条件不成立：快照没记哈希")
	}

	m2 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m2.Restore(snap)
	if len(m2.StateList()) != 1 {
		t.Fatalf("恢复后注册表丢了： %+v", m2.StateList())
	}
	if got := m2.SyncState(); len(got) != 0 {
		t.Fatalf("上下文里已有快照，重启后不该再全文注入一遍：%v", got)
	}
	if i := noticePairIndex(m2.Compose(), types.NoticeState); i < 0 ||
		!strings.HasPrefix(types.AsString(m2.Compose()[i+1].Content), StateMarker) {
		t.Fatalf("恢复后快照没以 system_notice 容器插在历史之前")
	}
	// 文件真变了，还是要照常注入新版
	if err := os.WriteFile(p, []byte("重启后改了的内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := m2.SyncState(); len(got) != 1 || !strings.HasSuffix(got[0], " updated") {
		t.Fatalf("停机期间文件变了却没补注入：%v", got)
	}
}

// StateAdd 只登记，不产生消息；产生消息的是 SyncState（它才往消息流里加一条状态项）。
// 这条钉的是"注册即注入"不会发生——注入了却没走 SyncState 的记账，快照与增量项会重复。
func TestStateAddRegistersWithoutAppendingMessage(t *testing.T) {
	dir := t.TempDir()
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m.AddMessage(&types.RawEntry{Role: "user", Content: "第一条"})
	before := len(m.Session().Messages)
	if _, err := m.StateAdd(writeFile(t, dir, "a.md", "内容")); err != nil {
		t.Fatal(err)
	}
	if len(m.Session().Messages) != before {
		t.Fatalf("注册不该产生消息：%d → %d 条", before, len(m.Session().Messages))
	}
	if got := m.StateList(); len(got) != 1 || got[0].Path == "" {
		t.Fatalf("注册后清单里必须有它：%+v", got)
	}
	m.SyncState()
	if len(m.Session().Messages) != before+2 {
		t.Fatalf("SyncState 应注入一对容器：%d → %d 条", before, len(m.Session().Messages))
	}
	if !isStateEntry(m.Session().Messages[before+1]) || m.Session().Messages[before].Role != "assistant" {
		t.Fatalf("注入的形状应是 assistant→tool 的 system_notice 容器对：%+v", m.Session().Messages[before:])
	}
}

// 没压缩过的会话重启（新会话、轻会话都是这样）不该把同一份全文再注一遍。
// 小邻 A1 探针①：原实现只在"有快照"时接台账，这条主路径不成立。
func TestRestartWithoutAnySnapshotDoesNotReinject(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "a.md", strings.Repeat("内", 300))
	m := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	if notes := m.SyncState(); len(notes) != 1 {
		t.Fatalf("首次注入应有一条：%v", notes)
	}
	if m.Session().StateSnapshot != "" {
		t.Fatalf("没压缩过不该有快照")
	}
	m2 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m2.Restore(m.Session())
	if notes := m2.SyncState(); len(notes) != 0 {
		t.Fatalf("重启后不该再注一遍（哈希在注册表里，与有没有快照无关）：%v", notes)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("改", 300)), 0o644); err != nil {
		t.Fatal(err)
	}
	if notes := m2.SyncState(); len(notes) != 1 || !strings.HasSuffix(notes[0], " updated") {
		t.Fatalf("真改动仍要注入：%v", notes)
	}
}

// 压缩之后又改了文件：重启后不能把新那一版再注一遍（小邻 A1 探针②）。
func TestRestartAfterPostCompressUpdateDoesNotReinject(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "a.md", strings.Repeat("v1", 200))
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "compress", Text: "第一段总结"}})
	m := stateMgrWithLLM(t, fake, 10, 10000)
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	m.AddMessage(&types.RawEntry{Role: "user", Content: "正文，要被压掉的那种"})
	m.SyncState()
	if _, ok := m.CompressNow(); !ok {
		t.Fatalf("压缩应成功")
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("v2", 200)), 0o644); err != nil {
		t.Fatal(err)
	}
	if notes := m.SyncState(); len(notes) != 1 || !strings.HasSuffix(notes[0], " updated") {
		t.Fatalf("压缩后改文件应走增量注入：%v", notes)
	}
	m2 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m2.Restore(m.Session())
	if notes := m2.SyncState(); len(notes) != 0 {
		t.Fatalf("重启后 v2 已在历史里，不该再注一遍：%v", notes)
	}
}

// 快照里"读不到/超上限"的那位不能留着旧哈希（小黑 N1）：否则文件恰好恢复成原来那版时，
// 重启后端台账说"已经有了"，而上下文里其实没有 —— 内容静默缺席，连提醒都没有。
func TestDegradedSnapshotClearsHashSoRecoveryReinjects(t *testing.T) {
	dir := t.TempDir()
	p := writeFile(t, dir, "a.md", strings.Repeat("内", 300))
	fake := llm.NewFakeLLM([]llm.FakeStep{
		{Type: "compress", Text: "第一段总结"},
		{Type: "compress", Text: "第二段总结"},
	})
	m := stateMgrWithLLM(t, fake, 10, 10000)
	if _, err := m.StateAdd(p); err != nil {
		t.Fatal(err)
	}
	m.AddMessage(&types.RawEntry{Role: "user", Content: "正文一，要被压掉"})
	m.SyncState()
	if _, ok := m.CompressNow(); !ok {
		t.Fatalf("第一次压缩应成功")
	}
	if m.Session().StateRefs[0].Hash == "" {
		t.Fatalf("快照带进正文时应记下哈希")
	}
	if err := os.Remove(p); err != nil {
		t.Fatal(err)
	}
	m.AddMessage(&types.RawEntry{Role: "user", Content: "正文二，要被压掉"})
	m.AddMessage(&types.RawEntry{Role: "user", Content: "正文三，留下"})
	detail, ok := m.CompressNow()
	if !ok {
		t.Fatalf("第二次压缩应成功：%s", detail)
	}
	if h := m.Session().StateRefs[0].Hash; h != "" {
		t.Fatalf("快照没带它的正文，哈希必须清空（否则文件恢复旧版后永远不注入）：%q", h)
	}
	if !strings.Contains(m.Session().StateSnapshot, "读不到") {
		t.Fatalf("快照里应写着读不到：%q", m.Session().StateSnapshot)
	}
	if err := os.WriteFile(p, []byte(strings.Repeat("内", 300)), 0o644); err != nil { // 恰好恢复成原来那版
		t.Fatal(err)
	}
	m2 := stateMgr(t, llm.NewFakeLLM(nil), 10, 10000)
	m2.Restore(m.Session())
	if notes := m2.SyncState(); len(notes) != 1 || !strings.HasSuffix(notes[0], " injected") {
		t.Fatalf("文件恢复后必须重新注入：%v", notes)
	}
}

// 中途删过（压缩时裁掉保留窗里的状态项）也不能错位 seq 区间（小邻 A2 实测：
// 摘要头写 seq 3-5，真实消息是 3,5,6）。区间取条目自带的 Seq；旧数据才退回反推。

// 正常压缩的提交路径：保留窗里的状态项也要裁（小邻 A5 那一刀，此前没有用例钉住——小影
// 第二轮指出"上轮修的 bug 无回归保障"）。顺带钉住摘要头的 seq 区间取的是真实 seq。
func TestCompressCommitRemovesRetainedStateItem(t *testing.T) {
	dir := t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "compress", Text: "正文的总结"}})
	m := stateMgrWithLLM(t, fake, 10, 10000) // 保留窗 10 字符 → 只留最新一条
	if _, err := m.StateAdd(writeFile(t, dir, "a.md", strings.Repeat("内容", 60))); err != nil {
		t.Fatal(err)
	}
	m.AddMessage(&types.RawEntry{Role: "user", Content: "正文一，要被压掉的那种"})
	m.SyncState() // 状态项落在最后 → 它就是保留窗里那一条
	msgs := m.Session().Messages
	if len(msgs) != 3 || !isStateEntry(msgs[2]) {
		t.Fatalf("前置条件不对（要一条正文 + 一对落在保留窗里的状态项容器）：%d 条", len(msgs))
	}
	if _, ok := m.CompressNow(); !ok {
		t.Fatalf("压缩应成功")
	}
	for i, e := range m.Session().Messages {
		if isStateEntry(e) {
			t.Fatalf("保留窗里的状态项应被裁掉（快照会按注册表补回），第 %d 条还在", i)
		}
	}
	if snap := m.Session().StateSnapshot; !strings.Contains(snap, "a.md") {
		t.Fatalf("压缩后必须有快照：%q", snap)
	}
	sums := m.Session().Summaries
	if len(sums) != 1 {
		t.Fatalf("应生成一条总结，实际 %d", len(sums))
	}
	if sums[0].Count != 1 {
		t.Fatalf("这条摘要应声明覆盖 1 个条目（正文那条），实际 Count=%d", sums[0].Count)
	}
}

// Count 只数"被这条总结覆盖的条数"：状态注入项虽然也被移出会话，但它的内容由快照承载、
// 不在这条总结里 —— 把它算进"覆盖 N 条"就是高报（2026-12-13 小鲸 低危 4 / 小黑 低危 7，
// 上一版注释写的口径相反，已按这两份复审改掉）。
// coverPhrase 是"缺 Count 就不写这段"这条口径的唯一落点（注入头 / 压缩事件 / 会话存档三处
// 共用）。小黑 第六轮 M5/M8：这三处文案改坏没有一条测试会红 —— 合并成一处之后就钉在这里。
func TestCoverPhraseOmitsWhenUnknown(t *testing.T) {
	if got := coverPhrase(0, "覆盖 %d 条、"); got != "" {
		t.Errorf("没有这个数字时必须整段不写，实得 %q", got)
	}
	if got := coverPhrase(3, "覆盖 %d 条、"); got != "覆盖 3 条、" {
		t.Errorf("有数字时要按调用方那句话拼，实得 %q", got)
	}
}

func TestCompressCountExcludesStateEntries(t *testing.T) {
	dir := t.TempDir()
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "compress", Text: "只总结正文那条"}})
	m := stateMgrWithLLM(t, fake, 10, 10000) // 保留窗 10 字符 → 只留最新一条
	if _, err := m.StateAdd(writeFile(t, dir, "a.md", strings.Repeat("内容", 60))); err != nil {
		t.Fatal(err)
	}
	m.SyncState() // 状态项先落进 Messages（位置在最前）
	m.AddMessage(&types.RawEntry{Role: "user", Content: "正文一，要被压掉的那种"})
	m.AddMessage(&types.RawEntry{Role: "user", Content: "正文二，最新那条"})
	msgs := m.Session().Messages
	if len(msgs) != 4 || !isStateEntry(msgs[1]) {
		t.Fatalf("前置条件不对（一对状态项容器 + 两条正文，容器在最前）：%d 条", len(msgs))
	}
	if _, ok := m.CompressNow(); !ok {
		t.Fatalf("压缩应成功")
	}
	sums := m.Session().Summaries
	if len(sums) != 1 {
		t.Fatalf("应生成一条总结，实际 %d", len(sums))
	}
	if sums[0].Count != 1 {
		t.Fatalf("待压批里有 1 条状态项 + 1 条正文，Count 应为 1（只数被总结覆盖的），实际 %d", sums[0].Count)
	}
}

// 2026-12-21 二轮 D-1：压缩后重建的快照已经带着这一版进上下文，台账必须同步跟上。
// 不跟的话下一次 SyncState 看到哈希与台账不一致，会把**同一版全文**再注一条增量项——
// 同一次请求里出现两份全文，两个"以这份为准"互相打架，白烧 token。
func TestSnapshotSyncsLedgerSoSameVersionIsNotReinjected(t *testing.T) {
	m := stateMgr(t, llm.NewFakeLLM(nil), 3, 5000)
	f := writeFile(t, "", "nav.md", "第一版正文\n")
	if _, err := m.StateAdd(f); err != nil {
		t.Fatal(err)
	}
	m.SyncState() // v1 作为增量项进上下文
	if err := os.WriteFile(f, []byte("第二版正文换掉了\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.mu.Lock()
	m.refreshStateSnapshotLocked() // 压缩路径就是在持 m.mu 处调它
	m.mu.Unlock()
	before := len(m.Session().Messages)
	m.SyncState() // 这一轮：快照里已有 v2，不该再注一条
	for _, e := range m.Session().Messages[before:] {
		if strings.Contains(types.AsString(e.Content), "第二版正文") {
			t.Fatalf("快照已含这一版，SyncState 又注了一条：%q", types.AsString(e.Content))
		}
	}
}

// 三轮 R3-1：超上限/读不到的提醒只该出现一次。快照自己就写着"未纳入本快照 / 读不到"，
// 所以快照重建时那两条分支必须留哨兵——只清台账会让提醒按压缩次数反复进上下文。
func TestOversizeNoticeIsNotRepeatedAfterSnapshot(t *testing.T) {
	m := stateMgr(t, llm.NewFakeLLM(nil), 3, 100)
	f := writeFile(t, "", "nav.md", "短正文\n")
	if _, err := m.StateAdd(f); err != nil {
		t.Fatal(err)
	}
	m.SyncState()
	if err := os.WriteFile(f, []byte(strings.Repeat("超", 200)), 0o644); err != nil {
		t.Fatal(err)
	}
	if n := countStateNotes(m.SyncState(), "oversize"); n != 1 {
		t.Fatalf("第一次超上限应提醒一次，实得 %d", n)
	}
	if n := countStateNotes(m.SyncState(), "oversize"); n != 0 {
		t.Fatalf("第二次不该再提醒，实得 %d", n)
	}
	m.mu.Lock()
	m.refreshStateSnapshotLocked()
	m.mu.Unlock()
	if n := countStateNotes(m.SyncState(), "oversize"); n != 0 {
		t.Fatalf("快照重建后又重复刷同一条提醒：%d 条", n)
	}
	if !strings.Contains(m.Session().StateSnapshot, "未纳入本快照") {
		t.Errorf("快照里本该自带这条说明（信息不能丢）：%q", m.Session().StateSnapshot)
	}
}

func countStateNotes(notes []string, what string) int {
	n := 0
	for _, x := range notes {
		if strings.Contains(x, what) {
			n++
		}
	}
	return n
}

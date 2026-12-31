package context

import (
	"strings"
	"testing"

	"okhuman/internal/llm"
	"okhuman/internal/types"
)

// 三条腿成组留着，删任何一条就开一个盲点（小邻提出、小影实证）：
//   - 只留直读腿：把 maybeCompress 的触发阈值硬编码（值存着但没人用）→ 全绿；
//   - 只留行为腿：MaxTokens 与 KeepRecentChars 两种错法红在同一条断言上，指不出是谁。
//
// 热更新入口（SetCfg / applyCfgPatch 最终都走它）对**窗口字段**的透传没有测试钉：小邻实测
// 在 SetCfg 里强行覆盖 MaxTokens、KeepRecentChars 会让全树 0 个包红。这里把三条可观察的行为钉上：
// 裁窗幅度跟 MaxTokens 走、token 估算跟 CharsPerToken 走、放宽后回到全留。
func TestSetCfgAppliesWindowFields(t *testing.T) {
	m := NewManager(llm.NewFakeLLM(nil), Cfg{MaxTokens: 100000, KeepRecentChars: 100000, CharsPerToken: 1}, "sys", t.TempDir())
	msg := &types.RawEntry{Role: "user", Content: strings.Repeat("字", 400)}
	for i := 0; i < 5; i++ {
		m.AddMessage(msg)
	}
	if n := len(m.Session().Messages); n != 5 {
		t.Fatalf("前置条件：应留着 5 条，实得 %d", n)
	}
	// 1) 收紧：越过 MaxTokens 就该压缩，保留集由 KeepRecentChars 定。小上限必须真生效。
	m.SetCfg(Cfg{MaxTokens: 10, KeepRecentChars: 100, CharsPerToken: 1})
	// 按字段名分头点名（小黑）：压缩可观测要求"触发"与"保留预算"同时生效，只看消没消分不出
	// 坏的是哪个字段，所以这里直读一次，让每种错法红在自己那一行。
	m.mu.Lock()
	mt, krc := m.cfg.MaxTokens, m.cfg.KeepRecentChars
	m.mu.Unlock()
	if mt != 10 {
		t.Errorf("SetCfg 丢了 MaxTokens：得 %d，要 10", mt)
	}
	if krc != 100 {
		t.Errorf("SetCfg 丢了 KeepRecentChars：得 %d，要 100", krc)
	}
	m.maybeCompress()
	if n := len(m.Session().Messages); n >= 5 {
		t.Errorf("SetCfg 里的 MaxTokens/KeepRecentChars 没生效：小上限下仍未压缩（%d 条全在）", n)
	}
	// 2) 放宽：同样这批消息在宽上限下不该被动。
	m.SetCfg(Cfg{MaxTokens: 100000, KeepRecentChars: 100000, CharsPerToken: 1})
	before := len(m.Session().Messages)
	m.AddMessage(msg)
	m.maybeCompress()
	if n := len(m.Session().Messages); n != before+1 {
		t.Errorf("SetCfg 里的宽上限没生效：%d 条 → %d 条（应原样追加）", before, n)
	}
}

// CharsPerToken 单独一条：token 估算必须跟着用户配的值走，不是内置的 1.5。
// 同一批正文按 4 折算应当明显低于按 1 折算（这里取"低于一半"，实际是四分之一）；
// 若这个字段被 SetCfg 丢掉（停在 1 或 1.5），比值落在阈值上 → 红。
func TestSetCfgAppliesCharsPerToken(t *testing.T) {
	m := NewManager(llm.NewFakeLLM(nil), Cfg{MaxTokens: 100000, KeepRecentChars: 100000, CharsPerToken: 1}, "sys", t.TempDir())
	msg := &types.RawEntry{Role: "user", Content: strings.Repeat("字", 400)}
	for i := 0; i < 6; i++ {
		m.AddMessage(msg)
	}
	m.mu.Lock()
	at1 := m.estimateTotalLocked()
	m.mu.Unlock()
	if at1 < 2400 {
		t.Fatalf("前置条件：按 1 折算应约 2400 token，实得 %d", at1)
	}
	m.SetCfg(Cfg{MaxTokens: 100000, KeepRecentChars: 100000, CharsPerToken: 4})
	m.mu.Lock()
	at4 := m.estimateTotalLocked()
	m.mu.Unlock()
	if at4 >= at1/2 {
		t.Errorf("SetCfg 里的 CharsPerToken 没生效：按 1 折算是 %d token，按 4 折算仍报 %d（应低于一半）", at1, at4)
	}
}

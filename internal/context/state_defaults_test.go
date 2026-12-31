package context

import (
	"okhuman/internal/config"
	"okhuman/internal/llm"
	"testing"
)

// 状态层两个上限的默认值只该有一套数字。生产里 config.Load 按 config.Default() 填，
// context 侧的兜底服务手工构造 Cfg 的调用方——两边必须同一个值，否则改一处漏一处，
// 出现"配置文件里的值被另一处数字悄悄改掉"。
func TestStateDefaultsAgreeWithConfig(t *testing.T) {
	d := config.Default().Context
	if d.StateMaxFiles != DefaultStateMaxFiles {
		t.Errorf("两个包的个数上限默认不一致：config=%d context=%d", d.StateMaxFiles, DefaultStateMaxFiles)
	}
	if d.StateMaxChars != DefaultStateMaxChars {
		t.Errorf("两个包的单文件上限默认不一致：config=%d context=%d", d.StateMaxChars, DefaultStateMaxChars)
	}
}

// NewManager 必经 NormalizeCfg：Cfg 里不写这两个键，Manager 看到的也必须是默认值，
// 而不是 0（0 = 谁都进不来，是静默失效）。
func TestNewManagerFillsStateDefaults(t *testing.T) {
	m := NewManager(llm.NewFakeLLM(nil), Cfg{MaxTokens: 1000, KeepRecentChars: 100, CharsPerToken: 1}, "sys", t.TempDir())
	files, chars := m.StateLimits()
	if files != DefaultStateMaxFiles || chars != DefaultStateMaxChars {
		t.Errorf("NewManager 没把缺省的两个上限兜到默认值：得到 %d/%d，要 %d/%d",
			files, chars, DefaultStateMaxFiles, DefaultStateMaxChars)
	}
}

// 删掉 state.go 里那份二次兜底，前提是两条 cfg 写点都必经归一。NewManager 那条有上面那条
// 测试钉着；这条钉另一条腿：热更新入口 SetCfg 塞进一个没填两个上限的 Cfg，Manager 看到的
// 也必须是默认值——这正是当初那份兜底想护的场景（小邻）。
func TestSetCfgFillsStateDefaults(t *testing.T) {
	m := NewManager(llm.NewFakeLLM(nil), Cfg{MaxTokens: 1000, KeepRecentChars: 100, CharsPerToken: 1, StateMaxFiles: 7, StateMaxChars: 8888}, "sys", t.TempDir())
	if files, chars := m.StateLimits(); files != 7 || chars != 8888 {
		t.Fatalf("前置条件：显式值应透传，实得 %d/%d", files, chars)
	}
	// 另一半（小邻）：热更新入口必须把用户显式写的上限原样带进来——把"归一后再一律盖成
	// 默认"那种错实现钉住（它会让用户的 30000 静默丢掉）。
	m.SetCfg(Cfg{MaxTokens: 1000, KeepRecentChars: 100, CharsPerToken: 1, StateMaxFiles: 7, StateMaxChars: 8888})
	if files, chars := m.StateLimits(); files != 7 || chars != 8888 {
		t.Errorf("SetCfg 丢了用户显式写的上限：得 %d/%d，要 7/8888", files, chars)
	}
	m.SetCfg(Cfg{MaxTokens: 1000, KeepRecentChars: 100, CharsPerToken: 1})
	files, chars := m.StateLimits()
	if files != DefaultStateMaxFiles || chars != DefaultStateMaxChars {
		t.Errorf("SetCfg 没把缺省的两个上限兜到默认值：得 %d/%d，要 %d/%d",
			files, chars, DefaultStateMaxFiles, DefaultStateMaxChars)
	}
}

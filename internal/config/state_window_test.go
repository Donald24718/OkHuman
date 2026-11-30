// 状态层上限 × 模型窗口的跨键校验（小邻 A6 / 小黑 F5②）：两处都用这一个判据，
// 此前没有任何测试引用它。
package config

import (
	"strings"
	"testing"
)

func cfgOf(maxTokens int, cpl float64, files, chars int) ContextCfg {
	return ContextCfg{MaxTokens: maxTokens, CharsPerToken: cpl, StateMaxFiles: files, StateMaxChars: chars}
}

func TestStateLayerWindowProblem(t *testing.T) {
	if msg := StateLayerWindowProblem(cfgOf(200000, 2, 10, 10000)); msg != "" {
		t.Fatalf("本机实况（窗口折算 40 万字符 vs 状态层 10 万）不该报：%q", msg)
	}
	// 小窗口 + 默认组合：正是"真注册满必然装不下"的那种组合
	msg := StateLayerWindowProblem(cfgOf(40000, 1.5, 10, 10000))
	if msg == "" {
		t.Fatal("40000 token × 1.5 = 6 万字符 < 10 万字符，应报")
	}
	for _, want := range []string{"state_max_files=10", "state_max_chars=10000", "60000"} {
		if !strings.Contains(msg, want) {
			t.Errorf("报错里要给出可核对的三个数，缺 %q：%s", want, msg)
		}
	}
	// 配置文件里没这两个键（或写 0）时按实际生效的默认值算，不能 0×0 静默放过（小黑 N2-B）
	if msg := StateLayerWindowProblem(cfgOf(40000, 1.5, 0, 0)); msg == "" {
		t.Fatal("缺键会被 context.NormalizeCfg 兜成 10/10000，校验必须按兜后的值算")
	}
	// 恰好等于窗口：按规格"不得超过"，放行
	if msg := StateLayerWindowProblem(cfgOf(100000, 1, 10, 10000)); msg != "" {
		t.Fatalf("乘积恰好等于窗口应放行：%q", msg)
	}
	if msg := StateLayerWindowProblem(cfgOf(100, 0, 50, 200000)); msg != "" {
		t.Fatalf("chars_per_token 未设（≤0）时无法折算，不该凭空报错：%q", msg)
	}
}

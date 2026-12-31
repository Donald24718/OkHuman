package config

import (
	"testing"
)

// 手改 config/*.json 里的旧键/错字必须被点名：不背旧别名之后，它们只剩"静默不生效"这一种
// 失效方式，看不见就查不到（2026-12-24 五方 小邻）。
func TestUnknownFileKeysAreNamed(t *testing.T) {
	got := unknownFileKeys(map[string]interface{}{
		"llm":    map[string]interface{}{"timeout_ms": 120000, "timeout_sec": 300},
		"tools":  map[string]interface{}{"no_such_key": 1},
		"server": map[string]interface{}{"port": 8451},
	})
	want := []string{"llm.timeout_ms", "tools.no_such_key"}
	if len(got) != len(want) {
		t.Fatalf("应点名 %v，实际 %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("应点名 %v，实际 %v", want, got)
		}
	}
}

// 端口这类值不能吞尾部垃圾：以前用 fmt.Sscanf，"8451x" 会被当成 8451，
// 配置写错就静默绑到别的端口上。
func TestParseIntRejectsTrailingGarbage(t *testing.T) {
	for _, bad := range []string{"8451x", "84 51", "0x10", "", "  ", "８４５１"} {
		if n, err := parseInt(bad); err == nil {
			t.Errorf("parseInt(%q) 应报错，得 %d", bad, n)
		}
	}
	for good, want := range map[string]int{"8451": 8451, " 80 ": 80, "-1": -1} {
		n, err := parseInt(good)
		if err != nil || n != want {
			t.Errorf("parseInt(%q) = %d,%v，期望 %d", good, n, err, want)
		}
	}
}

// 2026-12-21 二轮 B1：类型不对的键，Go 会跳过那一项继续解其余的。语义要钉住：
// 错键按默认值、其余照常生效，且必须留一行警告（原来错误被吞掉，全是静默的）。
func TestWrongTypeKeyKeepsDefaultButNotTheRest(t *testing.T) {
	d := Default()
	cfg := DeepMerge(d, map[string]interface{}{
		"context": map[string]interface{}{"keep_summaries": "五条", "max_tokens": 1234},
	})
	if cfg.Context.MaxTokens != 1234 {
		t.Errorf("同段里其它键必须照常生效，实得 %d", cfg.Context.MaxTokens)
	}
	if cfg.Context.KeepSummaries != d.Context.KeepSummaries {
		t.Errorf("类型不对的键应按默认值，实得 %d", cfg.Context.KeepSummaries)
	}
}

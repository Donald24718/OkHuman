package config

// 手改 config/user.json 不过 /config 那道闸（那里对越界值是**拒绝**）。这几条钉的是
// 绕过那道闸时的两条口径，且必须与 context.NormalizeCfg 一致（簇 A：小影 的
// hard_trunc_chars=0 + 小邻 的 F9——同一个"越界怎么办"原本三处各写一半）：
//   一、退化值（该字段没有合法读法的 0/负）兜回 Default()；
//   二、合理但偏小的值**不改写**：那是手改文件的人明确的意图。
// 兜了哪些键 Load 会往 stderr 记一行（措辞由人读，这里不钉）。

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeUserJSON(t *testing.T, root, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(root, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "user.json"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestDegenerateValuesBackfilledButExplicitValuesKept(t *testing.T) {
	root := t.TempDir()
	writeUserJSON(t, root, `{"context":{"hard_trunc_chars":0,"keep_recent_chars":-5,`+
		`"summary_max_chars":500,"state_max_chars":500},"doom":{"warn_after":0}}`)
	cfg, err := Load(root)
	if err != nil {
		t.Fatalf("Load 失败：%v", err)
	}
	d := Default()
	if cfg.Context.HardTruncChars != d.Context.HardTruncChars {
		t.Errorf("hard_trunc_chars=0 会把会话裁到只剩最后一条，必须兜回默认：得 %d 期望 %d",
			cfg.Context.HardTruncChars, d.Context.HardTruncChars)
	}
	if cfg.Context.KeepRecentChars != d.Context.KeepRecentChars {
		t.Errorf("keep_recent_chars 负值必须兜回默认：得 %d", cfg.Context.KeepRecentChars)
	}
	if cfg.Doom.WarnAfter != d.Doom.WarnAfter {
		t.Errorf("warn_after=0 会让 isSameRunLocked 切出空切片后越界，必须兜回默认：得 %d", cfg.Doom.WarnAfter)
	}
	// 合理但偏小：保留用户写的数，不"看着小就改写"
	if cfg.Context.SummaryMaxChars != 500 || cfg.Context.StateMaxChars != 500 {
		t.Errorf("明确的意图不该被改写：summary=%d state=%d", cfg.Context.SummaryMaxChars, cfg.Context.StateMaxChars)
	}
}

// 正常值一条都不该被兜（否则这条闸就成了第二个默认值来源）。
func TestValidValuesUntouched(t *testing.T) {
	root := t.TempDir()
	writeUserJSON(t, root, `{"context":{"hard_trunc_chars":80000,"keep_recent_chars":40000,`+
		`"state_max_chars":120,"state_max_files":3},"doom":{"warn_after":5}}`)
	cfg, err := Load(root)
	if err != nil {
		t.Fatalf("Load 失败：%v", err)
	}
	if cfg.Context.HardTruncChars != 80000 || cfg.Context.KeepRecentChars != 40000 ||
		cfg.Context.StateMaxChars != 120 || cfg.Context.StateMaxFiles != 3 || cfg.Doom.WarnAfter != 5 {
		t.Fatalf("合法值被改写了：%+v %+v", cfg.Context, cfg.Doom)
	}
}

// 「兜了哪些键 Load 会往 stderr 记一行」这句承诺必须对所有键成立：小邻 实测到只有
// 新加的两个键记名，max_tokens / chars_per_token / attachment_tokens / state_max_* 被兜时
// 是静默的——"有没有被说出去"取决于被兜的是哪个键，而不是"有没有被兜"。
func TestBackfilledKeysAreAllNamedOnStderr(t *testing.T) {
	root := t.TempDir()
	writeUserJSON(t, root, `{"context":{"max_tokens":0,"chars_per_token":0,"attachment_tokens":-5,`+
		`"state_max_files":0,"state_max_chars":0}}`)
	old := os.Stderr
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stderr = w
	cfg, lerr := Load(root)
	w.Close()
	os.Stderr = old
	out, _ := io.ReadAll(r)
	if lerr != nil {
		t.Fatalf("Load 失败：%v", lerr)
	}
	for _, k := range []string{"max_tokens", "chars_per_token", "attachment_tokens", "state_max_files", "state_max_chars"} {
		if !strings.Contains(string(out), k) {
			t.Errorf("%s 被兜回了默认却没被说出来（stderr 里没有这个键名）", k)
		}
	}
	d := Default()
	if cfg.Context.MaxTokens != d.Context.MaxTokens || cfg.Context.CharsPerToken != d.Context.CharsPerToken ||
		cfg.Context.AttachmentTokens != 0 || cfg.Context.StateMaxFiles != d.Context.StateMaxFiles ||
		cfg.Context.StateMaxChars != d.Context.StateMaxChars {
		t.Errorf("兜底本身要照常：%+v", cfg.Context)
	}
}

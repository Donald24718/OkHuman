package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// 出厂 config/default.json 里**不再有** state_max_* 两个键：默认值的唯一来源是 Default()。
// 读的是仓库里那份真文件，钉三件事：键不在文件里（加回来就红）、Load 出来是 Default() 的值、
// user.json 的覆盖与"写 0 兜回默认"都照常。
func TestShippedDefaultJSONLeavesStateLimitsToDefaults(t *testing.T) {
	src, err := os.ReadFile(filepath.Join("..", "..", "config", "default.json"))
	if err != nil {
		t.Fatalf("读仓库里的 config/default.json 失败：%v", err)
	}
	// 出厂文件里不该再有这两个键——默认值的唯一来源是 Default()，加回来就是第二个来源。
	var shipped struct {
		Context map[string]json.RawMessage `json:"context"`
	}
	if err := json.Unmarshal(src, &shipped); err != nil {
		t.Fatalf("解析 config/default.json 失败：%v", err)
	}
	for _, k := range []string{"state_max_files", "state_max_chars"} {
		if _, ok := shipped.Context[k]; ok {
			t.Errorf("config/default.json 里又出现了 %s：默认值只能有一处（Default()）", k)
		}
	}
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "config"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config", "default.json"), src, 0o644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(root)
	if err != nil {
		t.Fatalf("Load 失败：%v", err)
	}
	d := Default().Context
	if cfg.Context.StateMaxFiles != d.StateMaxFiles || cfg.Context.StateMaxChars != d.StateMaxChars {
		t.Errorf("出厂配置下应当拿到 Default() 的 %d/%d，实得 %d/%d",
			d.StateMaxFiles, d.StateMaxChars, cfg.Context.StateMaxFiles, cfg.Context.StateMaxChars)
	}
	// 实例想抬就抬：user.json 的覆盖不受影响（现役实例正是这么写的）
	if err := os.WriteFile(filepath.Join(root, "config", "user.json"),
		[]byte(`{"context":{"state_max_chars":30000}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg2, err := Load(root)
	if err != nil {
		t.Fatalf("带 user.json 的 Load 失败：%v", err)
	}
	if cfg2.Context.StateMaxChars != 30000 {
		t.Errorf("user.json 的 state_max_chars 没生效：%d", cfg2.Context.StateMaxChars)
	}
	if cfg2.Context.StateMaxFiles != d.StateMaxFiles {
		t.Errorf("个数上限不该被动：得 %d，要 %d", cfg2.Context.StateMaxFiles, d.StateMaxFiles)
	}

	// 手写 0（绕过 /config 校验）必须被兜回默认，不能变成"谁都进不来"
	if err := os.WriteFile(filepath.Join(root, "config", "user.json"),
		[]byte(`{"context":{"state_max_chars":0,"state_max_files":0}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg3, err := Load(root)
	if err != nil {
		t.Fatalf("写 0 的 Load 失败：%v", err)
	}
	if cfg3.Context.StateMaxChars != d.StateMaxChars || cfg3.Context.StateMaxFiles != d.StateMaxFiles {
		t.Errorf("写 0 应被兜回默认 %d/%d，实得 %d/%d", d.StateMaxFiles, d.StateMaxChars,
			cfg3.Context.StateMaxFiles, cfg3.Context.StateMaxChars)
	}
}

// 状态层的读侧（2026-11-29 小邻 A1）：写侧落盘而读侧不接 = 特性重启即失效。
// 这条测试钉的就是"落下去的能读回来"，以及坏形状整份拒载。
package persist

import (
	"os"
	"path/filepath"
	"testing"

	"okhuman/internal/types"
)

func TestLoadSessionFileReadsStateLayer(t *testing.T) {
	dir := t.TempDir()
	body := `{"no":4,"seq":9,"state":{"messages":[{"role":"user","content":"在","seq":7},{"role":"user","content":"旧条目没有这个字段"}],` +
		`"state_refs":[{"path":"/a.md","hash":"deadbeef","added_seq":3},{"path":"/b.md"}],` +
		`"state_snapshot":"[状态层] 快照正文"}}`
	if err := os.WriteFile(filepath.Join(dir, SessionFile), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := LoadSessionFile(dir)
	if err != nil || s == nil {
		t.Fatalf("带状态层的会话应能加载：s=%v err=%v", s, err)
	}
	if len(s.State.StateRefs) != 2 || s.State.StateRefs[0].Path != "/a.md" ||
		s.State.StateRefs[0].Hash != "deadbeef" ||
		s.State.StateRefs[1].Path != "/b.md" || s.State.StateRefs[1].Hash != "" {
		t.Fatalf("注册表读回不对：%+v", s.State.StateRefs)
	}
	// 2026-12-13 起 seq 已从模型与代码里整体去掉（它不参与任何计算，只有 53 行兼容代码
	// 在维护它）。旧 session.json 里那些 seq / added_seq / seq_from 键必须被**忽略**而不是
	// 报错：升级不该让上一版落盘的会话读不出来。
	if len(s.State.Messages) != 2 || types.AsString(s.State.Messages[0].Content) != "在" {
		t.Fatalf("旧文件里的消息应照常读回：%+v", s.State.Messages)
	}
	if s.State.StateSnapshot != "[状态层] 快照正文" {
		t.Fatalf("快照读回不对：%q", s.State.StateSnapshot)
	}
	// 没有状态层的旧文件照旧能读（字段是可选的）
	if err := os.WriteFile(filepath.Join(dir, SessionFile),
		[]byte(`{"no":1,"seq":1,"state":{"messages":[{"role":"user","content":"x"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, err = LoadSessionFile(dir); err != nil || s == nil || len(s.State.StateRefs) != 0 {
		t.Fatalf("旧格式应照读：s=%v err=%v", s, err)
	}
	// 半份注册表比报错更危险：宁缺毋半
	for name, bad := range map[string]string{
		"refs 非数组":   `{"no":1,"seq":1,"state":{"messages":[],"state_refs":{}}}`,
		"项缺 path":    `{"no":1,"seq":1,"state":{"messages":[],"state_refs":[{"hash":"x"}]}}`,
		"项不是对象":      `{"no":1,"seq":1,"state":{"messages":[],"state_refs":["/a.md"]}}`,
		"path 是相对的":  `{"no":1,"seq":1,"state":{"messages":[],"state_refs":[{"path":"a.md"}]}}`,
		"hash 不是字符串": `{"no":1,"seq":1,"state":{"messages":[],"state_refs":[{"path":"/a.md","hash":7}]}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, SessionFile), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if s, err = LoadSessionFile(dir); s != nil || err == nil {
			t.Errorf("%s：应整份拒载，实际 s=%v err=%v", name, s, err)
		}
	}
}

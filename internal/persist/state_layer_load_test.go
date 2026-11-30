// 状态层的读侧（2026-11-29 小邻 A1）：写侧落盘而读侧不接 = 特性重启即失效。
// 这条测试钉的就是"落下去的能读回来"，以及坏形状整份拒载。
package persist

import (
	"os"
	"path/filepath"
	"testing"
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
		s.State.StateRefs[0].Hash != "deadbeef" || s.State.StateRefs[0].AddedSeq != 3 ||
		s.State.StateRefs[1].Path != "/b.md" || s.State.StateRefs[1].Hash != "" {
		t.Fatalf("注册表读回不对：%+v", s.State.StateRefs)
	}
	// 条目自带的 seq 必须读回（写侧写了不读 = 重启后只能退回按条数反推，中途删过又错位）；
	// 没带号的（手写文件里出现在带号之后）按前一条 +1 续上，保持单调。
	if len(s.State.Messages) != 2 || s.State.Messages[0].Seq != 7 || s.State.Messages[1].Seq != 8 {
		t.Fatalf("条目 seq 读回/补齐不对：%+v", s.State.Messages)
	}
	if s.State.StateSnapshot != "[状态层] 快照正文" {
		t.Fatalf("快照读回不对：%q", s.State.StateSnapshot)
	}
	// 整段都没有 seq（补丁前落盘的会话）：按尾段 S-N+1..S 补齐，区间计算就不用再反推
	if err := os.WriteFile(filepath.Join(dir, SessionFile),
		[]byte(`{"no":1,"seq":9,"state":{"messages":[{"role":"user","content":"a"},{"role":"user","content":"b"}]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if s, err = LoadSessionFile(dir); err != nil || len(s.State.Messages) != 2 ||
		s.State.Messages[0].Seq != 8 || s.State.Messages[1].Seq != 9 {
		t.Fatalf("旧会话的 seq 补齐不对：s=%v msgs=%+v err=%v", s == nil, msgSeqs(s), err)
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
		"refs 非数组":      `{"no":1,"seq":1,"state":{"messages":[],"state_refs":{}}}`,
		"项缺 path":       `{"no":1,"seq":1,"state":{"messages":[],"state_refs":[{"hash":"x"}]}}`,
		"项不是对象":         `{"no":1,"seq":1,"state":{"messages":[],"state_refs":["/a.md"]}}`,
		"path 是相对的":     `{"no":1,"seq":1,"state":{"messages":[],"state_refs":[{"path":"a.md"}]}}`,
		"hash 不是字符串":    `{"no":1,"seq":1,"state":{"messages":[],"state_refs":[{"path":"/a.md","hash":7}]}}`,
		"added_seq 非数字": `{"no":1,"seq":1,"state":{"messages":[],"state_refs":[{"path":"/a.md","added_seq":"3"}]}}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, SessionFile), []byte(bad), 0o644); err != nil {
			t.Fatal(err)
		}
		if s, err = LoadSessionFile(dir); s != nil || err == nil {
			t.Errorf("%s：应整份拒载，实际 s=%v err=%v", name, s, err)
		}
	}
}

// 测试用的取号小工具（断言失败时打印得清楚些）。
func msgSeqs(s *Snapshot) []int {
	if s == nil || s.State == nil {
		return nil
	}
	out := make([]int, len(s.State.Messages))
	for i, e := range s.State.Messages {
		out[i] = e.Seq
	}
	return out
}

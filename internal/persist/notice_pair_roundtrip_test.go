package persist

// 落盘→重载往返：system_notice 容器对（心跳、强停、状态项、摘要都经它构造）写出去之后必须能
// 原样读回来。v13 复核五方都只测了生成侧，没测这一环 —— 容器对的 assistant 半边当时没有
// Content，落盘成 "content": null，而 validEntry 只接受字符串或数组 → 整份会话被拒、
// 实例从空会话开始（丢的是整条上下文，不是那一条）。2026-12-25 主人在 .3 实机撞上。
//
// 反向钉桩（实测，2026-12-25）：把 types.SystemNoticePair 里的 Content:"" 去掉 → 先红在写入侧
// 断言（落盘出现 "content":null）。再把写入侧断言摘掉 → 读入侧自己也会红：LoadSessionFile 报
// "第 0 条消息形状不被接受（role 须为字符串，content 须为字符串或数组）"。两条腿各钉一侧，
// 所以两处退化都能各自抓到，不是一条测试替另一条兜底。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"okhuman/internal/types"
)

func TestNoticePairSurvivesSaveLoadRoundTrip(t *testing.T) {
	dir := t.TempDir()
	pair := types.SystemNoticePair("sys-1", types.NoticeHeartbeat, "（心跳：系统主动开启一轮）")
	if len(pair) != 2 {
		t.Fatalf("容器对应是两条，实得 %d", len(pair))
	}
	snap := &Snapshot{No: 2, State: &types.SessionState{
		Messages: append(pair, types.RawEntry{Role: "user", Content: "主人的一条"}),
	}}
	data, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, SessionFile), data, 0o644); err != nil {
		t.Fatal(err)
	}
	// 写入侧：头的正文必须是空串。这一条单独存在，是因为读入侧万一放宽也救不了"写出 null"这个退化。
	if strings.Count(string(data), `"content":""`) < 1 || strings.Contains(string(data), `"content":null`) {
		t.Fatalf("容器对落盘出现了 content:null，这样的文件下次载不回来：%s", string(data))
	}
	got, err := LoadSessionFile(dir)
	if err != nil {
		t.Fatalf("含容器对的会话应能载入（被拒 = 整条上下文丢）：%v", err)
	}
	if got == nil || len(got.State.Messages) != 3 {
		t.Fatalf("条目数不对：%v", got)
	}
	head := got.State.Messages[0]
	if head.Role != "assistant" || len(head.ToolCalls) != 1 || head.ToolCalls[0].ID != "sys-1" ||
		head.ToolCalls[0].Function.Name != types.SystemNoticeTool ||
		!strings.Contains(head.ToolCalls[0].Function.Arguments, string(types.NoticeHeartbeat)) {
		t.Fatalf("容器对的头读回不对：%+v", head)
	}
	tail := got.State.Messages[1]
	if tail.Role != "tool" || tail.ToolCallID == nil || *tail.ToolCallID != "sys-1" ||
		types.AsString(tail.Content) != "（心跳：系统主动开启一轮）" {
		t.Fatalf("容器对的结果读回不对：%+v", tail)
	}
}

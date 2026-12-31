package background

import (
	"testing"
	"time"

	"okhuman/internal/tools"
	"okhuman/internal/types"
)

func settleWait(t *testing.T, done <-chan *types.PendingBackgroundTask) *types.PendingBackgroundTask {
	t.Helper()
	select {
	case tk := <-done:
		return tk
	case <-time.After(3 * time.Second):
		t.Fatal("settle 回调 3s 内未触发")
		return nil
	}
}

// 成功判断看 OK 字段，不看正文前缀。
func TestSettleOKIgnoresFailPrefixInText(t *testing.T) {
	o := NewOrchestrator()
	done := make(chan *types.PendingBackgroundTask, 1)
	pr := make(chan types.ToolOutcome, 1)
	o.OnBackgroundStart(types.BackgroundStartArgs{
		CallID:    "c1",
		ToolName:  "bash",
		StartedAt: time.Now().UnixMilli() - 1234,
		Promise:   pr,
		OnSettled: func(tk *types.PendingBackgroundTask) { done <- tk },
	})
	pr <- types.ToolOutcome{Text: tools.ToolFailPrefix + "some log line", OK: true}
	tk := settleWait(t, done)
	if !tk.OK {
		t.Errorf("正文以失败前缀开头但工具层成功 → OK 必须 true，实际 false（旧 bug 复发）")
	}
	if !tk.Settled {
		t.Errorf("Settled 应为 true")
	}
	if tk.Result != tools.ToolFailPrefix+"some log line" {
		t.Errorf("Result 必须原样保留正文（含前缀，给模型看）：%q", tk.Result)
	}
	if tk.DurationMs <= 0 {
		t.Errorf("DurationMs 应 >0，实际 %d", tk.DurationMs)
	}
}

func TestSettleOKFalseFromField(t *testing.T) {
	o := NewOrchestrator()
	done := make(chan *types.PendingBackgroundTask, 1)
	pr := make(chan types.ToolOutcome, 1)
	o.OnBackgroundStart(types.BackgroundStartArgs{
		CallID:    "c2",
		ToolName:  "bash",
		StartedAt: time.Now().UnixMilli(),
		Promise:   pr,
		OnSettled: func(tk *types.PendingBackgroundTask) { done <- tk },
	})
	pr <- types.ToolOutcome{Text: tools.ToolFailPrefix + "参数 command 缺失或不是字符串", OK: false}
	tk := settleWait(t, done)
	if tk.OK {
		t.Errorf("工具层出错必须 OK=false")
	}
}

// bash 非零退出码仍是工具层成功。
func TestSettleOKTrueForFailedCommandExitCode(t *testing.T) {
	o := NewOrchestrator()
	done := make(chan *types.PendingBackgroundTask, 1)
	pr := make(chan types.ToolOutcome, 1)
	o.OnBackgroundStart(types.BackgroundStartArgs{
		CallID:    "c3",
		ToolName:  "bash",
		StartedAt: time.Now().UnixMilli(),
		Promise:   pr,
		OnSettled: func(tk *types.PendingBackgroundTask) { done <- tk },
	})
	pr <- types.ToolOutcome{Text: "退出码: 1\n", OK: true}
	tk := settleWait(t, done)
	if !tk.OK {
		t.Errorf("命令退出码非 0 必须仍 OK=true（工具层成功），实际 false")
	}
}

func TestCapBytesValidUTF8(t *testing.T) {
	for _, tc := range []struct {
		in   string
		n    int
		want string
	}{
		{"aé", 2, "a"}, {"éx", 2, "é"}, {string([]byte{'a', 0xff, 'b'}), 3, "ab"},
	} {
		if got := capBytes(tc.in, tc.n); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

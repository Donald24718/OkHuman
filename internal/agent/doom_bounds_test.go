package agent

// 运行时守卫（2026-12-30，小邻二轮）：doom.warn_after 的两个入口都在配置侧拦（/config 按
// ≥2 拒绝、手改文件在 config.Load 兜回默认，见 config.degenerate_bounds_test）。这里钉的是
// 另一层：RunOptions.DoomWarnAfter 由调用方现搭，退化值不能让 §8 摔或误报。
import (
	"context"
	"testing"

	"okhuman/internal/types"
)

func sameBatches(n int) [][]types.ToolCall {
	var bs [][]types.ToolCall
	for i := 1; i <= n; i++ {
		// 同一条命令、同一个工具：三批完全相同（用 not_a_tool：不真起进程，也照样是"被调用过"）
		bs = append(bs, []types.ToolCall{otherCall(idOf(i))})
	}
	return bs
}

func idOf(i int) string {
	return []string{"c1", "c2", "c3", "c4"}[i-1]
}

// 退化值：不摔、不误报，三次调用照常各执行一次。
func TestDoomWarnAfterDegenerateIsInert(t *testing.T) {
	for _, n := range []int{0, 1, -3} {
		c := &scriptClient{batches: sameBatches(3), text: "收尾"}
		a := newScriptAgent(t, c)
		opt := testRunOpt()
		opt.DoomWarnAfter = n
		if _, err := a.Run(context.Background(), "跑", opt); err != nil {
			t.Fatalf("warn_after=%d：本轮不该出错（旧实现在这里越界）：%v", n, err)
		}
		if w := sessionWarnings(a); len(w) != 0 {
			t.Errorf("warn_after=%d：n<2 时不该有任何警告/强停（1 会把任何第二次调用都算重复）：%v", n, w)
		}
		got := sessionToolReplies(a)
		for _, id := range []string{"c1", "c2", "c3"} {
			if _, ok := got[id]; !ok {
				t.Errorf("warn_after=%d：调用 %s 该照常执行并回填，会话里只有 %v", n, id, keysOf(got))
			}
		}
	}
}

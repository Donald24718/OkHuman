// 手动压缩的前端事件（compress / compress_delta）此前没有任何测试覆盖，而它的接线代码
// 一度在两条路径上各抄一份（2026-11-13 四方审计 C1）。这里钉住两件事：
// 压缩过程必须发出事件；调用结束后监听必须注销干净（否则下一次压缩会把事件投给旧回调）。
package agent

import (
	"context"
	"strings"
	"testing"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/types"
)

type summaryClient struct{}

func (summaryClient) CompleteStream(context.Context, []types.Message, []types.ToolSpec,
	func(types.Delta), int) (*types.Response, error) {
	return &types.Response{Content: "这是压缩出来的总结"}, nil
}

func compressAgent(t *testing.T) (*Agent, *ctxmgr.Manager) {
	t.Helper()
	cm := ctxmgr.NewManager(summaryClient{}, ctxmgr.Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", t.TempDir())
	for i := 0; i < 8; i++ {
		cm.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("记录内容", 60)})
	}
	return New(summaryClient{}, "系统提示", cm), cm
}

func TestCompressNowWithEventsEmitsThenUnwires(t *testing.T) {
	a, cm := compressAgent(t)
	var got []string
	detail, ok := a.CompressNowWithEvents(func(e types.AgentEvent) {
		if s, _ := e["type"].(string); s != "" {
			got = append(got, s)
		}
	})
	if !ok {
		t.Fatalf("压缩应成功：%s", detail)
	}
	if !contains(got, "compress") {
		t.Errorf("没有收到压缩结果事件：%v", got)
	}
	// 再压一次：事件不得再投给上一次调用留下的回调。
	before := len(got)
	for i := 0; i < 8; i++ {
		cm.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("第二批记录", 60)})
	}
	if _, ok := cm.CompressNow(); !ok {
		t.Fatal("夹具没能造出第二次压缩，注销无从验证")
	}
	if len(got) != before {
		t.Errorf("调用结束后监听仍在投递事件：%v", got[before:])
	}
}

func contains(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// /stop 能不能打断手动压缩：小鲸 2026-12-13 第六轮读代码判"打不断"（说 Stop 只取消 run
// 的两个 cancel，手动压缩期间都是 nil）。实际 CompressNowWithEvents 自己登记 runCancel 并
// SetRunSignal，Stop() 取消的就是它。读代码会走眼，这条接线就用测试钉住。
type stalledClient struct{ entered chan struct{} }

func (c stalledClient) CompleteStream(ctx context.Context, _ []types.Message, _ []types.ToolSpec,
	_ func(types.Delta), _ int) (*types.Response, error) {
	c.entered <- struct{}{} // 告诉测试：压缩请求已经在飞
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestStopInterruptsManualCompress(t *testing.T) {
	entered := make(chan struct{}, 1)
	cm := ctxmgr.NewManager(stalledClient{entered}, ctxmgr.Cfg{
		MaxTokens: 100000, KeepRecentChars: 200, HardTruncChars: 200,
		CharsPerToken: 1, KeepSummaries: 5, SummaryMaxChars: 30000,
	}, "系统提示", t.TempDir())
	for i := 0; i < 8; i++ {
		cm.AddMessage(&types.RawEntry{Role: "user", Content: strings.Repeat("记录内容", 60)})
	}
	before := len(cm.Session().Messages)
	a := New(stalledClient{entered}, "系统提示", cm)
	go func() { <-entered; a.Stop() }()

	detail, ok := a.CompressNowWithEvents(nil)
	if ok {
		t.Errorf("被 /stop 打断的压缩不该报成功：%s", detail)
	}
	if !strings.Contains(detail, "停止") && !strings.Contains(detail, "取消") {
		t.Errorf("文案应说实话：是被停止打断了，%s", detail)
	}
	if after := len(cm.Session().Messages); after != before {
		t.Errorf("打断压缩不许动会话：%d → %d", before, after)
	}
	if n := len(cm.Session().Summaries); n != 0 {
		t.Errorf("被打断的压缩留下了 %d 条总结（占位也算）", n)
	}
}

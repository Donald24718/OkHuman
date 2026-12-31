package llm

// 六项之 6：夹具的压缩分支此前只看脚本、完全不看 ctx ——「压缩流被 /stop 打断」在测试里
// 根本不可能发生，围绕它的断言只会假通过。现在压缩增量与主循环增量同一规则：可被取消。
import (
	"context"
	"testing"
	"time"

	"okhuman/internal/types"
)

func TestFakeCompressStreamIsCancellable(t *testing.T) {
	f := NewFakeLLM([]FakeStep{{Type: "compress", Text: "不该走到这里的总结", Deltas: []types.Delta{
		{Text: "第一段"}, {Text: "第二段"}, {Text: "第三段"},
	}}})
	f.ChunkDelayMS = 30
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(40 * time.Millisecond); cancel() }()

	var got int
	resp, err := f.CompleteStream(ctx,
		[]types.Message{{Role: "user", Content: types.CompressInstructionMarker + "把最旧的一批写成总结"}},
		[]types.ToolSpec{{Name: "bash"}}, func(types.Delta) { got++ }, 5000)
	if err == nil {
		t.Fatalf("被取消的压缩流必须报错，却返回了 %+v", resp)
	}
	if resp != nil {
		t.Errorf("取消后不该带出聚合响应：%+v", resp)
	}
	if got == 0 {
		t.Error("取消前应当已经推出若干增量（压缩事件流的断言才有东西可断）")
	}
	if got >= 3 {
		t.Errorf("取消后还在继续推增量：%d 段", got)
	}
	if n := len(f.Requests); n != 0 {
		t.Errorf("被取消的压缩不该记成一次完整请求（Requests 是请求数断言的依据）：%d", n)
	}
}

// 不取消时压缩增量照常推出、请求照常记一次（别把既有夹具的契约改成只能中断）。
func TestFakeCompressStreamNotCancelledStillWorks(t *testing.T) {
	f := NewFakeLLM([]FakeStep{{Type: "compress", Text: "正常总结", Deltas: []types.Delta{{Text: "一段"}}}})
	var got int
	resp, err := f.CompleteStream(context.Background(),
		[]types.Message{{Role: "user", Content: types.CompressInstructionMarker + "写总结"}},
		nil, func(types.Delta) { got++ }, 5000)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Content != "正常总结" || got != 1 || len(f.Requests) != 1 {
		t.Fatalf("增量/响应/请求记录变了：%d %+v %d", got, resp, len(f.Requests))
	}
}

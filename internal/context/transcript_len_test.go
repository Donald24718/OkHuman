package context

// transcriptLen 与 Transcript 必须是同一个数（同一个片段函数两处消费，见 compress.go）。
// 这条钉的是"只数长度"那次改写没有把口径挪开——标签、换行、空正文的 assistant 都算在内。

import (
	"testing"

	"okhuman/internal/textutil"
	"okhuman/internal/types"
)

func TestTranscriptLenMatchesTranscript(t *testing.T) {
	cases := [][]types.RawEntry{
		{{Role: "user", Content: "一句话"}},
		{{Role: "assistant", Content: "回复", ToolCalls: []types.ToolCall{
			{Function: types.Function{Name: "bash", Arguments: `{"command":"ls 中文"}`}}}},
			{Role: "tool", Content: "结果\n第二行"}},
		{{Role: "assistant", Content: ""}, {Role: "whatever", Content: "没见过的 role"}},
		{},
	}
	for i, batch := range cases {
		want := textutil.UTF16Len(transcriptTextForTest(batch))
		if got := transcriptLen(batch); got != want {
			t.Errorf("第 %d 批：数出来 %d，拼出来 %d —— 两处口径不同", i, got, want)
		}
	}
}

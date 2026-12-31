package llm

import (
	"strings"
	"testing"
	"time"

	"okhuman/internal/types"
)

func TestClientContracts(t *testing.T) {
	for _, tc := range []struct{ timeout, stream, minutes int }{{300000, 120000, 2}, {300000, 0, 10}, {900000, 0, 15}} {
		c := NewOpenAiClient(ClientConfig{TimeoutMS: tc.timeout, StreamIdleMS: tc.stream})
		if got := c.idleFallback(); got != time.Duration(tc.minutes)*time.Minute {
			t.Fatalf("got %v, want %d minutes", got, tc.minutes)
		}
	}
	c := NewOpenAiClient(ClientConfig{Model: "m"})
	msgs := []types.Message{{Role: "assistant", Content: types.CompressInstructionMarker}}
	b, _ := c.buildBody(msgs, []types.ToolSpec{{Name: "bash"}}, true)
	if !strings.Contains(string(b), `"tool_choice":"auto"`) {
		t.Errorf("body = %s", b)
	}
}

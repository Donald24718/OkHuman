package server

import (
	"testing"
	"time"

	"okhuman/internal/config"
	"okhuman/internal/llm"
	"okhuman/internal/types"
)

// TestHeartbeatFiresAndResets 空闲心跳端到端（2026-10-17）：FakeLLM 全链路——
// 把 LastRunEnd 拨到 61 秒前（阈值 1 分钟）→ 心跳必须真的入队并开启一轮 run
// （会话里出现 system_notice 容器对：调用 + 装着心跳提示词的 tool 结果，再接模型回复），且触发后计时归零、不会在
// 后续 tick 反复入队（否则 agent 会变成自循环烧 LLM）。
// TestHeartbeatSkippedInEmptySession 空会话不发起心跳轮（G2）：只有 system 前缀的请求
// 严格后端会拒，而现网 quirk 是空会话首条就是 assistant 心跳 —— 两条都在这里钉住。
func TestHeartbeatSkippedInEmptySession(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	// 必须显式开心跳：默认 Enabled=false 时 tick 直接 continue，这条就成了死钉
	//（小和 + 小影 各自独立抓到：拔掉 G2 闸测试仍绿）。
	cfg.Heartbeat = config.HeartbeatCfg{Enabled: true, IntervalMin: 1, Prompt: "（心跳测试提示词）"}
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "text", Text: "不该出现"}})
	a := CreateAgentState(cfg, fake, "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	st.LastRunEnd.Store(time.Now().UnixMilli() - 61000)
	stop := startHeartbeat(st, a, 20)
	defer stop()
	time.Sleep(800 * time.Millisecond)
	if n := len(a.CM().Session().Messages); n != 0 {
		t.Errorf("空会话里心跳不该造出消息：%d 条：%#v", n, a.CM().Session().Messages)
	}
	if n := len(fake.Requests); n != 0 {
		t.Errorf("空会话里心跳不该付 LLM 调用：%d 次", n)
	}
}

func TestHeartbeatFiresAndResets(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	cfg.Heartbeat = config.HeartbeatCfg{Enabled: true, IntervalMin: 1, Prompt: "（心跳测试提示词）"}
	fake := llm.NewFakeLLM([]llm.FakeStep{
		{Type: "text", Text: "（心跳轮）无待办，状态正常。"},
		{Type: "text", Text: "不该出现的第二轮"},
	})
	a := CreateAgentState(cfg, fake, "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)

	// G2 首条防护：会话为空时不发起本轮。先放一条 user，心跳才会真的跑。
	a.CM().AddMessage(&types.RawEntry{Role: "user", Content: "先有一条用户消息"})

	// 拨到"上次 run 结束在 61 秒前"
	st.LastRunEnd.Store(time.Now().UnixMilli() - 61000)
	stop := startHeartbeat(st, a, 20)
	defer stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if len(a.CM().Session().Messages) >= 4 {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	// 契约：心跳不落 assistant 正文，而是 system_notice 容器对（kind=heartbeat）。
	msgs := a.CM().Session().Messages
	if len(msgs) < 4 {
		t.Fatalf("心跳未开启一轮 run：会话消息=%d：%#v", len(msgs), msgs)
	}
	call, res := msgs[1], msgs[2]
	if call.Role != "assistant" || len(call.ToolCalls) != 1 || call.ToolCalls[0].Function.Name != types.SystemNoticeTool {
		t.Fatalf("心跳应是 system_notice 调用：%+v", call)
	}
	if got := call.ToolCalls[0].Function.Arguments; got != types.SystemNoticeArgs(types.NoticeHeartbeat) {
		t.Errorf("容器 args 应是 %q，实际 %q", types.SystemNoticeArgs(types.NoticeHeartbeat), got)
	}
	if res.Role != "tool" || res.ToolCallID == nil || *res.ToolCallID != call.ToolCalls[0].ID {
		t.Fatalf("心跳正文应是配对的 tool 结果：%+v", res)
	}
	if types.AsString(res.Content) != "（心跳测试提示词）" {
		t.Errorf("心跳提示词未原样进容器：%v", res.Content)
	}
	if msgs[3].Role != "assistant" || types.AsString(msgs[3].Content) != "（心跳轮）无待办，状态正常。" {
		t.Errorf("模型回复不在预期位置：%+v", msgs[3])
	}

	// 触发后计时已重置：距 now 应远小于阈值
	if idle := time.Now().UnixMilli() - st.LastRunEnd.Load(); idle > 5000 {
		t.Errorf("触发后未重置计时：idle=%dms", idle)
	}

	// 不得反复触发：再等 300ms（15 个 tick），消息数不应增长
	before := len(msgs)
	time.Sleep(300 * time.Millisecond)
	if got := len(a.CM().Session().Messages); got != before {
		t.Errorf("心跳重复触发：消息数 %d → %d（同一空闲期只应触发一次）", before, got)
	}
}

// TestHeartbeatDisabledNoRun 开关关 → 即使空闲超阈值也不得开启 run。
func TestHeartbeatDisabledNoRun(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	cfg.Heartbeat = config.HeartbeatCfg{Enabled: false, IntervalMin: 1, Prompt: "（不该出现）"}
	fake := llm.NewFakeLLM([]llm.FakeStep{{Type: "text", Text: "不该出现"}})
	a := CreateAgentState(cfg, fake, "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, t.TempDir(), a)
	st.LastRunEnd.Store(time.Now().UnixMilli() - 61000)
	stop := startHeartbeat(st, a, 20)
	defer stop()
	time.Sleep(300 * time.Millisecond)
	if n := len(a.CM().Session().Messages); n != 0 {
		t.Errorf("开关关却开启了 run：消息数=%d", n)
	}
}

package tools

import "testing"

// system_notice 的 handler 是幂等 no-op：模型误调用只得到固定提示，不改任何状态。
// （真正的强停/警告由 agent 侧的重复调用检测接住，不靠这里特判。）
func TestSystemNoticeHandlerIsNoOp(t *testing.T) {
	Configure(30000, 600000, SearchSpec{})
	for _, args := range []map[string]interface{}{nil, {"kind": "bg_notice"}, {"kind": "任意"}} {
		text, refs, err := ExecuteToolWithAttaches("system_notice", args)
		if err != nil {
			t.Fatalf("误调用不该报错：%v", err)
		}
		if text != "禁止调用 system_notice：这是系统内部容器，不是可调用工具；请改用 bash、state、view_image 或 capabilities，不要重试。" || refs != nil {
			t.Errorf("返回不对：%q refs=%v", text, refs)
		}
	}
}

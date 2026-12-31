package server

// server 段三个键生效面不同（2026-12-30 一轮审计发现②）：此前整段进 restart，
// 「只换令牌」的补丁被回复成「未即时生效、需重启」——实际 auth_token 即时生效
//（CfgRef 快照实时读，令牌文件随 SetSelfID 同批重写），host/port 才要重启。
// 本测试钉住拆分口径：applied / restart 各归其位，且「说的」与「实际」一致。
import (
	"testing"
)

func TestServerPatchSplitsTokenAndAddr(t *testing.T) {
	// 只换令牌：applied 里有它、restart 为空，且新令牌当场可用（不重启）。
	// 独立 app：换掉令牌后固定测试令牌失效，后续用例不受牵连。
	ap := newCfgApp(t)
	var out map[string]interface{}
	code := postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{
		"server": map[string]interface{}{"auth_token": "rotated-hei-1"},
	}}, &out)
	if code != 200 {
		t.Fatalf("令牌补丁应 200，得 %d：%v", code, out)
	}
	if !hasLine(toAnyList(out["applied"]), "auth_token") {
		t.Errorf("applied 应说明 auth_token 即时生效：%v", out)
	}
	if l := toAnyList(out["restart"]); len(l) != 0 {
		t.Errorf("只换令牌不应有 restart 项：%v", l)
	}
	if c := doAuth(t, ap, "GET", "/status", "rotated-hei-1"); c != 200 {
		t.Errorf("新令牌应即时生效（不重启），/status 得 %d", c)
	}

	// 只改端口：restart 里有它、applied 为空（内存里的监听器不会跟着变）。
	ap = newCfgApp(t)
	code = postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{
		"server": map[string]interface{}{"port": 18999},
	}}, &out)
	if code != 200 {
		t.Fatalf("端口补丁应 200（内存更新+落盘成功），得 %d：%v", code, out)
	}
	if !hasLine(toAnyList(out["restart"]), "port") {
		t.Errorf("restart 应说明 port 需重启：%v", out)
	}
	if l := toAnyList(out["applied"]); len(l) != 0 {
		t.Errorf("只改端口不应有 applied 项：%v", l)
	}

	// 三个键一起改：各归其位，不互相吞。
	ap = newCfgApp(t)
	code = postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{
		"server": map[string]interface{}{"auth_token": "rotated-hei-2", "host": "0.0.0.0", "port": 18998},
	}}, &out)
	if code != 200 {
		t.Fatalf("混合补丁应 200，得 %d：%v", code, out)
	}
	if !hasLine(toAnyList(out["applied"]), "auth_token") {
		t.Errorf("applied 缺 auth_token：%v", out)
	}
	for _, want := range []string{"host", "port"} {
		if !hasLine(toAnyList(out["restart"]), want) {
			t.Errorf("restart 缺 %s：%v", want, out)
		}
	}
	if c := doAuth(t, ap, "GET", "/status", "rotated-hei-2"); c != 200 {
		t.Errorf("混合补丁后新令牌应即时生效，/status 得 %d", c)
	}
}

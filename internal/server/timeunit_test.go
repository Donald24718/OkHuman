package server

import (
	"net/http"
	"net/http/httptest"
	"okhuman/internal/config"
	"okhuman/internal/llm"
	"strings"
	"testing"
)

// TestConfigRejectsLegacyTimeKeys 已迁到 config_unknown_key_test.go（旧键=未知键）

// TestConfigPostSecRangeGuard 秒键的范围守卫：把旧毫秒数值填进秒键（手滑最常见形态）
// 必须 400，而不是接受一个 3.5 天的超时。
func TestConfigPostSecRangeGuard(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	a := CreateAgentState(cfg, llm.NewFakeLLM(nil), "sys", []PromptFileInfo{}, true, "")
	ap := New(NewAppState(cfg, t.TempDir(), a), nil)
	var out map[string]interface{}
	for _, bad := range []int{0, -5, 86401} {
		code := postJSON(ap, "/config", map[string]interface{}{
			"patch": map[string]interface{}{"tools": map[string]interface{}{"timeout_sec": bad}},
		}, &out)
		if code != 400 {
			t.Errorf("tools.timeout_sec=%d 应被拒（400），实际 %d body=%v", bad, code, out)
		}
	}
	for _, bad := range []int{0, 3601} {
		code := postJSON(ap, "/config", map[string]interface{}{
			"patch": map[string]interface{}{"llm": map[string]interface{}{"stream_idle_sec": bad}},
		}, &out)
		if code != 400 {
			t.Errorf("llm.stream_idle_sec=%d 应被拒（400），实际 %d", bad, code)
		}
	}
	if got := a.Cfg().Tools.TimeoutSec; got != config.Default().Tools.TimeoutSec {
		t.Errorf("非法值不应改动已生效配置：现=%d", got)
	}
}

// httpGet 取端点原文（断言回显 map 的键名）
func httpGet(t *testing.T, ap http.Handler, path string) string {
	t.Helper()
	srv := httptest.NewServer(authAs(ap))
	defer srv.Close()
	resp, err := srv.Client().Get(srv.URL + path)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := resp.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return sb.String()
}

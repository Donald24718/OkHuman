package server

import (
	"net/http/httptest"
	"strings"
	"testing"
)

// 写端点原有的 Origin/Host 两道守卫在 1d81b3d（2026-12-24，主人定：Host 白名单换
// token）被令牌鉴权整体取代：Origin/Host 不再被参考，关卡是 Bearer 令牌。
// 本文件钉的是这条后继语义（旧断言矩阵「本机无 Origin 放行 / 跨站 403」已不成立）：
//   - 无头（Host/Origin 任意组合）→ 401
//   - 错令牌（Origin 同样不影响）→ 401
//   - 正确令牌 → 跨站也放行：Origin 不再是关卡
//   - 页面渲染要发的四个静态 GET（/、/favicon.ico、/marked.min.js、/sanitize.js）
//     仍无头 200（浏览器对导航/子资源请求带不上自定义头）
//
// 端点 × 令牌的完整矩阵在 auth_test.go；这里只补验「Origin 维度」——
// 防止将来有人把 Origin/Host 判断悄悄加回来（那会挡住带令牌的跨站调用方）。
func TestTokenGateReplacesOriginGuard(t *testing.T) {
	ap, _ := authApp(t, testToken)

	post := func(host, origin, token string) int {
		req := httptest.NewRequest("POST", "/reset", strings.NewReader("{}"))
		req.Host = host
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		ap.ServeHTTP(rec, req)
		return rec.Code
	}
	// 非浏览器调用方（curl / 脚本 / QQ 桥 / 插件）不再有「无 Origin 放行」：
	// 无令牌 → 401，Host 与 Origin 都不改变这一点
	for _, host := range []string{"127.0.0.1:8451", "localhost:8451", "evil.example:8451"} {
		for _, origin := range []string{"", "http://127.0.0.1:8451", "http://evil.example"} {
			if c := post(host, origin, ""); c != 401 {
				t.Errorf("无令牌、Host=%s Origin=%q 应 401，得 %d", host, origin, c)
			}
		}
	}
	// 错令牌 → 401（跨站页面也一样）
	if c := post("127.0.0.1:8451", "http://evil.example", "wrong-token"); c != 401 {
		t.Errorf("错令牌应 401，得 %d", c)
	}
	// 正确令牌 → 跨站也放行：跨站页面带着令牌就能发带自定义头的 XHR
	if c := post("evil.example:8451", "http://evil.example", testToken); c != 200 {
		t.Errorf("正确令牌应放行（Origin 不再是关卡），得 %d", c)
	}
	// 四个开放静态 GET 仍无头 200
	for _, path := range []string{"/", "/favicon.ico", "/marked.min.js", "/sanitize.js"} {
		rec := httptest.NewRecorder()
		ap.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code != 200 {
			t.Errorf("%s 无头应仍 200，得 %d", path, rec.Code)
		}
	}
}

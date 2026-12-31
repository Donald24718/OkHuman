package server

// 路由表与"本实例自述"的不变式（2026-12-31，随表驱动改造一起落）。
//
// 这里钉的是**形状**，不是枚举：不写"必须正好 N 条"——清单的唯一真源就是 routeTable，
// 把条数写死等于再造一份要同步的拷贝，而这次改动的目的正是消掉那种拷贝。加一条路由
// 不必改这里；会红的是：漏写 summary、(method,path) 重复、路径不合法、把会改状态的
// 接口设成免鉴权、或表里某条其实分派不到（404）。
//
// 免鉴权那一组是**唯一**被写死的清单：它是安全边界（响应里不得含会话内容），
// 故意要新加一条时停下来想一想。

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"okhuman/internal/config"
	"okhuman/internal/llm"
	"okhuman/internal/tools"
)

// 免鉴权白名单：页面本身 + 它要加载的静态资源（浏览器对子资源带不上自定义头）。
var wantPublicPaths = map[string]bool{
	"/":              true,
	"/favicon.ico":   true,
	"/marked.min.js": true,
	"/sanitize.js":   true,
}

// newRouteProbe 起一个真的 App（FakeLLM，不落盘到仓库）并同时返回它：
// 表要读同一个实例的，不能另建一份——另建就可能出现"测的表与跑的表不是同一份"。
func newRouteProbe(t *testing.T) (*httptest.Server, *App) {
	t.Helper()
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	cfg.Data.Dir = t.TempDir()
	a := CreateAgentState(cfg, llm.NewFakeLLM(nil), "sys", []PromptFileInfo{}, true, "")
	ap := New(NewAppState(cfg, t.TempDir(), a), nil)
	srv := httptest.NewServer(ap)
	t.Cleanup(srv.Close)
	return srv, ap
}

func TestRouteTableShape(t *testing.T) {
	_, ap := newRouteProbe(t)
	seen := map[string]bool{}
	for _, r := range ap.routeTable() {
		where := r.meta.Method + " " + r.meta.Path
		if !strings.HasPrefix(r.meta.Path, "/") {
			t.Errorf("%s：path 不以 / 开头", where)
		}
		switch r.meta.Method {
		case http.MethodGet, http.MethodPost:
		default:
			t.Errorf("%s：method 只能是 GET 或 POST（其余没有对应 handler）", where)
		}
		if strings.TrimSpace(r.meta.Summary) == "" {
			t.Errorf("%s：没有 summary —— self=true 会输出一个空条目，读的人无从知道它管什么", where)
		}
		if n := len([]rune(r.meta.Summary)); n > 60 {
			t.Errorf("%s：summary %d 字，过长；自述要每条都装得下，细节以实际返回为准", where, n)
		}
		if seen[where] {
			t.Errorf("%s：重复条目（旧 switch 会静默让第一条盖掉第二条）", where)
		}
		seen[where] = true

		public := wantPublicPaths[r.meta.Path]
		if public && r.meta.Method != http.MethodGet {
			t.Errorf("%s：免鉴权只允许 GET", where)
		}
	}
	for _, r := range ap.routeTable() {
		if wantPublicPaths[r.meta.Path] {
			continue
		}
		if _, ok := webuiOpenPaths[r.meta.Path]; ok {
			t.Errorf("%s %s：在 webuiOpenPaths 里但不在测试的免鉴权白名单里——免鉴权清单被悄悄扩了", r.meta.Method, r.meta.Path)
		}
	}
}

// TestRouteTableAllReachable 两件事都要真的验到（小黑 指出第一件原先只覆盖到公开条目）：
//  1. 每条都**带着令牌**打一次，断言不是 404——鉴权门在分派之前，只看"不带令牌得 401"
//     根本走不到 route()，那 20 条非公开路由分不分得到是测不出来的。
//  2. 鉴权位与 webuiOpenPaths 一致：免鉴权的不带令牌也不 401，其余不带令牌必 401。
//
// 它读的是表本身，所以将来加路由自动覆盖，不需要在这儿补。
func TestRouteTableAllReachable(t *testing.T) {
	srv, ap := newRouteProbe(t)
	tbl := ap.routeTable()

	for _, r := range tbl {
		if r.meta.Path == "/events" {
			// SSE 会挂住连接（这里不等它）。它自己的可达性由 SSE 相关用例覆盖。
			continue
		}
		url := srv.URL + r.meta.Path
		public := wantPublicPaths[r.meta.Path]

		// 1) 带令牌：必须是"真的分派到了"（404 = 表里有这条却接不上）
		req, _ := http.NewRequest(r.meta.Method, url, strings.NewReader("{}"))
		req.Header.Set("Authorization", "Bearer "+testToken)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Errorf("%s %s：带令牌请求失败 %v", r.meta.Method, r.meta.Path, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == http.StatusNotFound {
			t.Errorf("%s %s：表里有这条却 404 —— 分派没接上", r.meta.Method, r.meta.Path)
		}

		// 2) 不带令牌：鉴权位必须与 webuiOpenPaths 一致
		req2, _ := http.NewRequest(r.meta.Method, url, strings.NewReader("{}"))
		resp2, err := srv.Client().Do(req2)
		if err != nil {
			t.Errorf("%s %s：不带令牌请求失败 %v", r.meta.Method, r.meta.Path, err)
			continue
		}
		resp2.Body.Close()
		if !public && resp2.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s %s：不带令牌应 401，得 %d", r.meta.Method, r.meta.Path, resp2.StatusCode)
		}
		if public && resp2.StatusCode == http.StatusUnauthorized {
			t.Errorf("%s %s：免鉴权路径却 401（页面加载会坏）", r.meta.Method, r.meta.Path)
		}
	}
	// 反方向：表里没有的路径必须 404（不能因为改造而静默兜到某个 handler）
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/not-a-route-xyz", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("404 探针请求失败：%v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Errorf("不存在的路径应 404，得 %d", resp.StatusCode)
	}
}

// TestInjectedSelfAPIEqualsRouteTable 保证"跑着的分派"与"self=true 说出来的清单"同源。
// 没有这一条，server 少调一次 tools.SetAPIDesc 不会有任何测试红——那正是这次改动最怕的
// 失效方式：接口在跑，自述里却没有。
func TestInjectedSelfAPIEqualsRouteTable(t *testing.T) {
	_, ap := newRouteProbe(t)
	got := tools.APIDescSnapshot()
	tbl := ap.routeTable()
	if len(got) != len(tbl) {
		t.Fatalf("注入的清单 %d 条，分派表 %d 条——不同源", len(got), len(tbl))
	}
	for i, want := range tbl {
		g := got[i]
		if g.Method != want.meta.Method || g.Path != want.meta.Path {
			t.Fatalf("第 %d 条不对：得 %s %s，望 %s %s", i, g.Method, g.Path, want.meta.Method, want.meta.Path)
		}
		if g.Summary != want.meta.Summary || g.Auth != !webuiOpenPaths[want.meta.Path] ||
			g.Mutates != (want.meta.Method != http.MethodGet) {
			t.Errorf("%s %s：自述字段与分派不一致（auth=%v mutates=%v summary=%q）",
				g.Method, g.Path, g.Auth, g.Mutates, g.Summary)
		}
	}
}

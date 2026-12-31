package server

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"okhuman/internal/config"
	"okhuman/internal/llm"
	"okhuman/internal/tools"
	"okhuman/webui"
)

// 鉴权：所有端点都要 `Authorization: Bearer <server.auth_token>`（见 authOK）。
// 别的测试文件里的 testToken/authAs 是给测试客户端补令牌，不测鉴权本身。

const testToken = "test-token-0123456789"

func authAs(ap http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Authorization", "Bearer "+testToken)
		ap.ServeHTTP(w, r)
	})
}

// authApp 造一个带令牌（token="" 即故意不配）的实例，root 是它的 Root（user.json 等落盘用）。
// assetRe 扫页面里引用的站内静态资源（src="/x" 或 href="/x"）。
var assetRe = regexp.MustCompile(`(?:src|href)="(/[^"?#]+)"`)

func authApp(t *testing.T, token string) (*App, string) {
	cfg := config.Default()
	cfg.Server.AuthToken = token
	cfg.Data.Dir = t.TempDir()
	root := t.TempDir()
	a := CreateAgentState(cfg, llm.NewFakeLLM([]llm.FakeStep{}), "sys", []PromptFileInfo{}, true, "")
	return New(NewAppState(cfg, root, a), nil), root
}

// serveAuth 给直接打在 ap 上的测试请求补令牌（等价于带令牌的调用方）。
func serveAuth(ap http.Handler, w http.ResponseWriter, r *http.Request) {
	r.Header.Set("Authorization", "Bearer "+testToken)
	ap.ServeHTTP(w, r)
}

func doAuth(t *testing.T, ap *App, method, path, tok string) int {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader("{}"))
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	rec := httptest.NewRecorder()
	ap.ServeHTTP(rec, req)
	return rec.Code
}

// 不带令牌、令牌错、GET 也要令牌 —— 三类都必须拒。
func TestEveryEndpointRequiresToken(t *testing.T) {
	ap, _ := authApp(t, testToken)
	for _, tc := range []struct{ method, path string }{
		{"GET", "/status"}, {"GET", "/history"}, {"GET", "/health"}, {"GET", "/events/poll?since=-1"},
		{"POST", "/reset"}, {"POST", "/enqueue"}, {"POST", "/config"},
	} {
		if c := doAuth(t, ap, tc.method, tc.path, ""); c != 401 {
			t.Errorf("%s %s 无令牌应 401，得 %d", tc.method, tc.path, c)
		}
		if c := doAuth(t, ap, tc.method, tc.path, "wrong-token"); c != 401 {
			t.Errorf("%s %s 错令牌应 401，得 %d", tc.method, tc.path, c)
		}
		if c := doAuth(t, ap, tc.method, tc.path, testToken); c == 401 {
			t.Errorf("%s %s 带正确令牌被拒了", tc.method, tc.path)
		}
	}
}

// 没配令牌时不能默默放行（那是"忘了配 = 无鉴权"的后路，主人明确不留）。
func TestMissingConfiguredTokenIsNotOpen(t *testing.T) {
	// 服务端自己没配令牌时先报自己的错（500），不去判客户端带没带 ——
	// "忘了配 = 全部放行"是主人明确不要的后路。
	ap, _ := authApp(t, "")
	for _, tok := range []string{"whatever", ""} {
		if c := doAuth(t, ap, "GET", "/status", tok); c != 500 {
			t.Errorf("服务端没配令牌应 500（带请求头 tok=%q），得 %d", tok, c)
		}
	}
}

// WebUI 页面无头可达（否则浏览器根本打不开），但页面里带上了本实例令牌，
// 而页面上的每个数据接口仍要头。
// WebUI 页面与它引用的静态资源必须无头可达（浏览器导航/子资源请求带不上自定义头）。
// 页面取的是**嵌进二进制的那份** webui/index.html（42faa09 起；构建期＝仓库同一文件）：
// 它引用了哪个资源，那个资源就必须被 webuiOpenPaths 覆盖 —— 新增静态资源忘了加
// 会在这里红（不是自造假页里的那几个）。
func TestWebuiPathsStayOpen(t *testing.T) {
	page, err := webui.FS.ReadFile("index.html")
	if err != nil {
		t.Fatalf("嵌入的 index.html 读不到：%v", err)
	}
	ap, _ := authApp(t, testToken)
	refs := map[string]bool{"/favicon.ico": true} // 浏览器隐式请求，页面上不会写出来
	for _, m := range assetRe.FindAllStringSubmatch(string(page), -1) {
		refs[m[1]] = true
	}
	if len(refs) < 3 {
		t.Fatalf("从页面里只扫出 %d 个资源引用，正则或页面不对", len(refs))
	}
	for path := range refs {
		rec := httptest.NewRecorder()
		ap.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
		if rec.Code == 401 || rec.Code == 403 {
			t.Errorf("WebUI 自己引用的资源 %s 要不了令牌（得 %d）—— 页面加载不出来；把它加进 webuiOpenPaths", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	ap.ServeHTTP(rec, httptest.NewRequest("GET", "/", nil))
	body := rec.Body.String()
	if !strings.Contains(body, "Bearer "+testToken) {
		t.Errorf("真页没有把本实例令牌递给前端")
	}
	if strings.Contains(body, "__AUTH_TOKEN__") {
		t.Errorf("真页里仍有 __AUTH_TOKEN__ 占位残留")
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("带令牌的页面必须 no-store（换令牌后旧页面会一路 401）")
	}
	for _, path := range []string{"/status", "/history", "/queue", "/health", "/events/poll?since=-1"} {
		if c := doAuth(t, ap, "GET", path, ""); c != 401 {
			t.Errorf("页面能打开不等于 %s 能打开：无头应 401，得 %d", path, c)
		}
	}
}

// 运行时把令牌清成空串是个单程门（所有请求 500，且改不回来）——必须在写入前拒掉。
func TestEmptyTokenRejectedAtConfigPost(t *testing.T) {
	ap, _ := authApp(t, testToken)
	body := `{"patch":{"server":{"auth_token":""}}}`
	req := httptest.NewRequest("POST", "/config", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	ap.ServeHTTP(rec, req)
	if rec.Code != 400 {
		t.Errorf("清空令牌应 400，得 %d body=%s", rec.Code, rec.Body.String())
	}
	if c := doAuth(t, ap, "GET", "/status", testToken); c == 500 {
		t.Errorf("被拒的补丁不应改动生效配置")
	}
	// 换成另一个非空令牌应当即时生效（旧令牌随之失效）。
	body2 := `{"patch":{"server":{"auth_token":"rotated-token-2"}}}`
	req2 := httptest.NewRequest("POST", "/config", strings.NewReader(body2))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer "+testToken)
	rec2 := httptest.NewRecorder()
	ap.ServeHTTP(rec2, req2)
	if rec2.Code != 200 {
		t.Fatalf("换令牌应 200，得 %d body=%s", rec2.Code, rec2.Body.String())
	}
	if c := doAuth(t, ap, "GET", "/status", "rotated-token-2"); c == 401 {
		t.Errorf("换后的令牌应即时可用")
	}
	if c := doAuth(t, ap, "GET", "/status", testToken); c != 401 {
		t.Errorf("旧令牌应即时失效，得 %d", c)
	}
}

func TestIndexCarriesToken(t *testing.T) {
	ap, _ := authApp(t, testToken)
	// 页面现在来自嵌入的真实 index.html（同样带 __AUTH_TOKEN__ 占位），断言不变。
	req := httptest.NewRequest("GET", "/", nil)
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	ap.ServeHTTP(rec, req)
	body := rec.Body.String()
	if strings.Contains(body, "__AUTH_TOKEN__") {
		t.Errorf("页面里的 __AUTH_TOKEN__ 没被替换（WebUI 会全部 401）")
	}
	if !strings.Contains(body, "Bearer "+testToken) {
		t.Errorf("页面里没有本实例令牌")
	}
}

// 换令牌后，独立服务读的那份也必须换：cron / lan-bridge / gpu-window 这些不在工具子进程里，
// 拿不到 OKHUMAN_AUTH_TOKEN，只按端口去 <dataDir>/auth-token 取（见 tools.SetSelfID）。
func TestTokenChangeRewritesTokenFile(t *testing.T) {
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	dataDir := t.TempDir()
	cfg.Data.Dir = dataDir // 不指到这里，写就落进 config.Default() 的 data.dir（我第一版就栽在这）
	a := CreateAgentState(cfg, llm.NewFakeLLM([]llm.FakeStep{}), "sys", []PromptFileInfo{}, true, "")
	ap := New(NewAppState(cfg, t.TempDir(), a), nil)
	// 启动路径上 main 会经 SetSelfID 写出这一份，这里照它做一遍。
	if err := tools.SetSelfID(cfg.Server.Port, dataDir, cfg.Server.AuthToken); err != nil {
		t.Fatalf("启动侧写令牌文件失败：%v", err)
	}
	p := filepath.Join(dataDir, "auth-token")
	if b, err := os.ReadFile(p); err != nil || string(b) != testToken {
		t.Fatalf("前置条件：先写好的应是生效令牌，实得 %q err=%v", string(b), err)
	}
	body := `{"patch":{"server":{"auth_token":"rotated-3"}}}`
	req := httptest.NewRequest("POST", "/config", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+testToken)
	rec := httptest.NewRecorder()
	ap.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("换令牌应 200，得 %d body=%s", rec.Code, rec.Body.String())
	}
	if b, err := os.ReadFile(p); err != nil || string(b) != "rotated-3" {
		t.Errorf("换令牌后 %s 没跟上：内容 %q err=%v（独立服务会拿旧令牌一路 401）", p, string(b), err)
	}
}

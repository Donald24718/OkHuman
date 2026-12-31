package main

// 跨机走桥时的两把钥匙：Bearer 认证、okh_inst 选上游。
// 多上游的桥现在要求显式点名（缺了就 400），所以这里要钉住"写了 inst 就一定带上 cookie"。

import (
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func echoHeaders(t *testing.T, p *Peer) (auth, cookie string, code int) {
	t.Helper()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo-Auth", r.Header.Get("Authorization"))
		w.Header().Set("X-Echo-Cookie", r.Header.Get("Cookie"))
		io.WriteString(w, "ok")
	}))
	defer ts.Close()
	req, err := http.NewRequest("GET", ts.URL+"/status", nil)
	if err != nil {
		t.Fatalf("建请求失败：%v", err)
	}
	p.auth(req)
	res, err := (&http.Client{}).Do(req)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	defer res.Body.Close()
	io.Copy(io.Discard, res.Body)
	return res.Header.Get("X-Echo-Auth"), res.Header.Get("X-Echo-Cookie"), res.StatusCode
}

func TestPeerAuthSendsBothKeysWhenInstSet(t *testing.T) {
	p := Peer{Name: "x", Token: "tok-1", Inst: "7001"} // 夹具透传值：桥只比对 cookie 原样，数本身不断言任何机器
	auth, cookie, _ := echoHeaders(t, &p)
	if auth != "Bearer tok-1" {
		t.Errorf("Bearer 不对：%q", auth)
	}
	if cookie != "okh_inst=7001" {
		t.Errorf("缺 okh_inst cookie：%q", cookie)
	}
}

func TestPeerAuthOmitsCookieWhenNoInst(t *testing.T) {
	p := Peer{Name: "x", Token: "tok-1"}
	auth, cookie, _ := echoHeaders(t, &p)
	if auth != "Bearer tok-1" {
		t.Errorf("Bearer 不对：%q", auth)
	}
	if cookie != "" {
		t.Errorf("没写 inst 就不该带 cookie：%q", cookie)
	}
}

// 拿不到令牌时什么都不带（旧实例、或跨机直连本地没有那个数据目录）——不是"直连就不带"，
// 同机直连现在会按端口现取实例写在数据目录里的令牌，见下一条。
func TestPeerAuthSendsNothingWithoutAnyToken(t *testing.T) {
	t.Setenv("OKHUMAN_DATA_ROOT", t.TempDir()) // 空的：按端口取也取不到
	p := Peer{Name: "x"}
	auth, cookie, _ := echoHeaders(t, &p)
	if auth != "" || cookie != "" {
		t.Errorf("直连 peer 却带了凭据：auth=%q cookie=%q", auth, cookie)
	}
}

// 同机直连的 peer：令牌由实例写在它数据目录里，按端口现取（config 里不必配第二份）。
func TestPeerAuthDirectPeerUsesInstanceTokenFile(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo-Auth", r.Header.Get("Authorization"))
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "okhuman-"+port)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth-token"), []byte("inst-tok\n"), 0o600); err != nil {
		t.Fatal(err) // 尾换行必须被剪掉，否则头是 "Bearer inst-tok\n"
	}
	p := Peer{Name: "x", URL: srv.URL}
	auth, cookie, _ := echoHeaders(t, &p)
	if auth != "Bearer inst-tok" {
		t.Errorf("同机直连没带上实例令牌：%q", auth)
	}
	if cookie != "" {
		t.Errorf("直连不该带 okh_inst cookie：%q", cookie)
	}
}

// 显式配的 token 优先于按端口取的那份（跨机走桥靠它）。
func TestPeerAuthExplicitTokenWins(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo-Auth", r.Header.Get("Authorization"))
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "okhuman-"+port)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth-token"), []byte("from-file"), 0o600); err != nil {
		t.Fatal(err)
	}
	p := Peer{Name: "x", URL: srv.URL, Token: "explicit"}
	auth, _, _ := echoHeaders(t, &p)
	if auth != "Bearer explicit" {
		t.Errorf("显式 token 应当优先：得 %q", auth)
	}
}

// 401 在 list 里要说出下一步做什么（点名试过的令牌文件，或指出该在 config 里写 token）。
func TestAuthHintNamesTokenPathOn401(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	want := filepath.Join(root, "okhuman-"+port, "auth-token")
	if err := os.MkdirAll(filepath.Dir(want), 0o700); err != nil {
		t.Fatal(err)
	}
	p := Peer{Name: "x", URL: srv.URL}
	h := authHint(&p, "[HTTP 401]")
	if !strings.Contains(h, want) {
		t.Errorf("401 提示要点名试过的文件 %s，实际：%q", want, h)
	}
	if h2 := authHint(&p, "[HTTP 500]"); h2 != "" {
		t.Errorf("非 401 不该加令牌提示：%q", h2)
	}
	// 显式 token 的 peer：不该点名本地文件，要说"config 里写的那个不对"。
	pe := Peer{Name: "z", URL: srv.URL, Token: "explicit"}
	if he := authHint(&pe, "[HTTP 401]"); !strings.Contains(he, "config 里写的 token 不对") || strings.Contains(he, want) {
		t.Errorf("显式 token 的提示方向错了：%q", he)
	}
	// 本地没有可取的令牌：要指出该在 config 里写 token。
	p2 := Peer{Name: "y", URL: "http://192.0.2.1:7001"} // 文档保留地址（RFC 5737）：这台不存在，端口也无实义
	t.Setenv("OKHUMAN_DATA_ROOT", t.TempDir())          // 空目录：按端口取不到
	if h3 := authHint(&p2, "[HTTP 401]"); !strings.Contains(h3, "config") {
		t.Errorf("取不到令牌时应指向 config 里的 token：%q", h3)
	}
}

// 终端手跑没有 OKHUMAN_DATA_ROOT 时：按 config.json 顶层 data_root（loadCfg 落进 dataRoot）现取令牌。
// 这条钉住"数据目录根从配置来"——编译默认值已删，没有这条腿就没人证它接上了。
func TestDirectPeerTokenUsesConfigDataRoot(t *testing.T) {
	t.Setenv("OKHUMAN_DATA_ROOT", "")
	old := dataRoot
	defer func() { dataRoot = old }()
	root := t.TempDir()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo-Auth", r.Header.Get("Authorization"))
		io.WriteString(w, "ok")
	}))
	defer srv.Close()
	_, port, err := net.SplitHostPort(srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(root, "okhuman-"+port)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth-token"), []byte("cfg-tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	dataRoot = root
	p := Peer{Name: "x", URL: srv.URL}
	auth, cookie, _ := echoHeaders(t, &p)
	if auth != "Bearer cfg-tok" {
		t.Errorf("没走 config 的 data_root：%q", auth)
	}
	if cookie != "" {
		t.Errorf("直连不该带 cookie：%q", cookie)
	}
}

// 两处都没声明：不猜数据根——不带凭据，且 401 提示要说出去哪配。
func TestNoDataRootMeansNoGuessing(t *testing.T) {
	t.Setenv("OKHUMAN_DATA_ROOT", "")
	old := dataRoot
	defer func() { dataRoot = old }()
	dataRoot = ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	p := Peer{Name: "x", URL: srv.URL}
	auth, _, _ := echoHeaders(t, &p)
	if auth != "" {
		t.Errorf("数据目录未声明却带了凭据：%q", auth)
	}
	h := authHint(&p, "[HTTP 401]")
	if !strings.Contains(h, "data_root") || !strings.Contains(h, "config") {
		t.Errorf("401 提示没指向 data_root/config：%q", h)
	}
}

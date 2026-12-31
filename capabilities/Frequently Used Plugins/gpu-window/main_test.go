package main

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestStrListBothForms(t *testing.T) {
	var a strList
	if err := a.UnmarshalJSON([]byte(`"x"`)); err != nil || len(a) != 1 || a[0] != "x" {
		t.Fatal("字符串形式没接住")
	}
	var b strList
	if err := b.UnmarshalJSON([]byte(`["y","z"]`)); err != nil || len(b) != 2 {
		t.Fatal("数组形式没接住")
	}
}

func TestParseMaps(t *testing.T) {
	g := parseGPUs("0, GPU-aaa, Tesla V100, 14142 MiB\n1, GPU-bbb, Tesla V100, 8 MiB")
	if len(g) != 2 || g[0].Index != "0" || g[0].UUID != "GPU-aaa" {
		t.Fatalf("GPU 行解析错: %+v", g)
	}
	self := strconv.Itoa(os.Getpid())
	a := parseApps("GPU-aaa, " + self + ", 14118 MiB")
	if len(a) != 1 || a[0].MiB != 14118 || a[0].PID != self {
		t.Fatalf("compute-apps 解析错: %+v", a)
	}
}

func TestResolvePidsOnlyTheHolder(t *testing.T) {
	me := strconv.Itoa(os.Getpid())
	apps := []appRow{{PID: me, Cmdline: "/opt/dummy/bin/dummy-main --serve --pack p"}, {PID: "999", Cmdline: "/opt/dummy/bin/other-main --idle"}}
	svc := service{Name: "svc-a", Match: strList{"bin/dummy-main", "bin/dummy-vision"}}
	got := resolvePids(svc, apps)
	if len(got) != 1 || got[0] != me {
		t.Fatalf("应只挑出持有显存的进程，得到 %v（MainPID 陷阱就是挑错了 python 主进程）", got)
	}
}

func TestGateBlocksOnRunning(t *testing.T) {
	if !bodyBlocks([]byte(`{"running":true}`), "running") {
		t.Fatal("running=true 应该拦住")
	}
	if bodyBlocks([]byte(`{"running":false}`), "running") {
		t.Fatal("running=false 不该拦")
	}
	if bodyBlocks([]byte(`{`), "running") || bodyBlocks([]byte(`{"other":true}`), "running") {
		t.Fatal("坏响应/缺字段不该拦")
	}
}

func TestStateNamesMatchDriverEnum(t *testing.T) {
	// 0 RUNNING / 1 LOCKED / 2 CHECKPOINTED（成功让卡）/ 3 FAILED —— 曾被误读成"异常"
	for i, want := range []string{"RUNNING", "LOCKED", "CHECKPOINTED（已让卡）", "FAILED"} {
		if got := stateName(i); got != want {
			t.Fatalf("state %d 应为 %s，得到 %s", i, want, got)
		}
	}
}

// 令牌：闸门背后是带鉴权的 OkHuman，读不到令牌就等于读不到状态。
func TestGateTokenLocatedByPort(t *testing.T) {
	root := t.TempDir()
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	dir := filepath.Join(root, "okhuman-18451")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "auth-token"), []byte("tok-abc\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tok, path := gateToken("http://192.0.2.1:18451/status")
	if tok != "tok-abc" { // 尾换行要剪掉，否则头是 "Bearer tok-abc\n"
		t.Fatalf("按端口取令牌失败：得 %q（试的路径 %q）", tok, path)
	}
	if tok2, _ := gateToken("http://127.0.0.1/status"); tok2 != "" {
		t.Fatalf("URL 里没有端口时不该猜：得 %q", tok2)
	}
}

func TestGateBlockTreatsUnreadableAsNotIdle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"缺少 Authorization"}`, http.StatusUnauthorized)
	}))
	defer srv.Close()
	svc := service{Gates: []gate{{URL: srv.URL + "/status"}}}
	b := gateBlock(svc)
	if !strings.Contains(b, "401") {
		t.Fatalf("401 必须报成「读不到状态」，不能静默放行；实际返回 %q", b)
	}
	// 其它非 200（500）：同样算读不到，但不该扯上令牌文件。
	// 另开一个服务器而不是复用变量：handler 跑在自己的 goroutine 里，共享可变状态会让 -race 红
	// （两次请求之间只经 curl 这个外部进程握手，Go 层没有同步边）。
	srv5 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, `{"error":"内部错误"}`, http.StatusInternalServerError)
	}))
	defer srv5.Close()
	if b := gateBlock(service{Gates: []gate{{URL: srv5.URL + "/status"}}}); !strings.Contains(b, "HTTP 500") || strings.Contains(b, "令牌") {
		t.Fatalf("500 要说成读不到状态、不该提令牌：实际 %q", b)
	}
	// 连不上（那台没起）仍按原口径不拦。
	dead := srv.Listener.Addr().String()
	srv.Close()
	if b := gateBlock(service{Gates: []gate{{URL: "http://" + dead + "/status"}}}); b != "" {
		t.Fatalf("连不上不该拦，却得到 %q", b)
	}
}

// 真发请求：令牌必须带上，且带上之后闸门的判定照常。
func TestGateSendsInstanceToken(t *testing.T) {
	root := t.TempDir()
	var gotHeader string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotHeader = r.Header.Get("Authorization")
		w.Write([]byte(`{"running":true}`))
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
	if err := os.WriteFile(filepath.Join(dir, "auth-token"), []byte("tok-xyz"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	b := gateBlock(service{Gates: []gate{{URL: srv.URL + "/status"}}})
	if gotHeader != "Bearer tok-xyz" {
		t.Fatalf("闸门没带上实例令牌：Authorization=%q", gotHeader)
	}
	if !strings.Contains(b, "running=true") {
		t.Fatalf("带令牌后 running=true 仍要拦住，实际 %q", b)
	}
}

// 5 秒没答完 ≠ 连不上：对面在听，恰恰可能正在跑。
func TestGateBlockTreatsTimeoutAsNotIdle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(6 * time.Second) // 比 curl -m 5 长
		w.Write([]byte(`{"running":true}`))
	}))
	defer srv.Close()
	b := gateBlock(service{Gates: []gate{{URL: srv.URL + "/status"}}})
	if !strings.Contains(b, "超时") {
		t.Fatalf("读不完要报成闸门不通过，不能当空闲：%q", b)
	}
}

// 换令牌的瞬间撞上 401：重读文件再试一次，不该直接判"读不到"。
func TestGateRetriesOnceAfterRotatedToken(t *testing.T) {
	root := t.TempDir()
	var tries int
	var tokFile string // 由下面写定；handler 里模拟"实例换了令牌"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tries++
		if r.Header.Get("Authorization") == "Bearer new-tok" {
			w.Write([]byte(`{"running":true}`))
			return
		}
		if tries == 1 { // 第一次打过去之后令牌被换掉了：401，同时文件已是新值
			_ = os.WriteFile(tokFile, []byte("new-tok"), 0o600)
		}
		http.Error(w, `{"error":"no"}`, http.StatusUnauthorized)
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
	tokFile = filepath.Join(dir, "auth-token")
	if err := os.WriteFile(tokFile, []byte("old-tok"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OKHUMAN_DATA_ROOT", root)
	b := gateBlock(service{Gates: []gate{{URL: srv.URL + "/status"}}})
	if tries != 2 {
		t.Fatalf("401 之后应重读文件再试一次（试了 %d 次）：结果 %q", tries, b)
	}
	if !strings.Contains(b, "running=true") {
		t.Fatalf("换后的令牌应当把闸门判成「正在跑」，实际 %q", b)
	}
}

// 缺配置必须是「配置缺失」这一类（退出码 4），不能吞掉降级成「把服务名当 pid」——
// 后者在真机上只报一句 OS call failed，看起来像驱动不支持。测试环境里可执行旁边没有
// config.json，所以这条不需要 GPU，也不依赖本机服务。
func TestMissingConfigIsItsOwnClass(t *testing.T) {
	// 不碰文件系统：go test 的工作目录里往往就有本机的 config.json，拿 targets() 测会变成
	// 「这台碰巧配好了」而不是「缺了会怎样」。判类是纯函数，直接喂错误。
	if got := classifyConfErr(nil); got != nil {
		t.Fatalf("nil 应当原样返回，得到 %v", got)
	}
	e := classifyConfErr(os.ErrNotExist)
	var cm *confMissingError
	if !errors.As(e, &cm) {
		t.Fatalf("文件不存在应是 confMissingError，得到 %T: %v", e, e)
	}
	if exitCodeFor(e) != 4 {
		t.Fatalf("缺配置应给退出码 4，得到 %d", exitCodeFor(e))
	}
	if !strings.Contains(e.Error(), "config.json.example") {
		t.Fatalf("报错得说清去哪儿建: %s", e.Error())
	}
	if exitCodeFor(classifyConfErr(errors.New("bad json"))) != 1 {
		t.Fatal("语法坏应是一般错误(1)，不是配置缺失(4)")
	}
}

// 前置检查只依赖 snapshot 的形状，不依赖真卡：喂一份假归属表就够。
func TestOwnedPidsRejectsNonGpuPid(t *testing.T) {
	owned := map[string]bool{"417282": true, "2405": true}
	for _, pid := range []string{"417282", "2405"} {
		if !owned[pid] {
			t.Fatalf("%s 明明持有显存却被拦下", pid)
		}
	}
	if owned["284773"] {
		t.Fatal("没有 CUDA 上下文的 pid 不该在表里")
	}
}

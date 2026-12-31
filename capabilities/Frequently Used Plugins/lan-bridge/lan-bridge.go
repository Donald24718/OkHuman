// okhuman-lan-bridge：把本机 OkHuman 实例的 WebUI 安全地暴露到局域网（独立进程）。
//
// 为什么是"桥"而不是改主程序：主程序只监听 127.0.0.1 且**零鉴权**，把 host 改成
// 0.0.0.0 等于把 /history（会话全文）、/enqueue（指挥 agent）、/config（改配置）
// 白送给同网段任何人。本插件是**唯一**监听局域网的东西：主程序继续只听 localhost，
// 鉴权只在这一处；过了鉴权就原样转发（端点/方法白名单 2026-12-25 取消，边界见 ServeHTTP 上方）。
//
// 手机侧不需要装任何东西：浏览器打开 http://<PC>:<桥端口>/login 输 token 即可，
// 之后加载的就是实例自己的 webui（webui 全用相对路径 fetch，所以原样转发就能跑）。
//
// 解耦契约：不 import OkHuman 任何模块，只走公开 HTTP 接口；config.json / data/ 自管。
package main

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// ---------- 配置 ----------

type Instance struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

type ListenCfg struct {
	Host string `json:"host"`
	Port int    `json:"port"`
}

type Cfg struct {
	Listen      ListenCfg  `json:"listen"`
	Token       string     `json:"token"` // 空 → 首次启动生成随机值并写回本文件（不打进日志）
	Instances   []Instance `json:"instances"`
	DefaultInst string     `json:"default_instance"` // 旧配置里的 allow_config_write 已废弃、不再被读（白名单 2026-12-25 取消）
	DataRoot    string     `json:"data_root"`        // 上游实例数据目录根（OKHUMAN_DATA_ROOT 环境变量优先）
}

// defaultCfg 只给插件级默认（监听地址与端口）；实例名册没有默认——
// 缺配置就报错（见 loadCfg），不用默认名册静默跑。
func defaultCfg() Cfg {
	return Cfg{
		Listen: ListenCfg{Host: "0.0.0.0", Port: 8602},
	}
}

func loadCfg(path string) (*Cfg, bool, error) {
	cfg := defaultCfg()
	generated := false
	b, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, false, fmt.Errorf("config.json 不存在（%s）：照本目录 config.json.example 复制为 config.json 并填 instances——缺配置不用默认名册", path)
		}
		return nil, false, err
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		return nil, false, fmt.Errorf("config.json 解析失败: %w", err)
	}
	if cfg.Listen.Host == "" {
		cfg.Listen.Host = "0.0.0.0"
	}
	if cfg.Listen.Port <= 0 {
		cfg.Listen.Port = 8602
	}
	if len(cfg.Instances) == 0 {
		return nil, false, fmt.Errorf("instances 不能为空")
	}
	for i := range cfg.Instances {
		cfg.Instances[i].URL = strings.TrimRight(cfg.Instances[i].URL, "/")
		if cfg.Instances[i].ID == "" {
			cfg.Instances[i].ID = cfg.Instances[i].URL
		}
	}
	if cfg.DefaultInst == "" {
		cfg.DefaultInst = cfg.Instances[0].ID
	}
	if cfg.Token == "" {
		nb := make([]byte, 16)
		if _, err := rand.Read(nb); err != nil {
			return nil, false, fmt.Errorf("生成 token 失败: %w", err)
		}
		cfg.Token = hex.EncodeToString(nb)
		generated = true
	}
	return &cfg, generated, nil
}

func saveCfg(path string, cfg *Cfg) error {
	b, _ := json.MarshalIndent(cfg, "", "  ")
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(b, '\n'), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// ---------- 转发边界 ----------
// 上游地址永远来自配置，绝不从请求里取——这条不是"白名单"，是"不变成开放代理"的边界。
// 端点/方法白名单于 2026-12-25 取消：桥只有一把 token，同一个 token 就是同一个权限，白名单
// 不做身份分级，只把"没列到"变成 403——/state、/prompts/file、/hard-truncate 各漏过一次，
// 且主程序每加一个端点这里就得同步加一次。剩下的边界只有两条：鉴权（不过 → 302 /login）、
// 多上游必须点名实例（漏 → 400，见 ServeHTTP）。路径存不存在、方法对不对由上游判。

// ---------- 桥 ----------

type bridge struct {
	cfg    Cfg
	client *http.Client
	cookie string
}

const instCookie = "okh_inst"

func newBridge(cfg *Cfg) *bridge {
	return &bridge{
		cfg: *cfg,
		// 不设 Timeout：/events 是常驻 SSE，超时会把流掐掉
		client: &http.Client{},
		cookie: "okh_bridge",
	}
}

// 页面壳与静态资源：人可以先落到默认实例再点 /pick 选；机器请求不适用。
var uiShell = map[string]bool{"/": true, "/favicon.ico": true, "/marked.min.js": true, "/sanitize.js": true}

// explicitInst 只认显式点名：okh_inst cookie 且 id 认得才返回，否则 nil（不猜）。
func (b *bridge) explicitInst(r *http.Request) *Instance {
	c, err := r.Cookie(instCookie)
	if err != nil {
		return nil
	}
	return b.findInst(c.Value)
}

func (b *bridge) findInst(id string) *Instance {
	for i := range b.cfg.Instances {
		if b.cfg.Instances[i].ID == id {
			return &b.cfg.Instances[i]
		}
	}
	return nil
}

// pickInst 只用于两处回落：/pick 页面高亮"当前是哪个"，以及单上游桥（没得可选）。
// 机器发起的请求一律走 explicitInst —— 多上游时不再静默兜默认（见 ServeHTTP）。
func (b *bridge) pickInst(r *http.Request) *Instance {
	if c, err := r.Cookie(instCookie); err == nil {
		if in := b.findInst(c.Value); in != nil {
			return in
		}
	}
	if in := b.findInst(b.cfg.DefaultInst); in != nil {
		return in
	}
	return &b.cfg.Instances[0]
}

func eq(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

func (b *bridge) authed(r *http.Request) bool {
	if c, err := r.Cookie(b.cookie); err == nil && eq(c.Value, b.cfg.Token) {
		return true
	}
	if ah := r.Header.Get("Authorization"); strings.HasPrefix(ah, "Bearer ") {
		return eq(strings.TrimSpace(ah[7:]), b.cfg.Token)
	}
	return false
}

func (b *bridge) setAuth(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name: b.cookie, Value: b.cfg.Token, Path: "/",
		HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 30 * 24 * 3600,
	})
}

var hopByHop = map[string]bool{
	"Connection": true, "Keep-Alive": true, "Proxy-Authenticate": true,
	"Proxy-Authorization": true, "Te": true, "Trailer": true, "Trailers": true,
	"Transfer-Encoding": true, "Upgrade": true, "Host": true, "Content-Length": true,
}

func copyHdr(dst http.Header, src http.Header) {
	for k, vs := range src {
		if hopByHop[k] {
			continue
		}
		for _, v := range vs {
			dst.Add(k, v)
		}
	}
}

// proxy 原样转发。SSE 逐块 flush（不缓冲，否则手机上流式输出会变成"最后一次性出来"）。
// upstreamToken：上游实例自己带鉴权（2026-12-24 起）。它要的是**实例**的令牌，而人/agent
// 带进桥的那一把是开桥的（登录换来的 cookie 或桥的 Bearer）——原样转过去上游一律 401。
// 实例把生效令牌写在它数据目录的 auth-token（0600），数据目录按端口命名 okhuman-<端口>，
// 所以从 instances[].url 的端口就能取到：桥不再需要配第二份，换令牌也不失步。
// 取不到就删掉这个头（旧实例不鉴权；留着桥的 token 反而会被上游当成错凭据）。
func upstreamToken(instURL string, dataRoot string) (tok, triedPath string) {
	u, err := url.Parse(instURL)
	if err != nil || u.Port() == "" {
		return "", ""
	}
	// 数据目录根：OKHUMAN_DATA_ROOT 环境变量优先，其次 config 的 data_root；都没设就不猜。
	root := os.Getenv("OKHUMAN_DATA_ROOT")
	if root == "" {
		root = dataRoot
	}
	if root == "" {
		return "", ""
	}
	triedPath = filepath.Join(root, "okhuman-"+u.Port(), "auth-token")
	if b, err := os.ReadFile(triedPath); err == nil {
		return strings.TrimSpace(string(b)), triedPath
	}
	return "", triedPath
}

func (b *bridge) proxy(w http.ResponseWriter, r *http.Request, in *Instance) {
	target := in.URL + r.URL.Path
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	req, err := http.NewRequestWithContext(r.Context(), r.Method, target, r.Body)
	if err != nil {
		http.Error(w, "桥内部错误", http.StatusInternalServerError)
		return
	}
	copyHdr(req.Header, r.Header)
	tok, triedPath := upstreamToken(in.URL, b.cfg.DataRoot)
	if tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	} else {
		req.Header.Del("Authorization")
	}
	req.Header.Set("X-Forwarded-For", r.RemoteAddr)
	req.Host = ""
	// 主程序的写请求守卫要求 Origin 的 host 是本机地址（挡 DNS rebinding / 跨站页面）。
	// 浏览器发给桥的是 http://<局域网IP>:<桥端口>，原样转过去会被判"不是本机同源"。
	// 桥是这台机器上该实例的唯一代理、且自己已经做完 token 鉴权，所以这里把 Origin
	// 换成上游自己的 origin —— 守卫的威胁模型没被削弱：恶意跨站页面连桥都进不来
	// （鉴权 cookie 是 SameSite=Lax，跨站 POST 不会带上），进不来就轮不到它写实例。
	if req.Header.Get("Origin") != "" {
		req.Header.Set("Origin", in.URL)
	}

	resp, err := b.client.Do(req)
	if err != nil {
		log.Printf("[%s] 上游失败 %s %s: %v", in.ID, r.Method, r.URL.Path, err)
		http.Error(w, "上游不可达（"+in.ID+"）", http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized {
		// 到这一步只剩一个原因：按端口取到的令牌不对、或压根没取到。点名试过的路径，
		// 排查的人就不用猜是哪份配置错了（cron / gpu-window / agent-wire 都点名）。
		if triedPath == "" {
			log.Printf("[%s] 上游 401 %s %s：取不到实例令牌（OKHUMAN_DATA_ROOT 与 config data_root 都没设）", in.ID, r.Method, r.URL.Path)
		} else {
			log.Printf("[%s] 上游 401 %s %s：按端口取的令牌不对或没取到（试过的文件：%s）", in.ID, r.Method, r.URL.Path, triedPath)
		}
	}

	copyHdr(w.Header(), resp.Header)
	w.Header().Set("X-Frame-Options", "") // 桥同源嵌入，不需要；留着会让某些浏览器拒绝
	w.WriteHeader(resp.StatusCode)

	fl, canFlush := w.(http.Flusher)
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") && canFlush {
		w.Header().Set("X-Accel-Buffering", "no")
		buf := make([]byte, 4096)
		for {
			n, err := resp.Body.Read(buf)
			if n > 0 {
				if _, werr := w.Write(buf[:n]); werr != nil {
					return // 手机断了：只断这条连接，上游 run 不受影响（实例侧已解耦）
				}
				fl.Flush()
			}
			if err != nil {
				return
			}
		}
	}
	_, _ = io.Copy(w, resp.Body)
}

const loginPage = `<!doctype html><meta charset=utf-8><meta name="viewport" content="width=device-width,initial-scale=1">
<title>OkHuman 局域网桥</title><style>body{font:16px system-ui;background:#14161a;color:#e6e6e6;padding:2rem;max-width:26rem;margin:auto}
input{width:100%%;padding:.7rem;font-size:1rem;background:#1e2228;color:#e6e6e6;border:1px solid #3a4048;border-radius:6px}
button{margin-top:.8rem;padding:.7rem 1.2rem;font-size:1rem;background:#2b6cb0;color:#fff;border:0;border-radius:6px}</style>
<h3>OkHuman 局域网桥</h3>%s
<form method="POST" action="/login"><input type="password" name="t" placeholder="token" autocomplete="off" autofocus>
<button type="submit">进入</button></form>`

func (b *bridge) handleLogin(w http.ResponseWriter, r *http.Request) {
	tok := ""
	if r.Method == http.MethodPost {
		_ = r.ParseForm()
		tok = r.FormValue("t")
	} else {
		tok = r.URL.Query().Get("t")
	}
	if tok == "" {
		// GET 是"来要表单"，200；POST 交空值是一次失败尝试，401（别把空提交当首次访问）
		code := http.StatusOK
		note := ""
		if r.Method == http.MethodPost {
			code = http.StatusUnauthorized
			note = "<p style='color:#e57373'>token 不能为空</p>"
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(code)
		fmt.Fprintf(w, loginPage, note)
		return
	}
	if !eq(tok, b.cfg.Token) {
		log.Printf("登录失败 from %s", r.RemoteAddr)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprintf(w, loginPage, "<p style='color:#e57373'>token 不对</p>")
		return
	}
	b.setAuth(w)
	http.Redirect(w, r, "/", http.StatusFound)
}

func (b *bridge) handlePick(w http.ResponseWriter, r *http.Request) {
	if id := r.URL.Query().Get("inst"); id != "" {
		if in := b.findInst(id); in != nil {
			http.SetCookie(w, &http.Cookie{Name: instCookie, Value: in.ID, Path: "/",
				HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 365 * 24 * 3600})
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
	}
	cur := b.pickInst(r).ID
	var s strings.Builder
	s.WriteString(`<!doctype html><meta charset=utf-8><meta name="viewport" content="width=device-width,initial-scale=1">
<title>切换实例</title><style>body{font:16px system-ui;background:#14161a;color:#e6e6e6;padding:2rem;max-width:26rem;margin:auto}
a{display:block;padding:.8rem;margin:.5rem 0;background:#1e2228;border-radius:6px;color:#e6e6e6;text-decoration:none}
.on{background:#2b6cb0}</style><h3>切换实例</h3>`)
	for _, in := range b.cfg.Instances {
		on := ""
		if in.ID == cur {
			on = " class=on"
		}
		s.WriteString(fmt.Sprintf("<a%s href=\"/pick?inst=%s\">%s <span style='opacity:.6'>%s</span></a>", on, in.ID, in.ID, in.URL))
	}
	s.WriteString(`<a href="/">返回</a>`)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	io.WriteString(w, s.String())
}

func (b *bridge) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	switch {
	case p == "/healthz": // 给 okmon / 排障用，不鉴权，不含任何会话内容
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ok":true,"instances":%d}`, len(b.cfg.Instances))
		return
	case p == "/login":
		b.handleLogin(w, r)
		return
	case p == "/pick":
		if !b.authed(r) {
			http.Redirect(w, r, "/login", http.StatusFound)
			return
		}
		b.handlePick(w, r)
		return
	}

	if !b.authed(r) {
		http.Redirect(w, r, "/login", http.StatusFound)
		return
	}
	in := b.explicitInst(r)
	if in == nil {
		// 桥挂着多个上游时，点名必填：漏写或写错都会静默打到默认实例，而错的形态是
		// "回信来自另一个 agent"——不报错、看不见，所以这里必须响。
		// 只留两种回落：① 桥只挂一个上游（没得选）；② 页面壳——人先落地看默认那个，
		// 同时把这次选择钉进 cookie，页面自己的 /status、/events 才接得上（要换实例走 /pick）。
		if len(b.cfg.Instances) > 1 {
			if !uiShell[p] {
				log.Printf("拒绝（多实例桥未点名实例）%s %s", r.Method, p)
				http.Error(w, "多实例桥：请求要带 okh_inst cookie（agent 在 config 里写 inst；浏览器先走 /pick 选一次）", http.StatusBadRequest)
				return
			}
			in = b.pickInst(r)
			http.SetCookie(w, &http.Cookie{Name: instCookie, Value: in.ID, Path: "/",
				HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: 365 * 24 * 3600})
		} else {
			in = b.pickInst(r)
		}
	}
	b.proxy(w, r, in)
}

func main() {
	dir := "."
	if len(os.Args) > 1 {
		dir = os.Args[1]
	}
	cp := filepath.Join(dir, "config.json")
	cfg, generated, err := loadCfg(cp)
	if err != nil {
		log.Fatalf("配置错误: %v", err)
	}
	if generated {
		if err := saveCfg(cp, cfg); err != nil {
			log.Fatalf("token 已生成但写不回 config.json（需要可写目录）: %v", err)
		}
		// 故意不把 token 打进日志：日志会外流，token 只落插件自己的文件
		log.Printf("已生成随机 token 并写入 %s（权限 600，日志里不重复）", cp)
	}
	b := newBridge(cfg)
	addr := fmt.Sprintf("%s:%d", cfg.Listen.Host, cfg.Listen.Port)
	if cfg.Listen.Host == "0.0.0.0" || cfg.Listen.Host == "" {
		log.Printf("⚠ 监听 %s = 整个局域网可达；只有本进程对外，实例仍只听 localhost", addr)
	}
	log.Printf("lan-bridge 启动 %s → 实例 %v（默认 %s）", addr,
		strings.Join(ids(cfg.Instances), ","), cfg.DefaultInst)
	srv := &http.Server{Addr: addr, Handler: b, ReadHeaderTimeout: 15 * time.Second}
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}

func ids(in []Instance) []string {
	s := make([]string, 0, len(in))
	for _, x := range in {
		s = append(s, x.ID)
	}
	return s
}

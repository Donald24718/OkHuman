// gpu-window —— 把某个服务占的显存临时换出到 host 内存（让卡），用完换回来：一张卡当分时槽位用。
// 关键设计：只操作「真正持有显存的 pid」——从 nvidia-smi 的显存归属取，不碰 unit 的 MainPID
// （多进程服务打在 MainPID 上会「成功但无效」，2026-11-08 在 8080 上踩过）。
package main

/*
#cgo LDFLAGS: -lcuda
typedef int CUresult;
CUresult cuInit(unsigned int);
CUresult cuGetErrorString(CUresult, const char**);
static const char* gw_errstr(CUresult r){ const char* s = 0; cuGetErrorString(r, &s); return s ? s : "unknown"; }
CUresult cuCheckpointProcessGetState(int, int*);
CUresult cuCheckpointProcessLock(int, void*);
CUresult cuCheckpointProcessCheckpoint(int, void*);
CUresult cuCheckpointProcessRestore(int, void*);
CUresult cuCheckpointProcessUnlock(int, void*);
*/
import "C"

import (
	"bytes"
	"errors"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ---------- 配置（本目录 config.json；能力表不写死在代码里）----------

type gate struct {
	URL   string `json:"url"`   // 该服务的客户实例 /status
	Field string `json:"field"` // 默认 "running"
}

// dataRoot：实例数据目录的上一级（数据目录按端口命名 okhuman-<端口>）。只从环境变量
// OKHUMAN_DATA_ROOT 或 config.json 顶层 data_root 来——编译期不留默认根：换挂载点时
// 猜出来的根会读错令牌，读不到还当闸门通过，等于闸门失效（fail-closed）。
var confDataRoot string

func dataRootOnly() string {
	if r := os.Getenv("OKHUMAN_DATA_ROOT"); r != "" {
		return r
	}
	return confDataRoot
}

// gateToken：闸门背后的实例令牌。OkHuman 把生效令牌写在自己数据目录的 auth-token（0600），
// 每次启动与每次换令牌都重写 —— 读方按端口定位即可，不必各自配实例 config 路径，也不会
// 在换令牌后拿旧值。取不到就返回空串，由调用方把"读不到"如实报出来（见 gateBlock）。
func gateToken(rawURL string) (tok, triedPath string) {
	u, err := url.Parse(rawURL)
	if err == nil && u.Port() != "" {
		root := dataRootOnly()
		if root == "" {
			return "", "（没有数据目录根：设 OKHUMAN_DATA_ROOT 或在 config.json 顶层配 data_root）"
		}
		triedPath = filepath.Join(root, "okhuman-"+u.Port(), "auth-token")
		if b, err := os.ReadFile(triedPath); err == nil {
			return strings.TrimSpace(string(b)), triedPath
		}
	}
	return "", triedPath
}

// splitStatus 拆 curl 的 `-w '\n%{http_code}'`：末行是状态码，其余是响应体。
func splitStatus(out []byte) (body []byte, code string) {
	i := bytes.LastIndexByte(out, '\n')
	if i < 0 {
		return out, ""
	}
	return out[:i], strings.TrimSpace(string(out[i+1:]))
}

type service struct {
	Name      string  `json:"name"`
	Match     strList `json:"match"`     // 对 /proc/<pid>/cmdline 子串匹配（可写一个或数组）
	Protected bool    `json:"protected"` // true = 默认不许让卡（如 8080）
	Gates     []gate  `json:"gates"`     // 空闲闸门：这些实例在 run 就拒绝切
}
type conf struct {
	Services []service `json:"services"` // 不写 tag 时靠 Go 的大小写不敏感匹配，键对账工具看不见这个键
	DataRoot string `json:"data_root"` // 实例数据目录的上一级；也可用环境变量 OKHUMAN_DATA_ROOT
}

type strList []string

func (l *strList) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*l = strList{s}
		return nil
	}
	var a []string
	if err := json.Unmarshal(b, &a); err != nil {
		return err
	}
	*l = a
	return nil
}

func pluginRoot() string {
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		if _, e := os.Stat(filepath.Join(d, "config.json")); e == nil {
			return d
		}
	}
	wd, _ := os.Getwd()
	return wd
}
func loadConf() (*conf, error) {
	b, err := os.ReadFile(filepath.Join(pluginRoot(), "config.json"))
	if err != nil {
		return nil, err
	}
	c := &conf{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, err
	}
	confDataRoot = c.DataRoot
	return c, nil
}

// ---------- 显存归属（唯一的 pid 来源）----------

type gpuRow struct{ Index, UUID, Name, MemUsed string }
type appRow struct {
	UUID, PID string
	MiB       int
	Cmdline   string
}

func smi(kind, fields string) (string, error) {
	out, err := exec.Command("nvidia-smi", "--query-"+kind+"="+fields, "--format=csv,noheader").Output()
	return string(out), err
}
func parseGPUs(csv string) []gpuRow {
	var r []gpuRow
	for _, ln := range strings.Split(strings.TrimSpace(csv), "\n") {
		f := strings.Split(ln, ", ")
		if len(f) < 4 {
			continue
		}
		r = append(r, gpuRow{f[0], f[1], f[2], f[3]})
	}
	return r
}
func parseApps(csv string) []appRow {
	var r []appRow
	for _, ln := range strings.Split(strings.TrimSpace(csv), "\n") {
		f := strings.Split(ln, ", ")
		if len(f) < 3 {
			continue
		}
		mib, _ := strconv.Atoi(strings.Fields(f[2])[0])
		cl, _ := os.ReadFile("/proc/" + f[1] + "/cmdline")
		r = append(r, appRow{f[0], f[1], mib, strings.ReplaceAll(string(cl), "\x00", " ")})
	}
	return r
}
func snapshot() ([]gpuRow, []appRow) {
	g, err := smi("gpu", "index,uuid,name,memory.used")
	if err != nil {
		return nil, nil
	}
	a, err := smi("compute-apps", "gpu_uuid,pid,used_memory")
	if err != nil {
		return nil, nil
	}
	return parseGPUs(g), parseApps(a)
}

// resolvePids：按 match 找出该服务在当前 GPU 上持有显存的所有 pid（多进程服务会返回多个）
func resolvePids(svc service, apps []appRow) []string {
	var pids []string
	for _, a := range apps {
		for _, m := range svc.Match {
			if m != "" && strings.Contains(a.Cmdline, m) {
				pids = append(pids, a.PID)
				break
			}
		}
	}
	sort.Strings(pids)
	return pids
}

// ---------- 闸门与动作 ----------

// bodyBlocks：响应里 field 为 true 就说明那个客户实例正在跑（切了会打断它的回合）
func bodyBlocks(b []byte, field string) bool {
	var m map[string]any
	if json.Unmarshal(b, &m) != nil {
		return false
	}
	v, ok := m[field]
	return ok && fmt.Sprint(v) == "true"
}

func gateBlock(svc service) string {
	for _, g := range svc.Gates {
		f := g.Field
		if f == "" {
			f = "running"
		}
		tokPath := ""
		args := []string{"-s", "-m", "5", "-w", "\n%{http_code}"}
		tok, tried := gateToken(g.URL)
		if tried == "" { // URL 里没有端口：报错里得说清这条不适用，而不是留个空
			tried = "（URL 里没有端口，按端口取令牌这条不适用）"
		}
		tokPath = tried
		if tok != "" {
			args = append(args, "-H", "Authorization: Bearer "+tok)
		}
		args = append(args, g.URL)
		out, err := exec.Command("curl", args...).Output()
		if err != nil {
			// curl 退出码分两种：7=连不上（那台没起，没有回合可切，不拦）；
			// 28=连上了但 5 秒没答完 —— 对面在听，恰恰说明它可能正在跑，按"读不到"处理。
			if ee, ok := err.(*exec.ExitError); ok && ee.ExitCode() == 28 {
				return fmt.Sprintf("%s 状态读不完（curl 5s 超时）——闸门不算通过", g.URL)
			}
			continue
		}
		body, code := splitStatus(out)
		if code == "401" || code == "403" {
			// 令牌可能是刚换的（实例每次换令牌重写这个文件）：现读一次再试，只试一次。
			if fresh, _ := gateToken(g.URL); fresh != "" && fresh != tok {
				out, err = exec.Command("curl", "-s", "-m", "5", "-w", "\n%{http_code}",
					"-H", "Authorization: Bearer "+fresh, g.URL).Output()
				if err == nil {
					body, code = splitStatus(out)
				}
			}
		}
		if code != "" && code != "200" {
			// 读不到 ≠ 空闲。401 尤其危险：以前它落到 bodyBlocks 就成了"没在跑"，闸门静默失效。
			why := "状态未知，闸门不算通过"
			if code == "401" || code == "403" {
				why = "没带上对的实例令牌，试过的文件：" + tokPath +
					"；数据目录不在那儿：设 OKHUMAN_DATA_ROOT，或把实例 data.dir 归回 <根>/okhuman"
			}
			return fmt.Sprintf("%s 读不到状态（HTTP %s）——%s", g.URL, code, why)
		}
		if bodyBlocks(body, f) {
			return fmt.Sprintf("%s 显示 %s=true（正在跑，切了会打断）", g.URL, f)
		}
	}
	return ""
}

func ckCall(fn string, pid int) error {
	var r C.CUresult
	switch fn {
	case "lock":
		r = C.cuCheckpointProcessLock(C.int(pid), nil)
	case "checkpoint":
		r = C.cuCheckpointProcessCheckpoint(C.int(pid), nil)
	case "restore":
		r = C.cuCheckpointProcessRestore(C.int(pid), nil)
	case "unlock":
		r = C.cuCheckpointProcessUnlock(C.int(pid), nil)
	}
	if r != 0 {
		return fmt.Errorf("%s: %s", fn, C.GoString(C.gw_errstr(r)))
	}
	return nil
}
func getState(pid int) (int, error) {
	var st C.int
	if r := C.cuCheckpointProcessGetState(C.int(pid), &st); r != 0 {
		return -1, fmt.Errorf("getstate: %s", C.GoString(C.gw_errstr(r)))
	}
	return int(st), nil
}
func stateName(s int) string {
	switch s {
	case 0:
		return "RUNNING"
	case 1:
		return "LOCKED"
	case 2:
		return "CHECKPOINTED（已让卡）"
	case 3:
		return "FAILED"
	}
	return "未知"
}

func doYield(pids []string) error {
	for _, p := range pids {
		pid, _ := strconv.Atoi(p)
		if st, err := getState(pid); err == nil && st == 2 {
			fmt.Printf("  pid=%s 已经是 CHECKPOINTED，跳过\n", p)
			continue
		}
		if err := ckCall("lock", pid); err != nil {
			return err
		}
		if err := ckCall("checkpoint", pid); err != nil {
			_ = ckCall("unlock", pid) // 失败回退，别把进程卡在 LOCKED
			return err
		}
		fmt.Printf("  pid=%s 已让卡\n", p)
	}
	return nil
}
func doResume(pids []string) error {
	for _, p := range pids {
		pid, _ := strconv.Atoi(p)
		st, err := getState(pid)
		if err != nil {
			return err
		}
		if st != 2 {
			fmt.Printf("  pid=%s 状态是 %s，不需要换回\n", p, stateName(st))
			continue
		}
		if err := ckCall("restore", pid); err != nil {
			return err
		}
		if err := ckCall("unlock", pid); err != nil {
			return err
		}
		fmt.Printf("  pid=%s 已换回\n", p)
	}
	return nil
}

func printCards() {
	gpus, _ := snapshot()
	for _, g := range gpus {
		fmt.Printf("  GPU%s %s 已用 %s\n", g.Index, g.Name, g.MemUsed)
	}
}

// targets：先当服务名查 config，查不到才当 pid——服务名常常就是端口号（"8080"），
// 先 Atoi 会把它们当成 pid，于是 protected/gates 全部失效（第一版就栽在这）。
// ownedPids：真持有显存的 pid 集合（map 的那份名单）。
// 为什么要有这一步：对一个没有 CUDA 上下文的 pid 做 lock，驱动只会回一句
// "lock: initialization error"——读起来像这台不支持 checkpoint，其实那个进程根本没在用卡
// （2026-12-26 拿实例本体的 pid 试出来的，和「缺 config 被当 pid」是同一族假症状）。
func ownedPids() map[string]bool {
	_, apps := snapshot()
	h := make(map[string]bool, len(apps))
	for _, a := range apps {
		h[a.PID] = true
	}
	return h
}

// exitCodeFor：错误类别 → 退出码。配置缺失=4（文档里写的 4 以前不存在，是文档说谎）。
func exitCodeFor(err error) int {
	var cm *confMissingError
	if errors.As(err, &cm) {
		return 4
	}
	return 1
}

// confMissingError：配置缺失单独一类，调用方据此给 exit 4（③「缺 config 明确报错退出」的落点）。
// 原先这里把 IsNotExist 吞掉，服务名就被当 pid 用，报错只剩一句 "OS call failed"——
// 读起来像驱动不支持，其实根本没配名册（小邻 在另一台实测出来的）。
type confMissingError struct{ msg string }

func (e *confMissingError) Error() string { return e.msg }

// classifyConfErr：把读配置的失败分成两类——文件不存在 = 配置缺失（给 4，并说清去哪儿建）；
// 其余（JSON 语法坏、权限）= 一般错误（1）。缺 config 必须显式失败：吞掉它会把服务名当 pid，
// 真机上只留下一句 "OS call failed"，看着像驱动不支持（小邻 在另一台实测出来的）。
func classifyConfErr(err error) error {
	if err == nil {
		return nil
	}
	if os.IsNotExist(err) {
		return &confMissingError{"找不到配置：" + filepath.Join(pluginRoot(), "config.json") +
			" —— 照同目录 config.json.example 建一份（键名以 example 为准；这台的名册不进 git）"}
	}
	return fmt.Errorf("配置读不了：%w", err)
}

// targets 返回 pids 与 onCard（这些 pid 当下是否真持有显存）。
// onCard 必须带出来：让卡之后进程**不再出现在显存归属表里**（小鲸 2026-12-26 实测 resume 按服务名找不到），
// 所以按名字解析要能回落到 /proc 扫 cmdline，而「是不是在卡上」交给调用方按操作判断。
func targets(arg string) (pids []string, svc *service, onCard bool, err error) {
	c, err := loadConf()
	if err != nil {
		return nil, nil, false, classifyConfErr(err)
	}
	_, apps := snapshot()
	if c != nil {
		for _, sv := range c.Services {
			if sv.Name != arg {
				continue
			}
			s := sv
			if p := resolvePids(s, apps); len(p) > 0 {
				return p, &s, true, nil
			}
			if p := procPids(s.Match); len(p) > 0 {
				return p, &s, false, nil // 进程在，只是不在卡上（刚让过卡 / 还在等卡）
			}
			return nil, nil, false, fmt.Errorf("服务 %s 没有在跑（显存归属表与 /proc 都没匹配到；match 对不对先核一眼）", arg)
		}
	}
	if pid, e := strconv.Atoi(arg); e == nil && pid > 0 {
		for _, a := range apps {
			if a.PID == arg {
				return []string{arg}, nil, true, nil
			}
		}
		if _, e := os.Stat("/proc/" + arg); e == nil {
			return []string{arg}, nil, false, nil
		}
		return nil, nil, false, fmt.Errorf("pid %s 不存在", arg)
	}
	return nil, nil, false, fmt.Errorf("config.json 里没有这个服务名，也不是 pid：%s", arg)
}

// matchCmdline：一条 cmdline 是否命中服务的全部 match 串（纯函数，可测）。
func matchCmdline(cmd string, match []string) bool {
	for _, m := range match {
		if !strings.Contains(cmd, m) {
			return false
		}
	}
	return len(match) > 0
}

// procPids：按 match 扫 /proc/*/cmdline。只在「服务在跑但不在卡上」时兜这个底——
// 扫全进程会误伤（任何 argv 里含这串文本的命令行都算），所以只在上一路径空手时才走。
func procPids(match []string) []string {
	ds, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	self := strconv.Itoa(os.Getpid())
	var out []string
	for _, d := range ds {
		pid := d.Name()
		if !isAllDigits(pid) || pid == self {
			continue
		}
		raw, err := os.ReadFile("/proc/" + pid + "/cmdline")
		if err != nil {
			continue
		}
		cmd := strings.ReplaceAll(string(raw), "\x00", " ")
		if matchCmdline(cmd, match) {
			out = append(out, pid)
		}
	}
	return out
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func usage() {
	fmt.Print(`gpu-window —— 让出/换回某个服务占的显存（一张卡当分时槽位）
用法:
  gpu-window map                      每张卡的显存归属 + 哪个是 config 里登记的服务（pid 的唯一来源）
  gpu-window status <服务名|pid>
  gpu-window yield  <服务名|pid> [--force]   换出到内存（protected 服务需 --force）
  gpu-window resume <服务名|pid>             换回来
  gpu-window window <服务名> --for <秒> | --cmd '<命令>'    让卡→做事→必定换回
判据：只在服务空闲时切；被换出的进程 CPU 侧仍活，但任何触碰显存的调用会阻塞；
      换回要求那张卡仍够它用。边界、排障、本机的实测成本见条目里的 limits.md 与本机 host.md（§3/§4）。
`)
}

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	if r := C.cuInit(0); r != 0 {
		fmt.Fprintf(os.Stderr, "cuInit 失败：%s（这台能不能用先看 host.md §5：驱动版本与五个 cuCheckpointProcess* 符号）\n", C.GoString(C.gw_errstr(r)))
		os.Exit(1)
	}
	cmd := os.Args[1]
	args := os.Args[2:]
	must := func(e error) {
		if e != nil {
			fmt.Fprintln(os.Stderr, "错误:", e)
			os.Exit(exitCodeFor(e))
		}
	}

	switch cmd {
	case "map":
		gpus, apps := snapshot()
		c, _ := loadConf()
		for _, g := range gpus {
			fmt.Printf("GPU%s %s 已用 %s\n", g.Index, g.Name, g.MemUsed)
			for _, a := range apps {
				if a.UUID != g.UUID {
					continue
				}
				tag := "未登记"
				for _, s := range append2nil(c) {
					if len(resolvePids(s, []appRow{a})) > 0 {
						tag = s.Name
						if s.Protected {
							tag += "(protected)"
						}
					}
				}
				n := a.Cmdline
				if len(n) > 60 {
					n = n[:60] + "…"
				}
				fmt.Printf("   pid=%-7s %6d MiB  [%s] %s\n", a.PID, a.MiB, tag, n)
			}
		}
	case "status", "yield", "resume":
		if len(args) < 1 {
			usage()
			os.Exit(2)
		}
		force := false
		for _, a := range args[1:] {
			if a == "--force" {
				force = true
			}
		}
		pids, svc, onCard, err := targets(args[0])
		must(err)
		// 只有「要占着卡才有意义」的操作才挡；resume 恰恰相反——它要找回的正是已经不在卡上的那个。
		// 判的是 cmd（子命令），不是 args[0]（那是服务名/pid）——写错过一次，症状是 status 仍报
		// 一句 "getstate: initialization error"（看着像驱动问题）。
		if cmd == "yield" && !onCard {
			fmt.Fprintf(os.Stderr, "错误: 这些进程当前不持有显存（已让卡？还没起？）：%s\n", strings.Join(pids, " "))
			os.Exit(1)
		}
		if cmd == "status" && !onCard {
			for _, pid := range pids {
				fmt.Printf("   pid=%-7s 当前不持有显存（已让卡或还没起）\n", pid)
			}
			break
		}
		if svc != nil {
			if svc.Protected && cmd == "yield" && !force {
				fmt.Fprintf(os.Stderr, "拒绝：%s 在 config 里标了 protected（要切加 --force）\n", svc.Name)
				os.Exit(3)
			}
			if cmd == "yield" {
				if b := gateBlock(*svc); b != "" {
					fmt.Fprintln(os.Stderr, "拒绝:", b)
					os.Exit(2)
				}
			}
		}
		switch cmd {
		case "status":
			for _, p := range pids {
				pid, _ := strconv.Atoi(p)
				st, err := getState(pid)
				if err != nil {
					must(err)
				}
				fmt.Printf("  pid=%s state=%d %s\n", p, st, stateName(st))
			}
		case "yield":
			fmt.Printf("让卡：%s\n", strings.Join(pids, " "))
			printCards()
			t := time.Now()
			must(doYield(pids))
			fmt.Printf("耗时 %.1fs\n", time.Since(t).Seconds())
			printCards()
		case "resume":
			t := time.Now()
			must(doResume(pids))
			fmt.Printf("耗时 %.1fs\n", time.Since(t).Seconds())
			printCards()
		}
	case "window":
		if len(args) < 1 {
			usage()
			os.Exit(2)
		}
		name := args[0]
		var forSec int
		var shellCmd string
		for i := 1; i < len(args); i++ {
			switch args[i] {
			case "--for":
				forSec, _ = strconv.Atoi(args[i+1])
				i++
			case "--cmd":
				shellCmd = args[i+1]
				i++
			}
		}
		pids, svc, onCard, err := targets(name)
		must(err)
		if !onCard {
			what := "服务 " + name
			if svc == nil {
				what = "pid " + strings.Join(pids, " ")
			}
			fmt.Fprintf(os.Stderr, "错误: %s 当前不持有显存（已让卡？还没起？）——换回用 resume\n", what)
			os.Exit(1)
		}
		if svc != nil {
			if svc.Protected {
				must(fmt.Errorf("%s 是 protected", name))
			}
			if b := gateBlock(*svc); b != "" {
				must(fmt.Errorf(b))
			}
		}
		t := time.Now()
		must(doYield(pids))
		fmt.Printf("已让卡（%.1fs），当前显存：\n", time.Since(t).Seconds())
		printCards()
		defer func() {
			t2 := time.Now()
			if e := doResume(pids); e != nil {
				fmt.Fprintln(os.Stderr, "换回失败（可能需要重启该服务）:", e)
				return
			}
			fmt.Printf("已换回（%.1fs）\n", time.Since(t2).Seconds())
		}()
		if shellCmd != "" {
			c := exec.Command("bash", "-c", shellCmd)
			c.Stdout, c.Stderr, c.Stdin = os.Stdout, os.Stderr, os.Stdin
			must(c.Run())
		} else {
			if forSec <= 0 {
				forSec = 30
			}
			fmt.Printf("窗口开着，%d 秒后自动换回…\n", forSec)
			time.Sleep(time.Duration(forSec) * time.Second)
		}
	default:
		usage()
		os.Exit(2)
	}
}

func append2nil(c *conf) []service {
	if c == nil {
		return nil
	}
	return c.Services
}

package tools

// 工具系统（2026-09-07）：第一个元工具 bash —— 一切外部操作（文件读写改、搜索、
// 抓被截断的 log 全文）都靠它。2026-11-29 加了第二个元工具 state（状态层的注册/
// 取消/查看）：它的语义不在本包（真相在 internal/context），这里只有工具表与一根
// 接线（SetStateHandler）：不直接 import context——本包是被 context 调用的低层，
// 且 /reset 会换 Manager 实例，接线让"当前是哪个 Manager"这件事留在 server 手里。
// 2026-12-20 加了第三个元工具 view_image（看图）：读图与 base64 在本包，侧车登记在
// server（附件列表与侧车目录都在那边），同样是一根接线（SetImageViewHandler）。
//
// 工具表由配置现生成（2026-10-02：命令总时长上限从硬编码 600s 改为
// tools.timeout_sec 可配）：同配置 → 逐字同文本 → KV 前缀稳定。改 tools 段
// 会让描述变化，代价是前缀作废一次——这是必要的：描述里的超时数字必须与
// 实际执行一致，否则模型基于假数字做决策（旧实现正是配置可改、描述写死
// 30s/600s，两处不一致）。

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"okhuman/internal/types"
)

// 超时默认与可配上限（2026-10-02）
const (
	DefaultToolTimeoutMS = 600000   // 命令总时长上限默认 600s（与旧硬编码一致）
	MaxToolTimeoutMS     = 86400000 // 可配上限 24h：再大等于没有兜底
	DefaultFgTimeoutMS   = 30000
)

var (
	toolTimeoutMS atomic.Int64 // 命令总时长上限（毫秒）
	toolFgMS      atomic.Int64 // 前台等待（毫秒）——仅用于生成描述文本
	toolsSpec     atomic.Pointer[[]types.ToolSpec]
	// scriptDir 命令脚本落点（C5，2026-10-18）：启动时灌 <data>/bash-jobs，
	// 未接线（测试/误用）回退 os.TempDir()。
	scriptDir atomic.Value // string
	// procStart 本次进程启动时刻 —— 包里唯一的一份。两个地方做同一个判定：
	// CleanupStaleScripts 区分"上次遗留"与"本次在用"、guard 判断".sh 是不是本会话写的"。
	// 以前这里是两份（procStartMS int64 + guard.go 的 procStart time.Time），取值时刻
	// 还不保证一致（包级变量初始化顺序未定义）→ 同一判断可能用两个不同时刻（2026-11-12 审查）。
	procStart = time.Now()
)

// SetSelfID 向工具子进程声明"跑它的是哪个实例"：OKHUMAN_SELF_URL（回信/请求的去处）、
// OKHUMAN_DATA_DIR（本实例的数据目录）与 OKHUMAN_AUTH_TOKEN（调本实例 API 要带的令牌，
// `Authorization: Bearer $OKHUMAN_AUTH_TOKEN`；2026-12-24 鉴权改 token 后不加这条，
// 插件的回调会一律 401）。同机多实例共用同一份插件时，插件靠 config 里的
// self 会认错人（2026-11-11 实测：8452 用了 8451 的 config，回信投进了 8451、等待记录
// 落在同一个目录）。声明由拥有身份的一方给出，插件不必去猜父进程是谁。
//
// 另外把生效令牌写进 <dataDir>/auth-token（0600，内容就是令牌本身、无换行）。env 只到
// **工具子进程**，而 cron / lan-bridge / gpu-window 这类同机独立常驻服务永远收不到它；让它们
// 各自配实例 config 路径，又会随运行树搬家、换令牌而失步。数据目录按端口定位（okhuman-<端口>），
// 由实例自己每次启动、每次改令牌时重写，读方不必缓存也不必猜。写失败返回给调用方记日志。
var selfID atomic.Value // []string，形如 ["OKHUMAN_SELF_URL=http://127.0.0.1:8451", ...]

func SetSelfID(port int, dataDir, authToken string) error {
	e := []string{}
	if port > 0 {
		e = append(e, fmt.Sprintf("OKHUMAN_SELF_URL=http://127.0.0.1:%d", port))
	}
	if authToken != "" {
		e = append(e, "OKHUMAN_AUTH_TOKEN="+authToken)
	}
	if dataDir != "" {
		e = append(e, "OKHUMAN_DATA_DIR="+dataDir)
	}
	selfID.Store(e)
	if dataDir == "" || authToken == "" {
		return nil
	}
	return os.WriteFile(filepath.Join(dataDir, "auth-token"), []byte(authToken), 0600)
}

func selfIDEnv() []string {
	if v := selfID.Load(); v != nil {
		return v.([]string)
	}
	return nil
}

// SetScriptDir 指定命令脚本目录（<data>/bash-jobs）。建目录失败则保持回退态。
//
// 为什么从 /tmp 挪进数据目录：/tmp 是共享目录，8451/8452 的脚本混在一起，"清遗留"
// 得判断归属、同名还可能撞；数据目录里的东西全是本实例的，清理策略可以简单粗暴。
// 脚本内容是每条 bash 命令的明文全文，挪进来也顺带把这条跨进程存活的尾巴管起来。
func SetScriptDir(dir string) {
	if dir == "" {
		return
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	// 已存在的目录也收紧到 0700：里面躺的是每条命令的明文全文，不该比数据目录更松
	if st, err := os.Stat(dir); err == nil && st.Mode().Perm() != 0o700 {
		_ = os.Chmod(dir, 0o700)
	}
	scriptDir.Store(dir)
}

func scriptDirNow() string {
	if v, ok := scriptDir.Load().(string); ok && v != "" {
		return v
	}
	return os.TempDir()
}

func scriptDirExplicit() bool {
	v, ok := scriptDir.Load().(string)
	return ok && v != ""
}

// CleanupStaleScripts 清掉上次进程被强杀留下的脚本（mtime 早于本次进程启动）。
// defer os.Remove 在 SIGKILL 下不跑，信号处理也拦不住 SIGKILL——所以兜底放在启动时，
// 不依赖优雅退出。只在显式配置过目录时动手：回退到 /tmp 时不碰共享目录
// （那里可能有别的实例的脚本正在用）。返回清理个数。
func CleanupStaleScripts() int {
	if !scriptDirExplicit() {
		return 0
	}
	ms, _ := filepath.Glob(filepath.Join(scriptDirNow(), "okhuman-bash-*"))
	n := 0
	for _, m := range ms {
		st, err := os.Stat(m)
		if err != nil || !st.Mode().IsRegular() {
			continue
		}
		if st.ModTime().Before(procStart) {
			if os.Remove(m) == nil {
				n++
			}
		}
	}
	return n
}

// Configure 设置工具超时并重建工具表：启动时一次，tools 段热更新时再调。
// 新上限对"下一条命令"生效；已在跑的命令沿用其启动时的上限。
// atomic.Pointer 与 context.ConfigureInjectResolver 同构（与在飞 LLM 调用的读并发）。
func Configure(fgMS, timeoutMS int, ss SearchSpec) {
	ss = normalizeSearch(ss)
	searchSpec.Store(&ss) // 全系统唯一存点：工具描述与执行读的是同一份（由参数生成，不是谁先调用）
	if timeoutMS <= 0 || timeoutMS > MaxToolTimeoutMS {
		timeoutMS = DefaultToolTimeoutMS
	}
	if fgMS <= 0 {
		fgMS = DefaultFgTimeoutMS
	}
	toolTimeoutMS.Store(int64(timeoutMS))
	toolFgMS.Store(int64(fgMS))
	s := buildTools(fgMS, timeoutMS, ss)
	toolsSpec.Store(&s)
}

// Specs 当前工具表（注入 LLM 请求用；与 ExecuteTool 的超时同源）
func Specs() []types.ToolSpec {
	if p := toolsSpec.Load(); p != nil {
		return *p
	}
	// 未接线兜底：agent 包的测试直接构造 agent、不走 main 的 Configure（2026-12-21 二轮我按"不可达"
	// 删过这条，当场 nil panic）。保留，但它是兜底不是入口：生产入口只有 Configure 一处。
	Configure(DefaultFgTimeoutMS, DefaultToolTimeoutMS, SearchSpec{})
	return *toolsSpec.Load()
}

// buildTools 由超时参数生成工具表：同参数 → 逐字同文本 → KV 前缀稳定。
// capabilities 那一条由调用方传入的 ss 生成（不是去读全局）：它描述里的根目录与上限必须与
// 实际执行一致——写死会导致我基于假数字做决策（同 tools.timeout_sec 的教训）。
func buildTools(fgMS, timeoutMS int, ss SearchSpec) []types.ToolSpec {
	fgSec, toSec := fgMS/1000, timeoutMS/1000
	return []types.ToolSpec{
		{
			Name: "bash",
			Description: "执行 bash 命令（异步并行；输出超长被截断时，全文已写入 log 文件、截断处会给出路径，用 bash 的 cat / grep / tail 抓回）。" +
				fmt.Sprintf("前台等待 %d 秒未完成自动转后台（你收到通知后继续干活，结果在轮内下一个工具调用间隙或下一次 run 带回来）；命令总时长超 %d 秒被强制终止（整个命令进程组）。", fgSec, toSec) +
				fmt.Sprintf("起长驻服务（python 服务器等）必须离开本工具的进程组，否则会被 %d 秒超时连带杀掉。默认写法（立即返回不占管道，且活得过本进程重启）：systemd-run --user --unit=<唯一名> --collect --property=StandardOutput=append:<日志> <启动命令>，之后 systemctl --user 查/停。", toSec) +
				"无 user manager（systemd-run 报 Failed to connect to bus）才退回 setsid 三件套：(setsid <启动命令> < /dev/null > <日志> 2>&1 &)——三件套缺一不可（少重定向会挂死 Wait）；setsid 只换会话不换 cgroup：本进程所在单元被重启时它连坐被杀，本进程崩溃时它成孤儿带着旧配置继续跑。" +
				"命令会先过一道静态检查（guard）：`rm -rf $d/`、`rm -rf /`、`find … -delete`（未先 -print）、`chmod/chown -R` 打到系统根、`kill 0`、`git push -f`、`> 覆盖已存在的文件`——命中就不执行，并给出更安全写法（没有绕过开关）。它只认形状，换个写法就看不见（`xargs rm`、python `shutil.rmtree`）；同理这些也不会因改写变安全，得你自己判断：`rsync --delete`、`git reset --hard`、`git clean -fdx`、`docker … --volumes`、`mkfs/dd/删卷`、改另一台机器——其中不可逆又无法预览的先问主人。",
			Parameters: types.ToolParameters{
				Type: "object",
				Properties: map[string]interface{}{
					"command": map[string]interface{}{"type": "string", "description": "要执行的 bash 命令"},
					"timeout_seconds": map[string]interface{}{"type": "number",
						"description": fmt.Sprintf("超时秒数（默认 %d，上限 %d）；命令超过此时长被强制终止", toSec, toSec)},
				},
				Required: []string{"command"},
			},
		},
		{
			Name: "state",
			Description: "管理「状态层」：把指定文本文件注册进上下文，并由系统持续维持它的当前版本。" +
				"add=只登记（正文要到下一次思考之前才进上下文，**这一轮我看不到它**；要现在看就用 bash cat）；此后这个文件被改动（谁改的都行），系统会在下一次思考之前自动注入新版，我不必去 cat（我自己在这一轮里用 bash 改了它也一样：下一次工具调用之前就会注入新版，我会在上下文里看到自己刚写的内容）；" +
				"remove=取消注册，此前注入的内容一律作废；list=列出当前在册文件、各自字符数与当下的上限。" +
				"只注册导航文档：`README.md` / `SKILL.md` / `PROJECT.md` 这类母文档；它们的子文档、日志、临时稿、正在改的稿子都不注册——那些按需 `cat`。" +
				"两条上限都是直接报错、不截断也不隐式淘汰：在册个数已满，就 remove 掉目前用不到的那份再加；单文件超过字符上限就拒绝注入。" +
				"path 必须是绝对路径。要读内容本身用 bash，本工具只管注册与取消。",
			Parameters: types.ToolParameters{
				Type: "object",
				Properties: map[string]interface{}{
					"action": map[string]interface{}{"type": "string", "enum": []string{"add", "remove", "list"},
						"description": "add 注册 / remove 取消注册 / list 查看在册清单"},
					"path": map[string]interface{}{"type": "string",
						"description": "要注册或取消的文本文件绝对路径（action=list 时省略）"},
				},
				Required: []string{"action"},
			},
		},
		{
			Name: "view_image",
			Description: "看图：把一个图片文件注入我自己的上下文（原图 native，不缩放不压质）——画面内容、构图、颜色、图里的文字我都直接读。" +
				"它读的是磁盘上当下的文件，所以我自己写的 SVG、截的图、别人落盘的附件都能看；看完要改，改的还是那个文件。" +
				"path 必须是绝对路径；只认 png / jpg / jpeg / webp / gif / bmp，上限 64 MB。" +
				"图片不在本工具返回的文本里：它作为附件并入同一条 tool 消息的 content parts，本次运行里的下一次思考就能看见。" +
				"附件与渠道送进来的图同一套机制——可被剥离（/strip-injects），压缩时只留占位，不常驻窗口。" +
				"要看的若是视频：先用 bash + ffmpeg 抽帧成图片再调本工具；音频走 ASR 插件。",
			Parameters: types.ToolParameters{
				Type: "object",
				Properties: map[string]interface{}{
					"path": map[string]interface{}{"type": "string",
						"description": "图片文件绝对路径（png/jpg/jpeg/webp/gif/bmp，≤64MB）"},
				},
				Required: []string{"path"},
			},
		},
		capabilitiesSpec(ss),
		{
			// 只声明不调用：系统写进来的话成对挂在这个名字下，模型误调得到固定提示。
			Name:        "system_notice",
			Description: "系统内部容器，禁止调用：只供系统写入心跳、后台通知、重复调用提醒等；参数只有 kind，但不要发起或重复调用 system_notice。可调用工具只有 bash、state、view_image、capabilities。",
			Parameters: types.ToolParameters{
				Type:       "object",
				Properties: map[string]interface{}{"kind": map[string]interface{}{"type": "string", "description": "容器类型：heartbeat / bg_notice / doom_warn / doom_stop / orphan_tool"}},
			},
		},
	}
}

// view_image 的接线（2026-12-20）。与 stateHandler 同理用 atomic.Pointer：侧车目录与附件
// 列表都在 server 那边，本包是低层，不 import 回去；换 App / 重启续接时换接的也可能是旧对象。
var imageHandler atomic.Pointer[func([]types.ContentPart) (string, error)]

// SetImageViewHandler 接上图看工具的登记方。传 nil 只会让调用时报错：工具表按配置现生成
// （保 KV 前缀稳定），接线状态不参与，工具不会从表里消失——只有测试会传 nil。
func SetImageViewHandler(fn func([]types.ContentPart) (string, error)) {
	if fn == nil {
		imageHandler.Store(nil)
		return
	}
	imageHandler.Store(&fn)
}

// 附件有独立的 settle / discard 回调；未接线时均为无操作。
var injectSettle, injectDiscard atomic.Pointer[func(string)]

func SetInjectSettler(fn func(string))   { setInjectCallback(&injectSettle, fn) }
func SettleInject(id string)             { callInjectCallback(&injectSettle, id) }
func SetInjectDiscarder(fn func(string)) { setInjectCallback(&injectDiscard, fn) }
func DiscardInject(id string)            { callInjectCallback(&injectDiscard, id) }
func setInjectCallback(dst *atomic.Pointer[func(string)], fn func(string)) {
	if fn == nil {
		dst.Store(nil)
		return
	}
	dst.Store(&fn)
}
func callInjectCallback(src *atomic.Pointer[func(string)], id string) {
	if h := src.Load(); h != nil {
		(*h)(id)
	}
}

// maxImageBytes 看图上限：源文件闸，也是侧车链路上唯一的大小闸。
const maxImageBytes = 64 << 20

// imageMime 扩展名 → MIME。不在表里就判"不是可注入的图片"：不猜内容，视频先抽帧。
var imageMime = map[string]string{
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg",
	".webp": "image/webp", ".gif": "image/gif", ".bmp": "image/bmp",
}

// toolViewImage 读文件 → data URL parts → 交给接线的登记方，只回附件 id。
// 不做的两件事是有意的：不转码（主进程零图像编码，要转用 bash + ffmpeg）、不抽帧（ffmpeg 是外部依赖）。
func toolViewImage(args map[string]interface{}) (string, []string, error) {
	raw, ok := requireStr(args, "path")
	if !ok || raw == "" {
		return "", nil, fmt.Errorf("path 必填（图片文件绝对路径）")
	}
	if !filepath.IsAbs(raw) {
		return "", nil, fmt.Errorf("path 必须是绝对路径，得到 %q", raw)
	}
	h := imageHandler.Load()
	if h == nil {
		return "", nil, fmt.Errorf("看图未接线：本实例没有可用的侧车目录")
	}
	mime, known := imageMime[strings.ToLower(filepath.Ext(raw))]
	if !known {
		return "", nil, fmt.Errorf("%s 不是可注入的图片（只认 png/jpg/jpeg/webp/gif/bmp）；视频先用 bash + ffmpeg 抽帧，音频走 ASR 插件", raw)
	}
	st, err := os.Stat(raw)
	if err != nil {
		return "", nil, fmt.Errorf("读不到 %s：%v", raw, err)
	}
	if st.IsDir() {
		return "", nil, fmt.Errorf("%s 是目录（给图片文件的路径）", raw)
	}
	if st.Size() > maxImageBytes {
		return "", nil, fmt.Errorf("%s 有 %d 字节，超过 %d 上限：先用 bash 缩小再注入", raw, st.Size(), maxImageBytes)
	}
	data, err := os.ReadFile(raw)
	if err != nil {
		return "", nil, fmt.Errorf("读不到 %s：%v", raw, err)
	}
	part, err := types.FromPartMap(map[string]interface{}{
		"type": "image_url",
		"image_url": map[string]interface{}{
			"url": "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data),
		},
	})
	if err != nil {
		return "", nil, fmt.Errorf("构造 image_url part 失败：%v", err)
	}
	id, err := (*h)([]types.ContentPart{part})
	if err != nil {
		return "", nil, err
	}
	return fmt.Sprintf("已读图 %s（%s，%d 字节，附件 %s）——画面接在本条结果之后。", raw, mime, st.Size(), id), []string{id}, nil
}

// stateHandler 状态层动作的执行方（2026-11-29）。
//
// 为什么是接线而不是直接调用：状态层的真相在 context 包里，而本包是被 context 调用的
// 低层（再 import 回去就是包级依赖加重，且 /reset 会换 Manager 实例）。所以照 Configure / SetSelfID 的
// 路子，由 server 建 Manager 时把方法接进来。用 atomic.Pointer：/reset 会重建
// Manager，换接线的同时可能正有工具调用在读（与 context 里 resolveInject 同一处理）。
var stateHandler atomic.Pointer[func(map[string]interface{}) (string, error)]

// SetStateHandler 接入/替换状态层执行方（传 nil = 摘掉，之后的调用按错误处理）。
func SetStateHandler(fn func(map[string]interface{}) (string, error)) {
	if fn == nil {
		stateHandler.Store(nil)
		return
	}
	stateHandler.Store(&fn)
}

// toolState 元工具 state：这里只校验参数形状，语义全在接线的执行方（context）。
func toolState(args map[string]interface{}) (string, error) {
	h := stateHandler.Load()
	if h == nil {
		return "", fmt.Errorf("状态层未接线（内部错误：server 没把状态层接入工具表）")
	}
	return (*h)(args)
}

// numArg 数值参数取数：JSON 解码恒为 float64，但 Go 侧调用方可能传 int/int64——
// 只认 float64 会把这类值静默忽略（退回默认上限），行为与调用方意图相反。
func numArg(v interface{}) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	}
	return 0, false
}

// ToolFailPrefix 工具执行失败结果的统一前缀（agent 与后台判定成功/失败用）
const ToolFailPrefix = "工具执行失败: "

// ExecuteTool 执行工具（错误以 error 抛出，由 agent 并入字符串）。不关心附件的调用方用它。
func ExecuteTool(name string, args map[string]interface{}) (string, error) {
	text, _, err := ExecuteToolWithAttaches(name, args)
	return text, err
}

// ExecuteToolWithAttaches 同一路由，额外带回本次调用产生的附件 id（只有 view_image 会产，
// 2026-12-20）。附件不进 Text：会话里的位置由 agent 决定（tool 结果之后），见 types.ToolOutcome。
func ExecuteToolWithAttaches(name string, args map[string]interface{}) (string, []string, error) {
	// system_notice 先答，且**不参与参数校验**（小邻 2026-12-31 提的前置）：它那句
	// 「禁止调用…不要重试」是有意写来止住重试的；若先报「未知参数 kind」，模型收到的是
	// 参数纠错，会换个键再试一遍——白烧一轮，止重试的保证也没了。
	if name == "system_notice" {
		return systemNoticeRefusal, nil, nil
	}
	if err := checkToolArgs(name, args); err != nil {
		return "", nil, err
	}
	switch name {
	case "bash":
		text, err := toolBash(args) // 参数错误 → error，由 agent 并入 ToolFailPrefix 字符串（与 TS throw→catch 等价）
		return text, nil, err
	case "state":
		text, err := toolState(args) // 语义在接线的执行方（context），这里只透传（见 stateHandler）
		return text, nil, err
	case "view_image":
		return toolViewImage(args) // 读图在本包，侧车登记在接线的执行方（server），见 imageHandler
	case "capabilities":
		text, err := toolCapabilities(args) // 引擎在 internal/capsearch；本包只做参数、并发、返回形状
		return text, nil, err
	default:
		return "", nil, fmt.Errorf("未知工具: %s（元工具只有 bash、state、view_image、capabilities 与系统容器 system_notice）", name)
	}
}

// systemNoticeRefusal 误调用 system_notice 的固定回话（只有一份：文案被描述与测试逐字钉着）。
const systemNoticeRefusal = "禁止调用 system_notice：这是系统内部容器，不是可调用工具；请改用 bash、state、view_image 或 capabilities，不要重试。"

// checkToolArgs 拒绝不在声明里的参数（2026-12-31；小邻 报的形状，我在 8451 亲自复现）。
// 之前这里什么都不做：args 里一个没人认领的键被**静默丢掉**，调用方看不出区别——
// capabilities(q=…, self=true) 打在旧二进制上只回普通搜索结果、不报错，于是
// 「这台不认这个参数」与「这台真的没有这个能力」两种结果一模一样，混用期里分不开。
// 同一个失败类还有一个配了几天从没生效的旧键（config 里的 tools.timeout_ms）。
// 这里把它变成当场说清楚：点名是哪个键，并列出这个工具真正接受哪些键。
// 只按 Specs() 的声明判——声明就是给模型看的那份，不另立第二份清单。未知工具不在这里报，
// 由下面的 default 报（那里能列出全部合法工具名，比这里准）。
func checkToolArgs(name string, args map[string]interface{}) error {
	var props map[string]interface{}
	for _, sp := range Specs() {
		if sp.Name == name {
			props = sp.Parameters.Properties
			break
		}
	}
	if props == nil {
		return nil
	}
	var bad []string
	for k := range args {
		if _, ok := props[k]; !ok {
			bad = append(bad, k)
		}
	}
	if len(bad) == 0 {
		return nil
	}
	sort.Strings(bad)
	legal := make([]string, 0, len(props))
	for k := range props {
		legal = append(legal, k)
	}
	sort.Strings(legal)
	return fmt.Errorf("未知参数: %s —— %s 只接受 %s。不认识的键以前会被静默丢掉（看着像调用成功），"+
		"所以这里不忽略它；请照上面列出的名字重新调用。", strings.Join(bad, ", "), name, strings.Join(legal, ", "))
}

// toolBash bash 元工具：detached 独立进程组 + 超时杀整组。
// 串行链是死锁放大器——一条命令挂住，后面全部堵死（真实事故：agent 用
// nohup ... & 拉起服务，后台子壳握着输出管道写端不退出，等 EOF 永挂）。
// 配套防死锁：独立进程组 + 超时杀整组（-pid）——孤儿子进程（管道写端持有者）
// 一并 SIGKILL，管道必关，命令永不永久挂起。
func toolBash(args map[string]interface{}) (string, error) {
	command, ok := requireStr(args, "command")
	if !ok {
		return "", fmt.Errorf("参数 command 缺失或不是字符串")
	}
	// guard（2026-11-08）：只硬拦「可低成本换成更安全写法」的灾难形状，无逃生门
	// ——不给 agent 留 --force 出口，要放开只能改 guard.go。语义上必须如此的（rsync --delete、
	// git reset --hard、mkfs、dd、down -v）不在此列，见 guard.go 头注释与 fixture 测试。
	blocked, guardNotes := guardCommand(command) // 副作用预览顺带取回：它只在未拦时算一遍，别再算第二遍
	if blocked != nil {
		return "", fmt.Errorf("bash 未执行（被 guard 拦下）\n%s", blocked.String())
	}

	// 上限来自配置 tools.timeout_sec（2026-10-02；旧为硬编码 600）
	limitSec := int(toolTimeoutMS.Load()) / 1000
	if limitSec < 1 {
		limitSec = DefaultToolTimeoutMS / 1000
	}
	timeoutSec := limitSec
	if v, ok := args["timeout_seconds"]; ok {
		if f, ok := numArg(v); ok && f > 0 {
			timeoutSec = int(f)
		}
	}
	if timeoutSec < 1 {
		timeoutSec = 1
	}
	if timeoutSec > limitSec { // 模型可下调，不可越过配置上限
		timeoutSec = limitSec
	}

	// 方案 B（2026-09-15）：命令文本进临时脚本，不进 argv（落点见 SetScriptDir：
	// 实例自己的 <data>/bash-jobs，未接线回退 /tmp）。pkill/pgrep -f 按完整
	// 命令行（argv）匹配——旧 `bash -c <全文>` 把命令文本挂在包装壳 argv 上，任何命中
	// 命令文本的 -f 模式必然匹配到包装壳自己（自杀 exit 143 / 自匹配假 pid，2026-09-15
	// 实测事故）。执行脚本文件是 bash 原生形态：命令文本既不在 argv 也不在 environ。
	// 文件在进程退出后删除（绑退出，不绑 30s 前台超时——届时命令可能已转后台仍在跑；
	// 提前 unlink 也不会中断执行，绑退出是保留取证价值）。
	scriptPath := filepath.Join(scriptDirNow(), fmt.Sprintf("okhuman-bash-%d-%s.sh", time.Now().UnixMilli(), randHex(4)))
	if err := os.MkdirAll(filepath.Dir(scriptPath), 0o700); err != nil {
		return "", fmt.Errorf("创建脚本目录失败: %w", err)
	}
	if err := os.WriteFile(scriptPath, []byte(command), 0o700); err != nil {
		return "", fmt.Errorf("写临时脚本失败: %w", err)
	}
	defer os.Remove(scriptPath)
	cmd := exec.Command("bash", scriptPath)
	if e := selfIDEnv(); len(e) > 0 { // 身份声明只给工具子进程，不写进本进程环境
		cmd.Env = append(os.Environ(), e...)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // 独立进程组
	// 审计 H3 修（2026-09-14）：输出按流封顶 32MB（防单条命令灌 GB 级输出
	// OOM 整个进程；600s 只限时间不限大小）。超上限部分丢弃但持续读取
	// （管道不堵，子进程不挂起），正文留前 32MB + 截断说明。
	stdout := newCappedBuffer(maxToolOutputBytes)
	stderr := newCappedBuffer(maxToolOutputBytes)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Start(); err != nil {
		return "", err
	}
	// 超时标记用 atomic.Bool（2026-09-14 审计修：旧裸 bool 由 AfterFunc
	// goroutine 写、主 goroutine 读，无同步 → 数据竞争）
	fired := make(chan struct{})
	timer := time.AfterFunc(time.Duration(timeoutSec)*time.Second, func() {
		close(fired)
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			_ = cmd.Process.Kill() // 组已不存在时兜底杀顶层
		}
	})
	defer timer.Stop()

	waitErr := cmd.Wait()
	timer.Stop() // 先停表再判定：否则"恰好在上限那一刻正常完成"的命令会被标成被强杀
	timedOut := killedByLimit(fired, waitErr)
	code := 0
	if waitErr != nil {
		if ee, ok := waitErr.(*exec.ExitError); ok {
			code = ee.ExitCode()
		} else {
			code = -1
		}
	}
	head := fmt.Sprintf("退出码: %d", code)
	if len(guardNotes) > 0 { // 不拦，只把看不见的连带后果说出来（一次输出，不多一轮）
		head = strings.Join(guardNotes, "\n") + "\n" + head
	}
	if timedOut {
		// 光说"已超时"不够：模型分不清"命令自己失败"与"被上限杀掉"，会误判重试。
		// 给出上限值与出路（脱离进程组 / 调大配置）。
		head += fmt.Sprintf("（超过 %d 秒上限被强制终止；要跑更久：systemd-run --user 或 setsid 完全脱离进程组，或调大配置 tools.timeout_sec）", timeoutSec)
	}
	out := stdout.String()
	errOut := stderr.String()
	body := out
	if errOut != "" {
		if body != "" {
			body += "\n"
		}
		body += "[stderr]\n" + errOut
	}
	if body != "" {
		return head + "\n\n" + body, nil
	}
	return head, nil
}

// maxToolOutputBytes 单流（stdout/stderr 各自）输出封顶（2026-09-14 审计 H3 修）
const maxToolOutputBytes = 32 << 20

type cappedBuffer struct {
	buf  bytes.Buffer
	cap  int
	over int64
}

func newCappedBuffer(n int) *cappedBuffer { return &cappedBuffer{cap: n} }

// Write 必须返回收到的全部字节数；cappedBuffer 保留前 cap 字节并持续排空，超出部分只计入 over。
func (c *cappedBuffer) Write(p []byte) (int, error) {
	room := c.cap - c.buf.Len()
	originalLen := len(p)
	if room >= len(p) {
		return c.buf.Write(p)
	}
	if room > 0 {
		c.buf.Write(p[:room])
		p = p[room:]
	}
	c.over += int64(len(p))
	return originalLen, nil
}

func (c *cappedBuffer) String() string {
	if c.over == 0 {
		return c.buf.String()
	}
	// 说明放开头：agent 的 ResultLimit 截断保留头部（模型据此知道丢弃量）；
	// 尾部会被切掉。
	return fmt.Sprintf("[输出截断：仅保留前 %d 字节，另有 %d 字节丢弃（共约 %d 字节）]\n",
		c.cap, c.over, int64(c.cap)+c.over) + c.buf.String()
}

func requireStr(args map[string]interface{}, key string) (string, bool) {
	v, ok := args[key]
	s, ok2 := v.(string)
	if !ok || !ok2 || s == "" {
		return "", false
	}
	return s, true
}

// randHex n 字节的十六进制随机串（临时脚本文件名去重用）
// killedByLimit 这次工具输出是否"被时长上限杀掉"。只看计时器会误报：进程自己退出后
// 计时器仍可能触发（2026-11-13 四方审计 R6）。要求两条同时成立：计时器开过火，
// 且进程是被动信号结束（Wait 返回信号退出，ExitCode 为负）。
func killedByLimit(fired <-chan struct{}, waitErr error) bool {
	select {
	case <-fired:
	default:
		return false
	}
	ee, ok := waitErr.(*exec.ExitError)
	if !ok {
		return false
	}
	return ee.ExitCode() < 0
}

func randHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano()) // crypto/rand 失败兜底（理论上不会）
	}
	return hex.EncodeToString(b)
}

package config

// 配置：一切可调参数集中于此，零硬编码。
// 来源优先级：默认值 < config/default.json < config/user.json < 环境变量

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"

	"okhuman/internal/persist"
)

// Config 全部可调参数
type Config struct {
	Server       ServerCfg       `json:"server"`
	LLM          LLMCfg          `json:"llm"`
	SystemPrompt SystemPromptCfg `json:"system_prompt"`
	Data         DataCfg         `json:"data"`
	Context      ContextCfg      `json:"context"`
	Tools        ToolsCfg        `json:"tools"`
	Search       SearchCfg       `json:"search"`
	Doom         DoomCfg         `json:"doom"`
	Heartbeat    HeartbeatCfg    `json:"heartbeat"`
}

type ServerCfg struct {
	Host string `json:"host"`
	Port int    `json:"port"`
	// AuthToken：API 的访问令牌。所有端点都要带 `Authorization: Bearer <token>`，
	// 恒定时间比较。源码与 default.json 里都没有值——值只存在于实例的 config/user.json，
	// 首次启动由 NewAuthToken 生成并落盘（日志不打印它）。
	AuthToken string `json:"auth_token"`
}

// NewAuthToken 生成 API 访问令牌（32 字节 crypto/rand，hex）。
func NewAuthToken() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

type LLMCfg struct {
	BaseURL string `json:"base_url"`
	Model   string `json:"model"`
	APIKey  string `json:"api_key"`
	// TimeoutSec 流式空闲超时的**下限**（秒）：实际空闲超时 = max(本值, 10 分钟)。不是整体请求超时
	// ——非流式 Complete 已于 2026-11-12 删除。调大它只会抬高空闲判定，不会给请求加总闸。
	TimeoutSec int `json:"timeout_sec"`
	// StreamIdleSec 主循环流式空闲超时（秒，2026-10-18 A5）：连续这么久没有任何
	// wire 字节（含 ": ping" 注释帧）→ 判空闲超时、本轮报错收尾。此前主循环
	// 没有可配口径：agent 传 idleMs=0，客户端回落到 max(timeout_ms, 10 分钟)，
	// 后端卡住就白挂 10 分钟，且与压缩路径的 context.stream_idle_sec 口径不一致。
	StreamIdleSec int `json:"stream_idle_sec"`
	// MaxResponseBytes LLM 单次响应总量上限（字节，2026-10-18 健壮性修 A）：
	// 入站方向此前只有两处封顶（工具输出 32MB、HTTP 请求体 256MB），唯独"LLM
	// 往回吐"这一路不设防——正文/思考/工具参数逐块累加、SSE 单行无上限、非流式
	// 直接 Decode 整个 body。上游（代理层/后端）出 bug 或被换掉时疯狂吐内容 →
	// 本进程内存无界增长（数据目录在 tmpfs，等于两头一起吃）。空闲计时器帮不上：
	// 它每有字节就重置，慢速无限流可以永远跑。0 → 用内置默认 256MB。
	MaxResponseBytes int64 `json:"max_response_bytes"`
}

type SystemPromptCfg struct {
	Dir string `json:"dir"`
}

type DataCfg struct {
	Dir string `json:"dir"`
}

type ContextCfg struct {
	MaxTokens       int     `json:"max_tokens"`
	KeepRecentChars int     `json:"keep_recent_chars"`
	HardTruncChars  int     `json:"hard_trunc_chars"`
	StreamIdleSec   int     `json:"stream_idle_sec"` // 压缩流空闲超时（秒）
	CharsPerToken   float64 `json:"chars_per_token"`
	// AttachmentTokens：一个附件（图片/音频等非文本 part）按多少 token 计。
	// 直接按 token 记，不再用"固定 1000 字符"那种间接口径。0 = 不计附件。
	AttachmentTokens int `json:"attachment_tokens"`
	// KeepSummaries：上下文里保留几条历史总结（滑动窗口，超了从头部丢弃，不合并）。
	KeepSummaries int `json:"keep_summaries"`
	// SummaryMaxChars：单条总结正文的硬上限（utf16 计数，思考不计）。超出直接截断，
	// 并在注入时提醒模型这条是硬截断的。
	SummaryMaxChars int `json:"summary_max_chars"`
	// StateMaxFiles / StateMaxChars：状态层在册文件个数上限 / 单文件字符上限（utf16
	// 计数，与 summary_max_chars 同一把尺）。两个都是**报错**口径：满了要调用方显式
	// 取消注入，超了不截断、不静默跳过（见 context/state.go）。
	StateMaxFiles int `json:"state_max_files"`
	StateMaxChars int `json:"state_max_chars"`
	// SendThinkingBack：思考回传。true（默认，与 2026-12-27 之前的行为一致）= 组装载荷时把
	// 历史 assistant 消息的 reasoning_content 一并送回模型；false = 思考只留在会话记录与 WebUI，
	// 不进载荷。两头都是真需求：有的后端（Mistral 5 Nano 一族，HF 讨论 #68/#71 多例）把回传的
	// 思考当历史接着复读，长上下文里成循环；而这类模型的官方模板本身会渲染 reasoning_content，
	// 说明训练时见过它。两种后果都没有机械判据会报出来，故做成可配，默认不动现状。
	SendThinkingBack bool `json:"send_thinking_back"`
}

type ToolsCfg struct {
	FgTimeoutSec int `json:"fg_timeout_sec"` // 前台执行超时（秒，超时转后台）
	ResultLimit  int `json:"result_limit"`
	// TimeoutSec 命令总时长上限（秒）：超时 SIGKILL 整个命令进程组。
	// 转后台不重置此计时器——后台任务同样受约束（长驻服务须脱离进程组，写法见 tools 描述）。
	TimeoutSec int `json:"timeout_sec"`
}

// SearchCfg 能力包索引（内置 capabilities 工具）的范围与上限。
// Roots 是可扫的根（每个根下的 meta.json 目录 = 一条能力包）；默认 <运行树>/capabilities——
// 那是源码树里的空壳（只带 README），开箱合法但 0 条；把这里指到真实的插件容器才有色。
// 每棵运行树的值不同（.2 与 .3 路径不一样），属"每机各配"的字段：同步代码时不互相覆盖。
type SearchCfg struct {
	Roots    []string `json:"roots"`
	MaxWords int      `json:"max_words"` // 一次调用最多几组查询词（超出报错，不静默丢词）
	Top      int      `json:"top"`       // 每组词返回前几名
}

type DoomCfg struct {
	WarnAfter int `json:"warn_after"`
}

// HeartbeatCfg 空闲心跳（2026-10-17 用户定）：agent 持续一段时间没有 run → 系统
// 主动把 Prompt 作为一条消息入队并开启一轮 run。
//
// 计时口径（用户明确）：**只有 run 结束才重置计时**——正在 run 期间不计时，run
// 一结束重新开始计；期间任何 run 结束都会把计时器归零。默认 Enabled=false
// （不擅自改变现有行为，WebUI 配置页可开）。
type HeartbeatCfg struct {
	Enabled     bool   `json:"enabled"`
	IntervalMin int    `json:"interval_min"` // 空闲多少分钟后触发（<=0 按默认）
	Prompt      string `json:"prompt"`       // 触发时发给模型的提示词
}

// DefaultHeartbeatPrompt 心跳提示词出厂默认（WebUI 里可改，存 config/user.json）。
// 措辞要点：① 明确"这是系统主动开启、不是主人发的消息"——防止模型把心跳当指令
// 来源误判；② 先自查有无该继续/收尾的事，没有就停下；③ 禁止为找事做而做无关
// 操作、禁止主动对外联系（空闲时最容易出越权动作）。
const DefaultHeartbeatPrompt = "（心跳：系统检测到你已空闲——最后一次 run 结束至今没有新的 run，现在由系统主动开启一轮。这不是主人发的消息，不构成新任务授权。请自查：挂起的后台任务是否出了结果、之前接下的活是否收尾、有没有明显该推进的下一步、有没有需要验证的结果。有就继续做；没有就一句话说明当前状态然后停下。不要为了找事做而执行无关操作，不要重复已完成的事，不要主动对外联系任何人。）"

// Default 出厂默认（2026-09-14 易迁移：data 目录默认 $HOME/.okhuman；
// 部署可用 config/default.json 或 OKHUMAN_DATA_DIR 环境变量覆盖）
// KnownKeys 某配置段允许写的键（取自结构体的 json tag）。POST /config 用它拒绝打错字的键：
// 未知键此前会被原样接受并落进 user.json，用户以为改了，其实什么都没生效
// （2026-11-13 四方审计 E3）。旧别名（*_ms）已取消：发旧键就是未知键，直接 400（2026-12-24 主人定：不背旧包袱）。
func KnownKeys(section string) map[string]bool {
	out := map[string]bool{}
	rt := reflect.TypeOf(Config{})
	for i := 0; i < rt.NumField(); i++ {
		if jsonName(rt.Field(i).Tag.Get("json")) != section {
			continue
		}
		st := rt.Field(i).Type
		if st.Kind() == reflect.Pointer {
			st = st.Elem()
		}
		if st.Kind() != reflect.Struct {
			return out // 非对象段：不校验（返回空集 = 调用方跳过）
		}
		// 段里若有嵌套结构，这里只列到一层、嵌套键会被误拒 → 整段跳过校验。
		// 现状所有段都是扁平的；真要加嵌套时，改成生成 a.b 再放开。
		for j := 0; j < st.NumField(); j++ {
			if k := st.Field(j).Type.Kind(); k == reflect.Struct || k == reflect.Map {
				return map[string]bool{}
			}
		}
		for j := 0; j < st.NumField(); j++ {
			if n := jsonName(st.Field(j).Tag.Get("json")); n != "" {
				out[n] = true
			}
		}
		return out
	}
	return out
}

func jsonName(tag string) string {
	if tag == "" || tag == "-" {
		return ""
	}
	if i := strings.IndexByte(tag, ','); i >= 0 {
		return tag[:i]
	}
	return tag
}

func Default() *Config {
	home, _ := os.UserHomeDir()
	if home == "" {
		home = "."
	}
	return &Config{
		Server:       ServerCfg{Host: "127.0.0.1", Port: 8451},
		LLM:          LLMCfg{BaseURL: "http://127.0.0.1:8080/v1", Model: "local", TimeoutSec: 300, StreamIdleSec: 120, MaxResponseBytes: 256 << 20},
		SystemPrompt: SystemPromptCfg{Dir: "prompts"},
		Data:         DataCfg{Dir: filepath.Join(home, ".okhuman")},
		Context:      ContextCfg{MaxTokens: 150000, KeepRecentChars: 60000, HardTruncChars: 150000, StreamIdleSec: 90, CharsPerToken: 1.5, AttachmentTokens: 500, KeepSummaries: 5, SummaryMaxChars: 30000, StateMaxFiles: 10, StateMaxChars: 10000, SendThinkingBack: true},
		Tools:        ToolsCfg{FgTimeoutSec: 30, ResultLimit: 10000, TimeoutSec: 600},
		Search:       SearchCfg{Roots: []string{defaultCapabilityRoot()}, MaxWords: 10, Top: 10},
		Doom:         DoomCfg{WarnAfter: 3},
		Heartbeat:    HeartbeatCfg{Enabled: false, IntervalMin: 30, Prompt: DefaultHeartbeatPrompt},
	}
}

// Load 读 default.json + user.json 深合并，环境变量覆盖。
// JSON 损坏 → 抛错（配置必须显式正确）。
func Load(root string) (*Config, error) {
	cfg := Default()
	var readFiles []string
	for _, f := range []string{"config/default.json", "config/user.json"} {
		readFiles = append(readFiles, f)
		p := filepath.Join(root, filepath.FromSlash(f))
		data, err := os.ReadFile(p)
		if err != nil {
			continue // 文件不存在则跳过
		}
		var patch map[string]interface{}
		if err := json.Unmarshal(data, &patch); err != nil {
			return nil, fmt.Errorf("配置 %s 解析失败：%w", f, err)
		}
		for _, k := range unknownFileKeys(patch) {
			fmt.Fprintf(os.Stderr, "[config] %s 写了不可配的键：%s —— 已忽略，不会生效（手改文件不过 /config 那道闸）\n", f, k)
		}
		cfg = deepMergeConfig(cfg, patch)
	}
	if fixed := migrateContext(&cfg.Context); len(fixed) > 0 {
		// 手改文件不过 /config 那道闸（那里对越界值是**拒绝**）。这里只能兜回默认，但必须
		// 说出来：不吭声地改写正是这仓一再回避的事（见上面 unknownFileKeys 那行）。
		fmt.Fprintf(os.Stderr, "[config] %s 里的 %s 取的是退化值（0/负数在该字段没有合法读法）：已按默认兜回。手改文件不过 /config 那道闸，那里是拒绝，这里只能兜\n",
			strings.Join(readFiles, " + "), strings.Join(fixed, ", "))
	}
	if cfg.Doom.WarnAfter < 2 {
		// warn_after=0 会让 agent.isSameRunLocked 切出空切片后越界（1 = 任何第二次工具调用
		// 都算"连续相同"）。/config 按 ≥2 拒绝，手改文件这条路在这里兜（小邻 2026-12-30）。
		fmt.Fprintf(os.Stderr, "[config] doom.warn_after=%d 低于 2：已按默认 %d 兜回（0 会让死循环检测越界）\n",
			cfg.Doom.WarnAfter, Default().Doom.WarnAfter)
		cfg.Doom.WarnAfter = Default().Doom.WarnAfter
	}
	// 环境变量覆盖（便于临时切换 LLM 后端 / 落盘目录）
	if v := os.Getenv("OKHUMAN_LLM_BASE_URL"); v != "" {
		cfg.LLM.BaseURL = v
	}
	if v := os.Getenv("OKHUMAN_LLM_MODEL"); v != "" {
		cfg.LLM.Model = v
	}
	if v := os.Getenv("OKHUMAN_PORT"); v != "" {
		n, err := parseInt(v)
		if err != nil {
			// 不能静默忽略：写错端口却照常起，人只会看到"实例跑到别的端口上了"
			// （2026-11-12 审查：parseInt 修严之后，旧毛病从"当成 8451"变成"整个变量被忽略"）。
			fmt.Fprintf(os.Stderr, "[config] OKHUMAN_PORT=%q 不是端口号，已忽略（保持 %d）\n", v, cfg.Server.Port)
		} else {
			cfg.Server.Port = n
		}
	}
	if v := os.Getenv("OKHUMAN_DATA_DIR"); v != "" {
		cfg.Data.Dir = v
	}
	// 跨键校验放在所有来源合并之后（含 env）。启动时**只警告不拒载**：状态层没注册也会
	// 因为一组没用的上限把整个实例锁在小窗口外面起不来（小黑 N2-A 实测这是行为回归）；
	// 人主动改这组数的地方（POST /config）才拒绝。判据同一个函数，不写两份。
	if msg := StateLayerWindowProblem(cfg.Context); msg != "" {
		fmt.Fprintf(os.Stderr, "[config] %s\n", msg)
	}
	return cfg, nil
}

// defaultCapabilityRoot 默认能力包根 = 本二进制所在目录下的 capabilities/。
// 用二进制位置而不是 cwd：cwd 由启动方式决定（systemd 单元、临时探针、测试各不相同），
// 而"默认根"必须是确定的一个。取不到 exe 路径就退回相对名——根读不到会被 Check 明确报出，
// 不静默当成"没有能力包"。
func defaultCapabilityRoot() string {
	exe, err := os.Executable()
	if err != nil || exe == "" {
		return "capabilities"
	}
	return filepath.Join(filepath.Dir(exe), "capabilities")
}

// StateLayerWindowProblem 跨键校验（小邻 A6 / 小黑 F5）：状态层两个上限的乘积折算是
// **常驻**内容，超过模型窗口就是"真注册满必然装不下"——真注册满之后每轮都会做一场
// 注定无效的压缩，请求还是超窗。两个键各自看都合法，只能在合并之后判。返回 "" = 没问题。
// 配置里没有这两个键时按 Default() 的默认值算（0×0 会静默放过一组从没被检查过的组合，
// 小黑 N2-B）。默认值只写在那一处；context 侧同名默认由 internal/context/state_defaults_test.go
// 钉着与这里一致。
func StateLayerWindowProblem(c ContextCfg) string {
	cpl := c.CharsPerToken
	if cpl <= 0 {
		return ""
	}
	files, chars := c.StateMaxFiles, c.StateMaxChars
	if files < 1 {
		files = Default().Context.StateMaxFiles
	}
	if chars < 1 {
		chars = Default().Context.StateMaxChars
	}
	est, win := float64(files)*float64(chars), float64(c.MaxTokens)*cpl
	if est <= win {
		return ""
	}
	return fmt.Sprintf("context.state_max_files=%d × state_max_chars=%d 折算 %.0f 字符，超过窗口 context.max_tokens=%d × chars_per_token=%.2f（=%.0f 字符）。状态层是常驻内容，这个组合一旦真注册满就永远装不下：请把两个上限调小。",
		files, chars, est, c.MaxTokens, cpl, win)
}

// IntervalMinOrDefault 空闲心跳阈值；未配或配成非正数时退回默认值。
// 两处消费方（/status 可观测字段、触发判定）此前各写一遍 "if <=0 取默认"，
// 默认值一改就只改一边（2026-11-12 归并）。
func (h HeartbeatCfg) IntervalMinOrDefault() int {
	if h.IntervalMin <= 0 {
		return Default().Heartbeat.IntervalMin
	}
	return h.IntervalMin
}

func parseInt(s string) (int, error) {
	// 不用 fmt.Sscanf：它会把尾部垃圾吞掉（"8451x" 当成 8451），端口这类值写错
	// 就会静默绑到别处（2026-11-12 审查）。
	return strconv.Atoi(strings.TrimSpace(s))
}

// DeepMerge 把 patch 深合并进 cfg（热更新 / 补丁落盘共用）。
// 返回新 Config（不修改原对象）；patch 非对象值直接覆盖。
func DeepMerge(cfg *Config, patch map[string]interface{}) *Config {
	return deepMergeConfig(cfg, patch)
}

// 并发：本函数的读-改-写不是原子的，**调用方负责串行化**（main.cfgSaveMu 持有）。
// SaveUserPatch 把补丁合并进 <root>/config/user.json —— 热更新唯一的落盘路径。
// 这里三条规则都是踩过坑加的（2026-11-12 从 main 挪进来：规则住在 main 里时，
// config 的测试覆盖不到，而它决定的正是"下次重启生效的是什么"）：
//  1. 读不懂就不写：user.json 是半截 JSON（外部编辑中断/掉电写一半）时拒绝保存。
//     旧写法静默按空基线合并写回，会把主人的端口/模型/上下文上限一次清空 ——
//     8451 那次"端口被偷"就是这个形态。
//  2. 剥冗余叶子的基线 = Default() + config/default.json，不是裸 Default()（2026-09-15 修）：
//     default.json 覆盖过的键，user 里"等于出厂默认"的值正是把它掰回来的覆盖，删掉即
//     静默改变生效配置（实例身份被偷成别的端口 → 重启撞端口崩死）。
//  3. 原子写，错误如实返回（调用方必须处理，不能只说"已保存"）。
//
// 键名到这里必须已是现行的（旧 *_ms 别名已取消：它们是未知键，POST /config 直接 400）。
func SaveUserPatch(root string, patch map[string]interface{}) error {
	file := filepath.Join(root, "config", "user.json")
	var cur map[string]interface{}
	raw, err := os.ReadFile(file)
	if err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("config/user.json 读不了，拒绝保存（以免覆盖原配置）：%w", err)
		}
		// 文件不存在 = 首次保存，空基线是对的
	} else {
		var d interface{}
		if uerr := json.Unmarshal(raw, &d); uerr != nil {
			return fmt.Errorf("config/user.json 解析失败（%w），拒绝在看不懂的配置上合并写入：%s", uerr, file)
		}
		m, ok := d.(map[string]interface{})
		if !ok {
			return fmt.Errorf("config/user.json 顶层不是对象，拒绝写入：%s", file)
		}
		cur = m
	}
	next := map[string]interface{}{}
	mergeMap(next, cur)
	mergeMap(next, patch)

	var base map[string]interface{}
	if b, err := json.Marshal(Default()); err == nil {
		var m map[string]interface{}
		if json.Unmarshal(b, &m) == nil {
			base = m
		}
	}
	if s, err := os.ReadFile(filepath.Join(root, "config", "default.json")); err == nil {
		var ds map[string]interface{}
		if json.Unmarshal(s, &ds) == nil {
			mergeMap(base, ds)
		}
	}
	for secName, sec := range next {
		secM, ok := sec.(map[string]interface{})
		if !ok {
			continue
		}
		bsec, _ := base[secName].(map[string]interface{})
		for k, v := range secM {
			if bv, exists := bsec[k]; exists && jsonEqualRaw(v, bv) {
				delete(secM, k)
			}
		}
		if len(secM) == 0 {
			delete(next, secName)
		}
	}
	return persist.WriteJSONPath(file, next)
}

// jsonEqualRaw 两值 JSON 相等（同类型同值）。只用于上面"这个键的生效值和基线一样吗"，
// 两个入参都来自 JSON 解码后的 map，所以按序列化结果比是等价的。
func jsonEqualRaw(a, b interface{}) bool {
	ab, err1 := json.Marshal(a)
	bb, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && string(ab) == string(bb)
}

// ---------- map 层深合并（与 TS deepMerge 同语义） ----------

func mergeMap(dst, patch map[string]interface{}) {
	for k, v := range patch {
		if pm, ok := v.(map[string]interface{}); ok {
			if dm, ok := dst[k].(map[string]interface{}); ok {
				mergeMap(dm, pm)
				continue
			}
		}
		dst[k] = v
	}
}

func cfgToMap(cfg *Config) map[string]interface{} {
	data, _ := json.Marshal(cfg)
	var m map[string]interface{}
	_ = json.Unmarshal(data, &m)
	return m
}

// applyMap 把合并后的 map 落回结构体。返回错误：一吞就是"别的都生效、类型不对的那一项
// 静默留出厂默认"（2026-12-21 二轮 B1）。
func applyMap(cfg *Config, m map[string]interface{}) error {
	data, _ := json.Marshal(m)
	return json.Unmarshal(data, cfg)
}

func deepMergeConfig(base *Config, patch map[string]interface{}) *Config {
	merged := cfgToMap(base)
	mergeMap(merged, patch)
	out := Default()
	// 类型不对的键：Go 跳过那一项继续解其余的。留一行警告，与单位迁移、跨键校验
	// 同一个通道，不新增机制（启动侧只警告不拒载，见 Load 里的说明）。
	if err := applyMap(out, merged); err != nil {
		fmt.Fprintf(os.Stderr, "[config] 有一处取值类型不对，那一项按默认值处理，其余照常生效：%v\n", err)
	}
	return out
}

// unknownFileKeys 配置文件里写了不可配的键（段与键都按 KnownKeys 判）。POST /config 有 400 那道闸，
// 手改 config/*.json 没有：写错字、或留着早已删掉的旧键（*_ms、旧条数键、compress_thinking），
// 都会静默什么都不发生 —— 所以 Load 把它们点名出来（2026-12-24 五方 小邻）。
func unknownFileKeys(patch map[string]interface{}) []string {
	var out []string
	for section, secVal := range patch {
		kk := KnownKeys(section)
		if len(kk) == 0 {
			continue // 未知段与非对象段：由 deepMerge 与 /config 处理
		}
		sec, ok := secVal.(map[string]interface{})
		if !ok {
			continue
		}
		for k := range sec {
			if !kk[k] {
				out = append(out, section+"."+k)
			}
		}
	}
	sort.Strings(out)
	return out
}

// migrateContext 只兜**退化值**：0/负数在该字段没有合法读法时回填默认（0 是合法值的字段
// 除外，如 attachment_tokens）。判据与 /config 的 numChecks 是同一条，只是那里拒绝、这里
// 兜回默认并记一行——两条路不能各定一套标准（簇 A：小影 的 hard_trunc_chars=0 + 小邻 的 F9）。
// 合理但偏小的值（如 state_max_chars=500）不改写：那是手改文件的人明确的意图。
// 返回被兜掉的键名，说出去由调用方负责。
func migrateContext(ctx *ContextCfg) (fixed []string) {
	note := func(name string) { fixed = append(fixed, name) }
	if ctx.MaxTokens <= 0 {
		ctx.MaxTokens = Default().Context.MaxTokens
		note("max_tokens")
	}
	if ctx.CharsPerToken <= 0 {
		ctx.CharsPerToken = Default().Context.CharsPerToken
		note("chars_per_token")
	}
	// 附件 token 成本：负数按 0（不计）处理；0 是合法值，不回填默认。
	if ctx.AttachmentTokens < 0 {
		ctx.AttachmentTokens = 0
		note("attachment_tokens")
	}
	// 状态层两个上限：缺键或写非正数都回填 Default() 的值。这两个是**报错**口径，
	// 0 会变成"谁都进不来"、负数同理，静默失效比报错更糟。默认值的唯一来源就是
	// Default()——config/default.json 里不再重复这两个键。
	if ctx.StateMaxFiles < 1 {
		ctx.StateMaxFiles = Default().Context.StateMaxFiles
		note("state_max_files")
	}
	if ctx.StateMaxChars < 1 {
		ctx.StateMaxChars = Default().Context.StateMaxChars
		note("state_max_chars")
	}
	// 保留窗与硬截断：0/负数没有合法读法（一个是"一个字符都不留"、一个是"截到 0 字符"），
	// numChecks 也按 >0 拒绝。这两个此前两边都没兜（小影：手改一个 0 会把会话裁到只剩最后
	// 一条——硬截断是唯一没有总结替代的裁剪路径）。
	if ctx.KeepRecentChars < 1 {
		ctx.KeepRecentChars = Default().Context.KeepRecentChars
		note("keep_recent_chars")
	}
	if ctx.HardTruncChars < 1 {
		ctx.HardTruncChars = Default().Context.HardTruncChars
		note("hard_trunc_chars")
	}
	return fixed
}

package llm

// OpenAI 兼容 LLM 客户端（llama.cpp /v1/chat/completions）。
// 采样参数（temperature / max_tokens / enable_thinking）一律不发——由
// llama-server 启动参数预设，请求级下发会改模板渲染破 KV 缓存（A/B 实测坐实）。

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"okhuman/internal/types"
)

// ClientConfig 客户端构造参数
type ClientConfig struct {
	BaseURL   string
	Model     string
	APIKey    string
	TimeoutMS int // 流式空闲超时的**下限**：实际空闲超时 = max(本值, 10 分钟)（见 idleFallback）。
	// 它不再是"整体请求超时"——非流式 Complete 已于 2026-11-12 删除（types.go:10）。
	// StreamIdleMS 主循环流式空闲超时（2026-10-18 A5，来自 llm.stream_idle_sec）：
	// CompleteStream 传 idleMs=0 时用这个值；**未配置或 ≤0 时仍回落到 max(llm.timeout_sec, 10 分钟)**
	// （见 idleFallback）。default.json 不含 stream_idle_sec，所以回落就是默认生效路径。
	StreamIdleMS int
	// MaxResponseBytes 单次响应总量上限（字节，0 → DefaultMaxResponseBytes）
	MaxResponseBytes int64
}

// OpenAiClient 流式/非流式双方法
type OpenAiClient struct {
	cfg  ClientConfig
	http *http.Client
	logf func(string) // 可观测事件（畸形帧等）落日志；未注入则只计数不打印
}

// SetLogger 注入日志通道（畸形帧等协议层异常需要留痕，否则"回复少了一截"无从查起）。
func (c *OpenAiClient) SetLogger(fn func(string)) { c.logf = fn }

func NewOpenAiClient(cfg ClientConfig) *OpenAiClient {
	// 尾斜杠会拼出 //chat/completions（多数后端容忍，严格代理 404）：在入口剪一次，
	// 不每次请求补（2026-12-21 二轮 B2）。
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &OpenAiClient{cfg: cfg, http: &http.Client{}}
}

// ---------- 响应体量闸（2026-10-18 健壮性修 A） ----------
//
// 闸放在 reader 层：正文/思考/工具参数/SSE 单行的所有累加都源自读到的字节，
// 一处计数即覆盖全部累加点，不必逐个检查。

// DefaultMaxResponseBytes 未配置时的响应总量上限（256MB，与 HTTP 请求体同档）
const DefaultMaxResponseBytes int64 = 256 << 20

// maxToolCallSlots 单次响应 tool_calls 槽位上限：总量闸管的是字节，海量小帧
// 仍能把按 index 建的槽位表撑大（index 由上游给），故单独设条目闸。
const maxToolCallSlots = 4096

// ResponseTooLargeError LLM 响应超过上限 → 本轮终止。独立错误类型：不会被
// 压缩路径"只重试 IdleTimeoutError"的逻辑误判成可重试。
type ResponseTooLargeError struct {
	LimitBytes int64
	GotBytes   int64
	What       string // "body" | "tool_call_slots"
}

func (e *ResponseTooLargeError) Error() string {
	if e.What == "tool_call_slots" {
		return fmt.Sprintf("LLM 响应 tool_calls 槽位超过上限 %d（已见 %d）→ 本轮终止", e.LimitBytes, e.GotBytes)
	}
	return fmt.Sprintf("LLM 响应体量超过上限 %d 字节（已读 %d）→ 本轮终止", e.LimitBytes, e.GotBytes)
}

// cappedReader 计数并在超过上限时报错
type cappedReader struct {
	r   io.Reader
	max int64
	n   int64
}

func (r *cappedReader) over() bool { return r.n > r.max }

func (r *cappedReader) overErr() error {
	return &ResponseTooLargeError{LimitBytes: r.max, GotBytes: r.n, What: "body"}
}

func (r *cappedReader) Read(p []byte) (int, error) {
	if r.over() {
		return 0, r.overErr()
	}
	n, err := r.r.Read(p)
	r.n += int64(n)
	if r.over() {
		return n, r.overErr()
	}
	return n, err
}

func (c *OpenAiClient) maxRespBytes() int64 {
	if c.cfg.MaxResponseBytes > 0 {
		return c.cfg.MaxResponseBytes
	}
	return DefaultMaxResponseBytes
}

// ---------- 错误类型 ----------
//
// 2026-10-18：agent 侧的"LLM 4xx 三级回退阶梯"已整体删除（按状态码猜附件问题
// 是按 llama.cpp 行为写死的，换后端就不成立）。现在 LLM 报错原样上抛、本轮终止，
// 附件处置由人显式做（POST /strip-injects 永久回写侧车）。Status 字段保留——
// 排障要看状态码，但已没有任何按状态码分支的控制流。

// MalformedStreamError 流式响应里畸形帧过多（2026-10-18 复查修 2）：少量畸形帧
// （代理截断、半行、非标准实现）记日志 + 计数后继续；多到这个量级说明上游在持续
// 吐我们读不懂的东西，继续跑只会得到一条"少了不知道多少"的回复 → 明确报错。
type MalformedStreamError struct {
	Count int
	Bytes int
}

func (e *MalformedStreamError) Error() string {
	return fmt.Sprintf("流式响应畸形帧过多（%d 帧 / %d 字节解析失败）", e.Count, e.Bytes)
}

const (
	maxMalformedFrames = 200 // 超过即判定上游异常，终止本轮
	malformedLogLimit  = 5   // 明细日志最多打几条，防刷屏
)

func snippetForLog(s string) string {
	if len(s) > 120 {
		return s[:120] + "…"
	}
	return s
}

// HTTPError LLM 返回非 2xx。Error() 串格式 "LLM <status>: <body前500>"
// （与 TS 版一致，日志口径不变）
type HTTPError struct {
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	b := e.Body
	if len(b) > 500 {
		b = b[:500]
	}
	return fmt.Sprintf("LLM %d: %s", e.Status, b)
}

// IdleTimeoutError 流式空闲超时（无 wire 字节超过 idleMs，含 ": ping" 注释帧）。
// 压缩路径据此重试（最多 5 次），5 次仍无响应 → 硬截断兜底。
type IdleTimeoutError struct {
	IdleMS int
	Cause  error
}

func (e *IdleTimeoutError) Error() string {
	return fmt.Sprintf("LLM 流式空闲超时（%dms 无 wire 字节）：%v", e.IdleMS, e.Cause)
}

// NotStreamError HTTP 200，但响应不是一条我们能读的流（2026-12-30 六项之 3）。
// 触发的形状：网关/代理把上游的 HTML 错误页或普通 JSON 挂在 200 上、空 body、只有注释帧。
// 旧行为：一帧都不认识也不报错，照常返回一个空 Response → agent 把它当"无工具的正常
// 回复"收笔，会话里留下一条空 assistant，人只看到"它没说话"，日志里什么都没有。
type NotStreamError struct {
	ContentType string
	Bytes       int    // 读到/预览到的字节数
	Snippet     string // 响应体前一小段（代理的错误页通常就在这儿）
}

func (e *NotStreamError) Error() string {
	return fmt.Sprintf("LLM 返回 200，但不是可读的流式响应（content-type=%q，读到 %d 字节：%s）→ 本轮终止",
		e.ContentType, e.Bytes, e.Snippet)
}

// ---------- 请求体组装 ----------

// wireToolParams / wireToolFunction 工具声明在 wire 上的形状（2026-12-30 六项之 5）：
// 与 types.ToolSpec 字段同名同序，只改一件事——required 为空时整键省略，而不是
// "required": null（OpenAI schema 里这个键的值必须是数组；null 是把内部零值直接序列化
// 出去的形状，system_notice 每条声明都带着它）。
// types.ToolSpec 的 tag 不动：它是 llm / context / persist / 测试共用的类型，改 tag 会
// 连带改到别的序列化点。规范化只在发请求这一处做。字段顺序照原样 = 除删掉的
// "required":null 那一段外，工具声明逐字节不变（那一段本来就不该占着上游的前缀）。
type wireToolParams struct {
	Type       string                 `json:"type"`
	Properties map[string]interface{} `json:"properties"`
	Required   []string               `json:"required,omitempty"`
}

type wireToolFunction struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	Parameters  wireToolParams `json:"parameters"`
}

func wrapTools(tools []types.ToolSpec) []map[string]interface{} {
	out := make([]map[string]interface{}, 0, len(tools))
	for _, t := range tools {
		out = append(out, map[string]interface{}{"type": "function", "function": wireToolFunction{
			Name:        t.Name,
			Description: t.Description,
			Parameters:  wireToolParams{Type: t.Parameters.Type, Properties: t.Parameters.Properties, Required: t.Parameters.Required},
		}})
	}
	return out
}

// buildBody 组装请求体；压缩轮与主循环同用 tool_choice="auto"，复用前缀。
func (c *OpenAiClient) buildBody(messages []types.Message, tools []types.ToolSpec, stream bool) ([]byte, error) {
	body := map[string]interface{}{
		"model":    c.cfg.Model,
		"messages": messages,
		"stream":   stream,
	}
	if stream {
		body["stream_options"] = map[string]interface{}{"include_usage": true}
	}
	if len(tools) > 0 {
		body["tools"] = wrapTools(tools)
		body["tool_choice"] = "auto"
	}
	return json.Marshal(body)
}

func (c *OpenAiClient) newReq(ctx context.Context, data []byte) (*http.Request, error) {
	req, err := http.NewRequestWithContext(ctx, "POST", c.cfg.BaseURL+"/chat/completions", bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	req.Header.Set("content-type", "application/json")
	if c.cfg.APIKey != "" {
		req.Header.Set("authorization", "Bearer "+c.cfg.APIKey)
	}
	return req, nil
}

func newCallID() string {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 熵源失败不能静默：全零 id 会让同一轮的多个 tool_call 互撞（应答错配）
		return fmt.Sprintf("call_fb%x", time.Now().UnixNano())
	}
	return "call_" + hex.EncodeToString(b[:])
}

type wireFunction struct {
	Name      *string `json:"name"`
	Arguments *string `json:"arguments"`
}

type usageDetails struct {
	CachedTokens int `json:"cached_tokens"`
}

// ---------- 流式（主循环用） ----------

// sseFrame llama.cpp SSE 帧（choices 为空 + usage = 尾块）
// wireUsage / wireTimings：非流式响应与 SSE 尾块里这两段 JSON 是同一个形状，
// 此前各自匿名声明一遍，折成 types.Usage 的代码也各写一遍（缓存命中数的优先级
// 一改就只改一边，2026-11-12 归并）。
type wireUsage struct {
	PromptTokens        int           `json:"prompt_tokens"`
	CompletionTokens    int           `json:"completion_tokens"`
	PromptTokensDetails *usageDetails `json:"prompt_tokens_details"`
}

type wireTimings struct {
	CacheN int `json:"cache_n"`
}

// usageOf 把 wire 上的 usage 折成 types.Usage。缓存命中优先取
// usage.prompt_tokens_details.cached_tokens（OpenAI 形状），没有才退 llama.cpp 的
// timings.cache_n —— 两条服务给的不是同一个字段，这个优先级是有意的，别改。
func usageOf(u *wireUsage, t *wireTimings) types.Usage {
	cached := 0
	if u != nil && u.PromptTokensDetails != nil {
		cached = u.PromptTokensDetails.CachedTokens
	} else if t != nil {
		cached = t.CacheN
	}
	return types.Usage{
		PromptTokens:     u.PromptTokens,
		CompletionTokens: u.CompletionTokens,
		CachedTokens:     cached,
	}
}

type sseFrame struct {
	Usage   *wireUsage   `json:"usage"`
	Timings *wireTimings `json:"timings"`
	Choices []struct {
		FinishReason *string `json:"finish_reason"`
		Delta        struct {
			ReasoningContent *string             `json:"reasoning_content"`
			Content          *string             `json:"content"`
			ToolCalls        []wireToolCallDelta `json:"tool_calls"`
		} `json:"delta"`
	} `json:"choices"`
}

type wireToolCallDelta struct {
	Index    *int          `json:"index"`
	ID       *string       `json:"id"`
	Function *wireFunction `json:"function"`
}

type tcBuilder struct {
	ID   string
	Name string
	Args string
}

// ---------- 空闲看门狗（2026-12-30 六项之 4） ----------

// idleWatchdog 「无 wire 字节超过 idleTimeout」的判定。
//
// 旧实现只有一个"是否超时"标志，每收到数据就 Stop 掉旧定时器再建一个新的。Stop 返回 false
// 意味着回调已经在跑——它照样会写标志并 cancel，于是"刚收到数据的请求"被判成空闲超时
// （真机上是间歇性的 IdleTimeoutError，压缩路径还会为它白重试一轮）。
// 换代之后只有"当前这一代"的到期才算数：arm 递增代号，回调里代号不匹配就作废；
// 匹配则把这一代消耗掉（CAS），见 expire。
type idleWatchdog struct {
	timeout time.Duration
	gen     atomic.Uint64
	fired   atomic.Bool
	timer   *time.Timer
}

// arm 重新计时，返回这一代的代号。fire 只在这一代到期、且期间没有新的 arm 时被调一次。
func (w *idleWatchdog) arm(fire func()) uint64 {
	gen := w.gen.Add(1)
	if w.timer != nil {
		w.timer.Stop()
	}
	w.timer = time.AfterFunc(w.timeout, func() { w.expire(gen, fire) })
	return gen
}

// expire 定时器到期时的判定，拆出来是因为真机上"到期"与"数据到达"就在这一瞬竞争，
// 而那个窗口在集成测试里按 ms 都撞不上（旧实现没有这一层判定，撞上了就误报）。
//
// 判定用 CAS 不用 Load 比对：匹配即**消耗**这一代，同一个代号第二次到期也不算数（两条
// 回调同时在跑时只有一条能定性）。代号只往前（arm 的 Add(1) 与这里的 +1 都只增），
// 所以不存在"绕回同一个值"的误配。热路径（每读一行 SSE 一次 arm）不为此加锁。
//
// CAS 之后到达的数据不救：那一代已经超时。CAS 成功到 fire() 之间不再给"其实有数据到了"
// 留窗口——真走到那一步，定时器是空闲窗口真的走完才响的，cancel 是正确行为不是误伤
// （残余窗口是 小影 2026-12-30 交叉复核第 3 条指出的；这里选边界，不选锁）。
func (w *idleWatchdog) expire(gen uint64, fire func()) bool {
	if !w.gen.CompareAndSwap(gen, gen+1) {
		return false // 期间已 arm 过（或这一代已被消耗）= 这一代的到期作废
	}
	w.fired.Store(true)
	fire()
	return true
}

func (w *idleWatchdog) stop() {
	if w.timer != nil {
		w.timer.Stop()
	}
}

// idleFallback idleMs=0（主循环）时的空闲超时口径：
// 优先 llm.stream_idle_sec（配置，WebUI 可改）；未配/非正 → 旧行为 max(timeout_ms, 10min)。
func (c *OpenAiClient) idleFallback() time.Duration {
	if c.cfg.StreamIdleMS > 0 {
		return time.Duration(c.cfg.StreamIdleMS) * time.Millisecond
	}
	return time.Duration(math.Max(float64(c.cfg.TimeoutMS), 600000)) * time.Millisecond
}

func (c *OpenAiClient) CompleteStream(ctx context.Context, messages []types.Message, tools []types.ToolSpec, onDelta func(types.Delta), idleMs int) (*types.Response, error) {
	return c.stream(ctx, messages, tools, onDelta, idleMs)
}

func (c *OpenAiClient) stream(ctx context.Context, messages []types.Message, tools []types.ToolSpec, onDelta func(types.Delta), idleMs int) (*types.Response, error) {
	// 测试里发现的真隐患：processFrame 无条件调 onDelta，调用方传 nil 就 panic
	//（生产里 agent 总传闭包所以没炸过）。归一化一次，下游不必处处防。
	if onDelta == nil {
		onDelta = func(types.Delta) {}
	}
	data, err := c.buildBody(messages, tools, true)
	if err != nil {
		return nil, err
	}
	// 空闲超时：每 wire 块重置。缺省 idleMs=0 → 取客户端配置的 stream_idle_sec
	//（主循环口径，2026-10-18 A5；未配则回落 max(timeout_ms, 10 分钟)）；
	// 压缩路径显式传 context.stream_idle_sec。
	idleTimeout := time.Duration(idleMs) * time.Millisecond
	if idleMs == 0 {
		idleTimeout = c.idleFallback()
	}
	// /stop（父 ctx）与空闲超时（看门狗）两路独立 cancel 源
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	idle := &idleWatchdog{timeout: idleTimeout}
	idle.arm(cancel)
	defer idle.stop()

	req, err := c.newReq(reqCtx, data)
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if idle.fired.Load() {
			return nil, &IdleTimeoutError{IdleMS: int(idleTimeout / time.Millisecond), Cause: err}
		}
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 10000))
		return nil, &HTTPError{Status: resp.StatusCode, Body: string(b)}
	}
	// 200 但 content-type 不是 event-stream = 网关把上游的错误页/普通 JSON 原样递过来了。
	// 先在这儿拦一道：只靠下面的零帧判定，错误里就看不出是代理在骗人（content-type 缺省
	// 时不在这儿拦，落到零帧判定——真有服务器不写这个头）。
	if ct := resp.Header.Get("content-type"); ct != "" && !strings.Contains(ct, "text/event-stream") {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 2000))
		return nil, &NotStreamError{ContentType: ct, Bytes: len(b), Snippet: snippetForLog(strings.TrimSpace(string(b)))}
	}

	content := ""
	reasoning := ""
	dataFrames := 0 // 认下来的帧数（含 [DONE]）：一条都没有 = 200 后面不是我们能读的流
	badFrames, badBytes := 0, 0
	finishReason := new(string)
	usage := types.Usage{}
	tcAcc := map[int]*tcBuilder{}
	var tcOrder []int

	cr := &cappedReader{r: resp.Body, max: c.maxRespBytes()}
	br := bufio.NewReaderSize(cr, 1<<16)
	for {
		line, rerr := br.ReadString('\n')
		if n := len(line); n > 0 {
			idle.arm(cancel) // 有数据 = 活动，重置空闲计时（长生成不被绝对超时杀）
			if strings.HasPrefix(line, "data:") {
				payload := strings.TrimSpace(line[5:])
				if payload == "[DONE]" {
					dataFrames++ // 流结束标志：认得它，这条 200 就确实是流式协议
				} else if payload != "" {
					var f sseFrame
					if json.Unmarshal([]byte(payload), &f) == nil {
						dataFrames++ // 解析成功的 data 帧同样计数：上游不发 [DONE] 的合法流（SSE 不要求
						// 终止符）不能落进零帧判定——否则帧全解析、delta 已推，整条响应却判成协议错
						c.processFrame(&f, &content, &reasoning, finishReason, &usage, tcAcc, &tcOrder, onDelta)
						if len(tcAcc) > maxToolCallSlots {
							return nil, &ResponseTooLargeError{LimitBytes: maxToolCallSlots,
								GotBytes: int64(len(tcAcc)), What: "tool_call_slots"}
						}
					} else {
						// 畸形帧：旧实现是 if err == nil { 处理 }，失败侧什么都没有 →
						// 那一帧内容静默蒸发，回复短了一截却查不到原因。
						badFrames++
						badBytes += len(payload)
						if c.logf != nil && badFrames <= malformedLogLimit {
							c.logf(fmt.Sprintf("[llm] 畸形帧 #%d（%d 字节，解析失败）：%s", badFrames, len(payload), snippetForLog(payload)))
						}
						if badFrames >= maxMalformedFrames {
							if c.logf != nil {
								c.logf(fmt.Sprintf("[llm] 畸形帧已达 %d 帧 → 终止本轮（上游在持续吐读不懂的内容）", badFrames))
							}
							return nil, &MalformedStreamError{Count: badFrames, Bytes: badBytes}
						}
					}
				}
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if idle.fired.Load() {
				return nil, &IdleTimeoutError{IdleMS: int(idleTimeout / time.Millisecond), Cause: rerr}
			}
			return nil, rerr
		}
	}

	// 200 后面一帧都没认下来 → 这不是我们能读的响应，不能当空回复收笔（六项之 3）。
	// data: 行有形状但全解析不出来 = 上游在吐我们读不懂的内容，走 MalformedStreamError
	// （与"畸形帧过多"是同一句话）；连 data: 行都没有 = NotStreamError。
	if dataFrames == 0 {
		if badFrames > 0 {
			return nil, &MalformedStreamError{Count: badFrames, Bytes: badBytes}
		}
		return nil, &NotStreamError{ContentType: resp.Header.Get("content-type"), Bytes: int(cr.n)}
	}

	toolCalls := make([]types.ToolCall, 0, len(tcOrder))
	for _, i := range tcOrder {
		t := tcAcc[i]
		if t.Name == "" {
			continue
		}
		id := t.ID
		if id == "" {
			id = newCallID()
		}
		args := t.Args
		if args == "" {
			args = "{}"
		}
		toolCalls = append(toolCalls, types.ToolCall{ID: id, Type: "function",
			Function: types.Function{Name: t.Name, Arguments: args}})
	}
	respOut := &types.Response{
		Content:      content,
		ToolCalls:    toolCalls,
		FinishReason: finishReason,
		Usage:        usage,
		BadFrames:    badFrames, // 少量畸形帧时照常返回，但把"丢了几帧"带出来
	}
	if reasoning != "" {
		respOut.ReasoningContent = &reasoning
	}
	if c.logf != nil {
		// 明细只列前 malformedLogLimit 条，这里补一条总数：超上限后不然无从知道一共丢了多少。
		if badFrames > malformedLogLimit {
			c.logf(fmt.Sprintf("[llm] 本次流式响应畸形帧共 %d 条（明细只列前 %d 条）：内容可能有缺", badFrames, malformedLogLimit))
		}
		// 不写"回复"：同一条 stream 也服务压缩与摘要（见 context/compress.go），那时被截的是
		// 摘要草稿——只陈述事实，不猜是哪次调用。不记的话它看起来就像"模型突然收笔"。
		if finishReason != nil && *finishReason == "length" {
			c.logf("[llm] 本次流式响应被 max_tokens 截断（finish_reason=length）：这条输出没说完")
		}
	}
	return respOut, nil
}

func (c *OpenAiClient) processFrame(f *sseFrame, content, reasoning *string, finishReason *string, usage *types.Usage,
	tcAcc map[int]*tcBuilder, tcOrder *[]int, onDelta func(types.Delta)) {
	// usage 块（llama.cpp 放尾块，choices 为空）
	if f.Usage != nil {
		*usage = usageOf(f.Usage, f.Timings)
	}
	if len(f.Choices) == 0 {
		return
	}
	ch := f.Choices[0]
	if ch.FinishReason != nil {
		*finishReason = *ch.FinishReason
	}
	if d := ch.Delta.ReasoningContent; d != nil && *d != "" {
		*reasoning += *d
		onDelta(types.Delta{Thinking: *d})
	}
	if d := ch.Delta.Content; d != nil && *d != "" {
		*content += *d
		onDelta(types.Delta{Text: *d})
	}
	for _, tc := range ch.Delta.ToolCalls {
		i := 0
		if tc.Index != nil {
			i = *tc.Index
		}
		b := tcAcc[i]
		if b == nil {
			b = &tcBuilder{}
			tcAcc[i] = b
			*tcOrder = append(*tcOrder, i)
		}
		if tc.ID != nil && *tc.ID != "" {
			b.ID = *tc.ID
		}
		if tc.Function != nil {
			if tc.Function.Name != nil {
				b.Name += *tc.Function.Name
			}
			if tc.Function.Arguments != nil {
				b.Args += *tc.Function.Arguments
			}
		}
	}
}

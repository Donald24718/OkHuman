// okhuman-qq-bridge：OkHuman 的 QQ 官方渠道桥（独立进程）——旧 TS 版 bridge.ts + qq.ts 的 1:1 Go 移植。
//
// 链路（常驻转发管道）：
//
//	上行：QQ 消息 → POST {实例}/enqueue { message }（入队即返，不等回合结束）
//	下行：桥常驻订阅 GET {实例}/events（SSE 广播）→ 按事件边界整段拆气泡发：
//	      thinking 整段 ≤2950 字（[思考] 前缀）/ text 整段 ≤3000 字 / tool_call [工具] /
//	      tool_result [结果] / finish flushAll+reply 兜底 / error [出错]
//	      轮内 60s 静默 → 15s 轮询 /history 补发回尾 → 10min 放弃
//
// 运行：./okhuman-qq-bridge（输出重定向落日志）。配置：config.json（client_secret 不入日志）。
// Token 盘缓存：<data_dir>/channels/qq/tokens/<botId>.json（原子写）。
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/gorilla/websocket"
)

// ---------- 常量（与 TS 版一致） ----------

const (
	tokenURL            = "https://bots.qq.com/app/getAppAccessToken"
	wsURL               = "wss://api.sgroup.qq.com/websocket?v=1"
	tokenRefreshAheadMs = 5 * 60 * 1000
	reauthAfter         = 3
	thinkBubbleChars    = 2950 // thinking 留 [思考] 前缀余量
	textBubbleChars     = 3000
	minSendGapMs        = 1000 // c2c 连发限流
	stuckSilenceMs      = 60_000
	stuckPollMs         = 15_000
	stuckMaxMs          = 10 * 60_000
	sseReadWatchdog     = 25 * time.Second // 服务端 5s 心跳，25s 无数据 = 静默断线
	eventsReconnect     = 2 * time.Second
)

// 官方渠道新版位编号：频道消息 + 交互 + DM(1<<12) + 群/C2C(1<<25)
var intents = (1 << 30) | (1 << 26) | (1 << 12) | (1 << 25)

// c2cMsgSeq：c2c markdown 消息的全局递增序号（TS 版同为模块级共享）
var c2cMu sync.Mutex
var c2cMsgSeq int
var c2cSeqFile string // 持久化文件：QQ 要求 msg_seq 单调递增，重启归 1 可能被拒

func nextC2CSeq() int {
	c2cMu.Lock()
	c2cMsgSeq++
	if c2cSeqFile != "" {
		tmp := c2cSeqFile + ".tmp"
		if err := os.WriteFile(tmp, []byte(strconv.Itoa(c2cMsgSeq)), 0644); err == nil {
			_ = os.Rename(tmp, c2cSeqFile)
		}
	}
	c2cMu.Unlock()
	return c2cMsgSeq
}

func c2cSeqSnapshot() int {
	c2cMu.Lock()
	defer c2cMu.Unlock()
	return c2cMsgSeq
}

// ---------- 小工具 ----------

func mask(s string) string {
	if utf16len(s) <= 4 {
		return "****"
	}
	return jsslice(s, 4) + "****"
}

// utf16len：JS 的 string.length 按 UTF-16 码元计（BMP 字符 1，astral 2）
func utf16len(s string) int {
	n := 0
	for _, r := range s {
		if r > 0xFFFF {
			n += 2
		} else {
			n++
		}
	}
	return n
}

// jsslice：按 UTF-16 码元取前 n 个（等价 JS 的 s.slice(0, n)，不切半码元）
func jsslice(s string, n int) string {
	if n <= 0 {
		return ""
	}
	count := 0
	var b strings.Builder
	for _, r := range s {
		u := 1
		if r > 0xFFFF {
			u = 2
		}
		if count+u > n {
			break
		}
		b.WriteRune(r)
		count += u
	}
	return b.String()
}

// 滑动窗口限流（1 分钟窗口）
type WindowLimiter struct {
	mu    sync.Mutex
	limit int
	hits  []int64
}

func (w *WindowLimiter) allow(now int64) bool {
	// 每条消息一个 goroutine 并发调用 → 必须持锁（否则 hits 并发 append = 数据竞争）
	w.mu.Lock()
	defer w.mu.Unlock()
	cutoff := now - 60_000
	for len(w.hits) > 0 && w.hits[0] <= cutoff {
		w.hits = w.hits[1:]
	}
	if w.limit > 0 && len(w.hits) >= w.limit {
		return false
	}
	w.hits = append(w.hits, now)
	return true
}

// ---------- 长文本分块（TS splitText 移植：换行边界切分；跨块围栏补开/闭；表格原子化） ----------

var qqMdFenceRe = regexp.MustCompile("^(`{3,}|~{3,})")
var qqMdTableSepRe = regexp.MustCompile(`^\s*\|?\s*:?-{3,}:?(\s*\|\s*:?-{3,}:?)*\s*\|?\s*$`)

func isMdTableSeparator(line string) bool {
	return qqMdTableSepRe.MatchString(line) && strings.Contains(line, "-")
}

func collectMdTableLines(lines []string, start int) ([]string, int) {
	tableLines := []string{lines[start], lines[start+1]}
	cursor := start + 2
	for cursor < len(lines) && strings.Contains(lines[cursor], "|") {
		if qqMdFenceRe.MatchString(strings.TrimSpace(lines[cursor])) {
			break
		}
		tableLines = append(tableLines, lines[cursor])
		cursor++
	}
	return tableLines, cursor
}

func splitMdTableBlock(tableLines []string, maxLen int) []string {
	if len(tableLines) < 2 {
		return []string{strings.Join(tableLines, "\n")}
	}
	header, separator := tableLines[0], tableLines[1]
	dataRows := tableLines[2:]
	if len(dataRows) == 0 {
		return []string{strings.Join(tableLines, "\n")}
	}
	preamble := header + "\n" + separator
	var chunks []string
	var currentRows []string
	currentLen := utf16len(preamble) + 1
	for _, row := range dataRows {
		rowLen := utf16len(row) + 1
		if len(currentRows) > 0 && currentLen+rowLen > maxLen {
			chunks = append(chunks, preamble+"\n"+strings.Join(currentRows, "\n"))
			currentRows = nil
			currentLen = utf16len(preamble) + 1
		}
		currentRows = append(currentRows, row)
		currentLen += rowLen
	}
	if len(currentRows) > 0 {
		chunks = append(chunks, preamble+"\n"+strings.Join(currentRows, "\n"))
	}
	return chunks
}

func splitText(text string, maxLen int) []string {
	if text == "" {
		return nil
	}
	if utf16len(text) <= maxLen {
		return []string{text}
	}
	var chunks []string
	var current []string
	length := 0
	fenceOpen := ""
	flush := func() {
		body := strings.TrimRight(strings.Join(current, ""), "\n")
		if fenceOpen != "" {
			body += "\n```"
		}
		chunks = append(chunks, body)
		current = nil
		length = 0
	}
	flushFor := func(incomingLen int) {
		if len(current) == 0 || length+incomingLen <= maxLen {
			return
		}
		savedFence := fenceOpen
		flush()
		if savedFence != "" {
			reopener := savedFence + "\n"
			current = append(current, reopener)
			length = utf16len(reopener)
		}
	}
	emitLine := func(line string) {
		lineWithNl := line + "\n"
		flushFor(utf16len(lineWithNl))
		if utf16len(lineWithNl) > maxLen {
			// 行本身超限 → 按 UTF-16 长度强制切（按 rune 数切对全增补字符行会产出 2 倍长度被拒收）
			var cur strings.Builder
			for _, r := range line {
				if cur.Len() > 0 && utf16len(cur.String())+utf16len(string(r)) > maxLen {
					chunks = append(chunks, cur.String())
					cur.Reset()
				}
				cur.WriteRune(r)
			}
			if cur.Len() > 0 {
				chunks = append(chunks, cur.String())
			}
			return
		}
		current = append(current, lineWithNl)
		length += utf16len(lineWithNl)
	}
	emitTableChunk := func(tableText string) {
		block := strings.TrimRight(tableText, "\n") + "\n"
		if len(current) > 0 && length+utf16len(block) > maxLen {
			flush()
		}
		if utf16len(block) > maxLen && len(current) == 0 {
			chunks = append(chunks, strings.TrimRight(block, "\n"))
			return
		}
		current = append(current, block)
		length += utf16len(block)
	}
	lines := strings.Split(text, "\n")
	i := 0
	for i < len(lines) {
		line := lines[i]
		stripped := strings.TrimSpace(line)
		if qqMdFenceRe.MatchString(stripped) {
			if fenceOpen != "" {
				fenceOpen = ""
			} else {
				fenceOpen = stripped
			}
			emitLine(line)
			i++
			continue
		}
		isTableStart := fenceOpen == "" && strings.Contains(line, "|") && i+1 < len(lines) && isMdTableSeparator(lines[i+1])
		if isTableStart {
			tableLines, nextI := collectMdTableLines(lines, i)
			for _, tc := range splitMdTableBlock(tableLines, maxLen) {
				emitTableChunk(tc)
			}
			i = nextI
			continue
		}
		emitLine(line)
		i++
	}
	if len(current) > 0 {
		body := strings.TrimRight(strings.Join(current, ""), "\n")
		if fenceOpen != "" {
			body += "\n```"
		}
		chunks = append(chunks, body)
	}
	var out []string
	for _, c := range chunks {
		if strings.TrimSpace(c) != "" {
			out = append(out, c)
		}
	}
	return out
}

// ---------- URL 净化（QQ 纯文本拒收链接；两级降级） ----------

var urlPattern = regexp.MustCompile(`(?i)https?://[^\s]+|www\.[^\s]+`)
var bareDomainPattern = regexp.MustCompile(`(?i)https?://[^\s]+|www\.[^\s]+|\b[\w][\w.-]*\.(?:com|cn|org|net|edu|gov|io|co|cc|tv|me|info|biz|app|dev|top|xyz|site|vip|shop|tech|club|pro|live|mobi|asia|wiki)(?:\.[a-z]{2,3})?\b(?:/[^\s]*)?`)

const urlPlaceholder = "[链接已省略]"

func sanitizeQQText(text string) (string, bool) {
	if text == "" {
		return "", false
	}
	n := 0
	out := urlPattern.ReplaceAllStringFunc(text, func(string) string {
		n++
		return urlPlaceholder
	})
	return out, n > 0
}

func aggressiveSanitizeQQText(text string) (string, bool) {
	if text == "" {
		return "", false
	}
	n := 0
	out := bareDomainPattern.ReplaceAllStringFunc(text, func(string) string {
		n++
		return urlPlaceholder
	})
	return out, n > 0
}

func isUrlContentError(body string) bool {
	return strings.Contains(body, "304003") || strings.Contains(body, "40034028") || strings.Contains(body, "不允许包含url")
}

// markdown 发送校验失败标记（50056 / 40034012 / msg_type…）→ 降级纯文本
func isMarkdownRejectPayload(payloadText string) bool {
	return strings.Contains(payloadText, "markdown") ||
		strings.Contains(payloadText, "msg_type") ||
		strings.Contains(payloadText, "msg type") ||
		strings.Contains(payloadText, "message type") ||
		strings.Contains(payloadText, "50056") ||
		strings.Contains(payloadText, "40034012")
}

// ---------- 配置 ----------

type InstanceCfg struct {
	ID  string `json:"id"`
	URL string `json:"url"`
}

type BotCfg struct {
	AppID         string `json:"app_id"`
	ClientSecret  string `json:"client_secret"`
	ChannelID     string `json:"channel_id"`
	Instance      string `json:"instance"`
	MaxMsgsPerMin int    `json:"max_msgs_per_min"`
}

type SharedCfg struct {
	DataDir         string `json:"data_dir"`
	DataRoot        string `json:"data_root"` // 上游实例数据目录根（OKHUMAN_DATA_ROOT 环境变量优先）
	Enabled         bool   `json:"enabled"`
	ReconnectMs     int    `json:"reconnect_ms"`
	ReauthMs        int    `json:"reauth_ms"`
	HeartbeatMs     int    `json:"heartbeat_ms"`
	MaxQueuePerMin  int    `json:"max_queue_per_min"`
	MaxMsgChars     int    `json:"max_msg_chars"`
	SendFailStop    int    `json:"send_fail_stop"`
	AckMessage      string `json:"ack_message"`
	MarkdownEnabled bool   `json:"markdown_enabled"`

	// QQ 侧控制指令（2026-10-18）：/stop 中断 agent 循环，/restart 重置会话。
	CommandsEnabled bool `json:"commands_enabled"`
	// 白名单（sender openid）。空 = 该 bot 绑定的渠道内任何人都可发指令。
	CommandOpenIDs []string `json:"command_openids"`
}

type BridgeConfig struct {
	Shared    SharedCfg
	Bots      []BotCfg
	Instances []InstanceCfg
}

func defaultSharedCfg() SharedCfg {
	return SharedCfg{
		DataDir:         "data",
		Enabled:         true,
		ReconnectMs:     3000,
		ReauthMs:        30000,
		HeartbeatMs:     30000,
		MaxQueuePerMin:  100,
		MaxMsgChars:     4000,
		SendFailStop:    5,
		AckMessage:      "收到",
		MarkdownEnabled: true,
		CommandsEnabled: true,
	}
}

// 插件根目录：exe 同目录有 config.json 用它；否则回退 CWD
func pluginRoot() string {
	if exe, err := os.Executable(); err == nil {
		d := filepath.Dir(exe)
		if _, e := os.Stat(filepath.Join(d, "config.json")); e == nil {
			return d
		}
	}
	return "."
}

func mustJSON(v interface{}) string {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return strings.TrimSpace(b.String())
}

func loadConfig(root string) (*BridgeConfig, error) {
	raw, err := os.ReadFile(filepath.Join(root, "config.json"))
	if err != nil {
		return nil, fmt.Errorf("config.json 读取失败（需含 instances[] + bots[]）：%v", err)
	}
	cfg := &BridgeConfig{Shared: defaultSharedCfg()}
	if err := json.Unmarshal(raw, &cfg.Shared); err != nil {
		return nil, fmt.Errorf("config.json 读取失败（需含 instances[] + bots[]）：%v", err)
	}
	var file struct {
		Bots      []BotCfg      `json:"bots"`
		Instances []InstanceCfg `json:"instances"`
	}
	if err := json.Unmarshal(raw, &file); err != nil {
		return nil, fmt.Errorf("config.json 读取失败（需含 instances[] + bots[]）：%v", err)
	}
	cfg.Bots = file.Bots
	if len(file.Instances) == 0 {
		return nil, fmt.Errorf("config.json 缺 instances[]（至少一项 { id, url }）")
	}
	seen := map[string]bool{}
	for _, it := range file.Instances {
		if it.ID == "" || !strings.HasPrefix(it.URL, "http") {
			return nil, fmt.Errorf("instances[] 每项需 { id: 非空字符串, url: http(s) 地址 }：%s", mustJSON(it))
		}
		if seen[it.ID] {
			return nil, fmt.Errorf("instances[].id 重复：%s", it.ID)
		}
		seen[it.ID] = true
	}
	cfg.Instances = file.Instances
	if !filepath.IsAbs(cfg.Shared.DataDir) {
		cfg.Shared.DataDir = filepath.Join(root, cfg.Shared.DataDir)
	}
	dataRootForToken = cfg.Shared.DataRoot // 令牌取法用（env 优先，见 instanceToken）
	// 数字字段 ≤0 一律回退默认（否则 NewTicker(0) panic / 重连紧循环 / 限流失效）
	if cfg.Shared.HeartbeatMs <= 0 {
		cfg.Shared.HeartbeatMs = 30000
	}
	if cfg.Shared.ReconnectMs <= 0 {
		cfg.Shared.ReconnectMs = 3000
	}
	if cfg.Shared.ReauthMs <= 0 {
		cfg.Shared.ReauthMs = 30000
	}
	if cfg.Shared.MaxQueuePerMin <= 0 {
		cfg.Shared.MaxQueuePerMin = 100
	}
	if cfg.Shared.MaxMsgChars <= 0 {
		cfg.Shared.MaxMsgChars = 4000
	}
	if cfg.Shared.SendFailStop <= 0 {
		cfg.Shared.SendFailStop = 5
	}
	return cfg, nil
}

// ---------- QQ 网关（TS QQChannel 移植） ----------

type tokenVal struct {
	value     string
	expiresAt int64
}

type qqAuthor struct {
	Bot        *bool   `json:"bot"`
	ID         *string `json:"id"`
	UserOpenID *string `json:"user_openid"`
}

// 频道/C2C 消息载荷（超集结构）
type qqMsg struct {
	ChannelID   *string         `json:"channel_id"`
	Content     *string         `json:"content"`
	Author      *qqAuthor       `json:"author"`
	ID          *string         `json:"id"`
	UserOpenID  *string         `json:"user_openid"`
	Attachments []*qqAttachment `json:"attachments"` // 2026-09-15 方向A：用户发来附件
}

// qqAttachment 消息附件（2026-09-15 方向A，用到的字段：CDN 直链 url + 原文件名 + 类型 + 语音识别文本）
type qqAttachment struct {
	URL          *string `json:"url"`
	Filename     *string `json:"filename"`
	ContentType  *string `json:"content_type"`
	ASRReferText *string `json:"asr_refer_text"`
}

type gatewayFrame struct {
	Op int             `json:"op"`
	S  *int64          `json:"s"`
	T  string          `json:"t"`
	D  json.RawMessage `json:"d"`
}

type QQChannel struct {
	shared      SharedCfg
	bot         BotCfg
	botID       string
	queueLim    *WindowLimiter
	agentLim    *WindowLimiter
	tokenFile   string
	onStream    func(string) error
	onCommand   func(string) (string, error) // QQ 侧控制指令：10-18 stop/restart，11-24 clear，12-14 truncate（含 /s /r /c /d 短形式）
	sendReplyFn func(string, string) error   // 回复出口（默认 = sendReply；测试可注入）
	logf        func(string)

	mu             sync.Mutex
	token          *tokenVal
	seq            int
	sessionID      string
	z              int
	ws             *websocket.Conn
	heartbeatStop  chan struct{}
	reconnectTimer *time.Timer
	stopped        bool
	inboxDir       string // 入站附件落盘目录（按实例分，见 inboxDirFor）
	abnormalRecon  int
	sendFailStreak int

	wmu sync.Mutex
}

func NewQQChannel(shared SharedCfg, bot BotCfg, dataDir string,
	onStream func(string) error, onCommand func(string) (string, error), logf func(string)) *QQChannel {
	c := &QQChannel{
		shared:    shared,
		bot:       bot,
		botID:     bot.AppID,
		queueLim:  &WindowLimiter{limit: shared.MaxQueuePerMin},
		agentLim:  &WindowLimiter{limit: bot.MaxMsgsPerMin},
		tokenFile: filepath.Join(dataDir, "channels", "qq", "tokens", bot.AppID+".json"),
		inboxDir:  inboxDirFor(bot),
		onStream:  onStream,
		onCommand: onCommand,
		logf:      logf,
	}
	c.sendReplyFn = c.sendReply
	return c
}

func (c *QQChannel) start() error {
	c.mu.Lock()
	c.loadTokenCacheLocked()
	c.mu.Unlock()
	return c.connect(false)
}

func (c *QQChannel) stop() {
	c.mu.Lock()
	c.stopped = true
	c.mu.Unlock()
	c.clearTimers()
	c.closeSocket()
}

// sendTo：向指定目标发一条消息（供桥级 /events 常驻转发循环调用）
func (c *QQChannel) sendTo(target, text string) error {
	return c.sendReply(target, text)
}

func (c *QQChannel) clearTimers() {
	c.mu.Lock()
	if c.reconnectTimer != nil {
		c.reconnectTimer.Stop()
		c.reconnectTimer = nil
	}
	c.stopHeartbeatLocked()
	c.mu.Unlock()
}

// ---------- token ----------

func (c *QQChannel) loadTokenCacheLocked() {
	if c.token != nil {
		return
	}
	raw, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return // 无缓存
	}
	var j struct {
		AccessToken string `json:"access_token"`
		ExpiresAt   int64  `json:"expires_at"`
	}
	if err := json.Unmarshal(raw, &j); err != nil {
		c.logf("token 缓存文件损坏，忽略")
		return
	}
	if j.AccessToken != "" && j.ExpiresAt > time.Now().UnixMilli()+tokenRefreshAheadMs {
		c.token = &tokenVal{value: j.AccessToken, expiresAt: j.ExpiresAt}
		c.logf("token 盘缓存已加载（mask=" + mask(j.AccessToken) + "）")
	}
}

func (c *QQChannel) fetchTokenLocked() (*tokenVal, error) {
	body, _ := json.Marshal(map[string]string{"appId": c.bot.AppID, "clientSecret": c.bot.ClientSecret})
	req, _ := http.NewRequest("POST", tokenURL, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	client := &http.Client{Timeout: 15 * time.Second}
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("token 获取失败：%v", err)
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, fmt.Errorf("token 获取失败：HTTP %d", res.StatusCode)
	}
	var j struct {
		AccessToken string      `json:"access_token"`
		ExpiresIn   json.Number `json:"expires_in"` // QQ 返回字符串 "7156"（TS 靠 JS 隐式转型掩盖，Go 严格解析会整包失败——2026-09-19 修）
	}
	if err := json.NewDecoder(res.Body).Decode(&j); err != nil || j.AccessToken == "" {
		return nil, fmt.Errorf("token 获取失败：响应无 access_token")
	}
	einStr := "?"
	ein := 7200
	if j.ExpiresIn.String() != "" {
		if n, err := j.ExpiresIn.Int64(); err == nil && n > 0 {
			ein = int(n)
			einStr = j.ExpiresIn.String()
		}
	}
	now := time.Now().UnixMilli()
	t := &tokenVal{value: j.AccessToken, expiresAt: now + int64(ein)*1000}
	c.token = t
	c.saveTokenCacheLocked(t)
	c.logf("token 已获取（mask=" + mask(t.value) + "，expires_in=" + einStr + "s）")
	return t, nil
}

func (c *QQChannel) saveTokenCacheLocked(t *tokenVal) {
	dir := filepath.Dir(c.tokenFile)
	_ = os.MkdirAll(dir, 0755)
	b, _ := json.Marshal(map[string]interface{}{"access_token": t.value, "expires_at": t.expiresAt})
	tmp := c.tokenFile + ".tmp"
	if err := os.WriteFile(tmp, b, 0600); err != nil { // 0600：内容是 live access_token
		return
	}
	_ = os.Rename(tmp, c.tokenFile) // 原子替换
}

func (c *QQChannel) ensureToken(force bool) (*tokenVal, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if force {
		c.token = nil // 强制（9009 / 升级重认证）→ 跳过内存与盘缓存
		return c.fetchTokenLocked()
	}
	c.loadTokenCacheLocked()
	if c.token != nil && c.token.expiresAt > time.Now().UnixMilli()+tokenRefreshAheadMs {
		return c.token, nil
	}
	c.token = nil // 过期 → 重取
	return c.fetchTokenLocked()
}

// ---------- WS ----------

// 主动关当前 socket（this.ws 先置空，readLoop 收尾判 stale 后不会再排重连）
func (c *QQChannel) closeSocket() {
	c.mu.Lock()
	ws := c.ws
	c.ws = nil
	c.stopHeartbeatLocked()
	c.mu.Unlock()
	if ws != nil {
		_ = ws.Close()
	}
}

func (c *QQChannel) connect(forceToken bool) error {
	token, err := c.ensureToken(forceToken)
	if err != nil {
		c.mu.Lock()
		stopped := c.stopped
		c.mu.Unlock()
		if stopped {
			return nil
		}
		c.logf("连接失败：" + err.Error())
		c.scheduleReconnect("connect-fail", forceToken || strings.Contains(err.Error(), "token"))
		return nil
	}
	if err := c.openSocket(token); err != nil {
		c.mu.Lock()
		stopped := c.stopped
		c.mu.Unlock()
		if stopped {
			return nil
		}
		c.logf("连接失败：" + err.Error())
		c.scheduleReconnect("connect-fail", forceToken || strings.Contains(err.Error(), "token"))
	}
	return nil
}

func (c *QQChannel) openSocket(token *tokenVal) error {
	dialer := websocket.Dialer{HandshakeTimeout: 10 * time.Second}
	ws, _, err := dialer.Dial(wsURL+"&access_token="+url.QueryEscape(token.value), nil)
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.ws = ws
	resume := c.sessionID != "" && c.seq >= 0
	sess, seq := c.sessionID, c.seq
	c.mu.Unlock()
	if resume {
		c.logf(fmt.Sprintf("网关已连接（resume session，seq=%d）", seq))
		c.send(map[string]interface{}{"op": 2, "d": map[string]interface{}{
			"token": "QQBot " + token.value, "session_id": sess, "seq": seq, "shard": []int{0, 1},
		}})
	} else {
		c.logf("网关已连接（IDENTIFY，token mask=" + mask(token.value) + "）")
		c.send(map[string]interface{}{"op": 2, "d": map[string]interface{}{
			"token": "QQBot " + token.value, "intents": intents, "shard": []int{0, 1},
		}})
	}
	go c.readLoop(ws)
	return nil
}

func (c *QQChannel) readLoop(ws *websocket.Conn) {
	code := 1006
	for {
		// 读看门狗：网关每心跳有 op11 ack 回流，60s（2 倍心跳）无任何数据 = 静默断线
		_ = ws.SetReadDeadline(time.Now().Add(2 * time.Duration(c.shared.HeartbeatMs) * time.Millisecond))
		_, msg, err := ws.ReadMessage()
		if err != nil {
			var ce *websocket.CloseError
			if errors.As(err, &ce) {
				code = ce.Code
			}
			break
		}
		var frame gatewayFrame
		if jerr := json.Unmarshal(msg, &frame); jerr != nil {
			continue
		}
		c.handleFrame(&frame)
	}
	c.handleClose(ws, code)
}

func (c *QQChannel) handleClose(ws *websocket.Conn, code int) {
	c.mu.Lock()
	if c.ws != ws {
		c.mu.Unlock()
		return // stale（已主动关）
	}
	c.ws = nil
	c.stopHeartbeatLocked()
	stopped := c.stopped
	c.mu.Unlock()
	if stopped {
		return
	}
	if code != 1000 && code != 1001 {
		c.mu.Lock()
		c.abnormalRecon++
		n := c.abnormalRecon
		c.mu.Unlock()
		c.logf(fmt.Sprintf("网关异常断开（code=%d，连续异常重连 %d 次）", code, n))
	} else {
		c.logf(fmt.Sprintf("网关正常断开（code=%d）", code))
	}
	c.scheduleReconnect("close", false)
}

// 安排一次重连；连续异常 ≥3 升级重认证（reauth_ms + 强制重取 token）
func (c *QQChannel) scheduleReconnect(reason string, forceToken bool) {
	c.mu.Lock()
	if c.stopped || c.reconnectTimer != nil {
		c.mu.Unlock()
		return
	}
	needReauth := forceToken || c.abnormalRecon >= reauthAfter
	delayMs := c.shared.ReconnectMs
	if needReauth {
		delayMs = c.shared.ReauthMs
	}
	if c.abnormalRecon >= reauthAfter {
		c.logf(fmt.Sprintf("连续异常重连 %d ≥ %d → 升级重认证（间隔 %dms，强制重取 token=%v）",
			c.abnormalRecon, reauthAfter, delayMs, forceToken))
	}
	c.reconnectTimer = time.AfterFunc(time.Duration(delayMs)*time.Millisecond, func() {
		c.mu.Lock()
		c.reconnectTimer = nil
		stopped := c.stopped
		c.mu.Unlock()
		if stopped {
			return
		}
		c.logf(fmt.Sprintf("重连中（reason=%s，forceToken=%v）", reason, needReauth))
		_ = c.connect(needReauth)
	})
	c.mu.Unlock()
}

// ---------- 帧处理 ----------

func (c *QQChannel) handleFrame(f *gatewayFrame) {
	// 带 seq 的帧：更新 seq 并回 op11 ack（QQ 官方协议要求）
	if f.S != nil {
		c.mu.Lock()
		c.seq = int(*f.S)
		c.mu.Unlock()
		c.send(map[string]interface{}{"op": 11, "d": map[string]interface{}{"s": *f.S}})
	}
	switch f.Op {
	case 0:
		var d map[string]interface{}
		_ = json.Unmarshal(f.D, &d)
		if code, ok := d["code"].(float64); ok {
			if code == 9009 {
				c.logf("网关事件 9009（token 失效）→ 重取 token 并 reconnect")
				c.closeSocket()
				c.scheduleReconnect("9009", true)
				return
			}
			if code == 9008 {
				c.logf("网关事件 9008（WebSocket 断开）→ reconnect（保 token）")
				c.closeSocket()
				c.scheduleReconnect("9008", false)
				return
			}
		}
		switch f.T {
		case "READY":
			sid := ""
			if d != nil {
				if s, ok := d["session_id"].(string); ok {
					sid = s
				}
			}
			c.mu.Lock()
			c.sessionID = sid
			c.abnormalRecon = 0
			c.mu.Unlock()
			c.startHeartbeat()
			sidShown := sid
			if sidShown == "" {
				sidShown = "?"
			}
			c.logf(fmt.Sprintf("READY：会话建立（session_id=%s，心跳 %dms）", sidShown, c.shared.HeartbeatMs))
			return
		case "RESUMED":
			c.mu.Lock()
			c.abnormalRecon = 0
			c.mu.Unlock()
			c.logf("RESUMED：会话恢复成功")
			return
		case "MESSAGE_CREATE", "AT_MESSAGE_CREATE":
			var m qqMsg
			_ = json.Unmarshal(f.D, &m)
			go c.handleMessage(&m)
			return
		case "C2C_MESSAGE_CREATE":
			var m qqMsg
			_ = json.Unmarshal(f.D, &m)
			go c.handleC2CMessage(&m)
			return
		default:
			return // 其余事件（GUILD_CREATE 等）忽略
		}
	case 1:
		// 服务端要求立即心跳
		c.sendHeartbeat()
		return
	case 7:
		c.logf("op7 RECONNECT：服务端要求重连（保会话，走 resume）")
		c.closeSocket()
		c.scheduleReconnect("op7", false)
		return
	case 9:
		var canResume bool
		_ = json.Unmarshal(f.D, &canResume)
		if !canResume {
			c.mu.Lock()
			c.sessionID = ""
			c.mu.Unlock()
		}
		c.mu.Lock()
		c.abnormalRecon++
		c.mu.Unlock()
		c.logf(fmt.Sprintf("op9 INVALID_SESSION（可恢复=%v）→ reconnect", canResume))
		c.closeSocket()
		c.scheduleReconnect("op9", false)
		return
	default:
		return // op10 HELLO 等：心跳间隔以 cfg.heartbeat_ms 为准
	}
}

func (c *QQChannel) startHeartbeat() {
	c.mu.Lock()
	c.stopHeartbeatLocked()
	stop := make(chan struct{})
	c.heartbeatStop = stop
	ms := c.shared.HeartbeatMs
	c.mu.Unlock()
	tk := time.NewTicker(time.Duration(ms) * time.Millisecond)
	go func() {
		for {
			select {
			case <-tk.C:
				c.sendHeartbeat()
			case <-stop:
				tk.Stop()
				return
			}
		}
	}()
}

func (c *QQChannel) stopHeartbeatLocked() {
	if c.heartbeatStop != nil {
		close(c.heartbeatStop)
		c.heartbeatStop = nil
	}
}

func (c *QQChannel) sendHeartbeat() {
	c.mu.Lock()
	c.z++
	z, seq := c.z, c.seq
	c.mu.Unlock()
	c.send(map[string]interface{}{"op": 1, "d": map[string]interface{}{
		"t": time.Now().UnixMilli(), "s": seq, "z": z,
	}})
}

func (c *QQChannel) send(obj map[string]interface{}) {
	c.mu.Lock()
	ws := c.ws
	c.mu.Unlock()
	if ws == nil {
		return
	}
	b, _ := json.Marshal(obj)
	c.wmu.Lock()
	err := ws.WriteMessage(websocket.TextMessage, b)
	c.wmu.Unlock()
	if err != nil {
		c.logf("WS send 失败：" + err.Error())
	}
}

// ---------- 消息处理 ----------

func (c *QQChannel) handleMessage(m *qqMsg) {
	now := time.Now().UnixMilli()
	// 1. 队列限流（所有上行消息）
	if !c.queueLim.allow(now) {
		c.logf(fmt.Sprintf("队列限流触发（>%d/min），消息丢弃", c.shared.MaxQueuePerMin))
		return
	}
	// 2. agent 限流
	if !c.agentLim.allow(now) {
		c.logf(fmt.Sprintf("agent 限流触发（>%d/min），消息丢弃", c.bot.MaxMsgsPerMin))
		return
	}
	// 3. 滤 bot 自身消息
	if m.Author != nil && m.Author.Bot != nil && *m.Author.Bot {
		return
	}
	chID := ""
	if m.ChannelID != nil {
		chID = *m.ChannelID
	}
	// 4. 渠道过滤
	if c.bot.ChannelID == "" {
		shown := chID
		if shown == "" {
			shown = "?"
		}
		c.logf(fmt.Sprintf("channel_id 未配置，消息不转发（channel=%s）", shown))
		return
	}
	if chID != c.bot.ChannelID {
		return
	}
	content := messageContent(m)
	if content == "" && len(m.Attachments) == 0 {
		return
	}
	// 控制指令按用户原文判断，附件路径不参与指令识别
	if cmd, ok := agentCommandOf(content); ok {
		c.handleAgentCommand(cmd, msgSenderID(m), chID)
		return
	}
	text := c.messageWithAttachments(m, content)
	if text == "" {
		return // 全部附件下载失败：不再假装已投递
	}
	c.logf(fmt.Sprintf("频道消息收到（channel=%s），转发 agent", chID))
	// 7. 即时 ACK
	if c.shared.AckMessage != "" {
		_ = c.sendReply(c.bot.ChannelID, c.shared.AckMessage)
	}
	// 8. 上行只有一条路：/enqueue（+ /events 下行）。同步 /chat 已从主程序删除，
	// 那段"桥没接 onStream 就同步问一轮"的兜底也就无处可去（2026-11-12）。
	if c.onStream == nil {
		c.logf("内部错误：该 bot 未接 onStream，消息未投递")
		return
	}
	if err := c.onStream(text); err != nil {
		c.logf("onStream 异常（不回复）：" + err.Error())
	}
}

// messageContent 取用户正文；messageWithAttachments 下载附件后，把路径随正文一起入队。
// 纯附件也触发一次回合；路径只是给 agent 看图的线索，主程序不自动注入图片。
func messageContent(m *qqMsg) string {
	if m.Content == nil {
		return ""
	}
	return strings.TrimSpace(*m.Content)
}

func (c *QQChannel) messageWithAttachments(m *qqMsg, content string) string {
	lines := []string{}
	downloaded := false
	if content != "" {
		lines = append(lines, content)
	}
	for _, a := range m.Attachments {
		if a == nil || a.URL == nil || *a.URL == "" {
			continue
		}
		landed, ok := c.downloadAttachment(a)
		if !ok {
			continue
		}
		downloaded = true
		line := fmt.Sprintf("[QQ附件] %s（%s %.1fKB，原文件名 %s）", landed.path, landed.fileType, float64(landed.size)/1024, landed.name)
		if a.ASRReferText != nil && strings.TrimSpace(*a.ASRReferText) != "" {
			line += "\n语音识别文本：" + strings.TrimSpace(*a.ASRReferText)
		}
		lines = append(lines, line)
	}
	if len(lines) == 0 || (len(m.Attachments) > 0 && !downloaded) {
		return ""
	}
	text := strings.Join(lines, "\n")
	if content != "" && utf16len(content) > c.shared.MaxMsgChars {
		text = jsslice(content, c.shared.MaxMsgChars)
		if len(lines) > 1 {
			text += "\n" + strings.Join(lines[1:], "\n")
		}
	}
	return text
}

// 私聊（C2C）消息处理：与 handleMessage 同构，差异在 sender 抽取与 c2c:<openid> 匹配
func (c *QQChannel) handleC2CMessage(m *qqMsg) {
	now := time.Now().UnixMilli()
	if !c.queueLim.allow(now) {
		c.logf(fmt.Sprintf("队列限流触发（>%d/min），消息丢弃", c.shared.MaxQueuePerMin))
		return
	}
	if !c.agentLim.allow(now) {
		c.logf(fmt.Sprintf("agent 限流触发（>%d/min），消息丢弃", c.bot.MaxMsgsPerMin))
		return
	}
	// 3. sender 抽取（user_openid 优先，逐级回退）
	sender := msgSenderID(m)
	if sender == "" {
		return
	}
	// 4. 渠道过滤
	if c.bot.ChannelID == "" {
		c.logf(fmt.Sprintf("channel_id 未配置，私聊不转发（sender=%s）", sender))
		return
	}
	if c.bot.ChannelID != "c2c:"+sender {
		c.logf(fmt.Sprintf("c2c 渠道未绑定，不转发（sender=%s，绑定=%s）", sender, c.bot.ChannelID))
		return
	}
	content := messageContent(m)
	if content == "" && len(m.Attachments) == 0 {
		return
	}
	if cmd, ok := agentCommandOf(content); ok {
		c.handleAgentCommand(cmd, sender, "c2c:"+sender)
		return
	}
	text := c.messageWithAttachments(m, content)
	if text == "" {
		return // 全部附件下载失败：不再假装已投递
	}
	c.logf(fmt.Sprintf("私聊收到（sender=%s），转发 agent", sender))
	// 7. 即时 ACK
	if c.shared.AckMessage != "" {
		_ = c.sendReply("c2c:"+sender, c.shared.AckMessage)
	}
	// 8. 同 handleMessage：只走 /enqueue，没有同步兜底
	if c.onStream == nil {
		c.logf("内部错误：该 bot 未接 onStream，消息未投递")
		return
	}
	if err := c.onStream(text); err != nil {
		c.logf("onStream 异常（不回复）：" + err.Error())
	}
}

// 按 ≤3000 字分块 POST；发送前主动剥 URL；连续失败 ≥ send_fail_stop → 停发本轮

func (c *QQChannel) sendReply(channelID, text string) error {
	token0, err := c.ensureToken(false)
	if err != nil {
		return err
	}
	token := token0.value
	// 2026-09-24：原 [File: <路径>] 正文标记自动发文件整块删除（纯副作用：思考段引用路径会
	// 误发，09-24 一图发 3 次）。发文件一律走 outbox 手动投递（见 main 里 outbox watcher）。
	cleanText, hadURL := sanitizeQQText(text)
	if hadURL {
		c.logf("回复含 URL：已剥离后发送（QQ 纯文本消息不允许链接）")
	}
	for _, chunk := range splitText(cleanText, textBubbleChars) {
		ok, err := c.sendChunkWithFallback(channelID, chunk, token)
		if err != nil {
			return err
		}
		if ok == "auth" {
			c.logf("发送 401（token 失效）→ 强制刷新 token 重试本块")
			t2, err := c.ensureToken(true)
			if err != nil {
				return err
			}
			token = t2.value
			ok, err = c.sendChunkWithFallback(channelID, chunk, token)
			if err != nil {
				return err
			}
			if ok == "auth" {
				c.logf("刷新 token 后仍 401（token 服务异常？）→ 本块按发送失败计")
				ok = "fail"
			}
		}
		if ok == "fail" {
			c.mu.Lock()
			c.sendFailStreak++
			n, stopAt := c.sendFailStreak, c.shared.SendFailStop
			c.mu.Unlock()
			c.logf(fmt.Sprintf("回复发送失败（连续 %d/%d）", n, stopAt))
			if n >= stopAt {
				c.logf("连续发送失败达上限，停发本轮（防重试风暴）")
				return nil
			}
			continue
		}
		c.mu.Lock()
		c.sendFailStreak = 0
		c.mu.Unlock()
	}
	return nil
}

// 2026-09-15 方向B：本地文件发 c2c 媒体消息（base64 上传 /v2/users/{openid}/files → msg_type 7 投递）
func (c *QQChannel) nextSeqLocked() int {
	c.mu.Lock()
	c.seq++
	s := c.seq
	c.mu.Unlock()
	return s
}

const maxFileSendBytes = int64(4.5 * 1024 * 1024) // QQ 官方媒体上传上限约 6MB，留余量预检

func (c *QQChannel) sendFileMessage(channelID, filePath, token string) bool {
	openid := strings.TrimPrefix(channelID, "c2c:")
	name := filepath.Base(filePath)
	fileType := qqFileTypeByExt(name)
	data, err := os.ReadFile(filePath)
	if err != nil {
		c.logf("文件读取失败（跳过）：" + name + " " + err.Error())
		return false
	}
	// QQ 官方媒体上传上限约 6MB，留余量预检 4.5MB（2026-09-24 从已删的正文标记路径移入）
	if int64(len(data)) > maxFileSendBytes {
		c.logf(fmt.Sprintf("文件超 4.5MB 上限未发（实际 %.1fMB）：%s", float64(len(data))/1048576, name))
		return false
	}
	b64 := base64.StdEncoding.EncodeToString(data)
	upBody, _ := json.Marshal(map[string]interface{}{
		"file_type":    fileType,
		"srv_send_msg": false,
		"file_data":    b64,
		"file_name":    name,
	})
	upReq, _ := http.NewRequest("POST", "https://api.sgroup.qq.com/v2/users/"+openid+"/files", bytes.NewReader(upBody))
	upReq.Header.Set("Content-Type", "application/json")
	upReq.Header.Set("Authorization", "QQBot "+token)
	upRes, err := (&http.Client{Timeout: 60 * time.Second}).Do(upReq)
	if err != nil {
		c.logf("文件上传异常：" + name + " " + err.Error())
		return false
	}
	upRespBody, _ := io.ReadAll(upRes.Body)
	upRes.Body.Close()
	if upRes.StatusCode < 200 || upRes.StatusCode >= 300 {
		c.logf(fmt.Sprintf("文件上传失败（HTTP %d）：%s %s", upRes.StatusCode, name, jsslice(string(upRespBody), 200)))
		return false
	}
	var upJson struct {
		FileInfo string `json:"file_info"` // 2026-09-24 修：QQ 返回的是 base64 字符串，不是对象（原 map 解析恒 nil → “缺 file_info”）
	}
	if json.Unmarshal(upRespBody, &upJson) != nil || upJson.FileInfo == "" {
		c.logf("文件上传返回缺 file_info：" + name)
		return false
	}
	msgBody, _ := json.Marshal(map[string]interface{}{
		"msg_type": 7,
		"media":    map[string]interface{}{"file_info": upJson.FileInfo},
		"msg_seq":  nextC2CSeq(), // 2026-09-24 修：原用 WS 会话 seq（c.seq），与 c2c 文本消息的 c2cMsgSeq 不同源，回退会被 QQ 拒
		"content":  name,
	})
	msgReq, _ := http.NewRequest("POST", "https://api.sgroup.qq.com/v2/users/"+openid+"/messages", bytes.NewReader(msgBody))
	msgReq.Header.Set("Content-Type", "application/json")
	msgReq.Header.Set("Authorization", "QQBot "+token)
	msgRes, err := (&http.Client{Timeout: 15 * time.Second}).Do(msgReq)
	if err != nil {
		c.logf("文件消息发送异常：" + name + " " + err.Error())
		return false
	}
	msgRespBody, _ := io.ReadAll(msgRes.Body)
	msgRes.Body.Close()
	if msgRes.StatusCode < 200 || msgRes.StatusCode >= 300 {
		c.logf(fmt.Sprintf("文件消息发送失败（HTTP %d）：%s %s", msgRes.StatusCode, name, jsslice(string(msgRespBody), 200)))
		return false
	}
	c.logf(fmt.Sprintf("文件已发：%s（type=%d，%dKB）", name, fileType, len(data)/1024))
	return true
}

// qqFileTypeByExt QQ 媒体类型：1 图片 / 2 视频 / 3 音频 / 4 文件
func qqFileTypeByExt(name string) int {
	ext := ""
	if i := strings.LastIndex(name, "."); i >= 0 && i < len(name)-1 {
		ext = strings.ToLower(name[i+1:])
	}
	switch ext {
	case "png", "jpg", "jpeg", "webp", "gif", "bmp":
		return 1
	case "mp4", "mov", "avi", "mkv", "flv", "webm", "m4v":
		return 2
	case "mp3", "wav", "m4a", "ogg", "flac":
		return 3
	}
	return 4
}

// 2026-09-15 方向A：下载 QQ 附件 → 收件口/<ts36>-<安全名>（30s 超时；失败返回 false + 日志，不阻断消息）
var unsafeNameRe = regexp.MustCompile(`[^0-9A-Za-z._\-一-龥]`)

type qqLandedFile struct {
	path     string
	name     string
	fileType string
	size     int
}

// inboxDirFor：入站附件按实例分一口（2026-11-12）。原来硬写 /tmp/qq-inbox，两个实例共用同一个收件口——
// 谁的附件都能落进同一目录，通知里的路径就可能指到另一个实例收的东西。分开只要加一层子目录，
// 仍留在 /tmp：重启自动清、不占数据目录，目录由下面的 MkdirAll 动态建。
// 谁的附件都能落进同一目录，通知里的路径就可能指到另一个实例收的东西；/tmp 还会在重启后凭空清掉，
// 那句“已保存到 …”就指向空。收件口改成和 outbox 同一根：data/channels/qq/inbox/<实例 id>。
func inboxDirFor(bot BotCfg) string {
	id := strings.TrimSpace(bot.Instance)
	if id == "" {
		id = strings.TrimSpace(bot.AppID) // 没写实例就用 app_id：照样一口一实例
	}
	id = unsafeNameRe.ReplaceAllString(id, "_")
	if id == "" || id == "." || id == ".." { // 消毒后剩下纯点会把大家合回同一口
		id = "default"
	}
	return filepath.Join("/tmp/qq-inbox", id)
}

// inboxKeep：收件口里的附件默认留 1 天（2026-11-12 定）。/tmp 只在重启时清，机器长期不重启时
// 靠这个上限防无限长（tmpfs 也占内存）；1 天足够让 agent 在这一天里回头再读那张图。
const inboxKeep = 24 * time.Hour

func (c *QQChannel) pruneInbox(dir string) {
	fs, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now, n := time.Now(), 0
	for _, f := range fs {
		if f.IsDir() {
			continue
		}
		st, err := f.Info()
		if err != nil || now.Sub(st.ModTime()) <= inboxKeep {
			continue
		}
		if os.Remove(filepath.Join(dir, f.Name())) == nil {
			n++
		}
	}
	if n > 0 {
		c.logf(fmt.Sprintf("收件口清掉 %d 个超过 1 天的旧附件", n))
	}
}

func (c *QQChannel) downloadAttachment(a *qqAttachment) (qqLandedFile, bool) {
	safe := "qqfile"
	if a.Filename != nil && *a.Filename != "" {
		r := []rune(unsafeNameRe.ReplaceAllString(*a.Filename, "_"))
		if len(r) > 64 {
			r = r[:64]
		}
		safe = string(r)
		if safe == "" {
			safe = "qqfile"
		}
	}
	dir := c.inboxDir
	path := filepath.Join(dir, ts36(time.Now().UnixMilli())+"-"+safe)
	name := safe
	if a.Filename != nil && *a.Filename != "" {
		name = *a.Filename
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", *a.URL, nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		c.logf("附件下载异常（跳过）：" + err.Error())
		return qqLandedFile{}, false
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		c.logf(fmt.Sprintf("附件下载失败 HTTP %d（原文件名 %s），跳过", res.StatusCode, name))
		return qqLandedFile{}, false
	}
	buf, err := io.ReadAll(res.Body)
	if err != nil {
		c.logf("附件读取异常（跳过）：" + err.Error())
		return qqLandedFile{}, false
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		c.logf("附件目录创建失败：" + err.Error())
		return qqLandedFile{}, false
	}
	if err := os.WriteFile(path, buf, 0o644); err != nil {
		c.logf("附件落盘失败：" + err.Error())
		return qqLandedFile{}, false
	}
	fileType := "file"
	if a.ContentType != nil && *a.ContentType != "" {
		fileType = *a.ContentType
	} else if i := strings.LastIndex(safe, "."); i >= 0 && len(safe)-i-1 <= 8 {
		fileType = strings.ToLower(safe[i+1:])
	}
	c.pruneInbox(dir)
	c.logf(fmt.Sprintf("附件已落：%s（%d 字节，原文件名 %s）", path, len(buf), name))
	return qqLandedFile{path: path, name: name, fileType: fileType, size: len(buf)}, true
}

// ts36 十进制整数 → base36（对齐 TS Date.now().toString(36)）
func ts36(n int64) string {
	const digits = "0123456789abcdefghijklmnopqrstuvwxyz"
	if n == 0 {
		return "0"
	}
	var out []byte
	for n > 0 {
		out = append([]byte{digits[n%36]}, out...)
		n /= 36
	}
	return string(out)
}

// 发一个分块；被 QQ 按 URL 内容拒收（304003/40034028）时激进剥裸域名重试一次
// 返回 {"ok"|"auth"|"fail", err}
func (c *QQChannel) sendChunkWithFallback(channelID, chunk, token string) (string, error) {
	aggressive, _ := aggressiveSanitizeQQText(chunk)
	attempts := []string{chunk}
	if aggressive != chunk {
		attempts = append(attempts, aggressive)
	}
	isC2C := strings.HasPrefix(channelID, "c2c:")
	useMd := c.shared.MarkdownEnabled
	for _, text := range attempts {
		for mdTry := 0; mdTry < 2; mdTry++ {
			var sendURL string
			if isC2C {
				sendURL = "https://api.sgroup.qq.com/v2/users/" + channelID[len("c2c:"):] + "/messages"
			} else {
				sendURL = "https://api.sgroup.qq.com/channels/" + channelID + "/messages"
			}
			// markdown 消息：{"markdown":{"content"}}；c2c 需 msg_type（md=2/纯文本=0）+ msg_seq
			body := map[string]interface{}{}
			if useMd {
				body["markdown"] = map[string]string{"content": text}
			} else {
				body["content"] = text
			}
			if isC2C {
				if useMd {
					body["msg_type"] = 2
				} else {
					body["msg_type"] = 0
				}
				body["msg_seq"] = nextC2CSeq()
			}
			b, _ := json.Marshal(body)
			req, _ := http.NewRequest("POST", sendURL, bytes.NewReader(b))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "QQBot "+token)
			client := &http.Client{Timeout: 15 * time.Second} // QQ API 偶发挂起，无超时会卡死转发循环
			res, err := client.Do(req)
			if err != nil {
				c.logf("回复发送失败：" + err.Error())
				return "fail", nil
			}
			kind := "guild"
			if isC2C {
				kind = "c2c"
			}
			c.logf(fmt.Sprintf("[DEBUG] POST %s md=%v seq=%d len=%d :: %s -> HTTP %d",
				kind, useMd, c2cSeqSnapshot(), utf16len(text), jsslice(text, 80), res.StatusCode))
			if res.StatusCode >= 200 && res.StatusCode < 300 {
				if text != chunk {
					c.logf("回复分块经激进 URL 剥离后发送成功")
				}
				res.Body.Close()
				return "ok", nil
			}
			if res.StatusCode == 401 {
				res.Body.Close()
				return "auth", nil // token 失效：交 sendReply 刷新重试
			}
			respBody, _ := io.ReadAll(res.Body)
			res.Body.Close()
			c.logf(fmt.Sprintf("[DEBUG] 非2xx 响应体（%d）：%s", res.StatusCode, jsslice(string(respBody), 300)))
			payloadText := strings.ToLower(string(respBody))
			if useMd && res.StatusCode >= 400 && res.StatusCode < 500 && isMarkdownRejectPayload(payloadText) {
				useMd = false // markdown 校验失败 → 降级纯文本重试同一块
				continue
			}
			if text == chunk && len(attempts) > 1 && isUrlContentError(string(respBody)) {
				c.logf(fmt.Sprintf("回复被 QQ 拒收（URL 内容，HTTP %d）→ 激进剥离裸域名重试", res.StatusCode))
				break
			}
			extra := ""
			if len(respBody) > 0 {
				extra = "：" + jsslice(string(respBody), 200)
			}
			c.logf(fmt.Sprintf("回复发送失败（HTTP %d）%s", res.StatusCode, extra))
			return "fail", nil
		}
	}
	return "fail", nil
}

// ---------- SSE 帧解析 ----------

// 从累积 buffer 里切出完整 SSE 帧（\n\n 分隔）→ [剩余buffer, 帧列表]
func takeSSEFrames(buf string) (string, []string) {
	var frames []string
	for {
		idx := strings.Index(buf, "\n\n")
		if idx < 0 {
			break
		}
		frames = append(frames, buf[:idx])
		buf = buf[idx+2:]
	}
	return buf, frames
}

// 解析单个帧 → { event, data }（data 为 JSON 解析结果，失败保留原文）
func parseSSEFrame(frame string) (string, interface{}) {
	event := ""
	var data interface{}
	for _, line := range strings.Split(frame, "\n") {
		if strings.HasPrefix(line, "event: ") {
			event = line[7:]
		} else if strings.HasPrefix(line, "data: ") {
			payload := line[6:]
			var v interface{}
			if err := json.Unmarshal([]byte(payload), &v); err == nil {
				data = v
			} else {
				data = payload
			}
		}
		// 其余行（id:/retry:/注释 ": ping"）忽略
	}
	return event, data
}

// ---------- 事件 → QQ 消息映射 ----------

type EventForwarder struct {
	thinkBuf    string
	textBuf     string
	textEmitted bool
}

// 喂一个 SSE 事件帧，返回要发的 QQ 消息列表（0..n 条）
func (f *EventForwarder) update(eventType string, data interface{}) []string {
	e, _ := data.(map[string]interface{})
	if e == nil {
		e = map[string]interface{}{}
	}
	switch eventType {
	case "delta":
		out := []string{}
		if s, ok := e["thinking"].(string); ok && s != "" {
			f.thinkBuf += s
		}
		if s, ok := e["text"].(string); ok && s != "" {
			// 正文开始 = thinking 结束边界：先把整段思考拆气泡发出
			if f.thinkBuf != "" {
				t := f.thinkBuf
				f.thinkBuf = ""
				for _, part := range splitText(t, thinkBubbleChars) {
					out = append(out, "[思考] "+part)
				}
			}
			f.textBuf += s
		}
		return out
	case "tool_call":
		out := f.flushAll()
		args := ""
		if e["args"] != nil {
			if b, err := json.Marshal(e["args"]); err == nil {
				args = string(b)
			}
		}
		name, _ := e["name"].(string)
		if name == "" {
			name = "?"
		}
		out = append(out, strings.TrimSpace("[工具] "+name+" "+jsslice(args, 300)))
		return out
	case "tool_result":
		out := f.flushAll()
		name, _ := e["name"].(string)
		if name == "" {
			name = "?"
		}
		content, _ := e["content"].(string)
		if content != "" {
			out = append(out, "[结果] "+name+"："+jsslice(content, 300))
		} else {
			out = append(out, "[结果] "+name)
		}
		return out
	case "finish":
		out := f.flushAll()
		// 全程无 delta（非流式兜底）：发 finish.reply
		if !f.textEmitted {
			if r, ok := e["reply"].(string); ok && strings.TrimSpace(r) != "" {
				out = append(out, strings.TrimSpace(r))
			}
		}
		return out
	case "error":
		// 出错前先把已攒的尾巴发出去
		out := f.flushAll()
		msg, _ := e["message"].(string)
		if msg == "" {
			msg = "未知错误"
		}
		out = append(out, "[出错] "+msg)
		return out
	case "stopped":
		// /stop 收尾发的是 stopped（非 finish）——同样 flush 尾巴
		return f.flushAll()
	default:
		return nil // run_start/run_msg/done/run_end/hello/bg_piggyback 等不转发
	}
}

// 回合收尾后重置 buffer（每个回合一份）
func (f *EventForwarder) reset() {
	f.thinkBuf = ""
	f.textBuf = ""
	f.textEmitted = false
}

func (f *EventForwarder) flushAll() []string {
	out := []string{}
	if f.thinkBuf != "" {
		for _, part := range splitText(f.thinkBuf, thinkBubbleChars) {
			out = append(out, "[思考] "+part)
		}
		f.thinkBuf = ""
	}
	if f.textBuf != "" {
		for _, part := range splitText(f.textBuf, textBubbleChars) {
			out = append(out, part)
		}
		f.textBuf = ""
		f.textEmitted = true
	}
	return out
}

// run_end 安全网：正常 finish/stopped 已 flush 时返回空
func (f *EventForwarder) tailFlush() []string {
	return f.flushAll()
}

// ---------- /events 常驻下行转发循环 ----------

type eventsLoop struct {
	url      string
	ch       *QQChannel
	target   string
	botID    string
	logf     func(string)
	stopping *atomic.Bool

	fwd EventForwarder

	mu              sync.Mutex
	lastSendAt      int64
	roundActive     bool
	delivered       bool
	lastEventAt     int64
	roundStartAt    int64
	historyBaseline int
	stuckStop       chan struct{}
}

func (el *eventsLoop) setStuckTimer(on bool) {
	el.mu.Lock()
	defer el.mu.Unlock()
	if on && el.stuckStop == nil {
		stop := make(chan struct{})
		el.stuckStop = stop
		go el.stuckLoop(stop)
	} else if !on && el.stuckStop != nil {
		close(el.stuckStop)
		el.stuckStop = nil
	}
}

func (el *eventsLoop) stuckLoop(stop chan struct{}) {
	tk := time.NewTicker(time.Duration(stuckPollMs) * time.Millisecond)
	defer tk.Stop()
	for {
		select {
		case <-stop:
			return
		case <-tk.C:
			el.mu.Lock()
			active, delivered := el.roundActive, el.delivered
			lastEvent, roundStart := el.lastEventAt, el.roundStartAt
			el.mu.Unlock()
			if !active || delivered {
				return
			}
			now := time.Now().UnixMilli()
			if now-lastEvent <= stuckSilenceMs {
				continue
			}
			if now-roundStart > stuckMaxMs {
				el.logf(fmt.Sprintf("静默兜底放弃（轮内 %ds 无收尾）", (now-roundStart)/1000))
				el.setStuckTimer(false)
				return
			}
			if el.deliverLostTail() {
				el.mu.Lock()
				el.delivered = true
				el.roundActive = false
				el.mu.Unlock()
				el.setStuckTimer(false)
			}
		}
	}
}

// 静默兜底：查 /history，若本轮已收尾但桥没收齐收尾帧，把最终回复补发给 QQ
func (el *eventsLoop) deliverLostTail() bool {
	base := strings.TrimRight(el.url, "/")
	client := &http.Client{Timeout: 15 * time.Second}
	hreq, _ := http.NewRequest("GET", base+"/history", nil)
	applyInstanceAuth(hreq, base)
	res, err := client.Do(hreq)
	if err != nil {
		return false
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return false
	}
	var j struct {
		Entries []struct {
			Role      string        `json:"role"`
			Content   *string       `json:"content"`
			ToolCalls []interface{} `json:"tool_calls"`
		} `json:"entries"`
	}
	if err := json.NewDecoder(res.Body).Decode(&j); err != nil {
		return false
	}
	// 无 tool_calls 的 assistant = 轮次最终回复（工具循环中途的 assistant 带 tool_calls）
	plain := 0
	lastContent := ""
	for i := range j.Entries {
		e := j.Entries[i]
		if e.Role == "assistant" && len(e.ToolCalls) == 0 {
			plain++
			if e.Content != nil {
				lastContent = *e.Content
			}
		}
	}
	el.mu.Lock()
	baseline := el.historyBaseline
	el.mu.Unlock()
	if plain <= baseline {
		return false // 本轮尚未收尾（LLM 真慢）
	}
	if strings.TrimSpace(lastContent) == "" {
		return true // 空回复（如强停轮）：视为已交付
	}
	for _, part := range splitText(lastContent, 3000) {
		el.sendWithGap(part, fmt.Sprintf("兜底补发失败（bot=%s）", el.ch.botID))
	}
	preview := strings.ReplaceAll(jsslice(lastContent, 80), "\n", " ")
	el.logf(fmt.Sprintf("静默兜底：已补发本轮回尾（%d 字，前 80：%s）", utf16len(lastContent), preview))
	return true
}

func countPlainAssistants(base string) int {
	client := &http.Client{Timeout: 15 * time.Second}
	hreq, _ := http.NewRequest("GET", base+"/history", nil)
	applyInstanceAuth(hreq, base)
	res, err := client.Do(hreq)
	if err != nil {
		return 0
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return 0
	}
	var j struct {
		Entries []struct {
			Role      string        `json:"role"`
			ToolCalls []interface{} `json:"tool_calls"`
		} `json:"entries"`
	}
	if err := json.NewDecoder(res.Body).Decode(&j); err != nil {
		return 0
	}
	n := 0
	for _, e := range j.Entries {
		if e.Role == "assistant" && len(e.ToolCalls) == 0 {
			n++
		}
	}
	return n
}

// 相邻消息至少隔 minSendGapMs（思考块本身 3~4s 一条，基本无感）
func (el *eventsLoop) sendWithGap(msg, failLabel string) {
	el.mu.Lock()
	gapWait := el.lastSendAt + minSendGapMs - time.Now().UnixMilli()
	el.mu.Unlock()
	if gapWait > 0 {
		time.Sleep(time.Duration(gapWait) * time.Millisecond)
	}
	if err := el.ch.sendTo(el.target, msg); err != nil {
		el.logf(failLabel + "：" + err.Error())
	}
	el.mu.Lock()
	el.lastSendAt = time.Now().UnixMilli()
	el.mu.Unlock()
}

// 25s 读看门狗：一次 read 与 25s 超时赛跑
func readChunkWithTimeout(r io.Reader, d time.Duration) ([]byte, error) {
	type result struct {
		b   []byte
		err error
	}
	ch := make(chan result, 1)
	go func() {
		buf := make([]byte, 16384)
		n, err := r.Read(buf)
		ch <- result{buf[:n], err}
	}()
	select {
	case res := <-ch:
		return res.b, res.err
	case <-time.After(d):
		return nil, fmt.Errorf("25s 无数据（疑似静默断线）")
	}
}

func (el *eventsLoop) subscribeOnce(traceCount *int, traceStart *time.Time) error {
	base := strings.TrimRight(el.url, "/")
	req, _ := http.NewRequest("GET", base+"/events", nil)
	applyInstanceAuth(req, base)
	req.Header.Set("Accept", "text/event-stream")
	client := &http.Client{} // 长连接，不设超时
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", res.StatusCode)
	}
	el.logf(fmt.Sprintf("已订阅 /events（bot=%s target=%s）", el.botID, el.target))
	buf := ""
	for {
		data, rerr := readChunkWithTimeout(res.Body, sseReadWatchdog)
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil // 服务端正常关流 → 立即重订（不记断线日志）
			}
			return rerr
		}
		if el.stopping.Load() {
			return nil
		}
		buf += string(data)
		rest, frames := takeSSEFrames(buf)
		buf = rest
		*traceCount += len(frames)
		now := time.Now()
		if now.Sub(*traceStart) >= 30*time.Second {
			el.logf(fmt.Sprintf("[TRACE] 30s 收到帧 %d 个，buf 残留 %d 字符", *traceCount, utf16len(buf)))
			*traceCount = 0
			*traceStart = now
		}
		for _, frame := range frames {
			event, data := parseSSEFrame(frame)
			if event == "run_start" || event == "hello" {
				el.fwd.reset()
				if event == "run_start" {
					el.mu.Lock()
					el.roundActive = true
					el.delivered = false
					el.roundStartAt = time.Now().UnixMilli()
					el.historyBaseline = countPlainAssistants(base) // 持锁：stuckLoop 并发读
					el.mu.Unlock()
					el.setStuckTimer(true)
				}
			}
			if event != "" {
				el.mu.Lock()
				el.lastEventAt = time.Now().UnixMilli() // 心跳（event=""）不算事件帧
				if event == "finish" || event == "stopped" {
					el.delivered = true
				}
				delivered := el.delivered
				el.mu.Unlock()
				if event == "run_end" {
					el.mu.Lock()
					el.roundActive = false
					el.mu.Unlock()
					el.setStuckTimer(false)
					// 安全网：run_end 到了但收尾没 flush → 把尾巴补发
					if !delivered {
						for _, msg := range el.fwd.tailFlush() {
							el.sendWithGap(msg, fmt.Sprintf("run_end 补发失败（bot=%s）", el.botID))
						}
					}
				}
			}
			for _, msg := range el.fwd.update(event, data) {
				el.sendWithGap(msg, fmt.Sprintf("转发失败（bot=%s %s）", el.botID, event))
			}
		}
	}
}

func (el *eventsLoop) run() {
	traceCount := 0
	traceStart := time.Now()
	for {
		if el.stopping.Load() {
			return
		}
		if err := el.subscribeOnce(&traceCount, &traceStart); err != nil {
			if el.stopping.Load() {
				return
			}
			el.logf(fmt.Sprintf("/events 断线（bot=%s %v），2s 后重连", el.botID, err))
			time.Sleep(eventsReconnect)
		} else if !el.stopping.Load() {
			// 干净关闭（服务端先断，如 200 后立即 EOF）：同样短睡，避免紧循环重连捶打服务端
			el.logf(fmt.Sprintf("/events 被服务端关闭（bot=%s），2s 后重连", el.botID))
			time.Sleep(eventsReconnect)
		}
	}
}

// instanceToken：按端口现取该实例的令牌（实例启动与每次换令牌都会写
// <数据目录根>/okhuman-<端口>/auth-token）。讲规则不讲配置：实例**生效的**数据目录是
// <根>/okhuman-<端口> 就成立（data.dir 会被自动追加 -<端口>）；根＝OKHUMAN_DATA_ROOT 环境变量 >
// config data_root，都没设就不猜；URL 要带显式端口。取不到返回空串 = 旧实例不鉴权，行为不变。
// dataRootForToken：上游实例数据目录根，由 loadConfig 定值——
// OKHUMAN_DATA_ROOT 环境变量优先，其次 config.json 的 data_root；都没设留空＝不猜。
var dataRootForToken = ""

func instanceToken(instanceURL string) (string, string) {
	root := os.Getenv("OKHUMAN_DATA_ROOT")
	if root == "" {
		root = dataRootForToken
	}
	if root == "" {
		return "", ""
	}
	u, err := url.Parse(strings.TrimSpace(instanceURL))
	if err != nil || u.Port() == "" {
		return "", ""
	}
	path := filepath.Join(root, "okhuman-"+u.Port(), "auth-token")
	b, err := os.ReadFile(path)
	if err != nil {
		return "", path
	}
	return strings.TrimSpace(string(b)), path
}

// applyInstanceAuth：发往实例的请求一律带上按端口现取的令牌（2026-12-25：实例侧只认 Bearer）。
// 每次现读文件，换令牌不用重启桥。
func applyInstanceAuth(req *http.Request, instanceURL string) {
	if tok, _ := instanceToken(instanceURL); tok != "" {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
}

// ---------- 上行转发 ----------

// QQ 消息 → 该 bot 绑定实例的 /enqueue（入队即返；事件走 /events 下行）
func makeOnStream(instanceURL, instanceID string, logf func(string)) func(string) error {
	return func(text string) error {
		base := strings.TrimRight(instanceURL, "/")
		b, _ := json.Marshal(map[string]string{"message": text})
		client := &http.Client{Timeout: 15 * time.Second}
		tok, tried := instanceToken(base)
		do := func(t string) (*http.Response, []byte, error) {
			req, _ := http.NewRequest("POST", base+"/enqueue", bytes.NewReader(b)) // body 每次重建：上一个请求已消费掉它
			req.Header.Set("Content-Type", "application/json")
			if t != "" {
				req.Header.Set("Authorization", "Bearer "+t)
			}
			res, err := client.Do(req)
			if err != nil {
				return nil, nil, err
			}
			defer res.Body.Close()
			body, _ := io.ReadAll(res.Body)
			return res, body, nil
		}
		res, body, err := do(tok)
		if err != nil {
			return err
		}
		if res.StatusCode == http.StatusUnauthorized {
			// 多半是实例那边换过令牌、而这份副本是换之前读的：重读一次，只重试一次。
			if fresh, p2 := instanceToken(base); fresh != "" && fresh != tok {
				tok, tried = fresh, p2
				if res2, body2, err2 := do(tok); err2 == nil {
					res, body = res2, body2
				} else {
					res, err = nil, err2
				}
			}
			if res == nil {
				return fmt.Errorf("实例 %s /enqueue 重试时连接失败：%v（试过的文件：%s）", instanceID, err, tried)
			}
		}
		var j struct {
			Queued   *bool   `json:"queued"`
			Position *int    `json:"position"`
			Error    *string `json:"error"`
		}
		_ = json.Unmarshal(body, &j)
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			detail := "（无错误详情）"
			if j.Error != nil && *j.Error != "" {
				detail = *j.Error
			}
			if res.StatusCode == http.StatusUnauthorized {
				return fmt.Errorf("实例 %s /enqueue 401：没带上对的实例令牌（试过的文件：%s；"+
					"数据目录不在那儿：设 OKHUMAN_DATA_ROOT，或在 config.json 设 data_root，或把实例 data.dir 归回 <根>/okhuman）", instanceID, tried)
			}
			return fmt.Errorf("实例 %s /enqueue %d：%s", instanceID, res.StatusCode, detail)
		}
		q := "?"
		if j.Queued != nil {
			q = strconv.FormatBool(*j.Queued)
		}
		p := "?"
		if j.Position != nil {
			p = strconv.Itoa(*j.Position)
		}
		logf(fmt.Sprintf("已入队 实例=%s（queued=%s pos=%s）：%s", instanceID, q, p, jsslice(text, 60)))
		return nil
	}
}

// ---------- QQ 侧控制指令（2026-10-18）----------

// agentCommandOf 识别整条消息是否为控制指令。必须整条 = 指令（"/stop 一下" 不算），
// 免得正常说话里带个 /stop 就误伤。返回规范名 stop / restart / clear / truncate。
// 单字母 /s /r /c /d 是 2026-12-14 主人要的简短版——门槛不变，仍必须整条恰好等于。
func agentCommandOf(text string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(text)) {
	case "/s", "/stop", "/停", "/停止", "/中断":
		return "stop", true
	case "/r", "/restart", "/reset", "/重开", "/重置":
		return "restart", true
	case "/c", "/clear", "/清附件", "/剥离附件", "/剥离":
		return "clear", true
	case "/d", "/丢弃", "/裁旧", "/硬截断":
		return "truncate", true
	}
	return "", false
}

// msgSenderID 抽发送者标识（user_openid 优先，逐级回退），用于指令白名单
func msgSenderID(m *qqMsg) string {
	if m.Author != nil && m.Author.UserOpenID != nil && *m.Author.UserOpenID != "" {
		return *m.Author.UserOpenID
	}
	if m.UserOpenID != nil && *m.UserOpenID != "" {
		return *m.UserOpenID
	}
	if m.Author != nil && m.Author.ID != nil && *m.Author.ID != "" {
		return *m.Author.ID
	}
	if m.ID != nil {
		return *m.ID
	}
	return ""
}

// commandAllowed 指令门控：总开关 + 可选白名单（空 = 该 bot 绑定的渠道内所有人可用；
// 渠道本身已在 handleMessage/handleC2CMessage 里按 channel_id / c2c:<openid> 过滤过）
func (c *QQChannel) commandAllowed(sender string) bool {
	if !c.shared.CommandsEnabled {
		return false
	}
	if len(c.shared.CommandOpenIDs) == 0 {
		return true
	}
	for _, o := range c.shared.CommandOpenIDs {
		if strings.EqualFold(strings.TrimSpace(o), sender) && sender != "" {
			return true
		}
	}
	return false
}

// handleAgentCommand 执行控制指令并把结果直接回给发送者：不进 agent、不入队、不发 ACK。
// target = 回复目标（频道 = channel_id，私聊 = "c2c:<openid>"）。返回是否已消费该消息。
func (c *QQChannel) handleAgentCommand(cmd, sender, target string) bool {
	if !c.commandAllowed(sender) {
		c.logf(fmt.Sprintf("控制指令被拒（cmd=%s sender=%s）：未启用或不在白名单", cmd, sender))
		_ = c.sendReplyFn(target, "控制指令未开放（本 bot 未启用，或你不在白名单里）。")
		return true
	}
	if c.onCommand == nil {
		c.logf("控制指令无处理器（onCommand 为空）")
		return true
	}
	reply, err := c.onCommand(cmd)
	if err != nil {
		c.logf(fmt.Sprintf("控制指令失败（cmd=%s）：%v", cmd, err))
		_ = c.sendReplyFn(target, "指令执行失败："+err.Error())
		return true
	}
	_ = c.sendReplyFn(target, reply)
	c.logf(fmt.Sprintf("控制指令完成（cmd=%s sender=%s）：%s", cmd, sender, jsslice(reply, 120)))
	return true
}

// queueSnap 实例 /queue 的快照（读失败返回零值，不影响主指令结果）
type queueSnap struct {
	running bool
	queued  int
	userSeq int
}

func queueSnapshot(base string) queueSnap {
	qreq, _ := http.NewRequest("GET", base+"/queue", nil)
	applyInstanceAuth(qreq, base)
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(qreq)
	if err != nil {
		return queueSnap{}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	var j struct {
		Running *bool    `json:"running"`
		Queued  []string `json:"queued"`
		UserSeq *int     `json:"user_seq"`
	}
	_ = json.Unmarshal(body, &j)
	q := queueSnap{queued: len(j.Queued)}
	if j.Running != nil {
		q.running = *j.Running
	}
	if j.UserSeq != nil {
		q.userSeq = *j.UserSeq
	}
	return q
}

// postAgentEndpoint 向实例发无 body 的 POST，返回解析后的 JSON（解析失败 = 空 map）与状态码
// ctxSnapshot 取实例 /status 的 context 计数（messages / msg_chars）。/hard-truncate 只回
// 中文 detail，QQ 文案要的是数字 → 前后各取一次自己算。取不到就当未知（文案退回保守说法）。
type ctxSnap struct {
	ok    bool
	msgs  int
	chars int
}

func ctxSnapshot(base string) ctxSnap {
	sreq, _ := http.NewRequest("GET", base+"/status", nil)
	applyInstanceAuth(sreq, base)
	res, err := (&http.Client{Timeout: 5 * time.Second}).Do(sreq)
	if err != nil {
		return ctxSnap{}
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	var j struct {
		Context struct {
			Messages *int `json:"messages"`
			MsgChars *int `json:"msg_chars"`
		} `json:"context"`
	}
	if json.Unmarshal(body, &j) != nil || j.Context.Messages == nil {
		return ctxSnap{}
	}
	s := ctxSnap{ok: true, msgs: *j.Context.Messages}
	if j.Context.MsgChars != nil {
		s.chars = *j.Context.MsgChars
	}
	return s
}

func postAgentEndpoint(url string, timeout time.Duration) (map[string]interface{}, int, error) {
	req, err := http.NewRequest("POST", url, nil)
	if err != nil {
		return nil, 0, err
	}
	applyInstanceAuth(req, url)
	res, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	j := map[string]interface{}{}
	if len(body) > 0 {
		_ = json.Unmarshal(body, &j)
	}
	return j, res.StatusCode, nil
}

func agentErrDetail(j map[string]interface{}) string {
	if v, ok := j["error"].(string); ok && strings.TrimSpace(v) != "" {
		return jsslice(strings.TrimSpace(v), 200)
	}
	return "（无错误详情）"
}

// makeOnCommand 控制指令 → 实例管理端点：
//
//	stop     → POST /stop          ：取消在飞 LLM 请求；若正在执行工具，本次工具跑完后在下次 LLM 调用前强停。
//	restart  → POST /reset         ：先停，再清未发消息队列/注入附件/后台任务，换会话（旧会话全文落盘）。
//	clear    → POST /strip-injects ：只把注入附件的侧车永久换成文本存根。
//	truncate → POST /hard-truncate ：先剥附件，再按 context.hard_trunc_chars 裁掉最旧（2026-12-14）。
//
// 文案里不带本机绝对路径（落盘路径只说"见实例日志/WebUI"）——QQ 是外部渠道。
func makeOnCommand(instanceURL, instanceID string, logf func(string)) func(string) (string, error) {
	return func(cmd string) (string, error) {
		base := strings.TrimRight(instanceURL, "/")
		switch cmd {
		case "stop":
			before := queueSnapshot(base)
			j, code, err := postAgentEndpoint(base+"/stop", 10*time.Second)
			if err != nil {
				return "", fmt.Errorf("实例 %s /stop 请求失败：%v", instanceID, err)
			}
			if code < 200 || code >= 300 {
				return "", fmt.Errorf("实例 %s /stop %d：%s", instanceID, code, agentErrDetail(j))
			}
			after := queueSnapshot(base)
			sb := &strings.Builder{}
			fmt.Fprintf(sb, "已中断 → 实例 %s（/stop %d）\n", instanceID, code)
			fmt.Fprintf(sb, "中断前：running=%v，待发消息 %d 条\n", before.running, before.queued)
			fmt.Fprintf(sb, "现在：running=%v，待发消息 %d 条\n", after.running, after.queued)
			sb.WriteString("已生成的部分保留进会话，不会丢。")
			if after.queued > 0 {
				fmt.Fprintf(sb, "队列里还有 %d 条，会接着开新轮——要一并清空发 /restart。", after.queued)
			}
			return sb.String(), nil
		case "restart":
			j, code, err := postAgentEndpoint(base+"/reset", 180*time.Second)
			if err != nil {
				// /reset 会等当前轮完全收尾（长工具在飞时可能很久）。超时 ≠ 没生效：
				// 请求已送达，实例会在当前轮结束后换会话。
				if ue, ok := err.(*url.Error); ok && ue.Timeout() {
					return "重置已送达实例 " + instanceID + "，但等当前轮收尾超过 180 秒" +
						"（可能有长工具在跑）。实例会在当前轮结束后完成换会话——" +
						"要立刻停掉在飞的先 /stop。", nil
				}
				return "", fmt.Errorf("实例 %s /reset 请求失败：%v", instanceID, err)
			}
			if code < 200 || code >= 300 {
				return "", fmt.Errorf("实例 %s /reset %d：%s", instanceID, code, agentErrDetail(j))
			}
			sess := "?"
			if v, ok := j["session"].(float64); ok {
				sess = strconv.Itoa(int(v))
			}
			after := queueSnapshot(base)
			sb := &strings.Builder{}
			fmt.Fprintf(sb, "已重置会话 → 实例 %s（/reset %d）：新会话 #%s\n", instanceID, code, sess)
			sb.WriteString("未发消息队列、注入附件、未完成后台任务已随会话清空。")
			if rec, ok := j["record"].(string); ok {
				if strings.TrimSpace(rec) == "" {
					sb.WriteString("\n旧会话为空，未落盘存档。")
				} else {
					n := -1
					if v, ok2 := j["record_msgs"].(float64); ok2 {
						n = int(v)
					}
					if n >= 0 {
						fmt.Fprintf(sb, "\n旧会话全文已落盘（%d 条消息，路径见实例日志与 WebUI）。", n)
					} else {
						sb.WriteString("\n旧会话全文已落盘（路径见实例日志与 WebUI）。")
					}
				}
			} else {
				sb.WriteString("\n（该实例版本不回报全文存档路径）")
			}
			if after.queued > 0 {
				fmt.Fprintf(sb, "\n注意：重置后又有 %d 条消息在队列里。", after.queued)
			}
			return sb.String(), nil
		case "clear":
			// 2026-11-24：QQ 里清附件 = 实例 /strip-injects（把注入附件的侧车**永久**回写成
			// 文本提示，之后的调用不再发原内容；只碰外部注入附件，不碰工具结果）。
			// count=0 有两种成因（没有附件 / 已被剥离过），文案分开说。
			j, code, err := postAgentEndpoint(base+"/strip-injects", 10*time.Second)
			if err != nil {
				return "", fmt.Errorf("实例 %s /strip-injects 请求失败：%v", instanceID, err)
			}
			if code < 200 || code >= 300 {
				return "", fmt.Errorf("实例 %s /strip-injects %d：%s", instanceID, code, agentErrDetail(j))
			}
			n, nf := 0, 0
			if v, ok := j["count"].(float64); ok {
				n = int(v)
			}
			if v, ok := j["failed"].([]interface{}); ok {
				nf = len(v)
			}
			sb := &strings.Builder{}
			if n > 0 {
				fmt.Fprintf(sb, "已剥离注入附件 → 实例 %s（/strip-injects %d）：%d 个\n", instanceID, code, n)
				sb.WriteString("之后的每次调用都不再发送这些附件的原内容。永久生效、不可撤销——要再看就得重新发一遍附件。")
			} else {
				fmt.Fprintf(sb, "实例 %s 没有可剥离的注入附件（/strip-injects %d）：本会话没有外部注入附件，或它们已被剥离过。\n", instanceID, code)
				sb.WriteString("没动任何东西。要清整段上下文发 /restart。")
			}
			if nf > 0 { // 失败明细带本机路径，不进 QQ；明细在实例日志
				fmt.Fprintf(sb, "\n另有 %d 个剥离失败，明细见实例日志。", nf)
			}
			return sb.String(), nil
		case "truncate":
			// 2026-12-14：QQ 里「直接丢弃」= 实例 POST /hard-truncate（先把注入附件永久换成文本存根，
			// 再按 context.hard_trunc_chars 裁掉最旧一批；不调 LLM、不生成总结）。实例只回 ok + 中文
			// detail（detail 里带本机存档路径），所以效果由 /status 前后计数说成数字，detail 只取首行
			//（那句只讲附件，不含路径）。run/drain 在飞时实例回 409 —— 与 /clear 不同，这里要说清。
			before := ctxSnapshot(base)
			j, code, err := postAgentEndpoint(base+"/hard-truncate", 15*time.Second)
			if err != nil {
				return "", fmt.Errorf("实例 %s /hard-truncate 请求失败：%v", instanceID, err)
			}
			if code == http.StatusConflict {
				return "实例 " + instanceID + " 这轮正在跑（或还在排空），现在不能直接丢弃：它会换掉会话结构。" +
					"等它结束，或先 /s 再发这条。", nil
			}
			if code < 200 || code >= 300 {
				return "", fmt.Errorf("实例 %s /hard-truncate %d：%s", instanceID, code, agentErrDetail(j))
			}
			after := ctxSnapshot(base)
			okResp, _ := j["ok"].(bool)
			sb := &strings.Builder{}
			fmt.Fprintf(sb, "已直接丢弃 → 实例 %s（/hard-truncate %d）\n", instanceID, code)
			if d, ok2 := j["detail"].(string); ok2 {
				if head := strings.SplitN(strings.TrimSpace(d), "\n", 2)[0]; head != "" {
					sb.WriteString(head + "\n") // 只转述讲附件那句；后面的存档路径不进 QQ
				}
			}
			cut := before.ok && after.ok && after.msgs < before.msgs
			switch {
			case cut:
				fmt.Fprintf(sb, "上下文：消息 %d → %d 条（少 %d 条），正文 %d → %d 字符\n",
					before.msgs, after.msgs, before.msgs-after.msgs, before.chars, after.chars)
				sb.WriteString("被裁原文已落盘（路径见实例日志与 WebUI）。注意那份存档里没有这些附件的原内容——侧车已被换成一行存根，要再看得重新发附件。")
			case okResp:
				sb.WriteString("最旧那半没裁动（会话比 context.hard_trunc_chars 还短就裁不动），这次做成的是剥附件。")
			default:
				sb.WriteString("没动任何东西：既没有可剥的注入附件，也没有可裁的最旧条目。要清整段发 /r。")
			}
			return sb.String(), nil
		default:
			return "", fmt.Errorf("未知指令：%s", cmd)
		}
	}
}

// ---------- 启动 ----------
// newGenToken：让位协议的持有令牌。绝不能用 PID 代替（PID 会被复用）。
func newGenToken() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%d-%d", os.Getpid(), time.Now().UnixNano())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// ---------- attach：把文件投进「我自己的」outbox（2026-11-11）----------
//
// 用法：okhuman-qq-bridge attach <文件> [--bot <app_id>] [--to <实例id>] [--dry-run]
//
// 为什么要有它：outbox 按 botAppID 分目录，而 app_id ↔ 实例 的映射本来就写在桥的 config 里。
// 以前 agent 要自己把 app_id 抄进路径（README 里甚至硬写过 app_id）——抄错 = 把图发进别人的
// 会话，而消息发出去收不回。这里按实例声明认人：OKHUMAN_SELF_URL（主程序
// internal/tools.SetSelfID 注入，与 agent-wire / view_image 同一个身份来源）→ 匹配
// instances[].url → 取 bots[].instance 等于我的那条。优先级：--bot/--to 显式 > 声明；
// 认不出不猜（报错退出，不落文件）。
// 落盘走「先写 outbox/.staging/ 再 rename 进 bot 目录」：watcher 每 2s 只扫 bot 目录，
// 直接 cp 大文件可能被半截拾取（rename 在同一文件系统内是原子的）。
func qqNorm(s string) string { return strings.TrimRight(strings.TrimSpace(s), "/") }

func botIDs(bs []BotCfg) string {
	out := []string{}
	for _, b := range bs {
		out = append(out, fmt.Sprintf("%s(渠道 %s)", b.AppID, b.ChannelID))
	}
	return strings.Join(out, "、")
}

// cmdOutbox：列出各 bot 的待发文件（只读：不起服务、不碰租约）。
// 「列出来是空的」≠「已发出」——发出的凭证只有日志行「文件已发：<name>」。
func cmdOutbox(cfg *BridgeConfig, args []string) int {
	outRoot := filepath.Join(cfg.Shared.DataDir, "channels", "qq", "outbox")
	ds, err := os.ReadDir(outRoot)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读不到 outbox（%s）：%v\n", outRoot, err)
		return 1
	}
	n := 0
	for _, d := range ds {
		if !d.IsDir() {
			continue
		}
		fs, _ := os.ReadDir(filepath.Join(outRoot, d.Name()))
		for _, f := range fs {
			if f.IsDir() || f.Name() == ".staging" {
				continue
			}
			info, ierr := f.Info()
			sz := int64(-1)
			if ierr == nil {
				sz = info.Size()
			}
			fmt.Printf("%s/%s  %d 字节\n", d.Name(), f.Name(), sz)
			n++
		}
	}
	fmt.Printf("待投递 %d 个（0 = 没有卡着的文件；是否已发出只看日志行「文件已发：<name>」）\n", n)
	return 0
}

// leaseAge：bridge.gen 的 mtime 距今多久＝"上一个持有者还在不在做工"。
func leaseAge(path string) (time.Duration, error) {
	st, err := os.Stat(path)
	if err != nil {
		return 0, err
	}
	return time.Since(st.ModTime()), nil
}

func cmdAttach(cfg *BridgeConfig, args []string) int {
	var file, botWant, instWant string
	dry := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--bot" || a == "--to" {
			if i+1 >= len(args) {
				fmt.Fprintf(os.Stderr, "%s 需要参数\n", a)
				return 2
			}
			if a == "--bot" {
				botWant = args[i+1]
			} else {
				instWant = args[i+1]
			}
			i++
			continue
		}
		if a == "--dry-run" {
			dry = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			fmt.Fprintf(os.Stderr, "未知参数：%s\n用法：okhuman-qq-bridge attach <文件> [--bot <app_id>] [--to <实例id>] [--dry-run]\n", a)
			return 2
		}
		if file != "" {
			fmt.Fprintln(os.Stderr, "只接受一个文件参数")
			return 2
		}
		file = a
	}
	if file == "" {
		fmt.Fprintln(os.Stderr, "用法：okhuman-qq-bridge attach <文件> [--bot <app_id>] [--to <实例id>] [--dry-run]")
		return 2
	}
	if !cfg.Shared.Enabled {
		fmt.Fprintln(os.Stderr, "config 里 shared.enabled=false：没有桥在跑，投了也没人发")
		return 2
	}
	// 我是哪个实例
	if instWant == "" {
		self := qqNorm(os.Getenv("OKHUMAN_SELF_URL"))
		if self == "" {
			fmt.Fprintln(os.Stderr, "认不出我自己：没有 OKHUMAN_SELF_URL，也没有 --to/--bot —— 不猜（猜错就发进别人的会话，收不回）")
			return 2
		}
		for _, in := range cfg.Instances {
			if qqNorm(in.URL) == self {
				instWant = in.ID
				break
			}
		}
		if instWant == "" {
			fmt.Fprintf(os.Stderr, "OKHUMAN_SELF_URL=%s 不在 config.instances 里。已配的实例：", self)
			for _, in := range cfg.Instances {
				fmt.Fprintf(os.Stderr, " %s=%s", in.ID, in.URL)
			}
			fmt.Fprintln(os.Stderr)
			return 2
		}
	}
	// 我的 bot
	byInst := []BotCfg{}
	for _, b := range cfg.Bots {
		if b.Instance == instWant {
			byInst = append(byInst, b)
		}
	}
	chosen := ""
	if botWant != "" {
		found := false
		for _, b := range cfg.Bots {
			if b.AppID == botWant {
				found = true
				if b.Instance != instWant {
					fmt.Fprintf(os.Stderr, "bot %s 绑的是实例 %s，不是 %s——要发给它请用 --to %s，或去掉 --bot 用我自己的实例\n", botWant, b.Instance, instWant, b.Instance)
					return 2
				}
			}
		}
		if !found {
			fmt.Fprintf(os.Stderr, "config.bots 里没有 bot %s。实例 %s 的 bot：%s\n", botWant, instWant, botIDs(byInst))
			return 2
		}
		chosen = botWant
	} else if len(byInst) == 0 {
		fmt.Fprintf(os.Stderr, "实例 %s 没配 bot（config.bots[].instance 加一条才能投递）\n", instWant)
		return 2
	} else if len(byInst) > 1 {
		fmt.Fprintf(os.Stderr, "实例 %s 配了 %d 个 bot，必须用 --bot 指定一个：%s\n", instWant, len(byInst), botIDs(byInst))
		return 2
	} else {
		chosen = byInst[0].AppID
	}
	ch := BotCfg{}
	for _, b := range cfg.Bots {
		if b.AppID == chosen {
			ch = b
		}
	}
	st, err := os.Stat(file)
	if err != nil || !st.Mode().IsRegular() {
		fmt.Fprintf(os.Stderr, "文件读不到：%s\n", file)
		return 1
	}
	outRoot := filepath.Join(cfg.Shared.DataDir, "channels", "qq", "outbox")
	dir := filepath.Join(outRoot, chosen)
	base := filepath.Base(file)
	if dry {
		fmt.Printf("（dry-run）将投递：%s（%d 字节）→ bot %s（实例 %s，渠道 %s）→ 目录 %s\n", file, st.Size(), chosen, ch.Instance, ch.ChannelID, dir)
		return 0
	}
	tmpDir := filepath.Join(outRoot, ".staging")
	if err := os.MkdirAll(tmpDir, 0755); err != nil {
		fmt.Fprintf(os.Stderr, "建暂存目录失败：%v\n", err)
		return 1
	}
	data, err := os.ReadFile(file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "读文件失败：%v\n", err)
		return 1
	}
	tmp := filepath.Join(tmpDir, fmt.Sprintf("%s.%d", base, time.Now().UnixNano()))
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		fmt.Fprintf(os.Stderr, "写暂存失败：%v\n", err)
		return 1
	}
	dest := filepath.Join(dir, base)
	if _, err := os.Stat(dest); err == nil { // 同名不覆盖：加后缀，免得把还没发的顶掉
		dest = filepath.Join(dir, fmt.Sprintf("%s.%d%s", base[:len(base)-len(filepath.Ext(base))], time.Now().Unix(), filepath.Ext(base)))
	}
	if err := os.MkdirAll(dir, 0755); err != nil {
		os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "建 outbox 目录失败：%v\n", err)
		return 1
	}
	if err := os.Rename(tmp, dest); err != nil {
		os.Remove(tmp)
		fmt.Fprintf(os.Stderr, "投递失败（未进 outbox）：%v\n", err)
		return 1
	}
	fmt.Printf("已投递：%s（%d 字节）→ bot %s（实例 %s，渠道 %s）→ %s。发送由运行中的桥完成（2s 轮询）；成功归档 sent/，失败留原位下轮重试。\n",
		file, st.Size(), chosen, ch.Instance, ch.ChannelID, dest)
	return 0
}

func main() {
	root := pluginRoot()
	cfg, err := loadConfig(root)
	if err != nil {
		fmt.Fprintln(os.Stderr, err.Error())
		os.Exit(1)
	}
	// 子命令：attach = 把文件投进「我自己的」outbox（不起服务也能用，见 cmdAttach）
	if len(os.Args) > 1 && os.Args[1] == "attach" {
		os.Exit(cmdAttach(cfg, os.Args[2:]))
	}
	if len(os.Args) > 1 && os.Args[1] == "outbox" {
		os.Exit(cmdOutbox(cfg, os.Args[2:]))
	}
	// 未知的位置参数＝打错命令，不等于"我要起一个桥"（12-08：`okhuman-qq-bridge outbox` 一路走到让位，
	// 把自启单元里在跑的桥挤得退 0 退出且不会被拉起，那份待发文件压了 10 分钟没人发）。
	if len(os.Args) > 1 && !strings.HasPrefix(os.Args[1], "-") {
		fmt.Fprintf(os.Stderr, "未知子命令：%s（可用：attach <文件> | outbox | 无参数=起服务；要接管已在跑的桥加 --takeover）\n", os.Args[1])
		os.Exit(2)
	}
	if !cfg.Shared.Enabled {
		fmt.Println("[qq-bridge] shared.enabled=false，桥不启动（配置 enabled 为 true 启用）")
		os.Exit(0)
	}
	// 单实例 = 让位（lease），不判活：本进程只自证"当前持有令牌的是不是我"。
	// 令牌随机、不落 PID —— 旧实现（O_EXCL 锁 + /proc/<pid> 判活）会因 PID 复用把陈旧锁永远判成"别人在跑"。
	// 新桥写令牌即接管，旧桥在下面的让位看门狗里自己退 0（退 0 不触发 systemd Restart）。
	genPath := filepath.Join(cfg.Shared.DataDir, "channels", "qq", "bridge.gen")
	os.MkdirAll(filepath.Dir(genPath), 0755)
	myGen := newGenToken()
	// **默认不抢占**（主人 2026-12-08：已经有桥在跑就不许再起一个去挤它）。判活靠心跳：持有者每次
	// 看门狗自检都重写 bridge.gen，它的 mtime 就是心跳；超过 leaseDead 没心跳才当没人在做工。
	// 要主动接管：--takeover 或 QQ_BRIDGE_TAKEOVER=1（旧桥仍在，会自己让位退 0）。
	takeover := os.Getenv("QQ_BRIDGE_TAKEOVER") == "1"
	for _, a := range os.Args[1:] {
		if a == "--takeover" {
			takeover = true
		}
	}
	const leaseDead = 6 * time.Second
	if _, serr := os.Stat(genPath); serr == nil && !takeover {
		for try := 0; try < 5; try++ { // 常驻 restart 时旧桥正在退场：等它心跳停（最多 10s）再接，不算抢占
			if age, aerr := leaseAge(genPath); aerr != nil || age > leaseDead {
				break
			}
			if try == 0 {
				fmt.Printf("[qq-bridge] 已有一个桥持有 bridge.gen → 先等它退场（最多 10s），它还在做工我就不起\n")
			}
			time.Sleep(2 * time.Second)
		}
		if age, aerr := leaseAge(genPath); aerr == nil && age <= leaseDead {
			fmt.Fprintf(os.Stderr, "[qq-bridge] 另一个桥正在做工（心跳 %s 前）→ 不抢占，退出。要接管加 --takeover；要换掉常驻那个用 systemctl --user restart <本机桥 unit>\n", age.Round(time.Second))
			os.Exit(3)
		}
	}
	writeGen := func() {
		tmp := genPath + ".tmp"
		if err := os.WriteFile(tmp, []byte(myGen+"\n"), 0644); err != nil {
			fmt.Fprintf(os.Stderr, "[qq-bridge] bridge.gen 写入失败（不阻塞启动）：%v\n", err)
			return
		}
		if err := os.Rename(tmp, genPath); err != nil {
			fmt.Fprintf(os.Stderr, "[qq-bridge] bridge.gen 原子替换失败（不阻塞启动）：%v\n", err)
		}
	}
	writeGen()
	validBots := []BotCfg{}
	for _, b := range cfg.Bots {
		if b.AppID != "" && b.ClientSecret != "" {
			validBots = append(validBots, b)
		}
	}
	if len(validBots) == 0 {
		fmt.Fprintln(os.Stderr, "config.json bots[] 无有效 bot（每个需 app_id + client_secret，可选 channel_id / instance / max_msgs_per_min）")
		os.Exit(1)
	}
	// c2c msg_seq 的恢复在让位完成后（见下方 leaseWatchdog）：早读会读到旧桥未落的尾值 → 新桥会重复用号

	logf := func(m string) {
		// TS 版 new Date().toISOString().slice(11,19) = UTC 时
		fmt.Printf("[%s] [qq-bridge] %s\n", time.Now().UTC().Format("15:04:05"), m)
	}

	// 让位看门狗（2s）：令牌被别人持有 → 立即退出，不再转发。文件被删/读不到 → 重新持有（自愈）。
	leaseTick := 2 * time.Second
	go func() {
		for {
			time.Sleep(leaseTick)
			b, rerr := os.ReadFile(genPath)
			if rerr != nil {
				writeGen()
				continue
			}
			if strings.TrimSpace(string(b)) == myGen {
				writeGen() // 心跳：mtime＝"我还在做工"，别人靠它判断能不能起新桥
				continue
			}
			logf("bridge.gen 已被新一代持有 → 让位退出（本进程停止转发与 msg_seq 取号）")
			os.Exit(0)
		}
	}()
	// 先让旧桥退场（它最多 leaseTick 后退出），再取号/连网关：把双写者窗口关在启动阶段
	time.Sleep(leaseTick + time.Second)

	// c2c msg_seq 从盘上恢复（QQ 要求单调递增）
	c2cSeqFile = filepath.Join(cfg.Shared.DataDir, "channels", "qq", "msg_seq")
	if data, err := os.ReadFile(c2cSeqFile); err == nil {
		if n, perr := strconv.Atoi(strings.TrimSpace(string(data))); perr == nil && n > 0 {
			c2cMsgSeq = n
		}
	}

	urlOfInstance := func(instanceID string) string {
		for _, i := range cfg.Instances {
			if i.ID == instanceID {
				return i.URL
			}
		}
		return cfg.Instances[0].URL
	}

	stopping := &atomic.Bool{}
	var started []*QQChannel
	for _, bot := range validBots {
		instanceID := bot.Instance
		if instanceID == "" {
			instanceID = "default"
		}
		instURL := urlOfInstance(instanceID)
		botID := bot.AppID
		ch := NewQQChannel(cfg.Shared, bot, cfg.Shared.DataDir,
			makeOnStream(instURL, instanceID, logf),
			makeOnCommand(instURL, instanceID, logf),
			func(m string) { logf("[bot=" + botID + "] " + m) })
		started = append(started, ch)
		go func(ch *QQChannel, instanceID, instURL string) {
			if err := ch.start(); err != nil {
				logf(fmt.Sprintf("启动失败（bot=%s）：%v", ch.botID, err))
			} else {
				logf(fmt.Sprintf("已连接（bot=%s → 实例=%s %s）", ch.botID, instanceID, instURL))
			}
		}(ch, instanceID, instURL)
		// 下行：bot 配了转发目标才起 /events 循环
		target := strings.TrimSpace(bot.ChannelID)
		if target != "" {
			go (&eventsLoop{url: instURL, ch: ch, target: target, botID: botID, logf: logf, stopping: stopping}).run()
		} else {
			logf(fmt.Sprintf("bot=%s 未配 channel_id，/events 下行循环不启动（上行仍入队）", botID))
		}
	}
	if len(started) == 0 {
		logf("无有效 bot，退出")
		os.Exit(1)
	}
	ids := make([]string, len(cfg.Instances))
	for i, inst := range cfg.Instances {
		ids[i] = inst.ID
	}
	logf(fmt.Sprintf("桥已启动：%d 个 bot → %d 个实例（%s；流式下行 /events；token 缓存 <%s/channels/qq/tokens/>)",
		len(started), len(cfg.Instances), strings.Join(ids, ","), cfg.Shared.DataDir))

	// 2026-09-24 outbox 手动投递：cp <文件> <DataDir>/channels/qq/outbox/<botAppID>/ = 向该 bot 的 c2c
	// 渠道明确发一条媒体消息（不扫聊天文本，谁放进来谁负责）。发送成功 → 删掉原文件不留档；失败 → 留在原位下轮重试。
	outboxRoot := filepath.Join(cfg.Shared.DataDir, "channels", "qq", "outbox")
	os.MkdirAll(outboxRoot, 0755)
	for _, ch := range started {
		if !strings.HasPrefix(ch.bot.ChannelID, "c2c:") {
			continue
		}
		dir := filepath.Join(outboxRoot, ch.botID)
		go func(ch *QQChannel, dir, botID string) {
			tk := time.NewTicker(2 * time.Second)
			defer tk.Stop()
			for range tk.C {
				entries, err := os.ReadDir(dir)
				if err != nil {
					continue
				}
				for _, e := range entries {
					if e.IsDir() || !e.Type().IsRegular() {
						continue
					}
					p := filepath.Join(dir, e.Name())
					token, terr := ch.ensureToken(false)
					if terr != nil {
						logf(fmt.Sprintf("[bot=%s] outbox 暂缓（token 不可用，下轮重试）：%v", botID, terr))
						break
					}
					if ch.sendFileMessage(ch.bot.ChannelID, p, token.value) {
						// 发完即删（2026-11-12）。原先归档 sent/：到 11-12 已积 475 个 / 730MB，没有任何
						// retention，只增不减。QQ 那边这条消息本来就留着；要留档请在 attach 前自己存一份。
						if rerr := os.Remove(p); rerr != nil {
							logf(fmt.Sprintf("[bot=%s] 已发出但删不掉（下轮会再发一遍）：%v", botID, rerr))
						} else {
							logf(fmt.Sprintf("[bot=%s] outbox 投递完成并删除：%s", botID, e.Name()))
						}
					}
				}
			}
		}(ch, dir, ch.botID)
	}
	logf(fmt.Sprintf("outbox 就绪：cp <文件> %s/<botAppID>/ = 一次手动媒体投递（发完即删，不留档）；入站收件口按实例分：/tmp/qq-inbox/<实例 id>（自动清 1 天前的）", outboxRoot))

	// 常驻：QQChannel 内部自重连/重认证；SIGINT 优雅收尾
	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	for s := range sigCh {
		if tok, rerr := os.ReadFile(genPath); rerr == nil && strings.TrimSpace(string(tok)) == myGen {
			os.Remove(genPath) // 退场就放下令牌：常驻 restart 时新桥不用等心跳过期
		}
		if s == syscall.SIGTERM {
			os.Exit(0)
		}
		if stopping.Swap(true) {
			continue
		}
		logf("收到 SIGINT，关闭所有 WS…")
		for _, ch := range started {
			ch.stop()
		}
		os.Exit(0)
	}
}

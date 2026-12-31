package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// alarm — 独立闹钟 daemon
// 独立进程：到点本地响铃（wav / 本地 TTS），不依赖 LLM。agent 只经 HTTP API 设置。

// ---------- 配置 ----------

type Config struct {
	Listen        string `json:"listen"`
	RingSeconds   int    `json:"ring_seconds"`
	MissWindowMin *int   `json:"miss_window_min"` // 省略＝默认 15；显式 0＝不补响
	TTSURL        string `json:"tts_url"`         // "off" = 禁用 TTS
	DataFile      string `json:"data_file"`
	SoundDir      string `json:"sound_dir"`
}

// defaultListenPort：插件默认端口（config 的 listen 覆盖）
const defaultListenPort = 8610

// defaultMissWindowMin：补响窗口默认（分钟）；显式 0＝不补响，与省略不同义（同 cron catchup_max 的处理）
const defaultMissWindowMin = 15

func loadConfig(base string) (Config, error) {
	p := filepath.Join(base, "config.json")
	b, err := os.ReadFile(p)
	if err != nil {
		return Config{}, fmt.Errorf("config.json 不存在（%s）：照本目录 config.json.example 复制为 config.json 并填值——缺配置不用默认配置", p)
	}
	var c Config
	if err := json.Unmarshal(b, &c); err != nil {
		return Config{}, fmt.Errorf("config.json 解析失败: %v", err)
	}
	cfg := Config{
		Listen:      ":" + strconv.Itoa(defaultListenPort),
		RingSeconds: 120,
		DataFile:    "data/alarms.json",
		SoundDir:    "sounds",
		// TTSURL 无默认：config 不设即禁用 TTS（resolveSound 把空当 "off"）
	}
	if c.Listen != "" {
		cfg.Listen = c.Listen
	}
	if c.RingSeconds > 0 {
		cfg.RingSeconds = c.RingSeconds
	}
	mw := defaultMissWindowMin
	if c.MissWindowMin != nil {
		if *c.MissWindowMin < 0 {
			return Config{}, fmt.Errorf("miss_window_min 需为不小于 0 的整数（分钟）：0＝不补响，与省略不同义")
		}
		mw = *c.MissWindowMin
	}
	cfg.MissWindowMin = &mw
	cfg.TTSURL = c.TTSURL
	if c.DataFile != "" {
		cfg.DataFile = c.DataFile
	}
	if c.SoundDir != "" {
		cfg.SoundDir = c.SoundDir
	}
	return cfg, nil
}

// ---------- 闹钟模型 ----------

type Alarm struct {
	ID      string     `json:"id"`
	At      string     `json:"at"` // "HH:MM" 或 "2006-01-02T15:04"；cron 可空
	Repeat  string     `json:"repeat"`
	Cron    string     `json:"cron,omitempty"`
	Sound   string     `json:"sound"`
	Label   string     `json:"label,omitempty"`
	Status  string     `json:"status"` // active | done | missed
	Created time.Time  `json:"created"`
	Snoozed *time.Time `json:"snooze_until,omitempty"`
	// LastHandledAt：最后一次已处理（响/贪睡响/补响/missed/skip）的排定点；
	// 启动补响据此跳过已消费的时点，防止重启二次响铃
	LastHandledAt *time.Time `json:"lastHandledAt,omitempty"`
	next          time.Time  `json:"-"`
}

type Store struct {
	mu      sync.Mutex
	cfg     Config
	base    string
	dbPath  string
	logF    *os.File
	logMu   sync.Mutex
	alarms  map[string]*Alarm
	plays   []playRec
	ringing map[string]bool // id → 铃声正在播（含 stopPlays 后到 goroutine 退出前的窗口）
}

type playRec struct {
	id  string
	cmd *exec.Cmd
}

// saveLocked：调用方须持有 s.mu
func (s *Store) saveLocked() {
	list := make([]*Alarm, 0, len(s.alarms))
	for _, a := range s.alarms {
		list = append(list, a)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].ID < list[j].ID })
	b, _ := json.MarshalIndent(list, "", "  ")
	if err := os.WriteFile(s.dbPath+".tmp", b, 0644); err == nil {
		os.Rename(s.dbPath+".tmp", s.dbPath)
	}
}

func (s *Store) flog(kind, detail string) {
	line := fmt.Sprintf("%s %-12s %s", time.Now().Format("2006-01-02T15:04:05"), kind, detail)
	s.logMu.Lock()
	if s.logF != nil {
		s.logF.WriteString(line + "\n")
	}
	s.logMu.Unlock()
	log.Print(line)
}

// ---------- 时间解析 ----------

var (
	reHM = regexp.MustCompile(`^([01]?\d|2[0-3]):([0-5]\d)$`)
	reDT = regexp.MustCompile(`^(\d{4})-(\d{1,2})-(\d{1,2})[T ]([01]?\d|2[0-3]):([0-5]\d)(:([0-5]\d))?$`)
)

func parseDateTime(s string) (time.Time, error) {
	m := reDT.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, fmt.Errorf("时间格式应为 2026-12-18T07:00，实际: %s", s)
	}
	n := func(i int) int {
		v, _ := strconv.Atoi(m[i])
		return v
	}
	sec := 0
	if m[6] != "" {
		sec = n(7)
	}
	return time.Date(n(1), time.Month(n(2)), n(3), n(4), n(5), sec, 0, time.Local), nil
}

func parseHM(s string) (int, int) {
	m := reHM.FindStringSubmatch(s)
	h, _ := strconv.Atoi(m[1])
	mi, _ := strconv.Atoi(m[2])
	return h, mi
}

// ---------- cron（5 段：分 时 日 月 周） ----------

type cronField struct {
	mask [64]bool
	star bool
}

type cronExpr struct {
	min, hour, dom, mon, dow cronField
}

func parseCronField(s string, lo, hi int) (cronField, error) {
	var f cronField
	f.star = (s == "*")
	for _, part := range strings.Split(s, ",") {
		step := 1
		if i := strings.Index(part, "/"); i >= 0 {
			st, err := strconv.Atoi(part[i+1:])
			if err != nil || st < 1 {
				return f, fmt.Errorf("步长无效: %s", part)
			}
			step = st
			part = part[:i]
		}
		var a, b int
		switch {
		case part == "*":
			a, b = lo, hi
		case strings.Contains(part, "-"):
			ab := strings.SplitN(part, "-", 2)
			av, e1 := strconv.Atoi(ab[0])
			bv, e2 := strconv.Atoi(ab[1])
			if e1 != nil || e2 != nil || av < lo || bv > hi || av > bv {
				return f, fmt.Errorf("区间无效: %s", part)
			}
			a, b = av, bv
		default:
			v, e := strconv.Atoi(part)
			if e != nil || v < lo || v > hi {
				return f, fmt.Errorf("数值无效: %s", part)
			}
			a, b = v, v
		}
		for v := a; v <= b; v += step {
			f.mask[v] = true
		}
	}
	return f, nil
}

func parseCron(s string) (*cronExpr, error) {
	p := strings.Fields(s)
	if len(p) != 5 {
		return nil, fmt.Errorf("cron 需要 5 段（分 时 日 月 周），实际 %d 段", len(p))
	}
	var c cronExpr
	var err error
	if c.min, err = parseCronField(p[0], 0, 59); err != nil {
		return nil, err
	}
	if c.hour, err = parseCronField(p[1], 0, 23); err != nil {
		return nil, err
	}
	if c.dom, err = parseCronField(p[2], 1, 31); err != nil {
		return nil, err
	}
	if c.mon, err = parseCronField(p[3], 1, 12); err != nil {
		return nil, err
	}
	dowF, err := parseCronField(p[4], 0, 7)
	if err != nil {
		return nil, err
	}
	c.dow.star = dowF.star
	for v := 0; v <= 7; v++ {
		if dowF.mask[v] {
			c.dow.mask[v%7] = true
		}
	}
	return &c, nil
}

func (c *cronExpr) match(t time.Time) bool {
	if !c.min.mask[t.Minute()] || !c.hour.mask[t.Hour()] || !c.mon.mask[int(t.Month())] {
		return false
	}
	domM := c.dom.mask[t.Day()]
	dowM := c.dow.mask[int(t.Weekday())] // Go: 周日=0
	if !c.dom.star && !c.dow.star {
		return domM || dowM // vixie 语义：两字段都受限时取 OR
	}
	return domM && dowM
}

// ---------- 下次/上次触发时间 ----------

func (s *Store) computeNext(a *Alarm, after time.Time) time.Time {
	switch a.Repeat {
	case "once":
		t, err := parseDateTime(a.At)
		if err == nil && t.After(after) {
			return t
		}
		return time.Time{}
	case "daily", "weekdays":
		h, m := parseHM(a.At)
		t := time.Date(after.Year(), after.Month(), after.Day(), h, m, 0, 0, after.Location())
		if !t.After(after) {
			t = t.Add(24 * time.Hour)
		}
		if a.Repeat == "weekdays" {
			for wd := t.Weekday(); wd == time.Saturday || wd == time.Sunday; wd = t.Weekday() {
				t = t.Add(24 * time.Hour)
			}
		}
		return t
	case "cron":
		c, err := parseCron(a.Cron)
		if err != nil {
			return time.Time{}
		}
		t := after.Truncate(time.Minute).Add(time.Minute)
		limit := after.AddDate(5, 0, 0)
		for t.Before(limit) {
			if c.match(t) {
				return t
			}
			t = t.Add(time.Minute)
		}
		return time.Time{}
	}
	return time.Time{}
}

func (s *Store) prevFire(a *Alarm, before time.Time) time.Time {
	switch a.Repeat {
	case "once":
		t, err := parseDateTime(a.At)
		if err == nil && t.Before(before) {
			return t
		}
		return time.Time{}
	case "daily", "weekdays":
		h, m := parseHM(a.At)
		t := time.Date(before.Year(), before.Month(), before.Day(), h, m, 0, 0, before.Location())
		for i := 0; i < 8; i++ {
			ok := t.Before(before)
			if a.Repeat == "weekdays" {
				ok = ok && t.Weekday() != time.Saturday && t.Weekday() != time.Sunday
			}
			if ok {
				return t
			}
			t = t.Add(-24 * time.Hour)
		}
		return time.Time{}
	case "cron":
		c, err := parseCron(a.Cron)
		if err != nil {
			return time.Time{}
		}
		t := before.Truncate(time.Minute)
		limit := before.AddDate(0, -5, 0)
		for t.After(limit) {
			if c.match(t) {
				return t
			}
			t = t.Add(-time.Minute)
		}
		return time.Time{}
	}
	return time.Time{}
}

// ---------- 铃声 ----------

func (s *Store) resolveSound(a *Alarm) (string, bool) {
	// 返回 (可播放路径, 是否TTS)
	def := filepath.Join(s.base, s.cfg.SoundDir, "default.wav")
	ensureDefault := func() string {
		if _, err := os.Stat(def); err != nil {
			synthesizeDefaultSound(def)
		}
		return def
	}
	switch {
	case a.Sound == "" || a.Sound == "default":
		return ensureDefault(), false
	case strings.HasPrefix(a.Sound, "tts:"):
		text := strings.TrimPrefix(a.Sound, "tts:")
		if s.cfg.TTSURL == "" || strings.EqualFold(s.cfg.TTSURL, "off") {
			return ensureDefault(), false
		}
		if p, ok := fetchTTS(s.cfg.TTSURL, text, filepath.Join(s.base, "data", "tts_"+a.ID+".wav")); ok {
			return p, true
		}
		log.Printf("TTS 合成失败，回退默认铃声: %s", text)
		return ensureDefault(), false
	default:
		p := a.Sound
		if !strings.HasPrefix(p, "/") {
			p = filepath.Join(s.base, p)
		}
		return p, false
	}
}

func fetchTTS(base, text, out string) (string, bool) {
	u := base + "?" + url.Values{"text": {text}, "format": {"wav"}}.Encode()
	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Get(u)
	if err != nil {
		log.Printf("tts 请求失败: %v", err)
		return "", false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		log.Printf("tts http %d", resp.StatusCode)
		return "", false
	}
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", false
	}
	if len(b) > 1 && b[0] == '{' { // 有的协议返回 {"path":...}
		var j struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(b, &j) == nil && j.Path != "" {
			if _, err := os.Stat(j.Path); err == nil {
				return j.Path, true
			}
		}
		return "", false
	}
	if err := os.WriteFile(out, b, 0644); err != nil {
		return "", false
	}
	return out, true
}

func shQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'"
}

func (s *Store) play(id, path string, tts bool) {
	var cmd *exec.Cmd
	if tts {
		if p, err := exec.LookPath("ffplay"); err == nil {
			cmd = exec.Command(p, "-nodisp", "-autoexit", "-loglevel", "quiet", path)
		} else if p, err := exec.LookPath("paplay"); err == nil {
			cmd = exec.Command(p, "-q", path)
		} else {
			s.flog("no-player", "ffplay/paplay 均不存在，铃声静音")
			return
		}
	} else {
		var inner string
		if _, err := exec.LookPath("ffplay"); err == nil {
			inner = "ffplay -nodisp -autoexit -loglevel quiet " + shQuote(path)
		} else if _, err := exec.LookPath("paplay"); err == nil {
			inner = "paplay -q " + shQuote(path)
		} else {
			s.flog("no-player", "ffplay/paplay 均不存在，铃声静音")
			return
		}
		cmd = exec.Command("bash", "-c", "while :; do "+inner+" 2>/dev/null; sleep 1; done")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		s.flog("play-err", fmt.Sprintf("启动播放器失败: %v", err))
		return
	}
	s.mu.Lock()
	s.plays = append(s.plays, playRec{id: id, cmd: cmd})
	s.ringing[id] = true
	s.mu.Unlock()
	time.Sleep(time.Duration(s.cfg.RingSeconds) * time.Second)
	_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	s.mu.Lock()
	for i, p := range s.plays {
		if p.cmd == cmd {
			s.plays = append(s.plays[:i], s.plays[i+1:]...)
			break
		}
	}
	s.ringing[id] = false
	s.mu.Unlock()
	_ = cmd.Wait()
}

// stopPlays：立即停掉所有正在响的铃声，返回停掉的个数
func (s *Store) stopPlays() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, p := range s.plays {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		s.ringing[p.id] = false
		n++
	}
	s.plays = nil
	return n
}

// stopPlaysFor：只停指定闹钟的铃声
func (s *Store) stopPlaysFor(id string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	keep := s.plays[:0]
	for _, p := range s.plays {
		if p.id == id {
			_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			n++
		} else {
			keep = append(keep, p)
		}
	}
	s.plays = keep
	if n > 0 {
		s.ringing[id] = false
	}
	return n
}

// 默认铃声：B5 四短音 + E6 长音，44.1kHz 16bit 单声道 WAV
func synthesizeDefaultSound(path string) {
	sr := 44100
	fsr := float64(sr)
	var s []float64
	beep := func(dur float64, freq float64) {
		n := int(fsr * dur)
		fade := int(fsr * 0.01)
		for i := 0; i < n; i++ {
			a := 0.6
			if i < fade {
				a *= float64(i) / float64(fade)
			}
			if i > n-fade {
				a *= float64(n-i) / float64(fade)
			}
			s = append(s, a*math.Sin(2*math.Pi*freq*float64(i)/fsr))
		}
	}
	gap := func(dur float64) {
		for i := 0; i < int(fsr*dur); i++ {
			s = append(s, 0)
		}
	}
	for k := 0; k < 4; k++ {
		beep(0.45, 987.77)
		gap(0.3)
	}
	beep(1.6, 1318.51)

	var buf bytes.Buffer
	nn := len(s)
	wstr := func(v string) { buf.WriteString(v) }
	wu16 := func(v uint16) { buf.Write([]byte{byte(v), byte(v >> 8)}) }
	wu32 := func(v uint32) { buf.Write([]byte{byte(v), byte(v >> 8), byte(v >> 16), byte(v >> 24)}) }
	wstr("RIFF")
	wu32(uint32(36 + nn*2))
	wstr("WAVEfmt ")
	wu32(16)
	wu16(1)
	wu16(1)
	wu32(uint32(sr))
	wu32(uint32(sr))
	wu16(2)
	wu16(16)
	wstr("data")
	wu32(uint32(nn * 2))
	for _, v := range s {
		x := int16(v * 32767)
		buf.Write([]byte{byte(uint16(x) & 0xff), byte(uint16(x) >> 8)})
	}
	os.MkdirAll(filepath.Dir(path), 0755)
	if err := os.WriteFile(path, buf.Bytes(), 0644); err != nil {
		log.Printf("默认铃声写入失败: %v", err)
	}
}

func (s *Store) ring(a *Alarm) {
	go func() {
		path, tts := s.resolveSound(a)
		if _, err := os.Stat(path); err != nil {
			s.flog("sound-missing", fmt.Sprintf("%s %q 铃声文件不存在: %s", a.ID, a.Label, path))
			return
		}
		s.play(a.ID, path, tts)
	}()
}

// ---------- 调度 ----------

func (s *Store) run() {
	now := time.Now()
	win := time.Duration(*s.cfg.MissWindowMin) * time.Minute
	s.mu.Lock()
	for _, a := range s.alarms {
		if a.Status != "active" {
			continue
		}
		if prev := s.prevFire(a, now); !prev.IsZero() {
			if a.LastHandledAt == nil || a.LastHandledAt.Before(prev) {
				if now.Sub(prev) <= win {
					s.flog("late-fired", fmt.Sprintf("%s %q", a.ID, a.Label))
					s.ring(a)
					if a.Repeat == "once" {
						a.Status = "done"
						a.next = time.Time{}
					} else {
						a.next = s.computeNext(a, now)
					}
					a.LastHandledAt = &prev
				} else {
					s.flog("missed", fmt.Sprintf("%s %q（应于 %s 触发）", a.ID, a.Label, prev.Format("2006-01-02 15:04")))
					if a.Repeat == "once" {
						a.Status = "missed"
					}
					a.LastHandledAt = &prev
				}
			}
		}
		if a.Status == "active" {
			a.next = s.computeNext(a, now)
		}
	}
	s.saveLocked()
	s.mu.Unlock()

	for {
		time.Sleep(time.Second)
		now = time.Now()
		s.mu.Lock()
		for _, a := range s.alarms {
			if a.Status != "active" {
				continue
			}
			if a.Snoozed != nil {
				if !now.Before(*a.Snoozed) {
					occ := *a.Snoozed
					a.Snoozed = nil
					s.flog("snooze-fired", fmt.Sprintf("%s %q", a.ID, a.Label))
					s.ring(a)
					if a.Repeat == "once" {
						a.Status = "done"
						a.next = time.Time{}
					} else {
						a.next = s.computeNext(a, now)
					}
					a.LastHandledAt = &occ
					s.saveLocked()
				}
				continue
			}
			if !a.next.IsZero() && !now.Before(a.next) {
				occ := a.next
				s.flog("fired", fmt.Sprintf("%s %q", a.ID, a.Label))
				s.ring(a)
				if a.Repeat == "once" {
					a.Status = "done"
					a.next = time.Time{}
				} else {
					a.next = s.computeNext(a, now)
				}
				a.LastHandledAt = &occ
				s.saveLocked()
			}
		}
		s.mu.Unlock()
	}
}

// ---------- HTTP ----------

type reqAlarm struct {
	At     string `json:"at"`
	Repeat string `json:"repeat"`
	Cron   string `json:"cron"`
	Sound  string `json:"sound"`
	Label  string `json:"label"`
}

func (s *Store) validate(in *reqAlarm) (*Alarm, error) {
	repeat := in.Repeat
	if in.At == "" && repeat != "cron" {
		return nil, errors.New("缺少 at（HH:MM 或 2026-12-18T07:00）")
	}
	if repeat == "" {
		if reDT.MatchString(in.At) {
			repeat = "once"
		} else {
			repeat = "daily"
		}
	}
	switch repeat {
	case "once":
		t, err := parseDateTime(in.At)
		if err != nil {
			return nil, fmt.Errorf("once 需要完整时间 2026-12-18T07:00: %v", err)
		}
		if !t.After(time.Now()) {
			return nil, errors.New("时间已过")
		}
	case "daily", "weekdays":
		if !reHM.MatchString(in.At) {
			return nil, fmt.Errorf("%s 需要 HH:MM: %s", repeat, in.At)
		}
	case "cron":
		if _, err := parseCron(in.Cron); err != nil {
			return nil, err
		}
	default:
		return nil, errors.New("repeat 只能是 once/daily/weekdays/cron")
	}
	if len([]rune(in.Label)) > 50 {
		return nil, errors.New("label 太长（≤50 字）")
	}
	sound := in.Sound
	if sound == "" {
		sound = "default"
	}
	return &Alarm{
		ID:      newID(),
		At:      in.At,
		Repeat:  repeat,
		Cron:    in.Cron,
		Sound:   sound,
		Label:   in.Label,
		Status:  "active",
		Created: time.Now(),
	}, nil
}

func view(a *Alarm) map[string]any {
	nx := ""
	if a.Snoozed != nil {
		nx = a.Snoozed.Format("2006-01-02 15:04") + "（贪睡）"
	} else if !a.next.IsZero() {
		nx = a.next.Format("2006-01-02 15:04")
	}
	m := map[string]any{
		"id": a.ID, "at": a.At, "repeat": a.Repeat,
		"sound": a.Sound, "status": a.Status,
		"next": nx, "created": a.Created.Format("2006-01-02 15:04"),
	}
	if a.Cron != "" {
		m["cron"] = a.Cron
	}
	if a.Label != "" {
		m["label"] = a.Label
	}
	return m
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v)
}

func (s *Store) hRoot(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	n, act := 0, 0
	for _, a := range s.alarms {
		n++
		if a.Status == "active" {
			act++
		}
	}
	s.mu.Unlock()
	writeJSON(w, 200, map[string]any{"ok": true, "time": time.Now().Format("2006-01-02 15:04:05"), "alarms": n, "active": act})
}

func (s *Store) hList(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := make([]map[string]any, 0, len(s.alarms))
	for _, a := range s.alarms {
		out = append(out, view(a))
	}
	s.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		ni, nj := out[i]["next"].(string), out[j]["next"].(string)
		if ni != nj {
			return ni < nj
		}
		return out[i]["id"].(string) < out[j]["id"].(string)
	})
	writeJSON(w, 200, map[string]any{"alarms": out})
}

func (s *Store) hGet(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	a, ok := s.alarms[id]
	var resp map[string]any
	if ok {
		resp = view(a)
	}
	s.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "闹钟不存在"})
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Store) hCreate(w http.ResponseWriter, r *http.Request) {
	var in reqAlarm
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			msg := "body 字段类型不符：" + ute.Field + " 应为字符串"
			if ute.Field == "at" {
				msg += "（at 用 HH:MM 或 2006-01-02T15:04 格式）"
			}
			writeJSON(w, 400, map[string]any{"error": msg})
		} else {
			writeJSON(w, 400, map[string]any{"error": "body 不是 JSON"})
		}
		return
	}
	s.mu.Lock()
	a, err := s.validate(&in)
	if err == nil {
		a.next = s.computeNext(a, time.Now())
		if a.next.IsZero() {
			err = errors.New("无法计算下次触发时间")
			a = nil
		} else {
			s.alarms[a.ID] = a
			s.saveLocked()
		}
	}
	var resp map[string]any
	if a != nil {
		resp = view(a)
	}
	s.mu.Unlock()
	if err != nil {
		writeJSON(w, 400, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Store) hUpdate(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in reqAlarm
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
		var ute *json.UnmarshalTypeError
		if errors.As(err, &ute) {
			msg := "body 字段类型不符：" + ute.Field + " 应为字符串"
			if ute.Field == "at" {
				msg += "（at 用 HH:MM 或 2006-01-02T15:04 格式）"
			}
			writeJSON(w, 400, map[string]any{"error": msg})
		} else {
			writeJSON(w, 400, map[string]any{"error": "body 不是 JSON"})
		}
		return
	}
	s.mu.Lock()
	old, ok := s.alarms[id]
	var resp map[string]any
	if ok {
		a, err := s.validate(&in)
		if err == nil {
			a.ID = old.ID
			a.Created = old.Created
			a.next = s.computeNext(a, time.Now())
			if a.next.IsZero() {
				err = errors.New("无法计算下次触发时间")
			} else {
				s.alarms[id] = a
				s.saveLocked()
				resp = view(a)
			}
		}
		if err != nil {
			s.mu.Unlock()
			writeJSON(w, 400, map[string]any{"error": err.Error()})
			return
		}
	}
	s.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "闹钟不存在"})
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Store) hDelete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	_, ok := s.alarms[id]
	if ok {
		delete(s.alarms, id)
		s.saveLocked()
	}
	s.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "闹钟不存在"})
		return
	}
	writeJSON(w, 200, map[string]any{"deleted": id})
}

func (s *Store) hSnooze(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var in struct {
		Minutes int `json:"minutes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&in); err != nil || in.Minutes < 1 || in.Minutes > 120 {
		writeJSON(w, 400, map[string]any{"error": "minutes 需 1..120"})
		return
	}
	s.mu.Lock()
	a, ok := s.alarms[id]
	var resp map[string]any
	if ok && a.Status == "active" {
		t := time.Now().Add(time.Duration(in.Minutes) * time.Minute)
		if !a.next.IsZero() && a.next.Before(t) {
			occ := a.next
			a.LastHandledAt = &occ
		}
		a.Snoozed = &t
		s.saveLocked()
		resp = view(a)
	}
	s.mu.Unlock()
	if resp != nil {
		s.stopPlays() // 贪睡 = 先静音再延后
	}
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "闹钟不存在"})
		return
	}
	if resp == nil {
		writeJSON(w, 400, map[string]any{"error": "仅 active 闹钟可贪睡"})
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Store) hStop(w http.ResponseWriter, r *http.Request) {
	n := s.stopPlays()
	writeJSON(w, 200, map[string]any{"ok": true, "stopped": n})
}

// hSkip：跳过下一次触发（每日/周→下个周期，cron→再下一匹配点，once→done）；若正在响则同时静音
func (s *Store) hSkip(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.mu.Lock()
	a, ok := s.alarms[id]
	wasRinging := ok && s.ringing[id]
	var resp map[string]any
	if ok && a.Status == "active" {
		if !wasRinging {
			base := a.next
			if base.IsZero() {
				base = time.Now()
			}
			if a.Repeat == "once" {
				a.Status = "done"
				a.next = time.Time{}
			} else {
				a.next = s.computeNext(a, base)
			}
			if !base.IsZero() {
				a.LastHandledAt = &base
			}
			s.saveLocked()
		}
		resp = view(a)
	}
	s.mu.Unlock()
	if wasRinging {
		s.stopPlaysFor(id) // 正在响的 skip = 只静音，不推下个周期
	}
	if !ok {
		writeJSON(w, 404, map[string]any{"error": "闹钟不存在"})
		return
	}
	if resp == nil {
		writeJSON(w, 400, map[string]any{"error": "仅 active 闹钟可跳过"})
		return
	}
	writeJSON(w, 200, resp)
}

func (s *Store) hRingTest(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Sound string `json:"sound"`
	}
	json.NewDecoder(r.Body).Decode(&in)
	if in.Sound == "" {
		in.Sound = "default"
	}
	fake := &Alarm{ID: "test", Sound: in.Sound}
	path, tts := s.resolveSound(fake)
	if _, err := os.Stat(path); err != nil {
		writeJSON(w, 400, map[string]any{"error": "铃声文件不存在: " + path})
		return
	}
	go s.play(fake.ID, path, tts)
	writeJSON(w, 200, map[string]any{"ok": true, "sound": in.Sound})
}

func newID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return fmt.Sprintf("%x", b)
}

// ---------- main ----------

func main() {
	exe, _ := os.Executable()
	base := filepath.Dir(exe)
	cfg, err := loadConfig(base)
	if err != nil {
		log.Fatalf("%v", err)
	}

	dbPath := cfg.DataFile
	if !strings.HasPrefix(dbPath, "/") {
		dbPath = filepath.Join(base, dbPath)
	}
	os.MkdirAll(filepath.Dir(dbPath), 0755)

	logF, err := os.OpenFile(filepath.Join(base, "data", "fired.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0644)
	if err != nil {
		log.Fatalf("fired.log 打开失败: %v", err)
	}

	s := &Store{
		cfg:     cfg,
		base:    base,
		dbPath:  dbPath,
		logF:    logF,
		alarms:  map[string]*Alarm{},
		ringing: map[string]bool{},
	}
	if b, err := os.ReadFile(dbPath); err == nil {
		var list []*Alarm
		if json.Unmarshal(b, &list) == nil {
			for _, a := range list {
				if a.ID != "" && (a.At != "" || a.Cron != "") {
					s.alarms[a.ID] = a
				}
			}
		}
	}

	go s.run()

	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", s.hRoot)
	mux.HandleFunc("POST /alarms", s.hCreate)
	mux.HandleFunc("GET /alarms", s.hList)
	mux.HandleFunc("GET /alarms/{id}", s.hGet)
	mux.HandleFunc("PUT /alarms/{id}", s.hUpdate)
	mux.HandleFunc("DELETE /alarms/{id}", s.hDelete)
	mux.HandleFunc("POST /alarms/{id}/snooze", s.hSnooze)
	mux.HandleFunc("POST /ring-test", s.hRingTest)
	mux.HandleFunc("POST /stop", s.hStop)
	mux.HandleFunc("POST /alarms/{id}/skip", s.hSkip)

	ln, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		log.Fatalf("listen %s: %v", cfg.Listen, err)
	}
	log.Printf("alarm daemon 启动，监听 %s", cfg.Listen)
	http.Serve(ln, mux)
}

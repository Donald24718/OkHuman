package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func writeCfg(t *testing.T, base, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(base, "config.json"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLoadConfigMissingFile(t *testing.T) {
	base := t.TempDir()
	_, err := loadConfig(base)
	if err == nil || !strings.Contains(err.Error(), "config.json 不存在") {
		t.Fatalf("缺 config 应报「config.json 不存在」，实际: %v", err)
	}
}

func TestLoadConfigParseError(t *testing.T) {
	base := t.TempDir()
	writeCfg(t, base, `{"listen":`)
	_, err := loadConfig(base)
	if err == nil || !strings.Contains(err.Error(), "解析失败") {
		t.Fatalf("坏 JSON 应报「解析失败」，实际: %v", err)
	}
}

func TestLoadConfigDefaultsAndNoTTSDefault(t *testing.T) {
	base := t.TempDir()
	writeCfg(t, base, `{"listen":":18610"}`)
	cfg, err := loadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":18610" {
		t.Errorf("listen 应取 config 值, got %q", cfg.Listen)
	}
	if cfg.RingSeconds != 120 || *cfg.MissWindowMin != 15 {
		t.Errorf("默认 ring/miss 应为 120/15, got %d/%d", cfg.RingSeconds, *cfg.MissWindowMin)
	}
	if cfg.DataFile != "data/alarms.json" || cfg.SoundDir != "sounds" {
		t.Errorf("默认 data_file/sound_dir 应保留, got %q/%q", cfg.DataFile, cfg.SoundDir)
	}
	if cfg.TTSURL != "" {
		t.Errorf("TTSURL 无默认（不设＝禁用），got %q", cfg.TTSURL)
	}
}

func TestLoadConfigMissWindowExplicitZeroAndNegative(t *testing.T) {
	base := t.TempDir()
	writeCfg(t, base, `{"miss_window_min":0}`)
	cfg, err := loadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if *cfg.MissWindowMin != 0 {
		t.Errorf("显式 0 应得 0（不补响）而非默认，got %d", *cfg.MissWindowMin)
	}
	writeCfg(t, base, `{"miss_window_min":-1}`)
	if _, err := loadConfig(base); err == nil {
		t.Error("负值应报错")
	}
}

func TestLoadConfigTTSURLKept(t *testing.T) {
	base := t.TempDir()
	writeCfg(t, base, `{"listen":":18610","tts_url":"http://127.0.0.1:18092/tts"}`)
	cfg, err := loadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.TTSURL != "http://127.0.0.1:18092/tts" {
		t.Errorf("tts_url 应原样保留, got %q", cfg.TTSURL)
	}
}

func TestLoadConfigListenDefaultNoColonLiteral(t *testing.T) {
	base := t.TempDir()
	writeCfg(t, base, `{}`)
	cfg, err := loadConfig(base)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":"+strconv.Itoa(defaultListenPort) {
		t.Errorf("listen 缺省应为插件默认端口, got %q", cfg.Listen)
	}
}

func TestParseCronField(t *testing.T) {
	f, err := parseCronField("0,15/15,30-35", 0, 59)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{0, 15, 30, 35} {
		if !f.mask[want] {
			t.Errorf("mask[%d] 应为真", want)
		}
	}
	for _, dont := range []int{7, 22, 29} {
		if f.mask[dont] {
			t.Errorf("mask[%d] 应为假", dont)
		}
	}
	if _, err := parseCronField("10-5", 0, 59); err == nil {
		t.Error("倒置区间应报错")
	}
	if _, err := parseCronField("abc", 0, 59); err == nil {
		t.Error("非数字应报错")
	}
}

// vixie 语义：日与周都受限时取 OR
func TestCronDomDowOR(t *testing.T) {
	c, err := parseCron("0 9 15 * 1")
	if err != nil {
		t.Fatal(err)
	}
	// 2026-12-15 是周二：命中 dom=15
	if !c.match(time.Date(2026, 12, 15, 9, 0, 0, 0, time.Local)) {
		t.Error("15 号（非周一）应命中 dom")
	}
	// 2026-12-14 是周一：命中 dow=1
	if !c.match(time.Date(2026, 12, 14, 9, 0, 0, 0, time.Local)) {
		t.Error("周一应命中 dow")
	}
	// 2026-12-16 是周三：两者都不命中
	if c.match(time.Date(2026, 12, 16, 9, 0, 0, 0, time.Local)) {
		t.Error("周三且非 15 号不应命中")
	}
}

func TestCronParseNeedsFiveFields(t *testing.T) {
	if _, err := parseCron("0 9 * *"); err == nil {
		t.Error("4 段应报错")
	}
}

func TestComputeNextDailyAndWeekdays(t *testing.T) {
	s := &Store{}
	daily := &Alarm{At: "07:30", Repeat: "daily"}
	after := time.Date(2026, 12, 27, 8, 0, 0, 0, time.Local) // 周日
	got := s.computeNext(daily, after)
	want := time.Date(2026, 12, 28, 7, 30, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Errorf("daily 次日 07:30, got %s", got)
	}
	// 已过今天时点 → 也是明天
	after2 := time.Date(2026, 12, 28, 7, 31, 0, 0, time.Local) // 周一，07:30 已过
	got2 := s.computeNext(daily, after2)
	want2 := time.Date(2026, 12, 29, 7, 30, 0, 0, time.Local)
	if !got2.Equal(want2) {
		t.Errorf("weekdays 周一已过点→周二, got %s", got2)
	}
	// weekdays：周五已过点 → 跳过周末到周一
	wk := &Alarm{At: "13:35", Repeat: "weekdays"}
	fri := time.Date(2026, 12, 25, 14, 0, 0, 0, time.Local) // 周五
	got3 := s.computeNext(wk, fri)
	want3 := time.Date(2026, 12, 28, 13, 35, 0, 0, time.Local) // 周一
	if !got3.Equal(want3) {
		t.Errorf("weekdays 周五→周一 13:35, got %s", got3)
	}
}

func TestComputeNextOnceAndCron(t *testing.T) {
	s := &Store{}
	once := &Alarm{At: "2026-12-30T07:00", Repeat: "once"}
	got := s.computeNext(once, time.Date(2026, 12, 27, 0, 0, 0, 0, time.Local))
	want := time.Date(2026, 12, 30, 7, 0, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Errorf("once 未来时点, got %s", got)
	}
	// 时点已过 → 零值（不再排）
	if got2 := s.computeNext(once, time.Date(2026, 12, 30, 8, 0, 0, 0, time.Local)); !got2.IsZero() {
		t.Errorf("once 时点已过应返回零值, got %s", got2)
	}
	cr := &Alarm{Repeat: "cron", Cron: "0 9 * * *"}
	got3 := s.computeNext(cr, time.Date(2026, 12, 27, 9, 30, 0, 0, time.Local))
	want3 := time.Date(2026, 12, 28, 9, 0, 0, 0, time.Local)
	if !got3.Equal(want3) {
		t.Errorf("cron 次日 09:00, got %s", got3)
	}
}

func TestPrevFireDailyAndOnce(t *testing.T) {
	s := &Store{}
	daily := &Alarm{At: "07:30", Repeat: "daily"}
	got := s.prevFire(daily, time.Date(2026, 12, 27, 8, 0, 0, 0, time.Local))
	want := time.Date(2026, 12, 27, 7, 30, 0, 0, time.Local)
	if !got.Equal(want) {
		t.Errorf("prevFire 当天 07:30, got %s", got)
	}
	// 还没到点 → 昨天
	got2 := s.prevFire(daily, time.Date(2026, 12, 27, 7, 0, 0, 0, time.Local))
	want2 := time.Date(2026, 12, 26, 7, 30, 0, 0, time.Local)
	if !got2.Equal(want2) {
		t.Errorf("未到点应取昨天, got %s", got2)
	}
	once := &Alarm{At: "2026-12-30T07:00", Repeat: "once"}
	if g := s.prevFire(once, time.Date(2026, 12, 27, 0, 0, 0, 0, time.Local)); !g.IsZero() {
		t.Errorf("once 尚未发生应零值, got %s", g)
	}
}

func TestValidateRepeatInference(t *testing.T) {
	s := &Store{}
	// HH:MM 无 repeat → daily
	a, err := s.validate(&reqAlarm{At: "07:30"})
	if err != nil || a.Repeat != "daily" || a.Sound != "default" {
		t.Errorf("HH:MM 应推 daily 且 sound 默认, got %+v err=%v", a, err)
	}
	// 完整时间 → once
	a2, err := s.validate(&reqAlarm{At: "2027-01-05T09:00"})
	if err != nil || a2.Repeat != "once" {
		t.Errorf("完整时间应推 once, got %+v err=%v", a2, err)
	}
	// once 时点已过 → 报错
	if _, err := s.validate(&reqAlarm{At: "2020-01-01T07:00"}); err == nil || !strings.Contains(err.Error(), "时间已过") {
		t.Errorf("过期的 once 应报「时间已过」, err=%v", err)
	}
	// cron 需要合法表达式
	if _, err := s.validate(&reqAlarm{Repeat: "cron", Cron: "not-a-cron"}); err == nil {
		t.Error("坏 cron 应报错")
	}
	// label 超长（按 rune 计）
	long := strings.Repeat("醒", 51)
	if _, err := s.validate(&reqAlarm{At: "07:30", Label: long}); err == nil {
		t.Error("label 超 50 字应报错")
	}
	// 无 at 非 cron → 报错
	if _, err := s.validate(&reqAlarm{Repeat: "daily"}); err == nil {
		t.Error("缺 at 应报错")
	}
}

func TestFieldTypeHintOnlyOnAt(t *testing.T) {
	s := &Store{}
	do := func(method, target, body string) string {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		w := httptest.NewRecorder()
		switch {
		case method == "POST" && target == "/alarms":
			s.hCreate(w, r)
		case method == "PUT" && target == "/alarms/x":
			s.hUpdate(w, r)
		default:
			t.Fatalf("意外: %s %s", method, target)
		}
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("响应不是 JSON: %v", err)
		}
		return out["error"].(string)
	}
	cases := []struct {
		method, target, body string
		wantHint             bool
	}{
		{"POST", "/alarms", `{"at":123}`, true},
		{"POST", "/alarms", `{"label":123}`, false},
		{"PUT", "/alarms/x", `{"at":123}`, true},
		{"PUT", "/alarms/x", `{"label":123}`, false},
	}
	for _, c := range cases {
		msg := do(c.method, c.target, c.body)
		if !strings.Contains(msg, "应为字符串") {
			t.Fatalf("%s %s: 应含「应为字符串」: %s", c.method, c.target, msg)
		}
		has := strings.Contains(msg, "HH:MM")
		if has != c.wantHint {
			t.Fatalf("%s %s: at 提示应在=%v 实际=%v: %s", c.method, c.target, c.wantHint, has, msg)
		}
	}
}

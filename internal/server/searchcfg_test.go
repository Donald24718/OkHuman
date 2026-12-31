package server

// 2026-12-21 三轮审计（两家独立命中）：search 段当时不在 hotSections，WebUI 的"能力包索引"
// 表单保存必 400，configpatch 里为 search 写的热更分支永远走不到。这几条把通路钉住：
// 能存、越界值当场拒绝（不接受后再偷偷改写）、0=用内置、400 文案如实列出可提交的段。
import (
	"fmt"
	"strings"
	"testing"

	"okhuman/internal/config"
	"okhuman/internal/llm"
)

func newCfgApp(t *testing.T) *App {
	t.Helper()
	cfg := config.Default()
	cfg.Server.AuthToken = testToken
	dir := t.TempDir()
	cfg.Data.Dir = dir
	a := CreateAgentState(cfg, llm.NewFakeLLM(nil), "sys", []PromptFileInfo{}, true, "")
	st := NewAppState(cfg, dir, a)
	st.Log = func(string) {}
	return New(st, nil)
}

func TestSearchSectionIsHotUpdatable(t *testing.T) {
	ap := newCfgApp(t)
	var out map[string]interface{}
	if code := postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{
		"search": map[string]interface{}{"roots": []string{t.TempDir()}}}}, &out); code != 200 {
		t.Fatalf("search.roots 必须可热更，得 %d：%v", code, out)
	}
	if !hasLine(toAnyList(out["applied"]), "search") {
		t.Errorf("applied 里没有 search：说明这条热更路径没被走到，%v", out)
	}
	for _, bad := range []struct {
		k string
		v int
	}{{"max_words", 999}, {"top", 999}, {"max_words", -1}} {
		if code := postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{
			"search": map[string]interface{}{bad.k: bad.v}}}, &out); code != 400 {
			t.Errorf("search.%s=%d 应被拒绝（不能接受后再偷偷夹到内置值），得 %d", bad.k, bad.v, code)
		}
	}
	if code := postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{
		"search": map[string]interface{}{"max_words": 0, "top": 0}}}, &out); code != 200 {
		t.Errorf("0 = 用内置默认（WebUI 的 note 就是这么写的），得 %d：%v", code, out)
	}
	// 400 的允许清单由两个白名单拼出来，不再手写枚举——所以它必须如实包含 search
	if code := postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{"nope": map[string]interface{}{}}}, &out); code != 400 ||
		!strings.Contains(fmt.Sprint(out["error"]), "search") {
		t.Errorf("未知段的文案必须列出当前可提交的段（含 search），得 %d：%v", code, out)
	}
}

func toAnyList(v interface{}) []string {
	out := []string{}
	if l, ok := v.([]interface{}); ok {
		for _, x := range l {
			out = append(out, fmt.Sprint(x))
		}
	}
	return out
}

// TestSearchRootsTypeIsRejected（第四轮，.3:8451 与 .2:8453 各自独立指出这条校验没被钉住）：
// roots 写成字符串会被 applyMap 丢掉该键、悄悄回落默认根（GET /config 也不再说真话）。
// 空数组是 WebUI 清空 textarea 时真实发出的形状（split/filter），必须放过——它的语义是"不扫任何根"。
func TestSearchRootsTypeIsRejected(t *testing.T) {
	ap := newCfgApp(t)
	var out map[string]interface{}
	for _, bad := range []interface{}{"oops", []interface{}{"ok-dir", 1}, map[string]interface{}{}} {
		if code := postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{
			"search": map[string]interface{}{"roots": bad}}}, &out); code != 400 {
			t.Errorf("search.roots=%#v 应被当场拒绝（类型错会被丢掉、回落默认根），得 %d：%v", bad, code, out)
		}
	}
	if code := postJSON(ap, "/config", map[string]interface{}{"patch": map[string]interface{}{
		"search": map[string]interface{}{"roots": []interface{}{}}}}, &out); code != 200 {
		t.Errorf("search.roots=[] 不该被拒（清空表单发的就是这个形状）：%d：%v", code, out)
	}
}

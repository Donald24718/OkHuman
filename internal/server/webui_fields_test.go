// 前端读压缩事件时，只能读后端真发出去的键。这条不是洁癖：这个文件里曾经长期写着
// data.forced / data.sum_window 参与的拼接，而 payload 里没有 forced、那段三元式的
// 两个分支都是空串 —— 徽章上的"⚠正文超 … 上限已硬截断"因此永远缺一块，且没人报错。
// 两边的键名都从源码现取（不手抄清单），改了后端不跟前端、或反过来，这里就红。
package server

import (
	ctxmgr "okhuman/internal/context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"

	"okhuman/webui"
)

// TestWebUICompressEventFields 后端 agent.go 的压缩事件监听器发出的键 ↔ 前端
// case "compress" 分支读到的 data.* 必须成对。
func TestWebUICompressEventFields(t *testing.T) {
	root := projectRoot(t)

	// 后端：agent.go 里那个 map 字面量的键
	agentSrc := readSource(t, filepath.Join(root, "internal", "agent", "agent.go"))
	i := strings.Index(agentSrc, `a.cm.AddCompressListener(`)
	if i < 0 {
		t.Fatalf("找不到压缩事件监听器：后端改结构了，这个守卫要跟着改")
	}
	block := agentSrc[i : i+strings.Index(agentSrc[i:], "\n\t})")]
	sent := map[string]bool{}
	// 两种写法都算"会发这个键"：map 字面量里的 "key": ，以及条件分支里的 ev["key"] =
	for _, m := range regexp.MustCompile(`"([a-z_][a-z_0-9]*)"\s*[:\]=]`).FindAllStringSubmatch(block, -1) {
		sent[m[1]] = true
	}
	if len(sent) < 5 {
		t.Fatalf("从后端只取到 %d 个键，取法失效了：%v", len(sent), keysOf(sent))
	}

	// 前端：case "compress" 分支里读的 data.<键>
	html := embeddedIndex(t)
	j := strings.Index(html, `case "compress": {`)
	if j < 0 {
		t.Fatalf("找不到前端压缩事件分支：前端改结构了，这个守卫要跟着改")
	}
	jsBlock := html[j : j+strings.Index(html[j:], "\n    case \"")]
	used := 0
	for _, m := range regexp.MustCompile(`\bdata\.([a-z_][a-z_0-9]*)`).FindAllStringSubmatch(jsBlock, -1) {
		used++
		key := m[1]
		if !sent[key] {
			t.Errorf("前端读了压缩事件里没有的键：data.%s（后端只发这些：%s）",
				key, strings.Join(keysOf(sent), " "))
		}
	}
	if used < 5 {
		t.Fatalf("只核到 %d 个前端字段引用，多半是那段渲染变了", used)
	}
}

// TestWebUIStatusCompressCard /status 的 "compress" 字段（CompressLogEntry）也是前端在读的。
// 小K 2026-12-13 就是在这里抓到的：卡片读 e.rounds / e.forced，而这两个键早在 11-30 之后
// 就没再发过 —— 上面那条 SSE 守卫看不见这张卡片。
func TestWebUIStatusCompressCard(t *testing.T) {
	sent := map[string]bool{}
	rt := reflect.TypeOf(CompressLogEntry{})
	for i := 0; i < rt.NumField(); i++ {
		tag := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if tag != "" && tag != "-" {
			sent[tag] = true
		}
	}
	if len(sent) < 5 {
		t.Fatalf("CompressLogEntry 只取到 %d 个 json 键，取法失效了", len(sent))
	}
	html := embeddedIndex(t)
	i := strings.Index(html, `$("stCompress").innerHTML`)
	if i < 0 {
		t.Fatalf("找不到压缩历史卡片：前端改结构了，这个守卫要跟着改")
	}
	j := strings.Index(html[i:], `$("stDoom")`)
	if j < 0 {
		j = len(html) - i
	}
	block := html[i : i+j]
	used := 0
	for _, m := range regexp.MustCompile(`\be\.([a-z_][a-z_0-9]*)`).FindAllStringSubmatch(block, -1) {
		used++
		if !sent[m[1]] {
			t.Errorf("卡片读了 /status 压缩记录里没有的键：e.%s（只有这些：%s）",
				m[1], strings.Join(keysOf(sent), " "))
		}
	}
	if used < 5 {
		t.Fatalf("只核到 %d 个字段引用，多半是卡片变了", used)
	}
}

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func embeddedIndex(t *testing.T) string {
	t.Helper()
	b, err := webui.FS.ReadFile("index.html")
	if err != nil {
		t.Fatalf("嵌入的 index.html 读不到：%v", err)
	}
	return string(b)
}

func readSource(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读不到 %s：%v", path, err)
	}
	return string(b)
}

// projectRoot 测试在 internal/server 下跑，取仓库根
func projectRoot(t *testing.T) string {
	t.Helper()
	p, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(filepath.Dir(filepath.Dir(p)))
}

// TestWebUISummaryFields 摘要列表在前端有两处渲染（/history 的"历史总结"、/status 的上下文卡片），
// 它们读的 sm.* 必须是对应端点真发的键。这条是 小K 抓 forced/rounds 之后补的第三面：
// 那两条守卫只覆盖压缩事件与压缩日志，摘要列表一直没被覆盖过。
func TestWebUISummaryFields(t *testing.T) {
	root := projectRoot(t)
	chatSrc := readSource(t, filepath.Join(root, "internal", "server", "handlers_chat.go"))
	html := embeddedIndex(t)
	for _, c := range []struct {
		what      string // 端点
		handlerAt string // 后端处理函数的定位串
		frontAt   string // 前端渲染块的定位串
	}{
		{"/history", "func (ap *App) handleHistory", "历史总结 ${i + 1}/"},
		{"/status context（SummaryStat）", "func (ap *App) handleStatus", "(s.context.summaries || [])"},
	} {
		i := strings.Index(chatSrc, c.handlerAt)
		if i < 0 {
			t.Fatalf("%s：找不到后端处理函数，这个守卫要跟着改", c.what)
		}
		next := len(chatSrc) - i - 1 // 处理函数体的终点（/history 面按它取键）
		if k := strings.Index(chatSrc[i+1:], "\nfunc "); k >= 0 {
			next = k
		}
		sent := map[string]bool{}
		if strings.HasPrefix(c.what, "/status") {
			// /status 的 context.summaries 不在 handleStatus 里拼，是 ctxmgr.ContextStatsOf 产的
			// []SummaryStat：这一面只认它的 json tag。把整个函数体的 "key": 都算进来会让守卫变松
			// ——小K 2026-12-13 变异 M5：把 SummaryStat 的 chars 改名，因为 raw_tail 也发 chars，全绿。
			rt := reflect.TypeOf(ctxmgr.SummaryStat{})
			for k := 0; k < rt.NumField(); k++ {
				if tag := strings.Split(rt.Field(k).Tag.Get("json"), ",")[0]; tag != "" {
					sent[tag] = true
				}
			}
		} else {
			for _, m := range regexp.MustCompile(`"([a-z_][a-z_0-9]*)"\s*:`).FindAllStringSubmatch(chatSrc[i:i+next], -1) {
				sent[m[1]] = true
			}
		}
		if len(sent) < 5 {
			t.Fatalf("%s：只从后端取到 %d 个键，取法失效", c.what, len(sent))
		}
		j := strings.Index(html, c.frontAt)
		if j < 0 {
			t.Fatalf("%s：找不到前端摘要渲染（%s），这个守卫要跟着改", c.what, c.frontAt)
		}
		used := 0
		for _, m := range regexp.MustCompile(`\bsm\.([a-z_][a-z_0-9]*)`).FindAllStringSubmatch(html[j:j+900], -1) {
			used++
			if !sent[m[1]] {
				t.Errorf("%s：前端读了摘要列表里没有的键 sm.%s（后端只发这些：%s）",
					c.what, m[1], strings.Join(keysOf(sent), " "))
			}
		}
		if used < 4 {
			t.Fatalf("%s：只核到 %d 个前端字段引用，多半是渲染变了", c.what, used)
		}
	}
}

// TestWebUIUnclosedRoundEvents 三个「本轮未收尾」标记——/stop → stopped、LLM 流中途
// 报错 → partial_kept、max_tokens 掐断 → truncated——都由 agent.go 的 keepPartial
// 统一发出（{"type": event, "chars": N}），前端必须消费它们并在界面上标出这轮没收尾。
// 2026-12-30 之前 truncated / partial_kept 在前端没有消费方，帧被静默丢弃，
// 界面上完全看不出「这轮没收尾」。
func TestWebUIUnclosedRoundEvents(t *testing.T) {
	root := projectRoot(t)

	// 后端：keepPartial 的发射行就是全部载荷（键集若变，这个守卫要跟着改）
	agentSrc := readSource(t, filepath.Join(root, "internal", "agent", "agent.go"))
	if i := strings.Index(agentSrc, `emit(types.AgentEvent{"type": event, "chars":`); i < 0 {
		t.Fatalf("找不到 keepPartial 的发射行：后端改结构了，这个守卫要跟着改")
	}

	// 前端：注册两个事件名 + handleChatEvent 有分支 + 分支读的 data.* ⊆ {chars}
	html := embeddedIndex(t)
	for _, name := range []string{"truncated", "partial_kept"} {
		if !strings.Contains(html, `on("`+name+`"`) {
			t.Errorf("前端 eventsFor 未注册 %s：该帧会被静默丢弃", name)
		}
		j := strings.Index(html, `case "`+name+`":`)
		if j < 0 {
			t.Errorf("前端 handleChatEvent 没有 %s 分支", name)
			continue
		}
		end := strings.Index(html[j:], "\n    case \"")
		if end < 0 {
			t.Errorf("找不到 %s 分支的终点", name)
			continue
		}
		used := false
		for _, m := range regexp.MustCompile(`\bdata\.([a-z_][a-z_0-9]*)`).FindAllStringSubmatch(html[j:j+end], -1) {
			used = true
			if m[1] != "chars" {
				t.Errorf("前端 %s 分支读了 data.%s：后端只发 chars（与 type）", name, m[1])
			}
		}
		if !used {
			t.Errorf("前端 %s 分支没读任何 data.*：事件名注册了却不用，多半渲染丢了", name)
		}
	}
}

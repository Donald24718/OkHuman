// 前端读压缩事件时，只能读后端真发出去的键。这条不是洁癖：这个文件里曾经长期写着
// data.forced / data.sum_window 参与的拼接，而 payload 里没有 forced、那段三元式的
// 两个分支都是空串 —— 徽章上的"⚠正文超 … 上限已硬截断"因此永远缺一块，且没人报错。
// 两边的键名都从源码现取（不手抄清单），改了后端不跟前端、或反过来，这里就红。
package server

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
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
	html := readSource(t, filepath.Join(root, "webui", "index.html"))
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

func keysOf(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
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

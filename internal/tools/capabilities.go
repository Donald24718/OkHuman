package tools

// capabilities 元工具（2026-12-21 内化）：把原 scout 插件（Go 常驻服务 :8480）的搜索面
// 搬进主进程。引擎在 internal/capsearch（无状态：每次调用现扫现打分）。
//
// 三个动作：q 找能力 / check 查语料健康 / rules 取规范全文。为什么无状态、为什么不缓存，
// 实测依据都写在 capsearch 的包注释里。为什么多词一次调用：一次工具调用省的是我的往返，
// 不是毫秒（实测四组词顺序 22.2 ms、并发 10.6 ms——省 12 ms，不值得单独成为理由）。
// 为什么"重复条目精简"而不是"合并去重封顶"：每词各自的排行是有效信息（哪种说法有货、
// 哪个词根本搜不到 → 说明 keywords 该补），合并会把它抹掉；实测四组词全量 18 KB → 精简 8.9 KB。

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"

	"okhuman/internal/capsearch"
	"okhuman/internal/types"
)

// SearchSpec capabilities 的范围与上限（由配置给出，与工具表同源生成——描述里的根目录和
// 数字必须与执行时一致，否则我基于假数字做决策，同 tools.timeout_sec 那次的教训）。
type SearchSpec struct {
	Roots    []string
	MaxWords int
	Top      int
}

const (
	DefaultSearchMaxWords = 10
	MaxSearchMaxWords     = 20 // 再大等于没有约束：20 组词的最坏返回已是百 KB 量级
	DefaultSearchTop      = 10
	MaxSearchTop          = 50
	// maxRuleBytes rules 的上限：RULE.md 是给人和 agent 读的规范，不该长到能淹没会话。
	// 超了就明说是截断的——半份规范比没有规范危险，所以必须说出来。
	maxRuleBytes = 256 << 10
)

var searchSpec atomic.Pointer[SearchSpec]

// normalizeSearch 兜底与整形。根一律转成绝对路径：描述里要写实况，相对根在别的 cwd 下
// 扫到的是别的东西（systemd 单元、探针、测试的 cwd 各不相同）。
// 纯函数，不碰全局：存进全局是调用方的事（只有 Configure 一处）。工具表由参数生成，
// 四条 spec 同一个入口——否则"描述与执行同源"靠的是调用顺序，不是结构。
func normalizeSearch(ss SearchSpec) SearchSpec {
	if ss.MaxWords <= 0 || ss.MaxWords > MaxSearchMaxWords {
		ss.MaxWords = DefaultSearchMaxWords
	}
	if ss.Top <= 0 || ss.Top > MaxSearchTop {
		ss.Top = DefaultSearchTop
	}
	roots := []string{}
	seen := map[string]bool{}
	for _, r := range ss.Roots {
		r = strings.TrimSpace(r)
		if r == "" {
			continue
		}
		if !filepath.IsAbs(r) {
			if abs, err := filepath.Abs(r); err == nil {
				r = abs
			}
		}
		r = filepath.Clean(r)
		if seen[r] {
			continue
		}
		seen[r] = true
		roots = append(roots, r)
	}
	ss.Roots = roots
	return ss
}

// currentSearch 只读：未接线时返回出厂空范围（不写回全局）。
func currentSearch() SearchSpec {
	if p := searchSpec.Load(); p != nil {
		return *p
	}
	return normalizeSearch(SearchSpec{})
}

// capabilitiesDescription 由当前配置现生成。根目录与上限都写实际值，不写"可配"。
func capabilitiesDescription(ss SearchSpec) string {
	roots := "（当前没有配置任何根：search.roots 为空，本工具只会报告这一点）"
	if len(ss.Roots) > 0 {
		roots = "\n" + strings.Join(ss.Roots, "\n")
	}
	return `查本机的能力包（插件与技能）。每条能力都不是设计出来的，而是某次真实做完、验收过之后留下的：` +
		`入口、参数、上限、判据，和当时踩过的坑。它随我的工作不断变长——今天做得成的事，多半是以前某次做完后写下的。` +
		`它不在我的内置工具里，但一次调用就能取到。不取，我就只能凭记忆硬编，而记忆不会随这里变长。所以：` +
		`凡超出内置工具的事，先来这里搜一次再决定怎么做；「做不到」只能在我确实搜过之后说（反例在案：没搜就自己啃了一段 OCR，绕了一大圈）。

当前扫描的根（实时来自配置）：` + roots + `
每次调用现扫现打分，不缓存。刚改过的 meta.json 立即生效，不需要刷索引。

要新建 / 改动 / 挪动重排插件或技能，要立一份长期维护的东西（母文档 + 按任务域切的子文档），或要改任何文档的
形状：先 rules=true 取规范全文，再动手。合法位置与目录布局、必备文件与 meta.json 必填字段、母文档两张路由表
与「不得出现参数/端口/数字」的硬判据、keywords 的边界与改词后的闸门、写作纪律（含「文档随实现走」）、
解耦契约——规范只在那一份里，提示词与本文都不复述、不给节选（它各节互相引用，半份会让人照着半份写歪）。

参数（三选一或组合）：q = 一组查询词（最多 ` + fmt.Sprint(ss.MaxWords) + ` 组，超出报错，不截断、不丢词）。
      check = true：附带语料健康自检（可与 q 同时给，两者都给就两件都做）——各根能否读、条目数、缺 keywords 的条目、keywords 里没有拉丁别名的条目、
              缺规范文件的根、meta.json 解析失败。
      rules = true：返回各根规范文件全文（就是上一条要取的那份）。
      self = true：本二进制自己的全部接口与源码版本（清单来自分派表，加路由自动多一条）。

索引只有关键词匹配，没有语义。把需求拆成 2–4 组词一起传进来分别搜：中文口语说法 / 动作名 /
英文工具名与别名（例：「看图」「read image」「image」）。一次传多词是省往返，不是只搜一个词再猜。

返回：按你给的词序分节（与执行并发无关，顺序稳定可复现），每节是该词的前 ` + fmt.Sprint(ss.Top) + ` 名排行，
并给出命中总数（不告诉你被截掉多少，我会把"只列了几条"误读成"只有几条"）。字段原样给出一条一个 JSON
对象 name / kind / score / breakdown / keywords / summary / path——不替你提字段，不替你格式化。
同一条目被多个词命中：按词序第一次给全文，其后只给 name 和 score 并注明在哪一节出现过，排行仍然完整。
某个词 0 命中也照样返回那一节：「搜不到」是有效信号——要么换个说法，要么那里的 keywords 该补了。

规矩：score 只能用来排序，不能用来断定「没有」。上榜候选一律去 cat 它的 README.md / SKILL.md 确认，
不许按分数自断。换两三组词仍无 → 先 check；确无才退回 bash（ls / grep）。本工具只读各条目的
meta.json 与根的 RULE.md，不读其它正文——要看内容去 cat。`
}

func capabilitiesSpec(ss SearchSpec) types.ToolSpec {
	return types.ToolSpec{
		Name:        "capabilities",
		Description: capabilitiesDescription(ss),
		Parameters: types.ToolParameters{
			Type: "object",
			Properties: map[string]interface{}{
				"q": map[string]interface{}{
					"type":        "array",
					"items":       map[string]interface{}{"type": "string"},
					"description": fmt.Sprintf("一组查询词（最多 %d 组，超出报错）；同一需求拆成中文口语 / 动作名 / 英文别名几组一起传", ss.MaxWords),
				},
				"check": map[string]interface{}{"type": "boolean",
					"description": "true = 附带语料健康自检（可与 q 同时给）"},
				"rules": map[string]interface{}{"type": "boolean",
					"description": "true = 返回各根 RULE.md 全文（建/改插件或技能前先取）"},
				"self": map[string]interface{}{"type": "boolean",
					"description": "true = 本实例的全部接口清单与源码版本"},
			},
		},
	}
}

// ---------- 执行 ----------

func toolCapabilities(args map[string]interface{}) (string, error) {
	ss := currentSearch()
	words := parseWords(args["q"])
	check := boolArg(args["check"])
	rules := boolArg(args["rules"])
	self := boolArg(args["self"])
	if len(words) == 0 && !check && !rules && !self {
		return "", fmt.Errorf("q / check / rules / self 至少要给一个（q 是一组查询词，check=true 自检，rules=true 取规范，self=true 取本实例自己的接口清单）")
	}
	if len(words) > ss.MaxWords {
		// 报错而不是截断：悄悄丢掉第 N 组词，会把"我没搜到"变成假阴性——那是最难发现的错法。
		return "", fmt.Errorf("一次最多 %d 组查询词，这次给了 %d 组", ss.MaxWords, len(words))
	}

	b := &strings.Builder{}
	if len(words) > 0 || check {
		docs, problems := capsearch.Scan(ss.Roots)
		if check {
			writeHealth(b, ss, docs, problems)
		}
		if len(words) > 0 {
			writeSearch(b, ss, docs, words)
		}
		if len(problems) > 0 && !check {
			b.WriteString(fmt.Sprintf("\n语料缺陷 %d 条（要明细用 check=true）\n", len(problems)))
		}
	}
	if rules {
		writeRules(b, ss)
	}
	if self {
		writeSelfAPI(b)
	}
	return b.String(), nil
}

// parseWords 容忍字符串与数组两种写法（模型给单词时写成字符串很自然）。空串与重复词静默合并：
// 重复的那一节本就只剩"见上面"，节数与编号会把它露出来，所以不另加提示。
func parseWords(v interface{}) []string {
	raw := []string{}
	switch t := v.(type) {
	case string:
		raw = []string{t}
	case []interface{}:
		for _, x := range t {
			if s, ok := x.(string); ok {
				raw = append(raw, s)
			}
		}
	}
	out := []string{}
	seen := map[string]bool{}
	for _, w := range raw {
		w = strings.TrimSpace(w)
		if w == "" || seen[w] {
			continue
		}
		seen[w] = true
		out = append(out, w)
	}
	return out
}

func boolArg(v interface{}) bool {
	s, ok := v.(string)
	if ok {
		s = strings.ToLower(strings.TrimSpace(s))
		return s == "true" || s == "1" || s == "yes"
	}
	b, ok2 := v.(bool)
	return ok2 && b
}

// writeSearch 现扫一次，各词并发打分（实测 2.1×；写进各自的槽位，输出仍按词序）。
// 重复条目的精简按**词序**决定归属，不按并发完成顺序——否则同一输入每次运行"哪条有全文"会变。
func writeSearch(b *strings.Builder, ss SearchSpec, docs []capsearch.Doc, words []string) {
	res := make([][]capsearch.Hit, len(words))
	tot := make([]int, len(words))
	var wg sync.WaitGroup
	for i, w := range words {
		wg.Add(1)
		go func(i int, w string) {
			defer wg.Done()
			res[i], tot[i] = capsearch.Rank(docs, w, ss.Top)
		}(i, w)
	}
	wg.Wait()

	// path 是身份（同名两条在不同路径都留着，由我决定删哪个——这是语料侧的既有语义）
	seenAt := map[string]string{}
	for i, w := range words {
		b.WriteString(fmt.Sprintf("\n== 第 %d 组词 %q：命中 %d 条，列前 %d 名\n", i+1, w, tot[i], len(res[i])))
		if len(res[i]) == 0 {
			b.WriteString("  （0 命中）这一节留着是有用的：说明这组说法在这批 keywords/summary 里没有痕迹——换个说法再试，或该给相关条目补 keywords。\n")
			continue
		}
		for r, h := range res[i] {
			if at, dup := seenAt[h.Path]; dup {
				b.WriteString(fmt.Sprintf("  %d. %s\n", r+1, jsonLine(map[string]any{"name": h.Name, "score": h.Score, "same_as": at})))
				continue
			}
			seenAt[h.Path] = fmt.Sprintf("第 %d 组词 #%d", i+1, r+1)
			b.WriteString(fmt.Sprintf("  %d. %s\n", r+1, hitJSON(h)))
		}
	}
}

// hitJSON 一条一个 JSON 对象，键名与索引服务的返回一致（name/kind/score/breakdown/
// keywords/summary/path）：换到内置不改口径，我也不必猜键名。不转义 HTML，中文保持可读。
func hitJSON(h capsearch.Hit) string {
	return jsonLine(map[string]any{
		"name": h.Name, "kind": h.Kind, "score": h.Score,
		"breakdown": map[string]any{"score": h.Score, "nameKw": h.NameKw, "kwKw": h.KwKw, "sumKw": h.SumKw, "pathKw": h.PathKw},
		"keywords":  h.Keywords, "summary": h.Summary, "path": h.Path,
	})
}

func jsonLine(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return fmt.Sprintf("{\"encode_error\":%q}", err.Error())
	}
	return strings.TrimRight(buf.String(), "\n")
}

// writeHealth 自检面（替代原 /doctor）：能不能读、有多少条、什么缺了。只列事实，
// 判断归我。no_latin_alias 是词桥删掉后补的：跨语言能不能被搜到，取决于 keywords 写没写。
func writeHealth(b *strings.Builder, ss SearchSpec, docs []capsearch.Doc, problems []capsearch.Problem) {
	b.WriteString(fmt.Sprintf("\n== 自检：根 %d 个，条目 %d 条，语料缺陷 %d 条\n", len(ss.Roots), len(docs), len(problems)))
	for _, p := range problems {
		b.WriteString(fmt.Sprintf("  缺陷 %s：%s\n", p.Path, p.Issue))
	}
	missingKW, noLatin, noRule := []string{}, []string{}, []string{}
	for _, d := range docs {
		if strings.TrimSpace(d.Keywords) == "" {
			missingKW = append(missingKW, d.Path)
		} else if !hasLatin(d.Keywords) {
			noLatin = append(noLatin, d.Path)
		}
	}
	for _, r := range ss.Roots {
		if findRuleFile(r) == "" {
			noRule = append(noRule, r)
		}
	}
	list := func(title string, xs []string) {
		b.WriteString(fmt.Sprintf("  %s：%d\n", title, len(xs)))
		for _, x := range xs {
			b.WriteString(fmt.Sprintf("    %s\n", x))
		}
	}
	list("缺 keywords（必填字段没写，这条只能靠 summary 被搜到）", missingKW)
	list("keywords 里没有任何拉丁别名（用英文说法搜不到它）", noLatin)
	list("根里没有规范文件（rule.md 的任意大小写形式都没有）", noRule)
}

// writeRules 各根 RULE.md 全文，逐字。缺了明说；超 maxRuleBytes 只给前一段并明说是截断的。
func writeRules(b *strings.Builder, ss SearchSpec) {
	for _, r := range ss.Roots {
		name := findRuleFile(r) // 大小写不敏感（2026-12-21，主人定：本来就没规定大小写，所以不评判、不标注）
		if name == "" {
			b.WriteString(fmt.Sprintf("\n== %s：没有规范文件（rule.md 的任意大小写形式都没有）\n", r))
			continue
		}
		p := filepath.Join(r, name)
		data, err := os.ReadFile(p)
		if err != nil {
			b.WriteString(fmt.Sprintf("\n== %s：读不出来：%v\n", p, err))
			continue
		}
		if len(data) > maxRuleBytes {
			b.WriteString(fmt.Sprintf("\n== %s（前 %d 字节，共 %d 字节：已截断，全文用 bash cat %s）\n", p, maxRuleBytes, len(data), p))
			b.Write(data[:maxRuleBytes])
			continue
		}
		b.WriteString(fmt.Sprintf("\n== %s（%d 字节，全文）\n", p, len(data)))
		b.Write(data)
	}
}

// ruleFileName 首选名（与 RULE 里的写法一致）。大小写不是规定，所以不作要求：
// 同名任意大小写都算，两个都在时优先用这个写法——只是为了结果可复现，不是因为另一个错。
const ruleFileName = "RULE.md"

// findRuleFile 在某根下找规范文件（只看这一层，不去别处猜）。大小写不敏感
// （2026-12-21 主人定：本来就没规定大小写）。同名多个变体时按名字排序取第一个，
// 保证同一目录每次结果一样。
func findRuleFile(dir string) string {
	if _, err := os.Stat(filepath.Join(dir, ruleFileName)); err == nil {
		return ruleFileName
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var hits []string
	for _, e := range ents {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(e.Name(), ruleFileName) {
			hits = append(hits, e.Name())
		}
	}
	if len(hits) == 0 {
		return ""
	}
	sort.Strings(hits)
	return hits[0]
}

func hasLatin(s string) bool {
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
			return true
		}
	}
	return false
}

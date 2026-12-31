// Package capsearch = 能力包索引（原 scout 插件的搜索面，2026-12-21 内化）。
//
// 无状态：每次调用现扫现打分，不缓存、不落盘、不做跨实例同步。理由都是实测
// （2026-12-21）：真实语料 28 条全扫 10 ms、查询 5–7 ms；合成语料到 4000 条
// 冷启动单次 832 ms（0.21 ms/条，秒级门槛 ≈4800 条）；而"判断一份持久化索引
// 是否过期"本身要付重建成本的 27–50%——缓存省不到东西，只多出一个会陈旧的副本。
//
// 分词与打分照搬 scout（去掉中英词桥）：中文 unigram+bigram、英文数字整词；
// score = 0.30*name + 0.35*keywords + 0.25*summary + 0.10*path，阈值 >0.02。
// 词桥（xling）已删（2026-12-21，主人定）：它做的事是补 keywords 里没写的跨语言
// 别名，那种信号的正确位置是各条目的 keywords；且工具要求一次传多组词，实测两处
// 损失里两处由多词补回，剩下的一处（出片插件因 <Audio N> 标签被"转写音频"抬上来）
// 本来就是桥造的误召回。缺英文别名现在由 Check 列出来，不再由索引长期补贴。
package capsearch

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Doc 一个能力包条目：目录里带 meta.json 且 summary 非空。
type Doc struct {
	Name     string `json:"name"`
	Keywords string `json:"keywords,omitempty"`
	Summary  string `json:"summary"`
	Path     string `json:"path"`
	Kind     string `json:"kind"` // plugin | skill
}

// Problem 语料侧的缺陷（解析失败、keywords 形状不对、根不可读）。
type Problem struct {
	Path  string `json:"path"`
	Issue string `json:"issue"`
}

// Breakdown 各字段贡献，随分数一起给出：我要能看出它是被哪个字段命中的。
type Breakdown struct {
	Score  float64 `json:"score"`
	NameKw float64 `json:"nameKw"`
	KwKw   float64 `json:"kwKw"`
	SumKw  float64 `json:"sumKw"`
	PathKw float64 `json:"pathKw"`
}

// Hit 一条结果。
type Hit struct {
	Doc
	Breakdown
}

// ---------- 分词：中文 字符 unigram+bigram（免分词库），英文/数字 整词 ----------

func isCJK(r rune) bool {
	return (r >= 0x4e00 && r <= 0x9fff) || (r >= 0x3400 && r <= 0x4dbf)
}

// tokenize：分词口径只有一份（不导出：包外没有调用方，测试在同包）。
func tokenize(s string) []string {
	norm := strings.ToLower(s)
	out := []string{}
	runes := []rune(norm)
	i := 0
	for i < len(runes) {
		c := runes[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') {
			j := i
			for j < len(runes) && ((runes[j] >= 'a' && runes[j] <= 'z') || (runes[j] >= '0' && runes[j] <= '9')) {
				j++
			}
			out = append(out, string(runes[i:j]))
			i = j
		} else if isCJK(c) {
			j := i
			for j < len(runes) && isCJK(runes[j]) {
				j++
			}
			run := runes[i:j]
			for k := range run {
				out = append(out, string(run[k]))
			}
			for k := 0; k+1 < len(run); k++ {
				out = append(out, string(run[k])+string(run[k+1]))
			}
			i = j
		} else {
			i++
		}
	}
	return out
}

// coverage queryTokens 在 field 里的覆盖率 |q∩f|/|q|
func coverage(queryTokens []string, field string) float64 {
	qset := map[string]bool{}
	for _, t := range queryTokens {
		qset[t] = true
	}
	if len(qset) == 0 {
		return 0
	}
	fset := map[string]bool{}
	for _, t := range tokenize(field) {
		fset[t] = true
	}
	hit := 0
	for t := range qset {
		if fset[t] {
			hit++
		}
	}
	return float64(hit) / float64(len(qset))
}

func r4(f float64) float64 { return float64(int64(f*10000+0.5)) / 10000 }

// score 四个字段各自的贡献 + 合分。权重与阈值是打分口径的一部分，不在调用方。
func score(d Doc, q string) Breakdown {
	qTokens := tokenize(q)
	ql := strings.ToLower(strings.TrimSpace(q))
	nl := strings.ToLower(d.Name)
	var nameKw float64
	if nl == ql {
		nameKw = 1
	} else if strings.HasPrefix(nl, ql) || strings.HasPrefix(ql, nl) {
		nameKw = 0.9
	} else {
		nameKw = 0.6*coverage(qTokens, d.Name) + 0.4*coverage(tokenize(d.Name), q)
	}
	kwKw := coverage(qTokens, d.Keywords)
	sumKw := coverage(qTokens, d.Summary)
	pathKw := coverage(qTokens, strings.ReplaceAll(d.Path, string(filepath.Separator), " "))
	return Breakdown{
		Score:  r4(0.30*nameKw + 0.35*kwKw + 0.25*sumKw + 0.10*pathKw),
		NameKw: r4(nameKw), KwKw: r4(kwKw), SumKw: r4(sumKw), PathKw: r4(pathKw),
	}
}

// Rank 现扫语料并取前 top 名（score > 0.02 才算命中），同时返回**命中总数**：
// 只给前几名而不说被截掉多少，调用方会把"我只列了 10 条"误读成"只有 10 条"。
// 排序：分数降序，同分按路径升序——不看遍历顺序，否则同分的两条今天这个在前明天那个在前。
func Rank(docs []Doc, q string, top int) ([]Hit, int) {
	out := []Hit{}
	for _, d := range docs {
		b := score(d, q)
		if b.Score > 0.02 {
			out = append(out, Hit{Doc: d, Breakdown: b})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].Path < out[j].Path
	})
	total := len(out)
	if len(out) > top {
		out = out[:top]
	}
	return out, total
}

// ---------- 语料扫描（口径与 RULE.md 一致） ----------

// splitInlineKeywords：历史上大家把触发词写在 summary 末尾的「关键词：…」里。
// 显式 keywords 优先，内联那截切出来并进去并从 summary 摘掉——同一信号不能算两遍。
// 触发词惯例写在 summary **末尾**（2026-12-30 审计：旧式取首次出现处，正文里
// 提前出现「关键词：」会把真 summary 砍掉）→ 取贴近末尾那一处。
func splitInlineKeywords(summary, explicit string) (string, string) {
	seps := []string{"关键词：", "关键词:"}
	cut := -1
	for _, s := range seps {
		if j := strings.LastIndex(summary, s); j >= 0 && (cut < 0 || j > cut) {
			cut = j
		}
	}
	kw := strings.TrimSpace(explicit)
	if cut >= 0 {
		tail := strings.TrimSpace(summary[cut:])
		for _, s := range seps {
			tail = strings.TrimPrefix(tail, s)
		}
		tail = strings.TrimSpace(strings.Trim(tail, "*"))
		summary = strings.TrimSpace(summary[:cut])
		if kw == "" {
			kw = tail
		} else if tail != "" {
			kw = kw + " " + tail
		}
	}
	return summary, kw
}

// kindOf：skill 与 plugin 的区分看在不在 skills 树下（2026-11-05 前所有条目都曾被误写成
// plugin，因此分错过一次——这里必须分对）。
func kindOf(path string) string {
	sep := string(filepath.Separator)
	for _, marker := range []string{"OkHuman_skill", "skills"} {
		if strings.Contains(path, sep+marker+sep) {
			return "skill"
		}
	}
	return "plugin"
}

// metaFile：keywords 允许字符串或字符串数组（2026-11-05：写成数组时按 string 解码失败
// → 整条被静默丢掉，索引 26 变 25 才发现）。解析失败一律记进 problems，不静默跳过。
type metaFile struct {
	Name     string          `json:"name"`
	Summary  string          `json:"summary"`
	Keywords json.RawMessage `json:"keywords"`
}

func keywordsText(raw json.RawMessage) (string, string) {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return "", ""
	}
	var str string
	if json.Unmarshal([]byte(s), &str) == nil {
		return strings.TrimSpace(str), ""
	}
	var arr []string
	if json.Unmarshal([]byte(s), &arr) == nil {
		return strings.TrimSpace(strings.Join(arr, " ")), ""
	}
	var anyv []any
	if json.Unmarshal([]byte(s), &anyv) == nil {
		out := make([]string, 0, len(anyv))
		for _, v := range anyv {
			out = append(out, fmt.Sprint(v))
		}
		return strings.TrimSpace(strings.Join(out, " ")), ""
	}
	return "", "keywords 必须是字符串或字符串数组，这条的 keywords 没被索引"
}

// assetDirs：运行时资产目录不进去走（venv/模型/声纹/数据）。名字撞车的目录若自带
// meta.json，它就是能力包本体，不能当资产跳过（2026-10-16 asr 差点因此进不了索引）。
var assetDirs = map[string]bool{"venv": true, "kokoro_venv": true, "asr": true, "speaker": true, "data": true}

// Scan 扫全部根，返回条目与语料缺陷。根不存在/不可读记进 problems——不能静默：
// 静默会让"没有能力包"看起来像"没有能力"。
func Scan(roots []string) ([]Doc, []Problem) {
	docs := []Doc{}
	problems := []Problem{}
	for _, root := range roots {
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			problems = append(problems, Problem{root, "根目录读不到（不存在或不是目录）"})
			continue
		}
		collect(root, &docs, &problems)
	}
	return docs, problems
}

func collect(root string, docs *[]Doc, problems *[]Problem) {
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) (r error) {
		if err != nil {
			return nil // 不可读子目录：跳过不中断
		}
		if !d.IsDir() {
			return nil
		}
		name := d.Name()
		if path != root && strings.HasPrefix(name, ".") {
			return filepath.SkipDir
		}
		if path != root && assetDirs[name] {
			if _, e := os.Stat(filepath.Join(path, "meta.json")); e != nil {
				return filepath.SkipDir
			}
		}
		b, e2 := os.ReadFile(filepath.Join(path, "meta.json"))
		if e2 != nil {
			return nil
		}
		var meta metaFile
		if err := json.Unmarshal(b, &meta); err != nil {
			*problems = append(*problems, Problem{path, "meta.json 解析失败：" + err.Error()})
			return nil
		}
		kwVal, kwIssue := keywordsText(meta.Keywords)
		if kwIssue != "" {
			*problems = append(*problems, Problem{path, kwIssue})
		}
		entryName := name
		if n := strings.TrimSpace(meta.Name); n != "" {
			entryName = n
		}
		summary, keywords := splitInlineKeywords(strings.TrimSpace(meta.Summary), kwVal)
		if summary == "" {
			return nil // 无 summary → 跳过（简介一律模型自写，不抓文件内容）
		}
		// 子技能不独立建索引（2026-11-05 主人定）：这个目录自认成文档后，它下面的一切
		// 都属于它的子模块，只通过母文档的路由表被发现。同名也不去重：两条都留下，
		// 让 agent 看见两处自己决定删哪个。
		defer func() { r = filepath.SkipDir }()
		*docs = append(*docs, Doc{entryName, keywords, summary, path, kindOf(path)})
		return nil
	})
}

package capsearch

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

// 分词口径：ASCII 字母数字连续段 = 一个词（小写化）；中文串 → 单字 + 相邻二元。
// 这条钉住的是"不分大小写"与"无词库"两个承诺。
func TestTokenizeShape(t *testing.T) {
	got := tokenize("Image Foo123 看图")
	want := []string{"image", "foo123", "看", "图", "看图"}
	gs := append([]string(nil), got...)
	sort.Strings(gs)
	ws := append([]string(nil), want...)
	sort.Strings(ws)
	if len(gs) != len(ws) {
		t.Fatalf("分词结果不同：\n得 %v\n望 %v", got, want)
	}
	for i := range gs {
		if gs[i] != ws[i] {
			t.Fatalf("分词结果不同：\n得 %v\n望 %v", got, want)
		}
	}
	if tokenize("IMAGE") == nil || tokenize("image")[0] != "image" {
		t.Errorf("大小写必须等价")
	}
}

// 打分权重是口径的一部分（0.30/0.35/0.25/0.10，阈值 >0.02）。期望值按公式手算，
// 不是从代码里抄——将来谁动权重，这条就该红。
func TestScoreWeightsAreFrozen(t *testing.T) {
	// Path 故意不含目录名 alpha：真实语料里 path 一定含目录名，所以 name 全等通常还会
	// 通过 pathKw 再加 0.10（同一条目的自然结果，不是 bug）。这里要的是纯 name 命中。
	d := Doc{Name: "alpha", Keywords: "看图", Summary: "无关内容", Path: "/x/somewhere-else", Kind: "plugin"}
	// keywords 完全覆盖查询（qTokens = 看/图/看图 三个，字段分词同样三个）→ kwKw=1，其余 0
	if got := score(d, "看图"); got.KwKw != 1 || got.Score != 0.35 || got.NameKw != 0 || got.SumKw != 0 || got.PathKw != 0 {
		t.Errorf("keywords 命中应当恰好 0.35，得 %+v", got)
	}
	// 查询与 name 全等 → nameKw=1，合分 0.30
	if got := score(d, "alpha"); got.NameKw != 1 || got.Score != 0.3 {
		t.Errorf("name 全等应当恰好 0.30，得 %+v", got)
	}
	// 毫不相干 → 不越过 0.02 阈值
	if got := score(d, "飞机火箭登月"); got.Score > 0.02 {
		t.Errorf("不相关条目越过了阈值：%+v", got)
	}
}

func TestRankReportsTotalAndOrdersStably(t *testing.T) {
	docs := []Doc{
		{Name: "zeta", Keywords: "看图", Path: "/b/zeta"},
		{Name: "alfa", Keywords: "看图", Path: "/a/alfa"},
		{Name: "mid", Keywords: "看图", Path: "/c/mid"},
	}
	hits, total := Rank(docs, "看图", 2)
	if total != 3 {
		t.Errorf("命中总数应为 3，得 %d", total)
	}
	if len(hits) != 2 {
		t.Fatalf("top=2 应只返回 2 条，得 %d", len(hits))
	}
	// 同分按路径升序，不看遍历顺序
	if hits[0].Path != "/a/alfa" || hits[1].Path != "/b/zeta" {
		t.Errorf("同分排序不稳定：%v", []string{hits[0].Path, hits[1].Path})
	}
}

// 扫描口径（与 RULE 一致）：父目录带 meta.json 就自认成文档，子里不再各建一条；
// 运行时资产目录跳过，但名字撞车而自带 meta.json 的目录是能力包本体。
func TestScanSemantics(t *testing.T) {
	root := t.TempDir()
	mk := func(dir, content string) {
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "meta.json"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("parent", `{"name":"parent","keywords":"k","summary":"母文档"}`)
	mk("parent/child", `{"name":"child","keywords":"k","summary":"子模块不该各建一条"}`)
	// venv 自己不建条目，且不进去走：里面埋一条 meta.json 也不该被索引
	mk("venv/pkgx", `{"name":"venvish","keywords":"k","summary":"资产目录深处的一条，不该进索引"}`)
	mk("asr", `{"name":"asr","keywords":"k","summary":"与资产目录同名但它是本体"}`)
	mk("nosummary", `{"name":"nosum","keywords":"k"}`) // 无 summary → 跳过
	docs, problems := Scan([]string{root})
	if len(problems) != 0 {
		t.Fatalf("不该有缺陷：%v", problems)
	}
	got := []string{}
	for _, d := range docs {
		got = append(got, d.Name)
	}
	sort.Strings(got)
	want := []string{"asr", "parent"}
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Errorf("建出的条目不对：得 %v 望 %v", got, want)
	}
}

// 根读不到必须报出来：静默会让"没有能力包"看起来像"没有能力"。
func TestScanUnreadableRootIsAProblem(t *testing.T) {
	docs, problems := Scan([]string{filepath.Join(t.TempDir(), "不存在")})
	if len(docs) != 0 {
		t.Errorf("不存在的根却建出了条目")
	}
	if len(problems) != 1 {
		t.Fatalf("应当报一条根缺陷，得 %d", len(problems))
	}
}

// keywords 允许字符串或字符串数组（曾因按 string 解码失败而整条被静默丢掉）。
func TestKeywordsAcceptStringOrArray(t *testing.T) {
	root := t.TempDir()
	mk := func(dir, content string) {
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "meta.json"), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("arr", `{"name":"arr","keywords":["看图","图片"],"summary":"数组写法"}`)
	mk("str", `{"name":"str","keywords":"看图 图片","summary":"字符串写法"}`)
	mk("bad", `{"name":"bad","keywords":{"oops":1},"summary":"形状不对"}`)
	docs, problems := Scan([]string{root})
	if len(docs) != 3 {
		t.Fatalf("三条都该建出来（形状不对的那条也要建，只是 keywords 不索引）：%d", len(docs))
	}
	if len(problems) != 1 {
		t.Fatalf("形状不对必须记一条缺陷，得 %d", len(problems))
	}
	for _, d := range docs {
		if d.Name == "arr" && d.Keywords != "看图 图片" {
			t.Errorf("数组 keywords 没拼好：%q", d.Keywords)
		}
		if d.Name == "bad" && d.Keywords != "" {
			t.Errorf("形状不对的 keywords 不该被索引：%q", d.Keywords)
		}
	}
}

// 历史写法：关键词写在 summary 末尾的「关键词：…」里。切出来并进 keywords，并从 summary
// 摘掉——同一个信号不能算两遍。
func TestInlineKeywordsMovedOutOfSummary(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "old")
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(p, "meta.json"),
		[]byte(`{"name":"old","summary":"一段能力描述。关键词：看图 抽帧"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	docs, _ := Scan([]string{root})
	if len(docs) != 1 {
		t.Fatalf("应当建出一条，得 %d", len(docs))
	}
	if docs[0].Keywords != "看图 抽帧" {
		t.Errorf("内联关键词没并进 keywords：%q", docs[0].Keywords)
	}
	if docs[0].Summary != "一段能力描述。" {
		t.Errorf("summary 里那一截没摘掉：%q", docs[0].Summary)
	}
}

// 2026-12-30 审计：触发词惯例写在 summary **末尾**；旧式取首次出现处，
// 正文里自引「关键词：」会把真 summary 砍掉。
func TestInlineKeywordsCutAtLastOccurrence(t *testing.T) {
	summary, kw := splitInlineKeywords("这是描述。关键词：抽帧；关键词：看图", "")
	if summary != "这是描述。关键词：抽帧；" {
		t.Errorf("summary 被砍早了：%q", summary)
	}
	if kw != "看图" {
		t.Errorf("应取贴近末尾那处：%q", kw)
	}
	summary, kw = splitInlineKeywords("正文。关键词：B", "显式")
	if summary != "正文。" || kw != "显式 B" {
		t.Errorf("显式+内联合并口径变了：%q %q", summary, kw)
	}
}

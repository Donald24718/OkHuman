package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 语料夹具：一条正常、一条只有中文别名、一条英文、一条缺 keywords、一条 meta.json 损坏，
// 外加一个"父目录带 meta.json、子里还有 meta.json"的嵌套（父自认文档 → 子里不单独建条目）。
func fixtureRoot(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	mk := func(dir, meta string) {
		p := filepath.Join(root, dir)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "meta.json"), []byte(meta), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	mk("alpha", `{"name":"alpha","keywords":"看图 图片 image video","summary":"看任何来源的视频里有什么，抽帧拼成网格图"}`)
	mk("beta", `{"name":"beta","keywords":"音频 转写 语音","summary":"音频转文字服务"}`)
	mk("gamma", `{"name":"gamma","keywords":"generate picture image","summary":"生成图片与出图"}`)
	mk("nokey", `{"name":"nokey","summary":"没有关键词的一条"}`)
	mk("badmeta", `{"name":`)
	mk("alpha/sub", `{"name":"sub","keywords":"子技能","summary":"子里还有一条 meta，不该单独进索引"}`)
	if err := os.WriteFile(filepath.Join(root, "RULE.md"), []byte("# 规范全文\n## 目录布局\n照做\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root
}

func setSearch(roots []string, maxWords, top int) {
	// 走唯一的入口（Configure 才存全局）——测试不许再改全局状态以外的东西
	Configure(30000, 600000, SearchSpec{Roots: roots, MaxWords: maxWords, Top: top})
}

func TestCapabilitiesDescriptionCarriesConfiguredRoots(t *testing.T) {
	root := fixtureRoot(t)
	Configure(30000, 600000, SearchSpec{Roots: []string{root}, MaxWords: 3, Top: 5})
	specs := Specs()
	if len(specs) != 5 || specs[3].Name != "capabilities" {
		t.Fatalf("capabilities 没进工具表")
	}
	d := specs[3].Description
	for _, want := range []string{root, "最多 3 组", "前 5 名"} {
		if !strings.Contains(d, want) {
			t.Errorf("描述里没有 %q：描述必须写实况，不能写「可配」", want)
		}
	}
	// 同配置 → 逐字同文本（KV 前缀稳定）；换根 → 必须变（否则描述会说谎）
	Configure(30000, 600000, SearchSpec{Roots: []string{root}, MaxWords: 3, Top: 5})
	if d != Specs()[3].Description {
		t.Errorf("同配置两次生成的描述不一致，前缀会白作废")
	}
	Configure(30000, 600000, SearchSpec{Roots: []string{root + "/other"}, MaxWords: 3, Top: 5})
	if d == Specs()[3].Description {
		t.Errorf("换了根描述却没变：描述与实际执行不一致")
	}
}

func TestCapabilitiesRanksAndReportsTotal(t *testing.T) {
	root := fixtureRoot(t)
	setSearch([]string{root}, 10, 2)
	out, err := toolCapabilities(map[string]interface{}{"q": []interface{}{"图片"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `== 第 1 组词 "图片"：命中 2 条，列前 2 名`) {
		t.Errorf("没有把命中总数与列出条数分开报：\n%s", out)
	}
	// top=2 截掉了第三条（gamma 的 keywords 里也有 image，但按同分路径序）——总数必须仍报 2
	if strings.Count(out, "\"summary\"") != 2 {
		t.Errorf("全文条目数不对：\n%s", out)
	}
}

// 多词：每词各自的排行保留，重复条目按词序第一次给全文、其后只留 name+score 与出处。
func TestCapabilitiesElidesRepeatsButKeepsRanking(t *testing.T) {
	root := fixtureRoot(t)
	setSearch([]string{root}, 10, 10)
	out, err := toolCapabilities(map[string]interface{}{"q": []interface{}{"看图", "image"}})
	if err != nil {
		t.Fatal(err)
	}
	i1 := strings.Index(out, `== 第 1 组词 "看图"`)
	i2 := strings.Index(out, `== 第 2 组词 "image"`)
	if i1 < 0 || i2 < 0 || i1 > i2 {
		t.Fatalf("没有按词序分节：\n%s", out)
	}
	first, second := out[i1:i2], out[i2:]
	if !strings.Contains(first, `"summary"`) {
		t.Errorf("第一节没有全文字段")
	}
	if !strings.Contains(second, `"same_as"`) {
		t.Errorf("第二节里没有精简标记（重复条目应只留 name+score 与出处）：\n%s", second)
	}
	if strings.Contains(second, `"summary"`) {
		t.Errorf("第二节里出现了第二条全文（重复条目必须精简）：\n%s", second)
	}
	// 精简行仍带 score：排行是有效信息，只留 name 等于把"排第几"丢了
	var row map[string]any
	for _, line := range strings.Split(second, "\n") {
		if strings.Contains(line, "same_as") {
			if err := json.Unmarshal([]byte(strings.TrimSpace(line[strings.Index(line, "{"):])), &row); err != nil {
				t.Fatalf("精简行不是合法 JSON：%v\n%s", err, line)
			}
			if _, ok := row["score"]; !ok {
				t.Errorf("精简行没有 score：%s", line)
			}
			if _, ok := row["name"]; !ok {
				t.Errorf("精简行没有 name：%s", line)
			}
			break
		}
	}
}

func TestCapabilitiesKeepsEmptySection(t *testing.T) {
	root := fixtureRoot(t)
	setSearch([]string{root}, 10, 10)
	out, err := toolCapabilities(map[string]interface{}{"q": []interface{}{"zzz根本不存在"}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "（0 命中）") {
		t.Errorf("空命中那一节被省掉了——它是有效信号：\n%s", out)
	}
}

// 超出上限必须报错：静默丢掉一组词会把"我没搜到"变成假阴性。
func TestCapabilitiesTooManyWordsIsAnError(t *testing.T) {
	root := fixtureRoot(t)
	setSearch([]string{root}, 2, 10)
	_, err := toolCapabilities(map[string]interface{}{"q": []interface{}{"看图", "image", "视频"}})
	if err == nil || !strings.Contains(err.Error(), "一次最多 2 组") {
		t.Errorf("没有因超出 max_words 报错：%v", err)
	}
}

func TestCapabilitiesRulesReturnsFullText(t *testing.T) {
	root := fixtureRoot(t)
	setSearch([]string{root}, 10, 10)
	out, err := toolCapabilities(map[string]interface{}{"rules": true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "# 规范全文") || !strings.Contains(out, "## 目录布局") {
		t.Errorf("rules 没有返回全文：\n%s", out)
	}
	// 没有规范文件的根必须明说
	other := t.TempDir()
	setSearch([]string{root, other}, 10, 10)
	out2, err := toolCapabilities(map[string]interface{}{"rules": true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2, "没有规范文件") {
		t.Errorf("缺规范文件的根被静默跳过了：\n%s", out2)
	}
	// 大小写不兼容，但也不能让"没有规范"和旁边的 rule.md 并存着不说
	if err := os.WriteFile(filepath.Join(other, "rule.md"), []byte("小写规范"), 0o644); err != nil {
		t.Fatal(err)
	}
	out3, err := toolCapabilities(map[string]interface{}{"rules": true})
	if err != nil {
		t.Fatal(err)
	}
	// 大小写不敏感，且不评判（本来就没规定大小写）：读到就算读到
	if !strings.Contains(out3, "小写规范") || !strings.Contains(out3, "rule.md") {
		t.Errorf("没有按大小写不敏感读到 rule.md：\n%s", out3)
	}
	if strings.Contains(out3, "命名不符规范") || strings.Contains(out3, "建议改名") {
		t.Errorf("它对大小写做了评判，而我们没有这条规定：\n%s", out3)
	}
}

func TestCapabilitiesCheckSurfacesCorpusGaps(t *testing.T) {
	root := fixtureRoot(t)
	setSearch([]string{root}, 10, 10)
	out, err := toolCapabilities(map[string]interface{}{"check": true})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		filepath.Join(root, "nokey"),   // 缺 keywords
		filepath.Join(root, "beta"),    // 只有中文别名（词桥已删，跨语言取决于这里写没写）
		filepath.Join(root, "badmeta"), // meta.json 解析失败
	} {
		if !strings.Contains(out, want) {
			t.Errorf("自检没报出 %s：\n%s", want, out)
		}
	}
	// 父目录带 meta.json → 子里不单独建条目（RULE 的既有语义）
	if strings.Contains(out, filepath.Join(root, "alpha", "sub")) {
		t.Errorf("子技能被单独建了一条：\n%s", out)
	}
	// 根不存在也必须说出来，不能静默成"没有能力包"
	setSearch([]string{filepath.Join(root, "不存在")}, 10, 10)
	out2, err := toolCapabilities(map[string]interface{}{"check": true})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out2, "根目录读不到") {
		t.Errorf("不可读的根被静默处理了：\n%s", out2)
	}
}

// 并发只跑搜索，输出必须按词序、可复现：同输入两次逐字相同。
func TestCapabilitiesOutputIsDeterministic(t *testing.T) {
	root := fixtureRoot(t)
	setSearch([]string{root}, 10, 10)
	args := map[string]interface{}{"q": []interface{}{"看图", "image", "音频 转写", "生成图片"}}
	first, err := toolCapabilities(args)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 20; i++ {
		again, err := toolCapabilities(args)
		if err != nil {
			t.Fatal(err)
		}
		if again != first {
			t.Fatalf("第 %d 次输出与第一次不同（并发完成顺序漏进了结果）", i+1)
		}
	}
}

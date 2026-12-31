package tools

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// TestUnknownArgIsRejected 未知参数必须当场报错并列出合法键（2026-12-31）。
// 用 timeout_ms 做样本不是随手挑的：config 里那个 `tools.timeout_ms` 是改名前的旧键，
// 配了几天从没生效、也没人报错——同一个失败类（没人认领的键被静默丢掉）。
func TestUnknownArgIsRejected(t *testing.T) {
	Configure(30000, 600000, SearchSpec{})
	_, err := ExecuteTool("bash", map[string]interface{}{"command": "true", "timeout_ms": 60000000})
	if err == nil {
		t.Fatalf("未知参数 timeout_ms 没报错——它会被静默丢掉，调用方看不出来")
	}
	msg := err.Error()
	for _, want := range []string{"timeout_ms", "timeout_seconds", "command"} {
		if !strings.Contains(msg, want) {
			t.Errorf("报错里没提到 %q：%s", want, msg)
		}
	}
	// 对照：同一个工具，键都对就不该被这里挡。
	if e := checkToolArgs("state", map[string]interface{}{"action": "list"}); e != nil {
		t.Errorf("合法参数被误挡：%v", e)
	}
	if e := checkToolArgs("capabilities", map[string]interface{}{"q": []interface{}{"x"}, "self": true}); e != nil {
		t.Errorf("self 已声明却被挡（会挡住 2ba9663 的新特性）：%v", e)
	}
	// 未知工具不在这里报：那里的 default 能列出全部合法工具名。
	if e := checkToolArgs("no_such_tool", map[string]interface{}{"x": 1}); e != nil {
		t.Errorf("未知工具应在 default 报，不该在这里：%v", e)
	}
}

// TestSystemNoticeRefusalPrecedesArgCheck 小邻 的前置：system_notice 的止重试文案必须
// 先到。若先做参数校验，模型收到的是「未知参数 kind」，会换个键再试一遍。
func TestSystemNoticeRefusalPrecedesArgCheck(t *testing.T) {
	Configure(30000, 600000, SearchSpec{})
	for _, args := range []map[string]interface{}{nil, {"kind": "heartbeat"}, {"bogus": 1, "kind": "x"}} {
		text, refs, err := ExecuteToolWithAttaches("system_notice", args)
		if err != nil {
			t.Fatalf("带未知键也不该报错（那是参数纠错，会引来重试）：%v", err)
		}
		if refs != nil || !strings.Contains(text, "不要重试") {
			t.Errorf("必须原样拿到止重试文案，得到 %q refs=%v", text, refs)
		}
	}
}

// TestDeclaredArgsAreTheKeysActuallyRead 声明的参数 = 真读的参数。
// 需要它是因为这两半不在一个包里：state / view_image 的参数声明在 internal/tools，
// 真正读参数的是接线的执行方（server/statelayer.go 的 stateCall）。这张对照不靠谁去
// grep 两个包：任一侧改键名，这里红。
//   - 读到但没声明 → 模型永远传不进来，读到的永远是零值（静默）。
//   - 声明了但没人读 → 白声明，还让模型以为可以传。
//
// 两个已知前提（小影 2026-12-31 复核时点出，写在这里而不是留白）：
//   - 扫的是这两个包**含子包**的全部非测试 .go（WalkDir，不是只扫顶层）——否则将来包下
//     加一层、读点挪进子包，"未声明却被读"这一侧会**静默**漏掉，那才是危险的方向。
//   - 只认字面变量名 `args`。写成 `a := args` 再 `a["k"]` 就扫不到（欠扫）。这种改名
//     **通常**往"假红"方向响，但有一个前提：该键只有一处按字面的读点。两张表都是**按键名的
//     全局并集、不按工具**，而 `path` 同时被 state 与 view_image 声明、statelayer.go 还按
//     字面读它——所以**改任一边的 `path` 读点都是静默的**（改 view_image 一侧：statelayer 还在
//     按字面读；改 statelayer 一侧：view_image 还在读。2026-12-31 两边各实测一次 → 都绿）。作为对照，
//     只属于 bash 的 `args["timeout_seconds"]` 改成别名读法 → 红。
//     这个静默窗口有多大：现共 9 个不同参数名，被两个工具共用的只有 `path` 一个（取法：临时
//     `zz_*_test.go` 里遍历 `Specs()` 打印"键名→哪些工具"，跑完删；我这边两次独立核过）。
//     要按工具对照就得建"函数→属于哪个工具"的映射，纯文本扫描做不到，不值得为它加。
//
// 它兜的范围（小邻 2026-12-31 要求把这句写准，别把它读大）：这是**文本扫描**，兜的是最常见
// 的那类漂——改键名 / 声明漏了 / 声明没人读。它**看不见**键来自变量的取法（`args[k]`），
// 也不看这两个包之外的接线方。所以能说出口的是"声明的键与按字面键取参的地方双向对上"，
// 不是"参数的语义都被钉住了"。两条腿各自能单独触发（我各跑过一次：只改 statelayer 读的
// 一侧 → 两个方向都红；只在 capabilities 的 Properties 里多插一个没人读的键 → 只有
// "声明给了模型却没有任何地方读它"红）。
func TestDeclaredArgsAreTheKeysActuallyRead(t *testing.T) {
	Configure(30000, 600000, SearchSpec{})
	declared := map[string]bool{}
	for _, sp := range Specs() {
		for k := range sp.Parameters.Properties {
			declared[k] = true
		}
	}
	// kind 是有意不读的：system_notice 不参与参数语义，声明它只是让误调用看起来完整
	// （见 ExecuteToolWithAttaches 里那条先答）。这条例外写在这里，不藏进实现。
	unreadOK := map[string]bool{"kind": true}

	read := map[string]string{} // 键 → 首个读它的 文件:行
	for _, dir := range []string{".", filepath.Join("..", "server")} {
		err := filepath.WalkDir(dir, func(full string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			f := d.Name()
			if d.IsDir() || !strings.HasSuffix(f, ".go") || strings.HasSuffix(f, "_test.go") {
				return nil
			}
			src, err := os.ReadFile(full)
			if err != nil {
				return err
			}
			for _, re := range []*regexp.Regexp{
				regexp.MustCompile(`args\[\s*"([a-z_]+)"\s*\]`),
				regexp.MustCompile(`requireStr\(\s*args\s*,\s*"([a-z_]+)"\s*\)`),
			} {
				for _, m := range re.FindAllStringSubmatch(string(src), -1) {
					if _, seen := read[m[1]]; !seen {
						read[m[1]] = full
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatalf("扫 %s 失败（挪了包就改这里）: %v", dir, err)
		}
	}
	if len(read) == 0 {
		t.Fatalf("一个参数读取都没扫到——正则或扫描范围坏了，这条用例就空转了")
	}
	var keys []string
	for k := range read {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if !declared[k] {
			t.Errorf("读 %q（%s）但没有任何工具声明它：模型传不进来，读到的永远是零值", k, read[k])
		}
	}
	for k := range declared {
		if _, ok := read[k]; !ok && !unreadOK[k] {
			t.Errorf("%q 声明给了模型却没有任何地方读它", k)
		}
	}
}

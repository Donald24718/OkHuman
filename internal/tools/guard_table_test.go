// guard 验收契约（2026-12-30 小邻 判定表洗定版，50 条）：逐条 期望ID vs 实得。
// 条目与期望是契约，不许随实现改动；新加期望必须在当前 main 上能过，
// 确实还没过的先标 NOTE，收口前别删。
// 本文件并入 main 的原因：原表只活在 /mnt/ramdisk（掉电就没），而它是以后的验收契约。
package tools

import (
	"os"
	"testing"
)

// 探针：把判定表跑一遍，看实际行为与预期是否一致（不修改生产代码）
func TestGuardTableContract(t *testing.T) {
	const f = "/tmp/probe-guard-target.txt"
	if err := os.WriteFile(f, []byte("已有内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("/tmp/probe-guard-glob", []byte("已有内容"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove("/tmp/probe-guard-glob.txt") // 清掉上一轮 glob 展开的残留
	cases := []struct {
		cmd  string
		want string // 期望被拦的 ID，"" = 期望放行
	}{
		{"kill -1 123", ""},
		{"rm -rf /tmp/probe-x && cp a \"b/$d/\"", ""},
		{"cp a \"b/$d/\"", ""},
		{"rm -rf /tmp/probe-y; echo $d/", ""},
		{"rm -rf \"$d/\"", "rm-empty-var"},
		{"cd x && rm -rf \"$d/\"", "rm-empty-var"},
		{"rm -rf ./${d}/build", ""}, // 裁定（小黑 2026-12-30）：不拦——这条规则只在变量是路径第一段时成立，前面有显式锚点（./）就不是根。边界写在这儿，不当判据本身用。当前仍拦 = 待收
		{"rm -rf /tmp/probe-z && chmod -R 755 /opt/probe-x", ""},
		{"chmod -R 755 probe-x && tar czf a.tar \"$d/\"", ""}, // 已收（53a6a55 走同一个切段 helper）：留作回归
		{"for t in a b; do grep -c 'rm -rf' $t/x; done", ""},  // 已绿（53a6a55）：简化形状不触发；真被拦的是下面 printf 那条引号文本形状
		{"rm -rf $d/", "rm-empty-var"},
		{"kill -123", "kill-whole-group"},
		{"kill -TERM -123", "kill-whole-group"},
		{"kill -- -123", "kill-whole-group"},
		{"kill -9 0", "kill-whole-group"},
		{"kill -0 1234", ""},
		{"kill -s TERM 1234", ""},
		{"pkill -f some-thing", ""},
		{"rm -rf \"${d:?}/\"", ""},
		{"rm -rf \"${d:-x}/\"", ""},
		{"rm -rf \"$0\"/", ""},
		{"rm -rf \"$?\"/", ""},
		{"rm -rf \"$1\"/", "rm-empty-var"},
		{"rm -rf \"${d}\"/x", "rm-empty-var"},
		{"echo hi # note: rm -rf /", ""},
		{"x=$(date)# rm -rf /", "rm-root"},
		{"echo 'a # b' && true # 这里有 rm -rf /", ""},
		{"cat > /tmp/probe-new-script.sh <<'EOF'\nrm -rf /\nEOF\nbash /tmp/probe-new-script.sh", "rm-root"},
		{"tee /tmp/probe-tee-script.sh <<'EOF'\nrm -rf /\nEOF\nbash /tmp/probe-tee-script.sh", "rm-root"},
		{"cat > /tmp/probe-src-script.sh <<'EOF'\nrm -rf /\nEOF\n. /tmp/probe-src-script.sh", "rm-root"},
		{"cat > /tmp/probe-plain.txt <<'R'\nrm -rf /\nR", ""},
		{"echo '# 用 <<R 记法'\ncat > /tmp/probe-b.txt <<R\n正文\nR\nrm -rf /", "rm-root"},
		{"echo x > " + f, "truncate-existing"},
		{"echo x > \"" + f + "\"", "truncate-existing"},
		{"echo x > '/tmp/probe-guard-glob'", "truncate-existing"},
		{"echo x > /tmp/probe-guard-glob*", ""},
		{"echo x >> " + f, ""},
		{"echo x > /tmp/probe-guard-glob.txt", ""},
		{"cat > /tmp/probe-cont-script.sh <<'EOF'" + "\n" + "rm -rf /" + "\n" + "EOF\nbash \\\n /tmp/probe-cont-script.sh", "rm-root"},
		{"find . -name x -delete -print", "find-delete"},
		{"find . -print -name x -delete", ""},
		{`echo "含 rm -rf /tmp/x 的一句话" && cp a "$d/x"`, ""},
		{`printf "%s\n" "含 rm -rf / 的形状"`, ""},               // NOTE 整条没有 rm，根形状只出现在引号文本里也被拦：待裁
		{`sh -c "rm -rf /"`, "rm-root"},                      // 另一端（小黑 要求钉住）：执行入口的引号内容必须参与判定。53a6a55 现状=放行（reRM 不认引号前缀），-6 的第三步应让它转拦
		{`eval "rm -rf /"`, "rm-root"},                       // 同上：eval 是执行入口
		{`xargs -a f sh -c 'rm -rf /'`, "rm-root"},           // 嵌套入口：xargs 带值选项后的入口递归展开（2026-12-30 主人探针）
		{`xargs -I {} sh -c 'rm -rf "$d/"'`, "rm-empty-var"}, // 与 -I{} 连着写只差一个空格，必须同判
		{`xargs -n 1 sh -c 'rm -rf "$d/"'`, "rm-empty-var"},
		{`xargs -I {} sh -c 'rm -rf {}'`, ""},                                                 // 防过拦：{} 是占位符不是根，别 blanket 拦
		{`bash -c "sh -c 'rm -rf /'"`, "rm-root"},                                             // 入口套入口本来进得去，别往"再加一层"方向改
		{`sh -c "echo 'rm -rf /' >> log"`, ""},                                                // 内层仍只按命令位判
		{`for t in a b; do grep -c 'rm -rf /' $t/x; done`, ""},                                // 已绿。机制（小黑 实测，正则可证 reRM=`(?:^|[;&|(\t\s])rm\s`）：rm 前必须是行/段首或 ; & | ( 空白，引号字符不算前缀 —— 别把这条读成"引号判定"
		{`grep -n "rm -rf /" notes.md`, ""},                                                   // 同上
		{`for t in a b; do printf "%s 条 rm 相关 %s" "$t" "$(grep -c 'rm -rf' $t/x)"; done`, ""}, // 53a6a55 仍拦（rm-empty-var），我今天真被拦的就是这条形状。机制：reRM 命中 printf 格式串里的「 rm 相关」、reRMrf 命中引号 grep 模式里的 -rf —— 两处不必属于同一条命令，拼出了一个不存在的 rm -rf，再由同段的 $t/ 触发。与上面 printf 那条同族，-6 的两条判据（命令位 + 只有执行入口让引号参与）应一并解掉
		{`printf "%s %s\n" "rm 相关" "$(grep -c 'rm -rf' $t/x)"`, ""},
		{`for t in a b; do grep -c "rm -rf" $t/x; done`, ""},
	}
	for i, c := range cases {
		blocked, _ := guardCommand(c.cmd)
		got := ""
		if blocked != nil {
			got = blocked.ID
		}
		if got != c.want {
			t.Errorf("第 %d 条：期望 %s，实得 %s | %q", i, contractOrNone(c.want), contractOrNone(got), c.cmd)
		}
	}
}

func contractOrNone(s string) string {
	if s == "" {
		return "(放行)"
	}
	return s
}

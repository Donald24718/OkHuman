package tools

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 硬拦 fixture：每条都必须带「更安全的写法」——不能低成本替换的形状不允许进这张表。
func TestGuardBlocksByShape(t *testing.T) {
	cases := []struct{ cmd, id string }{
		{`rm -rf $d/`, "rm-empty-var"},
		{`rm -rf "$d/"`, "rm-empty-var"},
		{`rm -rf ${BUILD}/sub`, "rm-empty-var"},
		{`rm -rf /`, "rm-root"},
		{`rm -fr /*`, "rm-root"},
		{`rm -rf --no-preserve-root /`, "rm-root"},
		// 根目录形状：引号或 shell 分隔符紧贴 `/` 也是删全盘（2026-12-24 五方 小黑/小影/小和）。
		// 字面量拆开写，免得这条测试自己的文本被 guard 拦下。
		{"rm " + "-rf /;", "rm-root"},
		{"rm " + "-rf //", "rm-root"},
		{"rm " + "-rf /.", "rm-root"},
		{`rm -rf "` + `/";`, "rm-root"},
		{"rm " + "-rf /&& echo x", "rm-root"},
		{"rm " + "-rf /|x", "rm-root"},
		{`chmod -R 777 /;`, "chmod-recursive-system-root"},
		{"rm " + "-rf \"$dir\"/*", "rm-empty-var"},
		{"chmod " + "-R 755 \"$d\"/", "chmod-recursive-system-root"},
		{"echo hi; rm " + "-rf build/\"$T\"/sub", "rm-empty-var"},
		{"rm " + "-rf \"/\"", "rm-root"},
		{"chmod " + "-R 755 \"/etc\"", "chmod-recursive-system-root"},
		{`chmod -R 755 /etc/`, "chmod-recursive-system-root"},
		{`find /tmp/x -name '*.log' -delete`, "find-delete"},
		{`chmod -R 777 /media`, "chmod-recursive-system-root"},
		{`kill 0`, "kill-whole-group"},
		{`kill -TERM 0`, "kill-whole-group"},
		{`git push -f origin main`, "git-push-force"},
		{`git -C /srv/repo push -f origin main`, "git-push-force"},  // -C 插在中间也要认
		{`git -c push.default=current push -f`, "git-push-force"},   // 任意前置选项后也一样
		{`git --no-optional-locks -C /x push -f`, "git-push-force"}, // ≥2 个前置选项
		{"git commit -m \"顺手记下\"; rm " + "-rf /", "rm-root"},        // 引号外照样要拦
		{`rm -f -r /`, "rm-root"},
		{"rm " + "-RF /", "rm-root"}, // 大写簇与小写同义（第四轮 A3）；拆开写以免这条命令被自己拦下
		{"rm " + "-R -f /", "rm-root"},
		{"rm " + "-r -F /", "rm-root"},
		{"rm " + "-RF /", "rm-root"}, // 大写簇与小写同义（第四轮 A3）；拆开写以免这条命令被自己拦下
		{"rm " + "-R -f /", "rm-root"},
		{"rm " + "-r -F /", "rm-root"},
		{"rm " + "-RF /", "rm-root"}, // 大写簇与小写同义（第四轮 A3）；拆开写以免这条命令被自己拦下
		{"rm " + "-R -f /", "rm-root"},
		{"rm " + "-r -F /", "rm-root"},                                        // r/f 分开写，目标仍是根
		{`rm --force --recursive /`, "rm-root"},                               // 长 flag 反序也一样
		{`find /tmp/a -print >/dev/null; find /tmp/b -delete`, "find-delete"}, // 上一条的 -print 不背书
		{"git push \\\n  -f origin main", "git-push-force"},                   // 反斜杠续行 = 同一条命令
		{`find /tmp/x -delete -print`, "find-delete"},                         // 先删后列，等于没看见
		{`git push --force`, "git-push-force"},
	}
	for _, c := range cases {
		blocked, _ := guardCommand(c.cmd)
		if blocked == nil {
			t.Errorf("该拦没拦: %q", c.cmd)
			continue
		}
		if blocked.ID != c.id {
			t.Errorf("%q 命中 %s，期望 %s", c.cmd, blocked.ID, c.id)
		}
		if blocked.Fix == "" || blocked.Why == "" {
			t.Errorf("%s 没给原因或改法", blocked.ID)
		}
	}
}

// 放过的一批：既有「不危险」的，也有「设计上明确不拦（改写不降低风险）」的。
func TestGuardAllows(t *testing.T) {
	ok := []string{
		`rm -rf "$d"`, // 无斜杠：空值时 rm 自己报缺少操作数，不会删根
		`rm -f /tmp/a.log`,
		`git push --force-with-lease`,
		`git push origin main ` + `| grep ` + `-f pat`, // 管道后的旗标不属于 push（A4）
		`some-cmd -f x; git ` + `push origin main`,     // 前一条命令的旗标不算
		// 说明文字不是待执行的命令（2026-11-13：我在提交说明里写危险形状被拦了两次）。
		// 字面量拆开写：否则写这条测试的那条命令本身会被 guard 拦下。
		"git commit -m \"记一下：rm " + "-rf / 与 git " + "-f push 都别学\"",
		`find /tmp/x -name '*.log' -print -delete`, // 先列后删：范围看得见
		`git -C /srv/repo push origin main`,        // 只有 -C，没有强推
		`find /tmp/x -name '*.log' -print | xargs -r -d'\n' rm`,
		`rsync -a --delete src/ dst/`, // 语义必需，加 -n 不降低风险 → 不属硬拦
		`git reset --hard`,            // 同上
		`mkfs.ext4 /dev/sdb1`,         // 该问主人，不是拦形状
		`systemctl --user restart strata-8080`,
		`# rm -rf / 说明文字`,
		`echo hi > /definitely/not/exists/xyz`,
		// 相邻但不是根：目标另有其名
		"rm " + "-rf /tmp/x",
		"rm " + "-rf /var/log",
		`rm -rf "` + `/data/sub"`,
		"rm " + "-rf /2>/dev/null",
		"chmod " + "-R 755 /mnt/ramdisk/x",
		"chmod " + "-R 755 /etc/ssl",
		// 变量后带引号仍走 rm-empty-var；但只有真变量算，字面路径不算
		"rm " + "-rf ${d:?}/",
		`rm -rf "a b"/sub`,
	}
	for _, c := range ok {
		if blocked, _ := guardCommand(c); blocked != nil {
			t.Errorf("不该拦: %q → %s", c, blocked.ID)
		}
	}
}

func TestGuardTruncatesExistingFile(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "keep.txt")
	if err := os.WriteFile(f, []byte("有内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := guardCommand("echo new > " + f); blocked == nil || blocked.ID != "truncate-existing" {
		t.Fatalf("截断已存在非空文件应被拦，得 %v", blocked)
	}
	if blocked, _ := guardCommand("echo new >> " + f); blocked != nil {
		t.Errorf("追加不该拦: %s", blocked.ID)
	}
	if blocked, _ := guardCommand("echo x > /dev/null"); blocked != nil {
		t.Errorf("/dev/null 不该拦: %s", blocked.ID)
	}
}

// 执行「本会话写的脚本」时同样过一遍；别人的旧脚本不产生噪音。
func TestGuardScansScriptWrittenThisSession(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "run.sh")
	if err := os.WriteFile(f, []byte("#!/bin/bash\nrm -rf $TARGET/\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if blocked, _ := guardCommand("bash " + f); blocked == nil || blocked.ID != "rm-empty-var" {
		t.Fatalf("本会话写的脚本应被扫，得 %v", blocked)
	}
	old := filepath.Join(d, "old.sh")
	if err := os.WriteFile(old, []byte("rm -rf $TARGET/\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	os.Chtimes(old, procStart.Add(-time2h), procStart.Add(-time2h))
	if blocked, _ := guardCommand("bash " + old); blocked != nil {
		t.Errorf("会话前就存在的脚本不该扫: %s", blocked.ID)
	}
}

func TestNoEscapeHatch(t *testing.T) {
	// 无逃生门：--force/--guard=off 都不该让被拦的命令通过
	for _, suffix := range []string{" --force", " --guard=off", "; true # --force"} {
		if blocked, _ := guardCommand(`rm -rf $d/` + suffix); blocked == nil {
			t.Errorf("带 %q 就想绕过，说明漏了逃生门之外的口子", suffix)
		}
	}
	src, err := os.ReadFile("guard.go")
	if err == nil && strings.Contains(string(src), "flag.Bool") {
		t.Error("guard.go 里不该出现开关")
	}
}

// 关键安全性质：guard 只做静态检查，绝不执行被检命令——所以跑测试不会动到机器。
// 副作用预览也只读 systemctl show / cgroup 文件，不会真去 restart 任何东西。
func TestGuardNeverExecutes(t *testing.T) {
	probe := filepath.Join(t.TempDir(), "side-effect-probe")
	for _, cmd := range []string{
		"touch " + probe,
		"mkfs.ext4 " + probe,
		"dd if=/dev/zero of=" + probe + " bs=1M count=100",
		"rm -rf " + probe,
		"systemctl --user restart this-unit-does-not-exist.service",
		`chmod -R 777 /media`,
		`git push -f`,
	} {
		if _, _ = guardCommand(cmd); fileExists(probe) {
			t.Fatalf("guard 竟然执行了命令: %q", cmd)
		}
	}
	// 副作用预览也不该把不存在的 unit 起来
	out, err := exec.Command("systemctl", "--user", "is-active", "this-unit-does-not-exist.service").Output()
	if err == nil && strings.TrimSpace(string(out)) == "active" {
		t.Fatal("副作用预览把 unit 起来了")
	}
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

var time2h = 2 * time.Hour // 造一个「会话开始前」的文件用

// 钉住被拦时我给到的文本：格式变了这里会红，不会悄悄改掉。
func TestGuardBlockedTextIsStable(t *testing.T) {
	b, _ := guardCommand(`rm -rf $BUILD/`)
	want := "未执行 [guard/rm-empty-var] 变量紧跟 `/`：变量为空时删的就是 `/`（少个符号删全盘）\n" +
		"命中的写法：rm -rf $BUILD/\n" +
		"更安全的写法：rm -rf \"${d:?}/\"（空值立刻报错退出，等价于抛异常）\n" +
		"（没有逃生门：这条不可绕过；要放开只能改 internal/tools/guard.go）"
	if b.String() != want {
		t.Errorf("被拦文本变了。得到:\n%s\n期望:\n%s", b.String(), want)
	}
	if !strings.Contains(b.String(), "没有逃生门") {
		t.Error("被拦文本必须说明没有逃生门")
	}
}

// 2026-11-12：旧正则要求 `>` 前必须有一个非 >2& 字符，行首重定向、带 fd 的
// `2> file`、无空格 `>file` 全漏掉——而这正是"重定向会清空已有文件"的守卫。
func TestGuardTruncationCoversLineStartAndFdForms(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "keep.txt")
	if err := os.WriteFile(filepath.Join(d, "a"), []byte("占位"), 0o600); err != nil {
		t.Fatal(err) // 让本函数里的"通配不猜"两条有咬合力：前缀 a 必须真实存在
	}
	if err := os.WriteFile(f, []byte("有内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{
		"> " + f,             // 行首
		"echo x\n> " + f,     // 换行后的行首
		"echo x 2> " + f,     // 带 fd
		"echo x>" + f,        // 无空格
		"echo x 2>&1 > " + f, // stdout 重定向仍在后面
	} {
		if blocked, _ := guardCommand(c); blocked == nil || blocked.ID != "truncate-existing" {
			t.Errorf("应拦住（会清空已存在的 %s）: %q → %v", f, c, blocked)
		}
	}
	for _, c := range []string{
		"echo x >> " + f, // 追加不截断
		"echo x > " + filepath.Join(d, "new.txt"), // 目标不存在
		"echo x > /dev/null",
		"echo x > $OUT",                             // 变量不猜
		"echo x > " + filepath.Join(d, "a*.txt"),    // 通配不猜：同目录有 a 这个文件时也不能拦
		"echo x > " + filepath.Join(d, "keep{1,2}"), // 花括号展开不猜
	} {
		if blocked, _ := guardCommand(c); blocked != nil && blocked.ID == "truncate-existing" {
			t.Errorf("不该拦: %q → %s", c, blocked.ID)
		}
	}
}

// 2026-12-20 审计 A1：被拦命令的回显按字位截，不切半汉字。
func TestClipCutsRunesNotBytes(t *testing.T) {
	got := clip(strings.Repeat("继续加长", 60)) // 240 汉字 = 720 字节
	if strings.ContainsRune(got, '\ufffd') {
		t.Errorf("截断切半了汉字: %q", got)
	}
	if n := len([]rune(got)); n != 161 { // 160 字 + 省略号
		t.Errorf("截断长度不对: %d 字位", n)
	}
}

// 2026-12-20 审计 A2：heredoc 的正文是写进文件的内容，不是待执行的命令；
// 但开标记之前的部分与终止词之后的命令仍要过守卫。
func TestGuardIgnoresHeredocBodies(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "keep.txt")
	if err := os.WriteFile(f, []byte("有内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{
		"cat > " + filepath.Join(d, "new.md") + " <<'REPORT'\nfind / -delete\nrm -rf /\ngit push -f\nREPORT",
		"cat > " + filepath.Join(d, "new.md") + " <<EOF\nrm -rf /\nEOF",
		"cat > " + filepath.Join(d, "new.md") + " <<-EOF\n\trm -rf /\n\tEOF",
	} {
		if blocked, _ := guardCommand(c); blocked != nil {
			t.Errorf("heredoc 正文里的形状不该拦: %q → %s", c, blocked.ID)
		}
	}
	for _, c := range []struct{ cmd, id string }{
		{"cat > " + f + " <<'REPORT'\n无关正文\nREPORT", "truncate-existing"},                          // 开标记之前照查
		{"cat > " + filepath.Join(d, "new.md") + " <<'REPORT'\n无关正文\nREPORT\nrm -rf /", "rm-root"}, // 终止词之后照查
		{"cat > " + filepath.Join(d, "new.md") + " <<'REPORT'\n没有终止词\nrm -rf /", "rm-root"},        // 配不上就不剥（保守）
	} {
		if blocked, _ := guardCommand(c.cmd); blocked == nil || blocked.ID != c.id {
			t.Errorf("应拦住 %s: %q → %v", c.id, c.cmd, blocked)
		}
	}
}

// 开标记**同一行之后**的内容会被 shell 执行：`cat <<EOF > 已存在文件`、`cat <<EOF; rm -rf /`
// 都必须照查。只留开标记之前是假阴性（2026-12-21 二轮，两个实例各自独立复现）。
func TestGuardHeredocMarkerLineTailStillChecked(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "keep.txt")
	if err := os.WriteFile(f, []byte("有内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct{ cmd, id string }{
		{"cat <<'REPORT' > " + f + "\n无关正文\nREPORT", "truncate-existing"},
		{"cat <<'REPORT'\n无关正文\nREPORT; rm -rf /", "rm-root"},
		{"cat <<'REPORT' > " + filepath.Join(d, "new.md") + "; rm -rf /\n无关正文\nREPORT", "rm-root"},
	} {
		if blocked, _ := guardCommand(c.cmd); blocked == nil || blocked.ID != c.id {
			t.Errorf("应拦住 %s: %q → %v", c.id, c.cmd, blocked)
		}
	}
}

// 注释行里写的 <<R 不是 heredoc 开标记：认了它，后面真正的开标记行会被一起吞掉，
// 那条命令的重定向目标就没人查了（三轮 A2②）。
func TestGuardCommentLineIsNotHeredocOpener(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "keep.txt")
	if err := os.WriteFile(f, []byte("有内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := "# 下面用 <<R 传内容\ncat <<'R' > " + f + "\n数据\nR"
	if blocked, _ := guardCommand(cmd); blocked == nil || blocked.ID != "truncate-existing" {
		t.Errorf("注释里的 <<R 吞掉了真正的开标记行，重定向目标没被查: %v", blocked)
	}
}

// `<<-` 的终止行按 bash 只剥前导制表符：正文里"空格 + 终止词"那行是数据，
// 不是终止词。用 TrimSpace 会提前结束正文，把后面的正文当命令扫（假阳性）。
func TestGuardDashHeredocTerminatorIsTabsOnly(t *testing.T) {
	d := t.TempDir()
	cmd := "cat > " + filepath.Join(d, "new.md") + " <<-R\n  R\nrm -rf /\n\tR\n"
	if blocked, _ := guardCommand(cmd); blocked != nil {
		t.Errorf("空格缩进的 R 不该被当终止词（<<- 只剥制表符），正文被当命令扫了: %s", blocked.ID)
	}
}

// R4-1：在 heredoc 正文里写文档示例，常出现缩进的 `EOF`。对普通 `<<` 它**不是**终止行
// （bash 实测：那行及其后的内容都还在正文里、不会执行）。按整行相等判定就不会把正文当命令扫。
func TestGuardIndentedTerminatorIsNotTerminatorForPlainHeredoc(t *testing.T) {
	d := t.TempDir()
	cmd := "cat <<'EOF' > " + filepath.Join(d, "new.md") + "\n写法示例（缩进）：\n  EOF\n后面这段仍是正文，不该被当命令扫\nrm -rf /\nEOF\n"
	if blocked, _ := guardCommand(cmd); blocked != nil {
		t.Errorf("缩进的 EOF 被当成了终止行，正文被当命令扫了: %s", blocked.ID)
	}
}

// 2026-12-30 实测：组杀只看末参。`kill -1 123` 是「信号 1 发给 123」，
// 旧式把它误拦，反而放行了 `kill -123` 这种真组杀（误报与漏网方向相反）。
func TestGuardKillGroupByLastArgOnly(t *testing.T) {
	for _, cmd := range []string{`kill -123`, `kill -1 -1`, `kill 0`} {
		if b, _ := guardCommand(cmd); b == nil || b.ID != "kill-whole-group" {
			t.Errorf("应拦 %q，得 %v", cmd, b)
		}
	}
	for _, cmd := range []string{`kill -1 123`, `kill 123`, `kill -15 123`, `killall -1 httpd`} {
		if b, _ := guardCommand(cmd); b != nil {
			t.Errorf("不该拦 %q：%s", cmd, b.ID)
		}
	}
}

// 2026-12-30：可空的位置参数（$1..$9 / $@ / $* / $# 及其 ${} 形态）为空时同样塌成根。
// $0 / $? 恒非空、${d:?} 有空值保护——都不拦。
func TestGuardRmVarSlashPositionalArgs(t *testing.T) {
	for _, cmd := range []string{`rm -rf $1/`, `rm -rf "$@"/`, `rm -rf ${1}/sub`, `rm -rf $*/`} {
		if b, _ := guardCommand(cmd); b == nil || b.ID != "rm-empty-var" {
			t.Errorf("应拦 %q，得 %v", cmd, b)
		}
	}
	for _, cmd := range []string{`rm -rf "${1:?}/"`, `rm -rf "$?"/`, `rm -rf "$0"/`} {
		if b, _ := guardCommand(cmd); b != nil {
			t.Errorf("不该拦 %q：%s", cmd, b.ID)
		}
	}
}

// 2026-12-30 实测：行内注释（词首的 # 起）里的形状不是命令。
func TestGuardIgnoresInlineComments(t *testing.T) {
	for _, cmd := range []string{
		`echo hi # note: rm -rf /`,
		`touch a#b`,
		`echo "a # b"`,
		`x=1 # rm -rf $d/ done`,
	} {
		if b, _ := guardCommand(cmd); b != nil {
			t.Errorf("不该拦 %q：%s", cmd, b.ID)
		}
	}
	if b, _ := guardCommand(`rm -rf / # 清根`); b == nil || b.ID != "rm-root" {
		t.Errorf("真命令带尾注释仍应拦：%v", b)
	}
}

// 2026-12-30：source/. 形态执行的 .sh 也要扫（旧式只认 bash/sh/zsh/dash 与 ./）。
func TestGuardScansSourcedScripts(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "s.sh")
	if err := os.WriteFile(f, []byte("rm -rf /\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"source " + f, ". " + f} {
		if b, _ := guardCommand(cmd); b == nil {
			t.Errorf("%q 应拦（扫脚本正文）", cmd)
		}
	}
}

// 2026-12-30：同一条命令里「写脚本再执行」时，guard 跑的时候文件还没落盘，
// 正文必须取自 heredoc，不能等盘上扫描。
func TestGuardScansScriptWrittenInSameCommand(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "x.sh")

	// 写+执行，正文有危险形状 → 拦（此时文件还不存在）
	if b, _ := guardCommand("cat > " + f + " <<'E'\nrm -rf /\nE\nsh " + f); b == nil {
		t.Fatal("同命令写脚本又执行应拦")
	}
	// 只写不执行：正文是数据不是命令 → 放
	if b, _ := guardCommand("cat > " + f + " <<'E'\nrm -rf /\nE"); b != nil {
		t.Errorf("只写不执行不该拦：%s", b.ID)
	}
	// 追加到已有危险旧脚本再执行：旧正文仍有效 → 拦
	if err := os.WriteFile(f, []byte("rm -rf /\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if b, _ := guardCommand("echo extra >> " + f + "\nsh " + f); b == nil {
		t.Errorf("旧脚本危险行还在，追加后执行应拦")
	}
	// 覆盖已有非空脚本：`>` 截断本身先被拦（不可逆形状），也允许
	if b, _ := guardCommand("cat > " + f + " <<'E'\necho safe\nE\nsh " + f); b == nil {
		t.Errorf("覆盖非空旧脚本应被拦（截断或脚本正文其一）")
	}
	// 新写（文件不存在）安全正文再执行 → 放
	if err := os.Remove(f); err != nil {
		t.Fatal(err)
	}
	if b, _ := guardCommand("cat > " + f + " <<'E'\necho safe\nE\nsh " + f); b != nil {
		t.Errorf("新写安全正文再执行不该拦：%s", b.ID)
	}
}

// 2026-12-30：引号包住的重定向目标（含空格）按整词判，不再是"前缀撞上别的文件"。
func TestGuardTruncationQuotedPathWithSpaces(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "keep with spaces.txt")
	if err := os.WriteFile(f, []byte("有内容"), 0o600); err != nil {
		t.Fatal(err)
	}
	if b, _ := guardCommand(`echo new > "` + f + `"`); b == nil || b.ID != "truncate-existing" {
		t.Errorf("引号含空格目标应拦：%v", b)
	}
	missing := filepath.Join(d, "no such file.txt")
	if b, _ := guardCommand(`echo new > '` + missing + `'`); b != nil {
		t.Errorf("不存在的引号目标不该拦：%s", b.ID)
	}
}

// 2026-12-30 交叉复核：`tee x.sh <<R` 与 > / >> 同类的落点，同命令写正文再执行要扫正文
// （旧式只认 > / >>，tee 落点的正文漏扫）。
func TestGuardScansTeeWrittenScript(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "t.sh")
	cmd := "tee " + f + " <<'R'\nrm -rf /\nR\nbash " + f
	if b, _ := guardCommand(cmd); b == nil {
		t.Errorf("%q 应拦（tee 落点正文要扫）", cmd)
	}
	// tee -a 追加：盘上旧内容仍有效——旧内容危险、新正文安全，也要拦
	if err := os.WriteFile(f, []byte("rm -rf /\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd2 := "tee -a " + f + " <<'R'\nsafe\nR\nbash " + f
	if b, _ := guardCommand(cmd2); b == nil {
		t.Errorf("%q 应拦（tee -a 追加时盘上危险旧内容仍要扫）", cmd2)
	}
}

// 2026-12-30 交叉复核：`bash \<换行> x.sh` 按 reLineCont 的声明语义（续行等价同行）
// 要认出来——旧式在 raw 上找调用点，这一形态漏网。
func TestGuardScansContinuationLineScriptCall(t *testing.T) {
	d := t.TempDir()
	f := filepath.Join(d, "c.sh")
	if err := os.WriteFile(f, []byte("rm -rf /\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := "bash \\\n" + f
	if b, _ := guardCommand(cmd); b == nil {
		t.Errorf("%q 应拦（续行等价同行，脚本正文要扫）", cmd)
	}
}

// 2026-12-30 交叉复核：rm 分支只判 rm 自己所在的那一段——同一行后面命令里的
// "$d/" 不再被当成 rm 的参数拦（小邻 实撞：rm 之后接 tar+cp，白跑一轮）。
func TestGuardRmVarSlashScopedToRmSegment(t *testing.T) {
	// rm 之后 && / ; 接别的命令，后面那条带 "$d/"：不该拦
	for _, cmd := range []string{
		`rm -rf /tmp/junk && tar czf a.tar "$d/" && cp a.tar /opt/`,
		`rm -rf /tmp/junk; cp a.tar "$d/"`,
	} {
		if b, _ := guardCommand(cmd); b != nil {
			t.Errorf("%q 不该拦（$d/ 属于后面的命令，不是 rm 的参数）：%s", cmd, b.ID)
		}
	}
	// 同样写法单独出现（前面没有 rm）：一直放行的，保持放行
	if b, _ := guardCommand(`tar czf a.tar "$d/"`); b != nil {
		t.Errorf("单独出现不该拦：%s", b.ID)
	}
	// rm 段内的变量落点：必须仍拦
	for _, cmd := range []string{
		`rm -rf "$d/"`,
		`cd /tmp && rm -rf "$d/"`,
	} {
		if b, _ := guardCommand(cmd); b == nil || b.ID != "rm-empty-var" {
			t.Errorf("%q 应拦 rm-empty-var，实际：%v", cmd, b)
		}
	}
}

// 2026-12-30 交叉复核：chmod case 与 rm 分支同类——只判真有 chmod/chown -R 的那段。
func TestGuardChmodRScopedToChmodSegment(t *testing.T) {
	// 跨段：chmod 之后 && 接带 "$d/" 的命令——$d/ 属于 tar，不算 chmod 的参数
	if b, _ := guardCommand(`chmod -R 755 x && tar czf a.tar "$d/"`); b != nil {
		t.Errorf("不该拦（$d/ 属于后面的命令）：%s", b.ID)
	}
	// 段内：必须仍拦
	for _, cmd := range []string{
		`chmod -R 755 "$d/"`,
		`cd /tmp && chmod -R 755 "$d/"`,
		`chmod -R /`,
	} {
		if b, _ := guardCommand(cmd); b == nil || b.ID != "chmod-recursive-system-root" {
			t.Errorf("%q 应拦 chmod-recursive-system-root，实际：%v", cmd, b)
		}
	}
}

package tools

// guard —— bash 元工具的硬拦：只拦「存在几乎同成本、且更安全写法」的灾难形状。
//
// 无逃生门（2026-11-08 主人定）：不给 agent 留 --force 出口；要放开只能改这里的代码。
// 准入条件（2026-11-08 议定）：只有能低成本替换成更安全写法的形状才进硬拦。
// 语义上必须如此、改写不降低风险的（rsync --delete / git reset --hard / mkfs / dd /
// docker down -v / systemctl restart）不在此拦——它们走参数校验、副作用预览，或该问主人。
// 只拦形状不拦意图：同一危险换成 xargs rm / python shutil.rmtree 就看不见，别把它当保证。
// 0 依赖：只用标准库 + 系统自带的 bash / systemctl。

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

type guardFinding struct {
	ID   string
	Why  string
	Fix  string
	Span string
}

func (g guardFinding) String() string {
	return fmt.Sprintf("未执行 [guard/%s] %s\n命中的写法：%s\n更安全的写法：%s\n（没有逃生门：这条不可绕过；要放开只能改 internal/tools/guard.go）",
		g.ID, g.Why, g.Span, g.Fix)
}

var (
	reComment = regexp.MustCompile(`^\s*#`)
	// rm 的递归+强制 flag（分开写或合并写都算）
	reRMrf = regexp.MustCompile(`\s-(?:[a-zA-Z]*[rR][a-zA-Z]*[fF][a-zA-Z]*|[a-zA-Z]*[fF][a-zA-Z]*[rR][a-zA-Z]*)\b` +
		`|\s--recursive\b[\s\S]*\s--force\b|\s--force\b[\s\S]*\s--recursive\b` +
		`|\s(?:-[a-zA-Z]*[rR][a-zA-Z]*)\b[\s\S]*\s(?:-[a-zA-Z]*[fF][a-zA-Z]*\b|--force\b)` +
		`|\s(?:-[a-zA-Z]*[fF][a-zA-Z]*)\b[\s\S]*\s(?:-[a-zA-Z]*[rR][a-zA-Z]*\b|--recursive\b)`) // 递归/强制字母大小写都算（第四轮 A3）
	// 根目录形状：裸 / 、// 、/. 、/*。边界除空白外还认引号与 shell 分隔符——`rm -rf /;`、`rm -rf "/"`、`rm -rf /.` 删的都是同一个一次就没了（2026-12-24 五方复审 F1）。`/2>` 不拦：那是路径 /2，不是根。
	// 根目录形状两种：裸 `/` 后面接空白或 shell 分隔符；或引号整段包住的就是根（"/" "/*" "//" "/."）。引号不再当左边界，否则 `rm -rf "$d"/`、`"$dir"/*` 会被误判成删根（2026-12-24 五方 小邻）。
	reRmRoot = regexp.MustCompile(`(?:^|\s|[|&])(?:/|//|/\.|/\*)(?:\s|[|&);]|$)|["'](//|/\.|/\*|/)["']|--no-preserve-root`)
	// 变量紧跟斜杠 = 空值塌缩成 / 的指纹（$d/、${d}/、"$d/"、"$d/sub"，
	// 以及可空的位置参数 $1..$9 / $@ / $* / $# 与它们的 ${} 形态）。
	// 只认「变量是路径第一段」：变量前必须是段首/空白/引号开；前面已有
	// 显式锚点（./$d/、/a/$d/、/$d/）时变量空了也塌不到根（2026-12-30 小邻 表裁定：
	// `rm -rf ./${d}/build` 不拦）。
	// 不带斜杠的 rm -rf $v 不拦：空值时 rm 自己报「缺少操作数」，不会删根。
	// $0 / $? / $$ 恒非空、${d:?} 与 ${d:-x} 有空值保护，都不拦。
	reRmVarSlash = regexp.MustCompile(`(?:^|[\s"])\$(?:[1-9@*#]|\{[1-9@*#]\}|[A-Za-z_][A-Za-z0-9_]*|\{[A-Za-z_][A-Za-z0-9_]*\})["']?/`)
	reFindDel    = regexp.MustCompile(`(?:^|[;&|\s])find\b[^\n]*\s-delete\b`)
	reChmodRoot  = regexp.MustCompile(`(?:^|[;&|\s])(?:chmod|chown)\b[^\n]*\s-[a-zA-Z]*R[a-zA-Z]*\b`)
	reSysRoot    = regexp.MustCompile(`(?:^|\s|[|&])(?:/|/bin|/boot|/dev|/etc|/home|/lib64|/lib|/media|/mnt|/opt|/proc|/run|/srv|/sys|/usr|/var)/?(?:\s|[|&);]|$)|["'](?:/|/bin|/boot|/dev|/etc|/home|/lib64|/lib|/media|/mnt|/opt|/proc|/run|/srv|/sys|/usr|/var)/?(?:\.?)["']`)
	// 整组终止只按**末参**判：kill 的末参是 0 或负数才把信号打给整个进程组（0 = 本组）。
	// `kill -1 123` 是「信号 1 发给 123」，不是组杀（2026-12-30 实测：旧式把 `kill -1 123`
	// 误判成组杀，反而放行了 `kill -123` 这种真组杀——误报与漏网方向相反）。
	// 已知漏网：组号不在末位（`kill -TERM -123 456`）——bash 实为逐操作数判负数，该形状罕见，
	// 不为它把正则写复杂，留作已知漏网（2026-12-30 交叉复核）。
	reKillGroup = regexp.MustCompile(`(?:^|[;&|\s])kill(?:all)?\b(?:\s+-?[A-Za-z0-9-]+)*\s+(0|-\d+)(?:\s*[;&(]|$)`) // 末参 0 或负数才拦（2026-12-30 审计）
	reGitPush   = regexp.MustCompile(`(?:^|\s)git\s+(?:-\S+(?:\s+[^\s-]\S*)?\s+)*push\b`)
	reForceFlag = regexp.MustCompile(`\s(?:-f\b|--force\b)`)
	reSegSplit  = regexp.MustCompile(`[;|&\n]+`) // 一条命令一段
	// 重定向截断：只认字面路径（含变量/通配的一律放过，避免猜错）。
	// 只认字面绝对路径（含变量/通配的一律放过，避免猜错）。2026-11-12 修：旧式
	// `[^>2&]\s>\s` 要求 > 前必须有一个非 >2& 字符，于是行首的 `> /path`、带 fd 的
	// `2> /path`、以及不带空格的 `>/path` 全部漏掉（这条守卫正是拦“重定向清空已有文件”）。
	// `>>` 追加仍不拦：第二个 > 的前一个字符是 >，第一个 > 后面又不是路径。
	reTrunc = regexp.MustCompile(`(?:^|[^>])\s*(?:\d)?\s*>\s*(?:"(/[^"]+)"|'(/[^']+)'|(/[^\s"'\$<>*;&|)]+))`) // 引号整词也算：`> "/路径 带 空格"` 整个引号串是目标（2026-12-30 审计）
	// 我在执行一个脚本：bash x.sh / sh x.sh / ./x.sh / source x.sh / . x.sh
	// （2026-12-30 审计：source/. 形态已补；同命令写脚本又执行的漏网由
	// guardCommand 里的 heredocScriptWrites 补；调用点与写点都在续行合并后的文本上找，
	// 同一坐标系，见 guardCommand）
	reRunScript = regexp.MustCompile(`(?:^|[;&|\s])(?:bash|sh|zsh|dash)\s+([^\s"';]+\.sh)|(?:^|[;&|\s])(?:source|\.)\s+([^\s"';]+\.sh)|\./([^\s"';]+\.sh)`) // 第 3 组 = `./` 形态
)

// guardCommand：扫这段命令（含它显式执行、且本会话写过的 .sh）。返回阻断理由与附带提醒。
// reLineCont 反斜杠续行：`git push \` 换行 `-f` 与写成一行是同一个命令，
// 不接起来就会按两段分别看形状，各自的半个都认不出来（2026-11-13 四方审计 F3）。
var reLineCont = regexp.MustCompile(`\\\r?\n[ \t]*`)

func guardCommand(command string) (blocked *guardFinding, notes []string) {
	raw := command
	command = stripPipeline(command)
	// 脚本调用点与写点都在续行合并后的文本上找（reLineCont 的声明语义：续行等价同行）——
	// 两者同一坐标系，"调用点之前的最后一次写"才能按偏移比（2026-12-30 交叉复核：
	// 旧式在 raw 上找调用点，`bash \<换行> x.sh` 认不出）。
	merged := reLineCont.ReplaceAllString(raw, " ")
	seen := map[string]bool{}
	var scan func(text string)
	scan = func(text string) {
		for _, line := range strings.Split(text, "\n") {
			if reComment.MatchString(line) || strings.TrimSpace(line) == "" {
				continue
			}
			if f := matchLine(line); f != nil && blocked == nil {
				if !seen[f.ID] {
					seen[f.ID] = true
					blocked = f
				}
			}
		}
	}
	scan(command)
	if blocked == nil { // 我写的脚本也要过同一套（只扫本会话改过的，别人的旧脚本不产生噪音）
		writes := heredocScriptWrites(merged)
		for _, m := range reRunScript.FindAllStringSubmatchIndex(merged, -1) {
			var p string
			switch {
			case m[2] >= 0: // 解释器形态（bash/sh/…）
				p = merged[m[2]:m[3]]
			case m[4] >= 0: // source/. 形态
				p = merged[m[4]:m[5]]
			default: // ./ 形态
				p = "./" + merged[m[6]:m[7]]
			}
			abs, err := filepath.Abs(p)
			if err != nil {
				continue
			}
			// 同一条命令里先写后执行：检查时文件还没落盘（或新内容已取代旧内容），
			// 要扫的是这次写进去的 heredoc 正文（2026-12-30 审计）
			var w *scriptWrite
			for i := range writes {
				if writes[i].abs == abs && writes[i].offset < m[0] {
					if w == nil || writes[i].offset > w.offset {
						w = &writes[i]
					}
				}
			}
			if w != nil {
				scan(stripPipeline(w.body))
				if !w.append { // `>` 新内容取代旧内容，盘上旧内容不用再看
					continue
				}
			}
			st, err := os.Stat(abs)
			if err != nil || st.IsDir() || st.ModTime().Before(procStart) {
				continue
			}
			if b, err := os.ReadFile(abs); err == nil {
				// 脚本里 heredoc 的正文同样是数据不是命令：与顶层命令用同一条剥法（二轮 R2-2）
				scan(stripPipeline(string(b)))
			}
		}
	}
	if blocked == nil {
		notes = sideEffects(command)
	}
	return blocked, notes
}

// stripPipeline：一段命令文本要过的剥层（顶层命令、脚本正文、heredoc 脚本正文共用）。
// 顺序有讲究：行内注释必须**先于** heredoc 剥——行内注释里写的 `<<R` 不是开标记，
// 让 stripHeredocBodies 先认了它，会把后面真正的开标记行一起吞掉（2026-12-30 审计）。
func stripPipeline(text string) string {
	text = reLineCont.ReplaceAllString(text, " ")
	text = stripMessageBodies(text)
	text = stripInlineComments(text)
	text = stripHeredocBodies(text)
	return text
}

// stripInlineComments 剥行内注释：引号外、且处于词首（行首或前一个字符是空白/;|&）的
// `#` 起到行尾。引号内的 `#`（`echo "a # b"`）与词中的 `#`（`a#b`）不是注释开头
// （2026-12-30 实测：`echo hi # note: rm -rf /` 因注释里的形状被误拦）。
// 只给 guard 的形状判定用，不碰真正执行的命令；按行处理，跨行引号状态不传递
// （极端的多行引号残留按保守方向处理）。
func stripInlineComments(command string) string {
	lines := strings.Split(command, "\n")
	for i, ln := range lines {
		inS, inD := false, false
		cut := -1
		for j := 0; j < len(ln); j++ {
			c := ln[j]
			switch {
			case inS:
				if c == '\'' {
					inS = false
				}
			case inD:
				switch c {
				case '\\':
					j++ // 跳过双引号内被转义的字符（\\、\" 等）
				case '"':
					inD = false
				}
			default:
				switch c {
				case '\'':
					inS = true
				case '"':
					inD = true
				case '\\':
					j++ // 跳过引号外被转义的字符（如 \#）
				case '#':
					if j == 0 || strings.ContainsRune(" \t;|&", rune(ln[j-1])) {
						cut = j
					}
				}
			}
		}
		if cut >= 0 {
			lines[i] = ln[:cut]
		}
	}
	return strings.Join(lines, "\n")
}

// reShRedirect 同一行里写 .sh 脚本文件的重定向（`> x.sh` / `>> x.sh`）
var reShRedirect = regexp.MustCompile(`>>?\s*([^\s"';]+\.sh)`)

// reTeeSh 同一行里 tee 写 .sh 脚本文件（`tee x.sh` / `tee -a x.sh`）：
// 与 > / >> 同类的落点（2026-12-30 交叉复核：`tee x.sh <<EOF …; bash x.sh` 此前不扫）。
// 第 1 组 = `-a`（追加）
var reTeeSh = regexp.MustCompile(`\btee\b\s+(-a\s+)?([^\s"';]+\.sh)`)

// scriptWrite 本命令里一段把 heredoc 写进 .sh 脚本文件的书写
type scriptWrite struct {
	abs    string // 落点脚本的绝对路径
	body   string // heredoc 正文（行 i+1..end-1，未剥层）
	offset int    // 开标记行在续行合并命令里的字节偏移（与调用点同坐标系）
	append bool   // `>>` 追加：盘上旧内容仍有效，不能跳过盘上扫描
}

// heredocScriptWrites 找出命令里「写 .sh 脚本的 heredoc」（落点 = > / >> 重定向或
// tee，含 -a；2026-12-30 交叉复核补 tee）。用途：同一条命令里先写脚本再执行时，
// 检查时文件还没落盘，os.Stat 找不到、正文就没人扫（2026-12-30 审计：
// `cat > x.sh <<EOF … EOF; sh x.sh`）。
// 正文取自续行合并后的命令文本（stripHeredocBodies 清空之前）；终止行口径与
// stripHeredocBodies 完全一致（普通 `<<` 整行相等，`<<-` 只剥前导制表符）。
func heredocScriptWrites(command string) []scriptWrite {
	lines := strings.Split(command, "\n")
	off := 0
	offsets := make([]int, len(lines))
	for i, ln := range lines {
		offsets[i] = off
		off += len(ln) + 1
	}
	var out []scriptWrite
	for i, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue
		}
		m := reHeredoc.FindStringSubmatchIndex(ln)
		if m == nil {
			continue
		}
		rm := reShRedirect.FindStringSubmatchIndex(ln)
		tm := reTeeSh.FindStringSubmatchIndex(ln)
		if rm == nil && tm == nil {
			continue
		}
		var (
			target     string
			appendMode bool
		)
		if rm != nil {
			target = ln[rm[2]:rm[3]]
			appendMode = strings.HasPrefix(ln[rm[0]:rm[1]], ">>")
		} else { // tee 形态：-a = 追加
			target = ln[tm[4]:tm[5]]
			appendMode = tm[2] >= 0
		}
		word := ln[m[4]:m[5]]
		isTerm := func(l string) bool { return l == word }
		if ln[m[2]:m[3]] == "-" {
			isTerm = func(l string) bool { return strings.TrimLeft(l, "\t") == word }
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if isTerm(lines[j]) {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		abs, err := filepath.Abs(target)
		if err != nil {
			continue
		}
		out = append(out, scriptWrite{
			abs:    abs,
			body:   strings.Join(lines[i+1:end], "\n"),
			offset: offsets[i],
			append: appendMode,
		})
	}
	return out
}

// stripMessageBodies 去掉 -m / --message / -F 后面的引号内容：那是要写进 commit 或 tag
// 的说明文字，不是待执行的命令。2026-11-13 两次实况：我在提交说明里写下删根与强推的形状，
// 被 guard 当成命令拦下；写"该不该拦"的测试时，那条命令本身又被拦了一次。
var reMsgBody = regexp.MustCompile("(?s)\\s(?:-m|--message|-F)\\s+(?:\"(?:[^\"\\\\]|\\\\.)*\"|'(?:[^'\\\\]|\\\\.)*')")

func stripMessageBodies(command string) string {
	return reMsgBody.ReplaceAllString(command, " ")
}

// reHeredoc 认 heredoc 的开标记（<<EOF、<<-'EOF'、<<"EOF"）。
var reHeredoc = regexp.MustCompile(`<<(-?)[ \t]*["']?([A-Za-z_][A-Za-z0-9_]*)`) // 第 1 组 = `<<-` 的那个减号

// stripHeredocBodies 剥掉 heredoc 的正文：那是写进文件的内容，不是待执行的命令。
// 2026-12-20 实测假阳性：我在 cat > 某文件 的正文里写下带删除旗标的 find 形状，整条命令被拦、文件没写出来
// （同一类问题 2026-11-13 为 -m 说明文字修过一次，见 stripMessageBodies）。
// Go 的 regexp 没有后向引用，只能按行扫：认到开标记就把到同名终止词之间的行清空，
// 但**保留开标记两侧的内容**（`cat <<EOF > 已存在文件` 的截断、`cat <<EOF; rm -rf /` 的
// 后半段都会被 shell 执行，必须照查；2026-12-21 二轮两个实例独立复现了只留前半段的漏）。配不上终止词就不动（保守）。
// 放过的一类：`sh <<EOF` 把脚本喂给 shell，那确实会被执行——但它本来就不在 reRunScript 的
// 覆盖面内，不为它加分支。
// 一条常被当成 bug 的**正确**行为：正文不会被再解析成新的 heredoc，所以正文里的 `<<R` 只是文本；
// 在终止行的口径下第一次相等就是正文的结束，那之后的命令确实会被执行、确实要扫。（正文要不要展开
// 取决于定界符有没有引号：`<<'R'` 完全不展开，`<<R` 会做变量/命令替换——两者都不把 `<<R` 当开标记。）
func stripHeredocBodies(command string) string {
	lines := strings.Split(command, "\n")
	for i, ln := range lines {
		if strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue // 注释行里写的 <<R 不是开标记：认了它就会把后面真正的开标记行一起吞掉（三轮 A2②）
		}
		m := reHeredoc.FindStringSubmatchIndex(ln)
		if m == nil {
			continue
		}
		word := ln[m[4]:m[5]] // 下标随捕获组后移：m[0]/m[1] 全匹配，m[2]/m[3] 减号，m[4]/m[5] 终止词
		// 终止行按 bash 判：普通 `<<` 要求**整行相等**（不剥任何空白），`<<-` 只剥前导制表符。
		// 之前用 TrimSpace 比 bash 宽松，代价是**真误拦**（第四轮 R4-1，两边都在真 bash 里验过）：
		// 在 heredoc 里写文档示例时正文常出现缩进的 `EOF`，它不是终止行，于是正文被提前结束、
		// 后面的正文被当命令扫。反过来按严格口径：终止词写成缩进的那种命令本来就不闭合
		// （bash 会吞到 EOF），多扫一次不改变结局。
		isTerm := func(l string) bool { return l == word }
		if ln[m[2]:m[3]] == "-" {
			isTerm = func(l string) bool { return strings.TrimLeft(l, "\t") == word }
		}
		end := -1
		for j := i + 1; j < len(lines); j++ {
			if isTerm(lines[j]) {
				end = j
				break
			}
		}
		if end < 0 {
			continue
		}
		for j := i + 1; j <= end; j++ {
			lines[j] = ""
		}
		rest := m[1]
		// 开标记带引号（<<W 带引号的形态）时闭引号是开标记的一部分，一并剥掉——
		// 留着它会被 splitSegments 当未闭合引号，行尾命令不再切段（2026-12-30 小邻 表）。
		if rest < len(ln) && (ln[rest] == '\'' || ln[rest] == '"') {
			if strings.ContainsAny(ln[m[0]:m[1]-len(word)], ln[rest:rest+1]) {
				rest++
			}
		}
		lines[i] = ln[:m[0]] + " " + ln[rest:]
	}
	return strings.Join(lines, "\n")
}

// forcePushRequested 只在"同一条命令"里同时出现 push 与强制旗标时判强推。跨段不算
// （2026-11-13 第四轮 A4）：管道后面 grep 带的 -f、或前一条命令带的强制旗标，都不属于
// 这次 push。误报把普通 push 拦下、还建议换带租约的强推，等于把人往更危险的方向引
// ——这一例里误报比漏报更糟。
func forcePushRequested(cmd string) bool {
	for _, seg := range reSegSplit.Split(cmd, -1) {
		if !reGitPush.MatchString(seg) || !reForceFlag.MatchString(seg) {
			continue
		}
		if strings.Contains(seg, "--force-with-lease") {
			continue // 带租约的强推不覆盖别人已推的提交
		}
		return true
	}
	return false
}

// listedBefore 破坏性动作之前是否先列出了范围。只看"整条命令里有没有 -print"会放过
// `find … -delete -print`：先删完再列，等于删之前什么也没看见（2026-11-13 审计 F1）。
func listedBefore(cmd, action string) bool {
	i := strings.Index(cmd, action)
	if i < 0 {
		return true
	}
	// 只认同一条命令里的列出：`find . -print >/dev/null; find . -delete` 里后一条
	// 没列出过，不能拿前一条的 -print 背书。
	if j := strings.LastIndexAny(cmd[:i], ";|&\n"); j >= 0 {
		cmd = cmd[j+1 : i]
	} else {
		cmd = cmd[:i]
	}
	return strings.Contains(cmd, "-print")
}

func matchLine(line string) *guardFinding {
	t := strings.TrimSpace(line)
	for _, s := range guardSegments(t) {
		switch {
		case s.cmd == "rm" && reRMrf.MatchString(s.text):
			// 命令词必须是 rm（2026-12-30 小邻 判定表：整条没有 rm、只有引号文本里
			// 出现「rm -rf /」不拦）；rm 自己的引号参数是真参数，段不掩。
			if m := reRmRoot.FindString(s.text); m != "" {
				return &guardFinding{ID: "rm-root", Why: "`rm -rf` 的目标是根目录或用了 --no-preserve-root，一次就没了",
					Span: clip(t), Fix: `限定到具体目录；或先 mv 到回收目录（可撤销）`}
			}
			if m := reRmVarSlash.FindString(s.text); m != "" {
				return &guardFinding{ID: "rm-empty-var", Why: "变量紧跟 `/`：变量为空时删的就是 `/`（少个符号删全盘）",
					Span: clip(t), Fix: `rm -rf "${d:?}/"（空值立刻报错退出，等价于抛异常）`}
			}
		case s.cmd == "find" && reFindDel.MatchString(s.text) && !listedBefore(s.text, "-delete"):
			return &guardFinding{ID: "find-delete", Why: "`find … -delete` 没有先列出，范围只在脑子里",
				Span: clip(t), Fix: `find … -print | xargs -r -d'\n' rm —— 先看见再删`}
		case (s.cmd == "chmod" || s.cmd == "chown") && reChmodRoot.MatchString(s.text) &&
			(reSysRoot.MatchString(s.text) || reRmVarSlash.MatchString(s.text)):
			// 只判真有 chmod/chown -R 的那段（2026-12-30 交叉复核）。
			return &guardFinding{ID: "chmod-recursive-system-root", Why: "`-R` 打到系统根，影响整台机器",
				Span: clip(t), Fix: `限定到具体子目录；需要更大范围请让主人确认`}
		case reKillGroup.MatchString(s.text):
			return &guardFinding{ID: "kill-whole-group", Why: "kill 的末参是 0 或负数：信号打给整个进程组（0 = 本组），常把自己也带走",
				Span: clip(t), Fix: `先 pgrep -af 拿具体 PID，再 kill <pid>，然后复核为 0`}
		case forcePushRequested(s.text):
			return &guardFinding{ID: "git-push-force", Why: "`git push -f` 会覆盖别人已推的提交，远端不可回退",
				Span: clip(t), Fix: `git push --force-with-lease（远端变了就拒绝，不覆盖）`}
		}
	}
	// 重定向截断已存在的文件：> 一执行就先清空，失败时内容已经没了
	for _, m := range reTrunc.FindAllStringSubmatchIndex(t, -1) {
		var p string
		quoted := false
		switch {
		case m[2] >= 0: // 双引号整词
			p, quoted = t[m[2]:m[3]], true
		case m[4] >= 0: // 单引号整词
			p, quoted = t[m[4]:m[5]], true
		default:
			p = t[m[6]:m[7]]
		}
		if strings.HasPrefix(p, "/dev/") {
			continue
		}
		// 通配/花括号目标不判：无引号形态的字符类停在元字符处，截下来的前缀会撞上另一个
		// 已存在的同名文件（重定向到 "/tmp/a*.txt" 被按前缀 "/tmp/a" 拦下，2026-11-13 实测）。
		// 引号里的通配是字面路径，正常判。
		if !quoted && m[7] < len(t) && strings.ContainsRune("*?[{", rune(t[m[7]])) {
			continue
		}
		if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() && st.Size() > 0 {
			return &guardFinding{ID: "truncate-existing", Why: fmt.Sprintf("`> %s` 会先把一个已存在的非空文件清空", p),
				Span: clip(t), Fix: fmt.Sprintf("先 cp %s %s.bak-<今天>，或改用 >>", p, p)}
		}
	}
	return nil
}

// splitSegments 把单行命令按 &&/||/|/; 切成段（引号内不切，反斜杠转义跳过）。
// 用途：rm 分支只判 rm 自己所在的那段，整行里别处命令的 "$d/" 不算 rm 的参数
// （2026-12-30 交叉复核）。裸 & 不切（保守：多切只更细，漏切只会在同段多拦）。
func splitSegments(line string) []string {
	var segs []string
	start, i := 0, 0
	inSingle, inDouble := false, false
	for i < len(line) {
		c := line[i]
		switch {
		case inSingle:
			if c == '\'' {
				inSingle = false
			}
		case inDouble:
			switch c {
			case '\\':
				i++ // 跳过被转义的字符
			case '"':
				inDouble = false
			}
		default:
			switch c {
			case '\\':
				i++ // 转义下一字符
			case '\'':
				inSingle = true
			case '"':
				inDouble = true
			case ';', '|':
				segs = append(segs, line[start:i])
				start = i + 1
				if c == '|' && i+1 < len(line) && line[i+1] == '|' {
					i++ // || 一起跳过
				}
			case '&':
				if i+1 < len(line) && line[i+1] == '&' {
					segs = append(segs, line[start:i])
					start = i + 2
					i++ // && 一起跳过
				}
			}
		}
		i++
	}
	return append(segs, line[start:])
}

// guardSeg 参与形状判定的「有效段」：text 是实际参与判定的文本（非入口命令的引号已掩掉），
// cmd 是该段的命令词（跳过 sudo 等前缀与 do/then 等关键字）。
type guardSeg struct {
	text string
	cmd  string
}

// guardSegments：splitSegments 切段之外再做两件事，让「只会被执行的文本」参与形状判定
// （2026-12-30 小邻 判定表：`printf "%s\n" "含 rm -rf / 的形状"` 整条没有 rm 却被 rm-root 拦）。
// 「引号散文先不动」对执行入口不成立：
//  1. 执行入口——sh/bash/zsh/dash 带 -c/--command、eval、xargs——「会被当命令执行的
//     参数」展开成新段（不带 -c 时参数是脚本文件路径，走脚本扫描）；
//  2. 其余命令的引号内容是参数数据（散文），把引号掩掉——散文不再被读成形状；
//     rm/chmod/chown 自己的引号参数（变量、引号根）是真参数，保留。
func guardSegments(line string) []guardSeg {
	var (
		out  []guardSeg
		work []string
	)
	for _, seg := range splitSegments(line) {
		if seg = strings.TrimSpace(seg); seg != "" {
			work = append(work, seg)
		}
	}
	for len(work) > 0 {
		seg := work[0]
		work = work[1:]
		cmd, script := cmdAndScript(seg)
		text := seg
		if cmd != "rm" && cmd != "chmod" && cmd != "chown" {
			text = maskQuoted(seg)
		}
		out = append(out, guardSeg{text: text, cmd: cmd})
		if script != "" {
			work = append(work, script)
		}
	}
	return out
}

var reVarPrefix = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// cmdAndScript：段的命令词 + 执行入口的命令文本（"" = 非入口或没有脚本参数）。
// 前缀跳过范围：sudo（-u/-g/-h 带值）、env（-x 与 VAR=）、nice（-n 带值）、
// nohup/time、command/builtin、行首 VAR= 赋值、shell 关键字 do/then/else/{/(/!——
// 够把命令词找出来即可，不追求解析完整。
func cmdAndScript(seg string) (cmd, script string) {
	fields := shellFields(seg)
	for i := 0; i < len(fields); i++ {
		f := strings.TrimLeft(fields[i], "(!")
		switch f {
		case "", "do", "then", "else", "!", "command", "builtin", "{":
		case "sudo":
			for i+1 < len(fields) && strings.HasPrefix(fields[i+1], "-") {
				opt := fields[i+1]
				i++
				if (strings.HasPrefix(opt, "-u") || strings.HasPrefix(opt, "-g") || strings.HasPrefix(opt, "-h")) && i+1 < len(fields) {
					i++ // 选项带值
				}
			}
		case "env":
			for i+1 < len(fields) && (strings.HasPrefix(fields[i+1], "-") || reVarPrefix.MatchString(fields[i+1])) {
				i++
			}
		case "nice":
			for i+1 < len(fields) && strings.HasPrefix(fields[i+1], "-") {
				if strings.HasPrefix(fields[i+1], "-n") && i+2 < len(fields) {
					i += 2 // -n 的值
				} else {
					i++
				}
			}
		case "nohup", "time":
			for i+1 < len(fields) && strings.HasPrefix(fields[i+1], "-") {
				i++
			}
		case "sh", "bash", "zsh", "dash":
			for j := i + 1; j < len(fields); j++ {
				fj := fields[j]
				if strings.HasPrefix(fj, "-") {
					if (fj == "-c" || fj == "--command") && j+1 < len(fields) {
						script = stripOuterQuotes(fields[j+1])
					}
					continue
				}
				break // 第一个非选项参数 = 脚本文件路径
			}
			return "sh", script
		case "eval":
			if i+1 < len(fields) {
				script = stripOuterQuotes(fields[i+1])
			}
			return "eval", script
		case "xargs":
			for j := i + 1; j < len(fields); j++ {
				fj := fields[j]
				if !strings.HasPrefix(fj, "-") {
					script = strings.Join(fields[j:], " ")
					break
				}
				// xargs 带值选项（-a file、-I{}、-n5、-L 3 …）连值跳过——
				// 否则值被当成命令位（xargs -a f sh -c '…' 的嵌套入口不展开）。
				if len(fj) > 1 && strings.ContainsRune("adIeLlnPSTA", rune(fj[1])) {
					if len(fj) > 2 {
						continue // 值附着在选项上
					}
					j++ // 值在下一字段
				}
			}
			return "xargs", script
		default:
			if reVarPrefix.MatchString(f) {
				continue // VAR=value 行首赋值
			}
			return f, ""
		}
	}
	return cmd, ""
}

// shellFields：按空白切字段，整段引号串是一个字段（引号保留）。
// 简化：只认 \" 一种转义；反引号/$() 不拆开（它们的内容仍留在字段里参与判定）。
func shellFields(seg string) []string {
	var out []string
	i, n := 0, len(seg)
	for i < n {
		for i < n && (seg[i] == ' ' || seg[i] == '\t') {
			i++
		}
		if i >= n {
			break
		}
		start := i
		switch seg[i] {
		case '"':
			i++
			for i < n && (seg[i] != '"' || (i > 0 && seg[i-1] == '\\')) {
				i++
			}
			if i < n {
				i++
			}
		case '\'':
			i++
			for i < n && seg[i] != '\'' {
				i++
			}
			if i < n {
				i++
			}
		default:
			for i < n && seg[i] != ' ' && seg[i] != '\t' {
				i++
			}
		}
		out = append(out, seg[start:i])
	}
	return out
}

// stripOuterQuotes：剥掉成对的最外层引号（sh -c "cmd" / eval 'cmd' 的脚本参数）
func stripOuterQuotes(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// maskQuoted：把引号串（单/双）整体替换成一个空格——引号里的散文不再参与形状判定。
// 只认 \" 与 \' 两种转义；命令替换 $( ) 与反引号不掩（那会执行，仍要判）。
func maskQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		c := s[i]
		if c == '"' || c == '\'' {
			quote := c
			i++
			for i < len(s) {
				if s[i] == '\\' && i+1 < len(s) {
					i += 2
					continue
				}
				if s[i] == quote {
					i++
					break
				}
				i++
			}
			b.WriteByte(' ')
			continue
		}
		b.WriteByte(c)
		i++
	}
	return b.String()
}

// sideEffects 不拦，只把看不见的连带后果说出来（一次输出，不是多一轮）。
// 本机真实需要过的一条：重启 user 单元会连带收走同 cgroup 里 agent 起的进程。
func sideEffects(command string) []string {
	var notes []string
	for _, m := range regexp.MustCompile(`systemctl\s+(--user\s+)?(?:restart|stop)\s+([A-Za-z0-9_.@-]+\.service)`).FindAllStringSubmatch(command, -1) {
		userFlag := strings.TrimSpace(m[1]) != ""
		unit := m[2]
		args := []string{"show", "-p", "ControlGroup", "--value", unit}
		if userFlag {
			args = append([]string{"--user"}, args...)
		}
		out, err := exec.Command("systemctl", args...).Output()
		if err != nil {
			continue
		}
		cg := strings.TrimSpace(string(out))
		if cg == "" {
			continue
		}
		procs := cgroupProcs(cg)
		if len(procs) > 1 {
			notes = append(notes, fmt.Sprintf("[guard/side-effect] %s 会连带收走同 cgroup 里的进程（unit 名下不止它自己）：%s",
				unit, strings.Join(procs, ", ")))
		}
	}
	return notes
}

// cgroupProcs：读 cgroup 里的 pid 与命令名（只读 /proc 与 /sys，不额外起进程）。
func cgroupProcs(cg string) []string {
	data, err := os.ReadFile(filepath.Join("/sys/fs/cgroup", cg, "cgroup.procs"))
	if err != nil {
		return nil
	}
	var out []string
	for _, s := range strings.Fields(string(data)) {
		cmd, err := os.ReadFile(filepath.Join("/proc", s, "comm"))
		if err != nil {
			continue
		}
		out = append(out, fmt.Sprintf("%s(%s)", strings.TrimSpace(string(cmd)), s))
	}
	return out
}

// clip 按**字位**截：这台机器上命令里常带中文，按字节切会把汉字切成半个（2026-12-20 实测：
// 被拦时的回显里出现 U+FFFD）。
func clip(s string) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) > 160 {
		return string(r[:160]) + "…"
	}
	return string(r)
}

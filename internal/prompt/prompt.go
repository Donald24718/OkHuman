package prompt

// 可定制系统提示词（§4.7）：扫描提示词目录下所有 .md 文件，
// 按文件名自然排序后拼接全文，作为系统提示词。
// 目录不存在 / 无 .md → 回退内置默认提示词（fallback=true，服务不因此失败）。

import (
	"okhuman/internal/textutil"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultSystemPrompt 内置默认提示词（prompts 目录缺失时的兜底）
var DefaultSystemPrompt = strings.Join([]string{
	"你是 OkHuman 的 agent。你有四个内置元工具：bash（执行命令、文件读写改、搜索、抓被截断的 log 全文）、state（把导航文档注册进上下文）、view_image（看图）、capabilities（查本机的能力包：已有的插件与技能怎么用最省）。",
	"规则：",
	"1. 需要外部信息或执行操作时先用 capabilities 查有没有现成做法，没有再用 bash；能用命令解决的不要凭空编造。",
	"2. 工具结果超长被截断时，截断处会给出完整结果落盘的文件路径，用 bash 的 cat / grep / tail 自己去看。",
	"3. 前台等待 30 秒未完成自动转后台（收到通知后继续干活，命令结果由下一次 run 搭车带回来）；单条命令最长活 600 秒，超时整个进程组被杀。",
	"4. 起长驻服务必须离开本工具的进程组，否则被 600 秒超时连带杀掉：默认 systemd-run --user --unit=<唯一名> --collect --property=StandardOutput=append:<日志> <启动命令>（活得过本进程重启）；无 user manager 才退回 (setsid <启动命令> < /dev/null > <日志> 2>&1 &) 三件套。",
	"5. 完成任务后直接给出结论；不要重复完全相同的工具调用。",
}, "\n")

type File struct {
	Name  string
	Chars int
}

type Loaded struct {
	Prompt   string
	Files    []File
	Fallback bool
	// Unreadable 是目录里存在但读不出来的 .md 名（2026-10-19 修）：以前读失败
	// 直接 continue，全部读不了时交出一个空提示词且 Fallback 仍为 false——
	// agent 带着零规则上线，日志里只看到"prompt=…（0 字符）"，没人会追问为什么。
	Unreadable []string
}

// NaturalCompare 文件名自然排序："02-x.md" < "10-x.md"（按数字段比较，其余字典序）
func NaturalCompare(a, b string) int {
	pa := splitNat(a)
	pb := splitNat(b)
	n := len(pa)
	if len(pb) < n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		x, y := pa[i], pb[i]
		nx, okx := asInt(x)
		ny, oky := asInt(y)
		if okx && oky && nx != ny {
			if nx < ny {
				return -1
			}
			return 1
		}
		if okx && !oky {
			return -1
		}
		if !okx && oky {
			return 1
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	if len(pa) != len(pb) {
		if len(pa) < len(pb) {
			return -1
		}
		return 1
	}
	return 0
}

func asInt(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	n := 0
	for _, r := range s {
		n = n*10 + int(r-'0')
	}
	return n, true
}

// splitNat 按"数字段/非数字段"切分（对应 TS 的 split(/(\d+)(\D*)/g)）
func splitNat(s string) []string {
	var parts []string
	i := 0
	for i < len(s) {
		if s[i] >= '0' && s[i] <= '9' {
			j := i
			for j < len(s) && s[j] >= '0' && s[j] <= '9' {
				j++
			}
			parts = append(parts, s[i:j])
			i = j
		} else {
			j := i
			for j < len(s) && (s[j] < '0' || s[j] > '9') {
				j++
			}
			parts = append(parts, s[i:j])
			i = j
		}
	}
	return parts
}

// LoadPromptDir 从任意目录加载系统提示词（*.md 自然排序拼接）
func LoadPromptDir(dir string) *Loaded {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return &Loaded{Prompt: DefaultSystemPrompt, Fallback: true}
	}
	var mdFiles []string
	var unreadable []string
	for _, e := range entries {
		if !strings.HasSuffix(strings.ToLower(e.Name()), ".md") {
			continue
		}
		if !e.Type().IsRegular() {
			// 符号链接的 .md：跟到目标再判（2026-12-30 审计：旧式只认 regular，
			// 软链来的提示词被静默跳过——文件明明在目录里却不见了）
			if st, err := os.Stat(filepath.Join(dir, e.Name())); err != nil || !st.Mode().IsRegular() {
				unreadable = append(unreadable, e.Name())
				continue
			}
		}
		mdFiles = append(mdFiles, e.Name())
	}
	sort.SliceStable(mdFiles, func(i, j int) bool {
		return NaturalCompare(mdFiles[i], mdFiles[j]) < 0
	})
	if len(mdFiles) == 0 {
		return &Loaded{Prompt: DefaultSystemPrompt, Fallback: true, Unreadable: unreadable}
	}
	files := make([]File, 0, len(mdFiles))
	chunks := make([]string, 0, len(mdFiles))
	for _, name := range mdFiles {
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			unreadable = append(unreadable, name)
			continue
		}
		text := string(data)
		files = append(files, File{Name: name, Chars: textutil.UTF16Len(text)})
		chunks = append(chunks, text)
	}
	// 一个都没读到：回退内置默认，而不是交出空串。空提示词 = agent 没有身份、
	// 没有工具规则、没有隐私铁律，却照样能跑、能调工具。
	if len(chunks) == 0 {
		return &Loaded{Prompt: DefaultSystemPrompt, Fallback: true, Unreadable: unreadable}
	}
	return &Loaded{Prompt: strings.Join(chunks, "\n\n"), Files: files, Fallback: false, Unreadable: unreadable}
}

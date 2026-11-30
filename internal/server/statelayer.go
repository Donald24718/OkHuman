package server

// 状态层的对外入口（2026-11-29 主人定）。两个前端，一份实现：
//   - 内置元工具 state（我自己调）→ stateCall
//   - HTTP（外部插件/本机进程调，不经过模型）→ GET /state、POST /state/add、POST /state/remove
//
// 这里只做取数、参数校验与错误文本；语义（注册表、增量注入、变化检测、压缩后刷新）
// 全在 internal/context/state.go。两条路径共用同一个 Manager，因此外部插件注册的文件
// 我这边同样会看到，反过来也一样。

import (
	"fmt"
	"net/http"
	"strings"

	"okhuman/internal/tools"

	ctxmgr "okhuman/internal/context"
)

// wireStateLayer 把新建的 Manager 接到 tools 的 state 执行方上。
// 必须在每次建 Manager 后调用（/reset 会重建）：接的是具体实例，接到旧的上面就
// 等于把状态层挂在一个已经没人用的会话上。
func wireStateLayer(m *ctxmgr.Manager) {
	tools.SetStateHandler(func(args map[string]interface{}) (string, error) {
		return stateCall(m, args)
	})
}

// stateCall 元工具 state 的执行体（tools 包经 SetStateHandler 调进来）。
func stateCall(m *ctxmgr.Manager, args map[string]interface{}) (string, error) {
	action := strings.TrimSpace(strOf(args["action"]))
	path := strings.TrimSpace(strOf(args["path"]))
	switch action {
	case "add":
		return m.StateAdd(path)
	case "remove":
		return m.StateRemove(path)
	case "list":
		maxFiles, maxChars := m.StateLimits()
		items := m.StateList()
		if len(items) == 0 {
			return fmt.Sprintf("状态层为空（上限 %d 个文件，单文件 %d 字符）", maxFiles, maxChars), nil
		}
		var b strings.Builder
		fmt.Fprintf(&b, "状态层在册 %d/%d 个（单文件上限 %d 字符）：\n", len(items), maxFiles, maxChars)
		for _, it := range items {
			if it.Missing {
				fmt.Fprintf(&b, "- %s（当前读不到）\n", it.Path)
				continue
			}
			fmt.Fprintf(&b, "- %s（%d 字符）\n", it.Path, it.Chars)
		}
		return strings.TrimRight(b.String(), "\n"), nil
	default:
		return "", fmt.Errorf("action 只能是 add / remove / list（给了 %q）", action)
	}
}

// handleStateList GET /state —— 给外部插件看当前注册了什么。
func (ap *App) handleStateList(w http.ResponseWriter, r *http.Request) {
	m := ap.state.Agent.CM()
	maxFiles, maxChars := m.StateLimits()
	writeJSON(w, 200, map[string]interface{}{
		"max_files": maxFiles, "max_chars": maxChars, "items": m.StateList(),
	})
}

// handleStateAdd / handleStateRemove POST {path} —— 外部插件注册/取消。
// 与 /inject 一样允许在 run 进行中调用（Manager 内部按 changeMu 串行，不并发改会话）。
func (ap *App) handleStateAdd(w http.ResponseWriter, r *http.Request) {
	body := tryReadJSON(r)
	if body == nil {
		writeJSON(w, 400, map[string]interface{}{"error": "请求体要是 JSON：{\"path\": \"/绝对路径\"}"})
		return
	}
	detail, err := ap.state.Agent.CM().StateAdd(strOf(body["path"]))
	if err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]interface{}{"ok": true, "detail": detail})
}

func (ap *App) handleStateRemove(w http.ResponseWriter, r *http.Request) {
	body := tryReadJSON(r)
	if body == nil {
		writeJSON(w, 400, map[string]interface{}{"error": "请求体要是 JSON：{\"path\": \"/绝对路径\"}"})
		return
	}
	detail, err := ap.state.Agent.CM().StateRemove(strOf(body["path"]))
	if err != nil {
		writeJSON(w, 400, map[string]interface{}{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]interface{}{"ok": true, "detail": detail})
}

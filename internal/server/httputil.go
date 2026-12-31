package server

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"

	ctxmgr "okhuman/internal/context"
	"okhuman/internal/types"
)

// safeName 提示词文件名合法性（防穿越）
func safeName(name string) bool {
	return safeNameRe.MatchString(name) && !strings.HasPrefix(name, ".") && !strings.Contains(name, "..")
}

// tryReadJSON 读 JSON body（失败 → nil，与 TS c.req.json().catch(() => null) 等价）
func tryReadJSON(r *http.Request) map[string]interface{} {
	var m map[string]interface{}
	if err := json.NewDecoder(io.LimitReader(r.Body, maxBodyBytes)).Decode(&m); err != nil {
		return nil
	}
	return m
}

// lastN 取末尾 n 条（空 → 空数组，非 nil，JSON 输出 [] 而非 null）
func lastN[T any](xs []T, n int) []T {
	if len(xs) <= n {
		out := make([]T, 0, len(xs))
		return append(out, xs...)
	}
	out := make([]T, 0, n)
	return append(out, xs[len(xs)-n:]...)
}

// sessionHasInjectRef inject_ref 是否仍在会话里（2026-09-12）：在 = 侧车必须保留
// （KV 前缀稳定）；不在 = 已被压缩吃掉，清掉安全（无匹配断）。
func sessionHasInjectRef(cm *ctxmgr.Manager, id string) bool {
	// 快照取一次（2026-09-14 审计修：旧代码每行调两次 Session() 取活引用，
	// 两次不一致时索引越界 panic）
	msgs := cm.Session().Messages
	for i := range msgs {
		for _, p := range types.AsParts(msgs[i].Content) {
			if p.Type == "inject_ref" && p.Ref == id {
				return true
			}
		}
	}
	return false
}

func jsonStr(v interface{}) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func strOf(v interface{}) string {
	s, _ := v.(string)
	return s
}

func writeJSON(w http.ResponseWriter, code int, v interface{}) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

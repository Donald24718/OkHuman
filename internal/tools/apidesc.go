package tools

// 本实例自己的接口自述（capabilities 的 self=true）。
//
// 清单不在这里维护，也不在任何文档里维护：唯一来源是分派表 internal/server 的 routeTable，
// 它在 server.New() 里注入过来（见 SetAPIDesc）。这条链是主人 2026-12-31 定的做法：
// 加一条路由 = 只改那张表，自述自动多一条，不存在第二份要同步的拷贝。
//
// 为什么非要自述：清洗过的运行目录里只有二进制（8452 已这样），agent 连 grep 源码都做不到，
// "这台暴露哪些接口"就只能靠外部记忆——而记忆不随代码变。
//
// 字段口径：Summary 只写"干什么"，不写字段/参数/端口/数字（那些以实际返回为准，写进
// 自述就会漂）。Auth 与 Mutates 不由表里手写，是 server 侧从鉴权门和 method 推出来的。

import (
	"fmt"
	"runtime/debug"
	"strings"
	"sync/atomic"
)

// APIRoute 一条对外接口。
type APIRoute struct {
	Method  string `json:"method"`
	Path    string `json:"path"`
	Auth    bool   `json:"auth"`    // 要 Authorization: Bearer <server.auth_token>
	Mutates bool   `json:"mutates"` // 非 GET：会改状态，访问日志逐条记
	Summary string `json:"summary"` // 一句话用途
}

var apiDesc atomic.Value // []APIRoute

// SetAPIDesc 由持有路由的一方（server.New）注入；注入点在选择分派表的地方，
// 所以"跑着的分派"与"自述出来的清单"必然同一份，不存在漏注入的运行路径。
func SetAPIDesc(rs []APIRoute) { apiDesc.Store(rs) }

// APIDescSnapshot 给测试与以后的自述端点用：拿当下被注入的那份。
func APIDescSnapshot() []APIRoute { return apiDescSnapshot() }

func apiDescSnapshot() []APIRoute {
	if v := apiDesc.Load(); v != nil {
		return v.([]APIRoute)
	}
	return nil
}

// selfBuildStamp 读二进制自带的 modinfo：与 `go version -m <exe>` 同一份来源
// （vcs.revision=源码 commit、vcs.time=构建时刻、vcs.modified=是否构自脏树）。
// 不注入、不猜：构不出来（go test 里的临时二进制等）就明确说没有。
func selfBuildStamp() string {
	bi, ok := debug.ReadBuildInfo()
	if !ok {
		return "source=（读不到 modinfo）"
	}
	get := func(k string) string {
		for _, s := range bi.Settings {
			if s.Key == k {
				return s.Value
			}
		}
		return "（无）"
	}
	return fmt.Sprintf("source=%s built=%s modified=%s", get("vcs.revision"), get("vcs.time"), get("vcs.modified"))
}

// writeSelfAPI 输出 self=true 的正文。按行排（不重复 JSON 的键名）：按当前条数这个量级，
// 一次调用装得下，而不是每轮常驻。条数不写在注释里——它随 routeTable 变，写了就会悄悄过期。
func writeSelfAPI(b *strings.Builder) {
	rs := apiDescSnapshot()
	b.WriteString("本实例这个二进制自己的全部接口。清单来自分派表本身（internal/server.routeTable），\n")
	b.WriteString("加一条路由这里自动多一条；要改行为去看那张表，别在这里找第二份。\n")
	b.WriteString(selfBuildStamp())
	if len(rs) == 0 {
		b.WriteString("\n（未注入：这个二进制里没有注册到路由表——正常实例不会走到这里）\n")
		return
	}
	b.WriteString(fmt.Sprintf("\n共 %d 条。列含义：auth=要带 Bearer 令牌，write=非 GET 会改状态。\n", len(rs)))
	b.WriteString("调用法：工具子进程里有 $OKHUMAN_SELF_URL 与 $OKHUMAN_AUTH_TOKEN；外部常驻服务读 <数据目录>/auth-token。\n\n")
	pad := 0
	for _, r := range rs {
		if n := len(r.Method) + 1 + len(r.Path); n > pad {
			pad = n
		}
	}
	for _, r := range rs {
		flags := ""
		if r.Auth {
			flags += "auth"
		}
		if r.Mutates {
			if flags != "" {
				flags += ","
			}
			flags += "write"
		}
		if flags == "" {
			flags = "-"
		}
		head := r.Method + " " + r.Path
		b.WriteString(fmt.Sprintf("%-*s %-10s %s\n", pad, head, flags, r.Summary))
	}
}

package tools

// self=true 的自述（2026-12-31）。清单不在这里维护：它由 server.New 从分派表注入
// （见 SetAPIDesc / server.routeTable）。所以这些用例钉的是"自述会不会说谎"，
// 不写死条数——加一条路由，这里自动多一条，不需要改。

import (
	"strings"
	"testing"
)

func TestSelfAPIRendersInjectedRoutes(t *testing.T) {
	setSearch([]string{fixtureRoot(t)}, 3, 5)
	SetAPIDesc([]APIRoute{
		{Method: "GET", Path: "/probe-a", Auth: true, Mutates: false, Summary: "探针甲"},
		{Method: "POST", Path: "/probe-b", Auth: false, Mutates: true, Summary: "探针乙"},
	})
	out, err := toolCapabilities(map[string]interface{}{"self": true})
	if err != nil {
		t.Fatalf("self=true 单独给就该能跑：%v", err)
	}
	// write 这条单独说一次：非 GET 会被访问日志逐条记，也可能改掉会话内容，自述必须标出来。
	for _, want := range []string{"GET /probe-a", "POST /probe-b", "探针甲", "探针乙", "auth", "write", "source="} {
		if !strings.Contains(out, want) {
			t.Errorf("自述里缺 %q：\n%s", want, out)
		}
	}
	if strings.Contains(out, "未注入") {
		t.Errorf("已注入却报未注入：\n%s", out)
	}
}

func TestSelfAPIUninjectedSaysSo(t *testing.T) {
	setSearch([]string{fixtureRoot(t)}, 3, 5)
	SetAPIDesc(nil)
	out, err := toolCapabilities(map[string]interface{}{"self": true})
	if err != nil {
		t.Fatalf("未注入也应正常返回并说明原因，不该报错：%v", err)
	}
	if !strings.Contains(out, "未注入") {
		t.Errorf("没注入时必须明说，不能给出一份空清单让人以为这实例没有接口：\n%s", out)
	}
}

func TestSelfAlonePassesTheAtLeastOneGate(t *testing.T) {
	setSearch([]string{fixtureRoot(t)}, 3, 5)
	SetAPIDesc([]APIRoute{{Method: "GET", Path: "/x", Auth: true, Summary: "x"}})
	if _, err := toolCapabilities(map[string]interface{}{}); err == nil {
		t.Errorf("什么参数都不给应该报错")
	} else if !strings.Contains(err.Error(), "self") {
		t.Errorf("那条报错要把 self 也列出来（否则下次还是没人知道有这个参数）：%v", err)
	}
}

// 工具声明里必须出现 self：这条钉的是"参数存在但没人告诉我"那种失败——
// 参数只进 schema 不进正文，模型这一轮就想不到去用它。
func TestSelfParamIsDocumented(t *testing.T) {
	Configure(30000, 600000, SearchSpec{Roots: []string{fixtureRoot(t)}, MaxWords: 3, Top: 5})
	specs := Specs()
	for _, sp := range specs {
		if sp.Name != "capabilities" {
			continue
		}
		if _, ok := sp.Parameters.Properties["self"]; !ok {
			t.Fatalf("capabilities 的 schema 里没有 self 参数")
		}
		if !strings.Contains(sp.Description, "self = true") {
			t.Errorf("capabilities 的描述正文里没有 self 的用法（只在 schema 里，模型不会想到用它）")
		}
	}
}

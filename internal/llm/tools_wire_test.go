package llm

// 2026-12-30 六项之 5：工具声明里 required 为空时整键省略，而不是 "required": null。
import (
	"encoding/json"
	"testing"

	"okhuman/internal/types"
)

func TestRequiredOmittedWhenEmpty(t *testing.T) {
	specs := []types.ToolSpec{
		{Name: "state", Description: "状态层", Parameters: types.ToolParameters{
			Type:       "object",
			Properties: map[string]interface{}{"action": map[string]interface{}{"type": "string"}},
			Required:   []string{"action"},
		}},
		{Name: "system_notice", Description: "系统容器", Parameters: types.ToolParameters{
			Type:       "object",
			Properties: map[string]interface{}{"kind": map[string]interface{}{"type": "string"}},
			// Required 留空（nil 与空 slice 都要省略整键）
		}},
		{Name: "empty_req", Description: "空数组", Parameters: types.ToolParameters{
			Type:       "object",
			Properties: map[string]interface{}{},
			Required:   []string{},
		}},
	}
	b, err := wrapToolsJSON(t, specs)
	if err != nil {
		t.Fatal(err)
	}
	var got []struct {
		Type     string `json:"type"`
		Function struct {
			Name       string         `json:"name"`
			Parameters map[string]any `json:"parameters"`
		} `json:"function"`
	}
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("工具声明不是合法 JSON：%v：%s", err, b)
	}
	if len(got) != 3 {
		t.Fatalf("条数不对：%d：%s", len(got), b)
	}
	byName := map[string]map[string]any{}
	for _, g := range got {
		if g.Type != "function" {
			t.Errorf("%s 外层 type 变了：%q", g.Function.Name, g.Type)
		}
		byName[g.Function.Name] = g.Function.Parameters
	}
	if r, ok := byName["state"]["required"]; !ok {
		t.Error("有必填项的声明必须保留 required")
	} else if r == nil {
		t.Error("有必填项的 required 不能是 null")
	}
	for _, name := range []string{"system_notice", "empty_req"} {
		if v, ok := byName[name]["required"]; ok {
			t.Errorf("%s：required 为空时整键要省略，实际得到 %#v", name, v)
		}
	}
}

// 声明的键序不能变：上游的 KV 前缀按字节复用，字段顺序换一次就整段重算（struct 字段序
// 序列化 = 与改前直接 marshal types.ToolSpec 一致）。
func TestToolDeclarationFieldOrderStable(t *testing.T) {
	b, err := wrapToolsJSON(t, []types.ToolSpec{{Name: "n", Description: "d", Parameters: types.ToolParameters{Type: "object", Properties: map[string]interface{}{}}}})
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"function":{"name":"n","description":"d","parameters":{"type":"object","properties":{}}},"type":"function"}]`
	if string(b) != want {
		t.Fatalf("工具声明的字节形状变了：\n得 %s\n期 %s", b, want)
	}
}

// wrapToolsJSON 直接取 wrapTools 的序列化结果（buildBody 里就是这个值）
func wrapToolsJSON(t *testing.T, specs []types.ToolSpec) ([]byte, error) {
	t.Helper()
	return json.Marshal(wrapTools(specs))
}

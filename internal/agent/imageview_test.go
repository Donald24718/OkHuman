package agent

// 工具只交回 refs；agent 将它们并入同一 tool 消息。

import (
	"os"
	"path/filepath"
	"testing"

	"okhuman/internal/tools"
	"okhuman/internal/types"
)

func TestExecToolSafeCarriesInjectRefs(t *testing.T) {
	img := filepath.Join(t.TempDir(), "shot.png")
	if err := os.WriteFile(img, []byte("\x89PNG fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	tools.SetImageViewHandler(func(parts []types.ContentPart) (string, error) { return "inj-3", nil })
	defer tools.SetImageViewHandler(nil)

	out := execToolSafe("view_image", map[string]interface{}{"path": img})
	if !out.OK || len(out.InjectRefs) != 1 || out.InjectRefs[0] != "inj-3" {
		t.Fatalf("附件 id 没带出来：OK=%v refs=%v text=%q", out.OK, out.InjectRefs, out.Text)
	}
	// 失败路径不该带附件
	bad := execToolSafe("view_image", map[string]interface{}{"path": "relative.png"})
	if bad.OK || len(bad.InjectRefs) != 0 {
		t.Fatalf("参数错应当失败且无附件：OK=%v refs=%v", bad.OK, bad.InjectRefs)
	}
}

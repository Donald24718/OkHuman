package tools

// view_image 元工具的接缝（2026-12-20）：读图/编码/扩展名判定在本包，侧车登记在接线的
// 执行方（server）。这里钉四件事：没接线就不干活、只认绝对路径与图片扩展名、成功时只交回
// 附件 id（**不自己**往会话里写东西）、上限与读不到的路径给出可读的错误。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"okhuman/internal/types"
)

func TestViewImageRequiresWiring(t *testing.T) {
	SetImageViewHandler(nil)
	if _, refs, err := ExecuteToolWithAttaches("view_image", map[string]interface{}{"path": "/tmp/x.png"}); err == nil || len(refs) != 0 {
		t.Fatalf("未接线应报错且不带附件，得 err=%v refs=%v", err, refs)
	}
}

func TestViewImageRejectsBadInput(t *testing.T) {
	called := 0
	SetImageViewHandler(func(parts []types.ContentPart) (string, error) { called++; return "inj-1", nil })
	defer SetImageViewHandler(nil)
	for _, tc := range []struct {
		name string
		path string
	}{
		{"相对路径被拒（与 state 的 path 口径一致）", "shot.png"},
		{"非图片扩展名被拒（不猜内容）", "/tmp/movie.mp4"},
		{"目录被拒", t.TempDir()},
		{"读不到的文件被拒", "/tmp/definitely-not-here-xyz.png"},
	} {
		if _, refs, err := ExecuteToolWithAttaches("view_image", map[string]interface{}{"path": tc.path}); err == nil || len(refs) != 0 {
			t.Errorf("%s：得 err=%v refs=%v", tc.name, err, refs)
		}
	}
	if called != 0 {
		t.Errorf("参数不合法时不该调登记方，被调了 %d 次", called)
	}
}

func TestViewImageRegistersAndReturnsID(t *testing.T) {
	dir := t.TempDir()
	// 按扩展名判类型，不嗅探内容（"不猜"是刻意的：真要是别的格式，后端会自己拒），所以夹具用任意字节
	img := filepath.Join(dir, "shot.png")
	if err := os.WriteFile(img, []byte("\x89PNG fake bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	var got []types.ContentPart
	SetImageViewHandler(func(parts []types.ContentPart) (string, error) {
		got = parts
		return "inj-7", nil
	})
	defer SetImageViewHandler(nil)
	text, refs, err := ExecuteToolWithAttaches("view_image", map[string]interface{}{"path": img})
	if err != nil {
		t.Fatalf("应当成功：%v", err)
	}
	if len(refs) != 1 || refs[0] != "inj-7" {
		t.Fatalf("附件 id 不对：%v", refs)
	}
	if !strings.Contains(text, "inj-7") || !strings.Contains(text, img) {
		t.Errorf("工具文本要带得出这是哪张图与哪个附件：%q", text)
	}
	if len(got) != 1 || got[0].Type != "image_url" {
		t.Fatalf("只该交一个 image_url part：%+v", got)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(got[0].Raw, &m); err != nil {
		t.Fatal(err)
	}
	u, _ := m["image_url"].(map[string]interface{})
	url, _ := u["url"].(string)
	if !strings.HasPrefix(url, "data:image/png;base64,") {
		t.Errorf("data URL 形状不对：%q", url)
	}
	if strings.Contains(url, "\n") {
		t.Errorf("base64 不该带换行（会破坏侧车紧凑 JSON）")
	}
}

func TestExecuteToolStillWorksForOthers(t *testing.T) {
	// ExecuteTool 保持原签名：bash 的调用点与既有测试不受影响
	if out, err := ExecuteTool("bash", map[string]interface{}{"command": "echo ok-img-1"}); err != nil || !strings.Contains(out, "ok-img-1") {
		t.Fatalf("ExecuteTool(bash) 回归：%q %v", out, err)
	}
	if _, err := ExecuteTool("nope", nil); err == nil {
		t.Errorf("未知工具仍要报错")
	}
}

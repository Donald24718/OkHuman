package server

import (
	"testing"

	"okhuman/webui"
)

// TestWebuiAssetsEmbedded 界面文件必须真在二进制里。
//
// 为什么要有这条：以前页面从 <运行目录>/webui/ 读，"部署了没有"是运行期才知道的事；
// 嵌入后失败模式变成"构建时漏嵌"——不嵌进去就是运行期 404/503，页面上不报错的那几个
// 只会安静地坏。这条把它钉到测试期，并顺手要求嵌进去的只有服务的那几个
// （*.mjs / *.cjs 是测试，不该进二进制）。
func TestWebuiAssetsEmbedded(t *testing.T) {
	want := map[string]int{"index.html": 1000, "marked.min.js": 1000, "sanitize.js": 100}
	names, err := fsList()
	if err != nil {
		t.Fatalf("读嵌入目录失败：%v", err)
	}
	got := map[string]bool{}
	for _, n := range names {
		got[n] = true
		if _, ok := want[n]; !ok {
			t.Errorf("嵌了不该嵌的：%s（只该嵌服务出去的文件）", n)
		}
	}
	for n, minChars := range want {
		if !got[n] {
			t.Errorf("没嵌 %s：webuiOpenPaths 会指向一个不存在的资源", n)
			continue
		}
		b, err := webui.FS.ReadFile(n)
		if err != nil {
			t.Errorf("读 %s：%v", n, err)
			continue
		}
		if len(b) < minChars {
			t.Errorf("%s 只有 %d 字节，像是被截空了", n, len(b))
		}
	}
}

func fsList() ([]string, error) {
	es, err := webui.FS.ReadDir(".")
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(es))
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out, nil
}

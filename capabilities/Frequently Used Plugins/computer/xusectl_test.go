package main

import (
	"fmt"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testCfg() recCfg {
	c := defaultRecCfg()
	c.Dir = os.TempDir()
	return c
}

// 任何分辨率都必须：格子铺满整屏、互不重叠、最后一格不是碎条。
func TestBoundsExactCoverNoSliver(t *testing.T) {
	for _, sz := range [][2]int{{1920, 1080}, {2560, 1440}, {1366, 768}, {1680, 1050}, {800, 600}, {720, 540}, {101, 47}} {
		w, h := sz[0], sz[1]
		c := testCfg()
		cols, rows := gridFor(w, h, c)
		if cols < 1 || rows < 1 {
			t.Fatalf("%dx%d 切成 %dx%d", w, h, cols, rows)
		}
		for _, got := range []struct {
			total, n int
			kind     string
		}{{w, cols, "宽"}, {h, rows, "高"}} {
			b := bounds(got.total, got.n)
			if len(b) != got.n+1 || b[0] != 0 || b[got.n] != got.total {
				t.Fatalf("%dx%d %s 边界没铺满: %v", w, h, got.kind, b)
			}
			var minW, maxW int = got.total, 0
			for i := 0; i < got.n; i++ {
				cw := b[i+1] - b[i]
				if cw <= 0 {
					t.Fatalf("%dx%d %s 出现零宽格: %v", w, h, got.kind, b)
				}
				if cw < minW {
					minW = cw
				}
				if cw > maxW {
					maxW = cw
				}
			}
			if maxW-minW > 1 {
				t.Fatalf("%dx%d %s 格子宽差超过 1px: min=%d max=%d", w, h, got.kind, minW, maxW)
			}
		}
	}
}

// 格子数随分辨率走（比例自适应），不是固定一刀切；小屏不会切成渣。
func TestGridForScalesWithResolution(t *testing.T) {
	c := testCfg()
	for _, tc := range [][2]int{{1920, 1080}, {2560, 1440}, {1366, 768}, {3840, 2160}, {800, 600}, {100, 80}} {
		cols, rows := gridFor(tc[0], tc[1], c)
		if cols < 1 || rows < 1 {
			t.Fatalf("%dx%d 切成 %dx%d", tc[0], tc[1], cols, rows)
		}
		target := float64(tc[0]) * c.CellRatio
		if target < float64(c.CellMin) {
			target = float64(c.CellMin)
		}
		if target > float64(c.CellMax) {
			target = float64(c.CellMax)
		}
		if float64(tc[0]) < target { // 屏幕比一格还小 → 整屏一块，不硬切
			if cols != 1 || rows != 1 {
				t.Errorf("%dx%d 比一格还小，应 1x1，实为 %dx%d", tc[0], tc[1], cols, rows)
			}
			continue
		}
		cw, ch := float64(tc[0])/float64(cols), float64(tc[1])/float64(rows)
		// 既不是一刀切切成渣，也不会一大块糊住整屏：单格边长落在目标附近（±35%）
		if cw > target*1.35 || ch > target*1.35 || cw < target*0.65 || ch < target*0.65 {
			t.Errorf("%dx%d 单格 %.0fx%.0f 偏离目标边长 %.0f 太远", tc[0], tc[1], cw, ch, target)
		}
	}
	bigC, bigR := gridFor(3840, 2160, c)
	smallC, smallR := gridFor(1366, 768, c)
	if bigC*bigR <= smallC*smallR {
		t.Errorf("大屏格子数没比小屏多: 3840=%dx%d 1366=%dx%d", bigC, bigR, smallC, smallR)
	}
}

func full(rows, cols int) [][]bool {
	g := make([][]bool, rows)
	for r := range g {
		g[r] = make([]bool, cols)
		for c := range g[r] {
			g[r][c] = true
		}
	}
	return g
}

func TestMergeChanged(t *testing.T) {
	m := func(rows, cols int, sets ...[2]int) [][]bool {
		g := make([][]bool, rows)
		for i := range g {
			g[i] = make([]bool, cols)
		}
		for _, p := range sets {
			g[p[1]][p[0]] = true
		}
		return g
	}
	cover := func(t *testing.T, cols, rows int, in [][]bool, boxes []box) {
		t.Helper()
		seen := make([][]int, rows)
		for i := range seen {
			seen[i] = make([]int, cols)
		}
		for _, b := range boxes {
			if b.c0 > b.c1 || b.r0 > b.r1 {
				t.Fatalf("框反了: %+v", b)
			}
			for r := b.r0; r <= b.r1; r++ {
				for c := b.c0; c <= b.c1; c++ {
					seen[r][c]++
					if seen[r][c] > 1 {
						t.Fatalf("格子 %d,%d 被两个框重叠覆盖", c, r)
					}
				}
			}
		}
		for r := 0; r < rows; r++ {
			for c := 0; c < cols; c++ {
				if in[r][c] != (seen[r][c] == 1) {
					t.Fatalf("格子 %d,%d 覆盖不对: 要=%v 实=%v", c, r, in[r][c], seen[r][c] == 1)
				}
			}
		}
	}
	cases := []struct {
		name       string
		rows, cols int
		in         [][]bool
		want       int
	}{
		{"单格", 3, 3, m(3, 3, [2]int{1, 1}), 1},
		{"同行两格并成一块", 3, 3, m(3, 3, [2]int{0, 1}, [2]int{1, 1}), 1},
		{"2x2 一整块", 3, 3, m(3, 3, [2]int{0, 0}, [2]int{1, 0}, [2]int{0, 1}, [2]int{1, 1}), 1},
		{"L 形两块", 3, 3, m(3, 3, [2]int{0, 0}, [2]int{0, 1}, [2]int{1, 1}), 2},
		{"对角分开", 2, 2, m(2, 2, [2]int{0, 0}, [2]int{1, 1}), 2},
		{"分散六点各一块", 4, 6, m(4, 6, [2]int{0, 0}, [2]int{5, 0}, [2]int{0, 3}, [2]int{5, 3},
			[2]int{2, 1}, [2]int{3, 2}), 6},
		{"整屏连通=一块", 4, 6, full(4, 6), 1},
	}
	for _, tc := range cases {
		got := mergeChanged(tc.in, tc.cols, tc.rows)
		if len(got) != tc.want {
			t.Errorf("%s: 合并出 %d 块（期望 %d）：%v", tc.name, len(got), tc.want, got)
		}
		cover(t, tc.cols, tc.rows, tc.in, got)
	}
}

// 去重规则：相对底图变了但和上次存的一样 → 不再存；又变了 → 再存。

// 底图左上角是暗的：右下角那格亮起时必须被发现（拿整帧当基准就是在跟左上角比，会漏）。

func paintCell(fr []byte, fw int, xb, yb []int, c, r int, v byte) {
	for y := yb[r]; y < yb[r+1]; y++ {
		for x := xb[c]; x < xb[c+1]; x++ {
			i := (y*fw + x) * 3
			fr[i], fr[i+1], fr[i+2] = v, v, v
		}
	}
}

// 文件名带相对秒；合并块带 +宽x高；裁出来的像素与位置对得上。
func TestSaveCropsNamingAndPixels(t *testing.T) {
	dir := t.TempDir()
	w, h, cols, rows := 8, 8, 2, 2
	raw := make([]byte, w*h*3)
	for i := range raw {
		raw[i] = byte(i % 251)
	}
	raw[0], raw[1], raw[2] = 10, 20, 30
	names := saveCrops(dir, raw, w, h, cols, rows, []box{{0, 0, 0, 0}, {1, 0, 1, 1}}, 1.5)
	want := []string{"t+001.5s-c0r0.png", "t+001.5s-c1r0+1x2.png"}
	if len(names) != 2 || names[0] != want[0] || names[1] != want[1] {
		t.Fatalf("文件名不对: %v（期望 %v）", names, want)
	}
	for i, n := range names {
		f, err := os.Open(filepath.Join(dir, n))
		if err != nil {
			t.Fatalf("打不开 %s: %v", n, err)
		}
		img, derr := png.Decode(f)
		f.Close()
		if derr != nil {
			t.Fatalf("%s 不是有效 PNG: %v", n, derr)
		}
		wantW, wantH := []int{4, 4}[0], 0
		if i == 0 {
			wantW, wantH = 4, 4
		} else {
			wantW, wantH = 4, 8
		}
		if b := img.Bounds(); b.Dx() != wantW || b.Dy() != wantH {
			t.Errorf("%s 尺寸 %dx%d，期望 %dx%d", n, b.Dx(), b.Dy(), wantW, wantH)
		}
		st, _ := os.Stat(filepath.Join(dir, n))
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s 权限 %v，期望 0600（屏幕内容可能敏感）", n, st.Mode().Perm())
		}
	}
	f, _ := os.Open(filepath.Join(dir, want[0]))
	img, _ := png.Decode(f)
	f.Close()
	if r, g, bb, _ := img.At(0, 0).RGBA(); r>>8 != 10 || g>>8 != 20 || bb>>8 != 30 {
		t.Errorf("裁片左上角像素不对: %d,%d,%d", r>>8, g>>8, bb>>8)
	}
}

func TestPruneRecKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	c := testCfg()
	c.Dir = dir
	c.KeepCalls = 15
	var made []string
	for i := 1; i <= 18; i++ {
		d := filepath.Join(dir, fmt.Sprintf("20261225T0000%02dZ", i))
		os.MkdirAll(d, 0o700)
		os.WriteFile(filepath.Join(d, "t+000.0s-base.png"), []byte("x"), 0o600)
		made = append(made, d)
	}
	note := pruneRec(c, 0)
	left := recDirs(c)
	if len(left) != 15 {
		t.Fatalf("还剩 %d 个（期望 15）：%s", len(left), note)
	}
	for _, gone := range made[:3] {
		if _, err := os.Stat(gone); err == nil {
			t.Errorf("最旧的没删掉: %s", filepath.Base(gone))
		}
	}
	for _, keep := range made[3:] {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("不该删的被删了: %s", filepath.Base(keep))
		}
	}
	if !strings.Contains(note, "删掉最旧的 3 个") {
		t.Errorf("说明不对: %s", note)
	}
	// 再跑一次不该再删
	note2 := pruneRec(c, 0)
	if len(recDirs(c)) != 15 || !strings.Contains(note2, "未到保留上限") {
		t.Errorf("第二次不该再删: %s", note2)
	}
}

func TestSafeName(t *testing.T) {
	if got := safeName("../../etc/passwd"); got != "etcpasswd" {
		t.Errorf("路径没洗: %q", got)
	}
	if got := safeName("打开 设置-面板 8"); got != "打开设置-面板8" {
		t.Errorf("中文/连字符被洗掉了: %q", got)
	}
	if got := safeName(strings.Repeat("a", 99)); len(got) != 40 {
		t.Errorf("没截断: %d", len(got))
	}
	if got := safeName(""); got != "" {
		t.Errorf("空的应得空: %q", got)
	}
}

// 口径（主人 2026-12-25）：动一个像素就算新的；存过的样子不再重复存。
func TestScanFrameAnyPixelCountsAndSeenContentSkipped(t *testing.T) {
	c := testCfg()
	if c.MinPX != 1 {
		t.Fatalf("默认就该是一个像素算变，MinPX=%d", c.MinPX)
	}
	fw, fh := 40, 20
	cols, rows := 4, 2
	xb, yb := bounds(fw, cols), bounds(fh, rows)
	base := make([]byte, fw*fh*3)
	baseCells := cells(base, fw, xb, yb, cols, rows)
	seen := newSeen(cols * rows)
	cur := append([]byte(nil), base...)

	// 只动一个像素（1×1 像素 = 单格的万分之几）也必须被发现并存下来
	nudge(cur, fw, xb[2], yb[1], 200)
	toSave, hit, changed, pending := scanFrame(cur, baseCells, seen, fw, xb, yb, cols, rows, c.MinPX)
	if changed != 1 || pending != 1 || len(hit) != 1 || hit[0] != [2]int{2, 1} {
		t.Fatalf("一个像素动了就该存: changed=%d pending=%d hit=%v", changed, pending, hit)
	}
	if !toSave[1][2] {
		t.Fatalf("toSave 没标到 2,1")
	}
	mark(seen, cur, fw, xb, yb, cols, rows, [][2]int{{2, 1}}, toSave)

	// 同样的样子再来一次：变了（相对底图）但不该再存
	_, _, changed2, pending2 := scanFrame(cur, baseCells, seen, fw, xb, yb, cols, rows, c.MinPX)
	if changed2 != 1 || pending2 != 0 {
		t.Errorf("相对底图仍算变，但不该重复存: changed=%d pending=%d", changed2, pending2)
	}

	// 光标闪这类来回打转：A、B 各存一次，之后一直闪就不再刷图
	nudge(cur, fw, xb[2], yb[1], 90) // → 样子 B（新的）
	if _, _, _, p := scanFrame(cur, baseCells, seen, fw, xb, yb, cols, rows, c.MinPX); p != 1 {
		t.Fatalf("又动了一点，该存: pending=%d", p)
	}
	mark(seen, cur, fw, xb, yb, cols, rows, [][2]int{{2, 1}}, nil)
	nudge(cur, fw, xb[2], yb[1], 200) // → 回到样子 A（存过）
	if _, _, _, p := scanFrame(cur, baseCells, seen, fw, xb, yb, cols, rows, c.MinPX); p != 0 {
		t.Errorf("回到存过的样子就不该再存: pending=%d", p)
	}

	// min_px 是可以调的：调到 10 之后，这一个像素的动就不算变了
	if _, _, ch, _ := scanFrame(cur, baseCells, newSeen(cols*rows), fw, xb, yb, cols, rows, 10); ch != 0 {
		t.Errorf("min_px=10 时一个像素的动不该算变: changed=%d", ch)
	}
}

// 每一格必须对**自己那格**的底图（拿整帧或左上角那格比，暗处出的变化会被漏掉）。
func TestScanFrameComparesEachCellAgainstItsOwnBaseCell(t *testing.T) {
	c := testCfg()
	fw, fh := 60, 30
	cols, rows := 6, 3
	xb, yb := bounds(fw, cols), bounds(fh, rows)
	base := make([]byte, fw*fh*3)
	baseCells := cells(base, fw, xb, yb, cols, rows)
	seen := newSeen(cols * rows)
	cur := append([]byte(nil), base...)
	paintCell(cur, fw, xb, yb, cols-1, rows-1, 255) // 最右下那格涂白（左上角仍是黑）
	if _, _, ch, p := scanFrame(cur, baseCells, seen, fw, xb, yb, cols, rows, c.MinPX); ch != 1 || p != 1 {
		t.Fatalf("右下角亮起来没被发现: changed=%d pending=%d", ch, p)
	}
	// 让左上角也变成白的：右下角再涂白时，对自己那格（黑）仍然算变了
	paintCell(cur, fw, xb, yb, 0, 0, 255)
	paintCell(cur, fw, xb, yb, cols-1, rows-1, 0)
	baseCells = cells(cur, fw, xb, yb, cols, rows)
	paintCell(cur, fw, xb, yb, cols-1, rows-1, 255) // 与左上角同色
	if _, _, ch2, _ := scanFrame(cur, baseCells, seen, fw, xb, yb, cols, rows, c.MinPX); ch2 != 1 {
		t.Errorf("右下角涂成与左上角同色时应仍算变化（每格对自己那格），changed=%d", ch2)
	}
}

// 像素判定不带容差：差 1 个色阶也算动；两格一样则 0。
func TestCountDiffIsExact(t *testing.T) {
	a := make([]byte, 300) // 100 像素
	b := append([]byte(nil), a...)
	if n := countDiff(a, b); n != 0 {
		t.Errorf("一样的两格差异应为 0，实为 %d", n)
	}
	b[0] = a[0] + 1
	if n := countDiff(a, b); n != 1 {
		t.Errorf("差一个色阶就该算 1 个像素，实为 %d", n)
	}
	b[0] = 0
	for i := range b {
		b[i] = 255
	}
	if n := countDiff(a, b); n != 100 {
		t.Errorf("全变应为 100，实为 %d", n)
	}
	if n := countDiff(a[:2], b); n != 0 { // 不足一个像素不越界
		t.Errorf("不足一个像素应为 0，实为 %d", n)
	}
}

func cells(fr []byte, fw int, xb, yb []int, cols, rows int) [][]byte {
	out := make([][]byte, cols*rows)
	for r := 0; r < rows; r++ {
		for c := 0; c < cols; c++ {
			out[r*cols+c] = cellBytes(fr, fw, xb, yb, c, r)
		}
	}
	return out
}

func newSeen(n int) []map[uint64]bool {
	out := make([]map[uint64]bool, n)
	for i := range out {
		out[i] = map[uint64]bool{}
	}
	return out
}

func mark(seen []map[uint64]bool, cur []byte, fw int, xb, yb []int, cols, rows int, hits [][2]int, toSave [][]bool) {
	for _, hc := range hits {
		if toSave != nil && !toSave[hc[1]][hc[0]] {
			continue
		}
		seen[hc[1]*cols+hc[0]][contentHash(cellBytes(cur, fw, xb, yb, hc[0], hc[1]))] = true
	}
}

// nudge：改一个像素（模拟光标、复选框这种级别的变化）
func nudge(fr []byte, fw, x, y int, v byte) {
	i := (y*fw + x) * 3
	fr[i], fr[i+1], fr[i+2] = v, v, v
}

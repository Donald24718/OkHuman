package context

// 这三条（state_capped_read_test）钉的是"超上限怎么说话"；这里钉的是另一件事：
// 判定超上限时**到底读了多少字节**。它不出现在任何返回值里，所以只能借一个没有
// 长度的输入去观察：FIFO。写入端能看见读的一端什么时候走的——整份读会把 N 字节
// 全收走，有界读到 4*maxChars+1 就收手，剩下的字节没人要，写入端撞上 EPIPE。
// 生产代码一行没改（os.Open + io.LimitReader 对 FIFO 本来就是对的：它不靠 st_size，
// 而 FIFO / proc 这类文件的 st_size 是 0，靠 stat 判大小会把它当成空文件）。

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestStateReadStopsAtByteCap(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(p, 0o644); err != nil {
		t.Skipf("这台机器建不了 FIFO：%v", err)
	}
	const maxChars = 100
	const limit = 4*maxChars + 1 // readStateCapped 的字节闸
	// 远大于"字节闸 + 管道缓冲"（Linux 默认 64KiB）：有界读一定收不完。
	const total = limit + 512<<10
	written := make(chan int, 1)
	go func() {
		f, err := os.OpenFile(p, os.O_WRONLY, 0o644)
		if err != nil {
			written <- -1
			return
		}
		defer f.Close()
		chunk := []byte(strings.Repeat("y", 4096))
		n := 0
		for n < total {
			w, err := f.Write(chunk)
			n += w
			if err != nil {
				break // 读的一端已经关掉了：它没有把字节收完
			}
		}
		written <- n
	}()

	m := stateMgr(t, nil, 10, maxChars)
	_, err := m.StateAdd(p)
	if err == nil || !strings.Contains(err.Error(), "字符数超出限制") {
		t.Fatalf("FIFO 上的字节超过上限，必须按超上限处理，实得 %v", err)
	}
	var got int
	select {
	case got = <-written:
	case <-time.After(30 * time.Second):
		t.Fatal("写入端一直没结束：读取端既没收完也没关掉")
	}
	if got >= total {
		t.Errorf("读取端把 %d 字节全收走了 = 没有收手；字节闸应在 %d 附近（+管道缓冲）", total, limit)
	}
	if got < limit {
		t.Errorf("读取端收手得太早：只取了 %d 字节，闸在 %d（判断「是不是超上限」至少要读到闸）", got, limit)
	}
}

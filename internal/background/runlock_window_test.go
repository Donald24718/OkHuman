package background

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// 2026-12-30 审计：取锁与置位必须同一次原子完成——持锁期间 Running() 恒 true，
// 释放后恒 false。
func TestRunLockRunningTrueWhileHeld(t *testing.T) {
	l := NewRunLock()
	entered := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- l.Run(func() error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	for i := 0; i < 20000; i++ {
		if !l.Running() {
			t.Fatal("持锁期间 Running() 读到 false（观察窗未消除）")
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Run 返回值异常：%v", err)
	}
	if l.Running() {
		t.Fatal("释放后 Running() 仍为 true")
	}
}

// 多个 run 排队必须严格串行：最大并发恒 1。
func TestRunLockSerializes(t *testing.T) {
	l := NewRunLock()
	var cur, max int32
	body := func() error {
		c := atomic.AddInt32(&cur, 1)
		if c > atomic.LoadInt32(&max) {
			atomic.StoreInt32(&max, c)
		}
		time.Sleep(2 * time.Millisecond)
		atomic.AddInt32(&cur, -1)
		return nil
	}
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = l.Run(body)
		}()
	}
	wg.Wait()
	if m := atomic.LoadInt32(&max); m != 1 {
		t.Fatalf("最大并发 %d，应为 1", m)
	}
	if atomic.LoadInt32(&cur) != 0 {
		t.Fatal("全部结束后计数未归零")
	}
}

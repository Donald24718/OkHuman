package main

import "testing"

// `/剥离` 是 2026-12-25 补的短别名：原版只有 `/c /clear /清附件 /剥离附件` 四个（小和把两台在跑
// 二进制的 agentCommandOf 反汇编解码，19 个 case 值全部解出，没有独立 `/剥离`；此前"二进制里有
// 独立 /剥离"是 rodata grep 的假命中——Go 把 switch 的 case 串内联成立即数，grep 不可靠）。
// 补它是无害超集，这条钉住防丢；那条更早的提交消息里的说法以此为准。
func TestStripAliasStillRecognized(t *testing.T) {
	for _, in := range []string{"/剥离", " /剥离 ", "/剥离附件", "/清附件", "/clear", "/c"} {
		got, ok := agentCommandOf(in)
		if !ok || got != "clear" {
			t.Errorf("%q 应当识别为 clear，得 (%q,%v)", in, got, ok)
		}
	}
}

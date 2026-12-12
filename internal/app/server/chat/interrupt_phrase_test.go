package chat

import (
	"testing"

	data_client "xiaozhi-esp32-server-golang/internal/data/client"
)

// 播报过程中只有暂停词能打断：回声随机识别出的文本必须被挡住，
// 带语气词/回声前缀的真实指令必须放行。
func TestIsInterruptPhrase(t *testing.T) {
	session := &ChatSession{clientState: &data_client.ClientState{}}
	cases := []struct {
		text string
		want bool
	}{
		{"停", true},
		{"停一下。", true},
		{"哎，等一下", true},
		{"换一个故事吧", true},
		{"别说了", true},
		// 实测：用户插话被 ASR 和播报回声连成一句，暂停词在结尾。
		{"好的，小红帽。稍等一下", true},
		// 暂停词夹在中间、后面还带着真实请求，也要能打断。
		{"从前山上有个庙，庙里有个老和尚，给小和尚讲故事。哎，等一下，我想听三只小猪的故事", true},
		{"小红帽的故事。稍等一下，稍等一下。", true},
		{"掏钱这不行", false},
		{"您可能把玻璃的", false},
		{"开始了，这个不是小红帽", false},
		{"我想听那个龟兔赛跑", false},
		{"我想听听关于停车的故事", false},
		{"", false},
	}
	for _, c := range cases {
		if got := session.isInterruptPhrase(c.text); got != c.want {
			t.Fatalf("isInterruptPhrase(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

// 停止类指令在打断后要吞掉它的尾音；"换一个"必须继续当作用户请求。
func TestIsStopOnlyInterrupt(t *testing.T) {
	session := &ChatSession{clientState: &data_client.ClientState{}}
	cases := []struct {
		text string
		want bool
	}{
		{"哎等一下，等一下，停，稍等一", true},
		{"稍等一下", true},
		// 暂停词后面带真实请求：不能在打断后被吞掉。
		{"等一下，你还是说回小红帽吧", false},
		{"换一个故事吧", false},
		{"讲别的", false},
		{"我想听那个龟兔赛跑", false},
	}
	for _, c := range cases {
		if got := session.isStopOnlyInterrupt(c.text); got != c.want {
			t.Fatalf("isStopOnlyInterrupt(%q) = %v, want %v", c.text, got, c.want)
		}
	}
}

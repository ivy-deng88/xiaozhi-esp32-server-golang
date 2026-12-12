package chat

import (
	"strings"
	"testing"
)

func TestTextLooksLikeTtsEchoFuzzy(t *testing.T) {
	tts := "有一个小女孩，大家都叫她小红帽，因为她总是戴着红色的帽子。"
	if !textLooksLikeTtsEcho("黑色的吗？", tts) {
		t.Fatal("expected misheard red/black echo to match the TTS text")
	}
	if textLooksLikeTtsEcho("帮我想想看下午喝什么好呢？", tts) {
		t.Fatal("long unrelated user command must not be treated as echo")
	}
}

// 回声把相邻两句播报连起来、又听错几个字时，逐句比较会漏掉；
// 拼起来比较必须命中，而长度相同的真实请求不能被误伤。
func TestTextLooksLikeTtsEchoAcrossSentences(t *testing.T) {
	joined := joinRecentTtsTexts([]string{
		"好的。",
		"开始了，",
		"这个故事讲的是小红帽和森林里的朋友们。",
	}, 3)
	if !textLooksLikeTtsEcho("开始了，这个不是小红帽", joined) {
		t.Fatalf("expected cross-sentence echo to match, joined=%q", joined)
	}
	if textLooksLikeTtsEcho("再给我讲一个别的故事吧", joined) {
		t.Fatal("unrelated user request must not be treated as echo")
	}
	if textLooksLikeTtsEcho("今天天气怎么样", joined) {
		t.Fatal("unrelated daily command must not be treated as echo")
	}
}

// 实测：全双工下 ASR 会把两句播报和用户插话连成一条，开头的播报内容必须剥掉，
// 否则用户的话永远排在回声后面。
func TestStripKnownTtsPrefix(t *testing.T) {
	recent := []string{
		"给你讲个小红帽的故事",
		"有个叫小红帽的小女孩，她给奶奶送食物时，遇到了大灰狼。",
		"大灰狼骗她后抢先吃了奶奶，又假装成奶奶等小红帽。",
	}
	text := "有个叫小红帽的小女孩给奶奶送食物时，遇到了大灰狼，大灰狼骗她后抢先吃了奶奶。等一下，我想听三只小猪的。"
	got := stripKnownTtsPrefix(text, recent)
	if got == "" || strings.Contains(got, "小红帽") {
		t.Fatalf("echo prefix not stripped: %q", got)
	}
	if !strings.Contains(got, "三只小猪") {
		t.Fatalf("user words lost: %q", got)
	}

	if got := stripKnownTtsPrefix("有个叫小红帽的小女孩，她给奶奶送食物时，遇到了大灰狼。", recent); got != "" {
		t.Fatalf("pure echo should strip to empty, got %q", got)
	}
	if got := stripKnownTtsPrefix("等一下，我想听三只小猪的。", recent); !strings.Contains(got, "三只小猪") {
		t.Fatalf("plain user text must be untouched, got %q", got)
	}
}

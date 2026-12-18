package chat

import (
	"strings"
	"testing"
)

func TestClassifyRealtimeEmotion(t *testing.T) {
	cases := []struct {
		text     string
		emotion  string
		minInten int
	}{
		{"哈哈太好玩了", "laughing", 70},
		{"哥儿们觉得这主意简直太棒了！", "happy", 70},
		{"真的吗？居然发生了这种事", "surprised", 65},
		{"我很难过，听起来有点伤心", "sad", 60},
		{"让你这么一说我都害羞了", "embarrassed", 60},
		{"让我想想，这周末可以去夜市", "thinking", 50},
		{"这是什么意思，我不懂", "confused", 50},
		{"今天天气不错，我们去公园散步吧。", "neutral", 40},
		{"[[emo:cheerful:medium]]\n火锅行啊，辣得过瘾！", "happy", 65},
		{"[[emo:ecstatic:high]]\n整起！", "laughing", 85},
		{"", "neutral", 40},
	}
	for _, tc := range cases {
		emotion, intensity := classifyRealtimeEmotion(tc.text)
		if emotion != tc.emotion {
			t.Errorf("classify(%q) emotion = %q, want %q", tc.text, emotion, tc.emotion)
		}
		if intensity < tc.minInten {
			t.Errorf("classify(%q) intensity = %d, want >= %d", tc.text, intensity, tc.minInten)
		}
	}
}

func TestFirstSentenceText(t *testing.T) {
	if got := firstSentenceText("第一句。第二句。"); got != "第一句。" {
		t.Fatalf("firstSentenceText = %q, want %q", got, "第一句。")
	}
	if got := firstSentenceText("没有标点的半句"); got != "没有标点的半句" {
		t.Fatalf("firstSentenceText(no punct) = %q", got)
	}
	if !hasSentenceBoundary("有标点！") {
		t.Fatal("hasSentenceBoundary should be true")
	}
	if hasSentenceBoundary("还没标点") {
		t.Fatal("hasSentenceBoundary should be false")
	}
}

func TestStripEmoMarkers(t *testing.T) {
	if got := stripEmoMarkers("[[emo:cheerful:medium]]\n火锅行啊"); got != "火锅行啊" {
		t.Fatalf("stripEmoMarkers = %q, want %q", got, "火锅行啊")
	}
	if got := stripEmoMarkers("没有标记的普通文本"); got != "没有标记的普通文本" {
		t.Fatalf("stripEmoMarkers(plain) = %q", got)
	}
}

func TestSanitizeRealtimeInstructions(t *testing.T) {
	in := "你是小智。\n表情标记指令：输出 [[emo:happy:80]] 格式标记。\n正常说话即可。"
	out := sanitizeRealtimeInstructions(in)
	if strings.Contains(out, "[[emo") || strings.Contains(out, "表情标记指令") {
		t.Fatalf("sanitized instructions still contain marker spec: %q", out)
	}
	if !strings.Contains(out, "你是小智。") || !strings.Contains(out, "正常说话即可。") {
		t.Fatalf("sanitized instructions lost normal lines: %q", out)
	}
	if !strings.Contains(out, "不要输出任何标记") {
		t.Fatalf("sanitized instructions missing ban sentence: %q", out)
	}
}

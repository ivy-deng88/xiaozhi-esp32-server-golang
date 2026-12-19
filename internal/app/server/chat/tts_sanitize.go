package chat

import (
	"regexp"
	"strings"
)

var (
	toolCallBlockPattern = regexp.MustCompile(`(?s)<tool_call>.*?</tool_call>`)
	toolCallTagPattern   = regexp.MustCompile(`(?s)</?tool_call[^>]*>`)
)

// stripEmojis 去掉文本里的 emoji（模型回复常带 😊 这类字符）：TTS 念不出来、
// 设备字幕字体也大多没有对应字形，留着只会显示成方块或被合成器怪读。
// 覆盖常用表情/符号区间与变体选择符、ZWJ（组合 emoji 的连接符）。
func stripEmojis(text string) string {
	hasEmoji := false
	for _, r := range text {
		if isEmojiRune(r) {
			hasEmoji = true
			break
		}
	}
	if !hasEmoji {
		return text
	}
	var b strings.Builder
	b.Grow(len(text))
	for _, r := range text {
		if !isEmojiRune(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func isEmojiRune(r rune) bool {
	switch {
	case r >= 0x1F000 && r <= 0x1FAFF: // 补充图形与表情符号等
		return true
	case r >= 0x2600 && r <= 0x27BF: // 杂项符号与装饰符
		return true
	case r == 0xFE0F || r == 0x200D: // 变体选择符 / ZWJ
		return true
	}
	return false
}

// sanitizeTTSResponseText removes tool-call markup that some LLMs leak into
// the assistant text stream. The actual tool call is delivered separately via
// LLMResponseStruct.ToolCalls; the XML wrapper and a dangling JSON tail must
// never reach TTS or the saved assistant message. Emoji are also stripped:
// they cannot be spoken and usually render as tofu on device subtitles.
func sanitizeTTSResponseText(text string) string {
	if text == "" {
		return text
	}
	text = stripEmojis(text)

	hadToolCallTag := strings.Contains(text, "</tool_call>") || strings.Contains(text, "<tool_call>")
	text = toolCallBlockPattern.ReplaceAllString(text, "")
	text = toolCallTagPattern.ReplaceAllString(text, "")
	if !hadToolCallTag {
		return text
	}

	text = strings.TrimSpace(text)
	if !strings.HasSuffix(text, "}") {
		return text
	}
	if idx := strings.LastIndex(text, "{"); idx >= 0 {
		return strings.TrimSpace(text[:idx])
	}
	return strings.TrimSpace(strings.TrimSuffix(text, "}"))
}

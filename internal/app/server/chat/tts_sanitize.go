package chat

import (
	"regexp"
	"strings"
)

var (
	toolCallBlockPattern = regexp.MustCompile(`(?s)<tool_call>.*?</tool_call>`)
	toolCallTagPattern   = regexp.MustCompile(`(?s)</?tool_call[^>]*>`)
)

// sanitizeTTSResponseText removes tool-call markup that some LLMs leak into
// the assistant text stream. The actual tool call is delivered separately via
// LLMResponseStruct.ToolCalls; the XML wrapper and a dangling JSON tail must
// never reach TTS or the saved assistant message.
func sanitizeTTSResponseText(text string) string {
	if text == "" {
		return text
	}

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

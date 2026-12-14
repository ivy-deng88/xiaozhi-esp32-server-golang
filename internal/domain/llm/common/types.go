package common

import (
	"github.com/cloudwego/eino/schema"
)

// 请求与响应结构体
// Message 表示对话消息

// 响应类型常量
const (
	ResponseTypeContent   = "content"
	ResponseTypeToolCalls = "tool_calls"
)

type LLMResponseStruct struct {
	Text      string            `json:"text,omitempty"`
	IsStart   bool              `json:"is_start"`
	IsEnd     bool              `json:"is_end"`
	ToolCalls []schema.ToolCall `json:"tool_calls,omitempty"`
	// Emotion/EmotionIntensity 由 emotion_marker 插件从回复首部的
	// [[emo:<name>:<intensity>]] 标记解析而来，只挂在每轮回复的第一段文本上。
	Emotion          string `json:"emotion,omitempty"`
	EmotionIntensity int    `json:"emotion_intensity,omitempty"`
}

package streamtransform

import (
	"context"

	"github.com/cloudwego/eino/schema"
)

type Context struct {
	Ctx       context.Context
	SessionID string
	DeviceID  string
	RequestID string
}

type ItemKind string

const (
	ItemKindTextDelta   ItemKind = "text_delta"
	ItemKindTextSegment ItemKind = "text_segment"
	ItemKindToolCalls   ItemKind = "tool_calls"
)

// Meta keys shared between output transformers and their consumers.
// Emotion markers are parsed by the emotion_marker plugin (priority <
// output_segmenter) and carried on the first text item of a reply.
const (
	MetaEmotion          = "emotion"
	MetaEmotionIntensity = "emotion_intensity"
)

type Item struct {
	Kind      ItemKind
	Text      string
	ToolCalls []schema.ToolCall
	IsEnd     bool
	Meta      map[string]any
}

type Result struct {
	Items []Item
	Stop  bool
}

type Factory interface {
	Name() string
	Priority() int
	New(Context) (Transformer, error)
}

type Transformer interface {
	Transform(Item) (Result, error)
	Close() error
}

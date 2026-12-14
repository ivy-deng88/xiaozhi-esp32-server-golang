package plugins

import (
	"testing"

	"xiaozhi-esp32-server-golang/internal/domain/chat/streamtransform"
)

func newEmotionMarkerTransformer(t *testing.T) streamtransform.Transformer {
	t.Helper()
	tr, err := emotionMarkerFactory{}.New(streamtransform.Context{})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	return tr
}

func pushDelta(t *testing.T, tr streamtransform.Transformer, text string, isEnd bool) streamtransform.Result {
	t.Helper()
	out, err := tr.Transform(streamtransform.Item{
		Kind:  streamtransform.ItemKindTextDelta,
		Text:  text,
		IsEnd: isEnd,
	})
	if err != nil {
		t.Fatalf("Transform(%q) error = %v", text, err)
	}
	return out
}

func TestEmotionMarkerStripsAndAnnotates(t *testing.T) {
	tr := newEmotionMarkerTransformer(t)

	// 标记被拆在两个 delta 里，期间不应输出任何文本。
	out := pushDelta(t, tr, "[[emo:happy:", false)
	if len(out.Items) != 0 {
		t.Fatalf("partial marker emitted %d items, want 0", len(out.Items))
	}
	out = pushDelta(t, tr, "80]]你好呀，今天很开心。", false)
	if len(out.Items) != 1 {
		t.Fatalf("len(out.Items) = %d, want 1", len(out.Items))
	}
	if got := out.Items[0].Text; got != "你好呀，今天很开心。" {
		t.Fatalf("text = %q, want marker stripped", got)
	}
	if got, _ := out.Items[0].Meta[streamtransform.MetaEmotion].(string); got != "happy" {
		t.Fatalf("emotion = %q, want happy", got)
	}
	if got, _ := out.Items[0].Meta[streamtransform.MetaEmotionIntensity].(int); got != 80 {
		t.Fatalf("intensity = %d, want 80", got)
	}

	// 后续 delta 直通，不再带情绪（每轮只发一次由 llm.go 兜底，这里保证源头干净）。
	out = pushDelta(t, tr, "第二句。", false)
	if len(out.Items) != 1 {
		t.Fatalf("len(out.Items) = %d, want 1", len(out.Items))
	}
	if _, ok := out.Items[0].Meta[streamtransform.MetaEmotion]; ok {
		t.Fatalf("later delta unexpectedly carries emotion meta")
	}
}

// TestEmotionMarkerTokenSizedDeltas 是实机日志的回归：流式分词常把标记切成
// "[[" / "emo" / ":neutral" / ":40" 这种小块，插件必须攒到 "]]" 才能判定，
// 任何提前放行都会让标记被分段器的冒号切片漏给 TTS。
func TestEmotionMarkerTokenSizedDeltas(t *testing.T) {
	tr := newEmotionMarkerTransformer(t)

	chunks := []string{"[[", "emo", ":neutral", ":40", "]]好的，第一个故事是《三只小猪和大灰狼》。"}
	var texts []string
	var firstMeta map[string]any
	for _, chunk := range chunks {
		out := pushDelta(t, tr, chunk, false)
		for _, item := range out.Items {
			if item.Text != "" {
				texts = append(texts, item.Text)
				if firstMeta == nil {
					firstMeta = item.Meta
				}
			}
		}
	}
	if len(texts) == 0 {
		t.Fatalf("no text emitted")
	}
	joined := ""
	for _, s := range texts {
		joined += s
	}
	if joined != "好的，第一个故事是《三只小猪和大灰狼》。" {
		t.Fatalf("joined text = %q, want marker stripped", joined)
	}
	if got, _ := firstMeta[streamtransform.MetaEmotion].(string); got != "neutral" {
		t.Fatalf("emotion = %q, want neutral", got)
	}
	if got, _ := firstMeta[streamtransform.MetaEmotionIntensity].(int); got != 40 {
		t.Fatalf("intensity = %d, want 40", got)
	}
}

func TestEmotionMarkerNoMarkerPassthrough(t *testing.T) {
	tr := newEmotionMarkerTransformer(t)

	out := pushDelta(t, tr, "你好", false)
	if len(out.Items) != 1 || out.Items[0].Text != "你好" {
		t.Fatalf("passthrough = %+v, want [你好]", out.Items)
	}
	if _, ok := out.Items[0].Meta[streamtransform.MetaEmotion]; ok {
		t.Fatalf("unexpected emotion meta without marker")
	}
}

func TestEmotionMarkerLeadingBracketHeld(t *testing.T) {
	tr := newEmotionMarkerTransformer(t)

	// "[" 单字开头要攒住判定（可能是被拆开的 [[emo:）。
	out := pushDelta(t, tr, "[", false)
	if len(out.Items) != 0 {
		t.Fatalf("len(out.Items) = %d, want 0 (held)", len(out.Items))
	}
	out = pushDelta(t, tr, "注]这是一条注释。", false)
	if len(out.Items) != 1 || out.Items[0].Text != "[注]这是一条注释。" {
		t.Fatalf("flush = %+v, want original text", out.Items)
	}
}

func TestEmotionMarkerIncompleteAtEndFlushes(t *testing.T) {
	tr := newEmotionMarkerTransformer(t)

	out := pushDelta(t, tr, "[[emo:hap", false)
	if len(out.Items) != 0 {
		t.Fatalf("len(out.Items) = %d, want 0 (held)", len(out.Items))
	}
	out = pushDelta(t, tr, "", true)
	if len(out.Items) != 1 || out.Items[0].Text != "[[emo:hap" {
		t.Fatalf("end flush = %+v, want original held text", out.Items)
	}
	if !out.Items[0].IsEnd {
		t.Fatalf("end flush IsEnd = false, want true")
	}
}

func TestEmotionMarkerUnknownNameStrippedWithoutEmotion(t *testing.T) {
	tr := newEmotionMarkerTransformer(t)

	out := pushDelta(t, tr, "[[emo:unknown:50]]正文", false)
	if len(out.Items) != 1 {
		t.Fatalf("len(out.Items) = %d, want 1", len(out.Items))
	}
	if got := out.Items[0].Text; got != "正文" {
		t.Fatalf("text = %q, want marker stripped", got)
	}
	if _, ok := out.Items[0].Meta[streamtransform.MetaEmotion]; ok {
		t.Fatalf("unexpected emotion meta for unknown name")
	}
}

// TestEmotionMarkerSurvivesSegmenter 是集成回归：标记在无句号的 delta 里
// 被吃掉、要到下一个 delta 才触发分段时，情绪 Meta 不能随触发 delta 一起丢。
func TestEmotionMarkerSurvivesSegmenter(t *testing.T) {
	registry := streamtransform.NewRegistry()
	RegisterEmotionMarker(registry)
	RegisterOutputSegmenter(registry)
	pipeline, err := registry.Open(streamtransform.Context{})
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}

	var segments []streamtransform.Item
	push := func(text string, isEnd bool) {
		t.Helper()
		items, _, err := pipeline.Push(streamtransform.Item{
			Kind:  streamtransform.ItemKindTextDelta,
			Text:  text,
			IsEnd: isEnd,
		})
		if err != nil {
			t.Fatalf("Push(%q) error = %v", text, err)
		}
		segments = append(segments, items...)
	}

	push("[[emo:happy:80]]你好", false)
	if len(segments) != 0 {
		t.Fatalf("segments after marker delta = %d, want 0", len(segments))
	}
	push("呀，今天很开心。", false)
	push("第二句也很好。", false)
	push("", true)

	if len(segments) == 0 {
		t.Fatalf("no segments emitted")
	}
	first := segments[0]
	if got := first.Text; got != "你好呀，" {
		t.Fatalf("first segment text = %q, want marker stripped sentence", got)
	}
	if got, _ := first.Meta[streamtransform.MetaEmotion].(string); got != "happy" {
		t.Fatalf("first segment emotion = %q, want happy (meta lost in segmenter?)", got)
	}
	if got, _ := first.Meta[streamtransform.MetaEmotionIntensity].(int); got != 80 {
		t.Fatalf("first segment intensity = %d, want 80", got)
	}
	for _, seg := range segments[1:] {
		if _, ok := seg.Meta[streamtransform.MetaEmotion]; ok {
			t.Fatalf("later segment %q unexpectedly carries emotion", seg.Text)
		}
	}
}

func TestParseEmotionMarker(t *testing.T) {
	cases := []struct {
		body      string
		wantName  string
		wantInten int
		wantOK    bool
	}{
		{"happy", "happy", 0, true},
		{"happy:80", "happy", 80, true},
		{"ANGRY:120", "angry", 100, true},
		{"sad:-5", "sad", 0, true},
		{"喜:60", "happy", 60, true},
		{"confused:abc", "confused", 0, true},
		{"unknownmood:50", "", 0, false},
		{"", "", 0, false},
	}
	for _, tc := range cases {
		name, inten, ok := parseEmotionMarker(tc.body)
		if name != tc.wantName || inten != tc.wantInten || ok != tc.wantOK {
			t.Errorf("parseEmotionMarker(%q) = (%q,%d,%v), want (%q,%d,%v)",
				tc.body, name, inten, ok, tc.wantName, tc.wantInten, tc.wantOK)
		}
	}
}

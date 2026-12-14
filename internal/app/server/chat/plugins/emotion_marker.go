package plugins

import (
	"strconv"
	"strings"

	"xiaozhi-esp32-server-golang/internal/domain/chat/streamtransform"
)

// emotionMarkerPrefix 是回复最开头允许的情绪标记：[[emo:<emotion>[:<intensity>]]]
// 例如 [[emo:happy:80]]。标记由 llm.go 追加到系统提示词中要求模型输出，
// 本插件负责在流式输出阶段把它剥离、解析成 Meta（streamtransform.MetaEmotion
// / MetaEmotionIntensity），挂到第一段文本上，供 llm.go 发 {"type":"llm",...}
// 消息给固件。标记不会进入 TTS 文本，也不会进入聊天历史。
const (
	emotionMarkerOpen   = "[[emo:"
	emotionMarkerClose  = "]]"
	emotionMarkerMaxLen = 48 // 开头多少字内找不到 ]] 就放弃判定，原样透传
	emotionIntensityMax = 100
)

// emotionAliases 把模型可能输出的名字归一到固件能识别的规范名（与固件
// EyeCompositor::ResolveExpression 对齐的子集，尽量只发英文规范名）。
var emotionAliases = map[string]string{
	"happy": "happy", "glad": "happy", "delighted": "happy", "excited": "happy",
	"喜": "happy", "开心": "happy", "兴奋": "happy",
	"laughing": "laughing", "joy": "laughing", "funny": "laughing", "silly": "laughing",
	"乐": "laughing", "好笑": "laughing",
	"angry": "angry", "mad": "angry", "怒": "angry", "生气": "angry",
	"sad": "sad", "crying": "sad", "upset": "sad", "哀": "sad", "难过": "sad",
	"thinking": "thinking", "思考": "thinking",
	"surprised": "surprised", "shocked": "surprised", "惊": "surprised", "惊讶": "surprised",
	"sleepy": "relaxed", "relaxed": "relaxed", "cool": "relaxed", "困": "relaxed", "放松": "relaxed",
	"loving": "loving", "kissy": "loving", "love": "loving", "爱": "loving", "喜欢": "loving",
	"confused": "confused", "dizzy": "confused", "困惑": "confused", "晕": "confused",
	"embarrassed": "embarrassed", "shy": "embarrassed", "害羞": "embarrassed", "尴尬": "embarrassed",
	"playful": "playful", "winking": "playful", "wink": "playful", "teasing": "playful",
	"confident": "playful", "调皮": "playful",
	"neutral": "neutral", "default": "neutral", "中性": "neutral",
}

type emotionMarkerFactory struct{}

func (f emotionMarkerFactory) Name() string { return "emotion_marker" }

// Priority 必须小于 output_segmenter(200)：标记要在分段前剥离，
// 否则标记会混进第一句被 TTS 朗读。
func (f emotionMarkerFactory) Priority() int { return 100 }

func (f emotionMarkerFactory) New(ctx streamtransform.Context) (streamtransform.Transformer, error) {
	return &emotionMarkerTransformer{}, nil
}

type emotionMarkerTransformer struct {
	held    strings.Builder
	decided bool // 已判定过（有标记/无标记），之后全部直通
}

func (t *emotionMarkerTransformer) Close() error {
	t.held.Reset()
	return nil
}

func (t *emotionMarkerTransformer) Transform(item streamtransform.Item) (streamtransform.Result, error) {
	if item.Kind != streamtransform.ItemKindTextDelta {
		// 工具调用/结束前若还攥着没判定的文本，先原样冲出，保证顺序。
		var out []streamtransform.Item
		if !t.decided && t.held.Len() > 0 {
			out = append(out, streamtransform.Item{
				Kind: streamtransform.ItemKindTextDelta,
				Text: t.held.String(),
				Meta: item.Meta,
			})
			t.held.Reset()
			t.decided = true
		}
		return streamtransform.Result{Items: append(out, item)}, nil
	}

	if t.decided {
		return streamtransform.Result{Items: []streamtransform.Item{item}}, nil
	}

	t.held.WriteString(item.Text)
	s := t.held.String()
	trimmed := strings.TrimLeft(s, " \t\r\n")

	if !strings.HasPrefix(trimmed, emotionMarkerOpen) {
		// 可能标记被拆在多个 delta 里（如 "[[" / "emo" / ":happy"）：当前内容
		// 只要还是标记前缀的真前缀（""、"["、"[[", "[[emo" …）就继续攒，
		// 绝不能因为超过一个字符就提前放行。
		if !item.IsEnd && strings.HasPrefix(emotionMarkerOpen, trimmed) {
			return streamtransform.Result{}, nil
		}
		t.decided = true
		t.held.Reset()
		out := item
		out.Text = s
		return streamtransform.Result{Items: []streamtransform.Item{out}}, nil
	}

	body := trimmed[len(emotionMarkerOpen):]
	idx := strings.Index(body, emotionMarkerClose)
	if idx < 0 {
		if item.IsEnd || len(trimmed) > emotionMarkerMaxLen {
			// 残缺标记：原样透传（fail-open，宁可让标记漏出去一次，
			// 也不吞掉正文）。
			t.decided = true
			t.held.Reset()
			out := item
			out.Text = s
			return streamtransform.Result{Items: []streamtransform.Item{out}}, nil
		}
		return streamtransform.Result{}, nil
	}

	// 标记完整：剥离标记，把解析结果挂到 Meta 上；解析失败只剥离不发情绪。
	name, intensity, ok := parseEmotionMarker(body[:idx])
	rest := body[idx+len(emotionMarkerClose):]
	t.decided = true
	t.held.Reset()
	out := item
	out.Text = rest
	if ok {
		meta := make(map[string]any, len(item.Meta)+2)
		for k, v := range item.Meta {
			meta[k] = v
		}
		meta[streamtransform.MetaEmotion] = name
		if intensity > 0 {
			meta[streamtransform.MetaEmotionIntensity] = intensity
		}
		out.Meta = meta
	}
	return streamtransform.Result{Items: []streamtransform.Item{out}}, nil
}

// parseEmotionMarker 解析 "happy:80" / "happy"；intensity 缺省 0 表示不指定。
func parseEmotionMarker(body string) (string, int, bool) {
	parts := strings.Split(body, ":")
	name, exists := emotionAliases[strings.ToLower(strings.TrimSpace(parts[0]))]
	if !exists {
		return "", 0, false
	}
	intensity := 0
	if len(parts) > 1 {
		if v, err := strconv.Atoi(strings.TrimSpace(parts[1])); err == nil {
			if v < 0 {
				v = 0
			}
			if v > emotionIntensityMax {
				v = emotionIntensityMax
			}
			intensity = v
		}
	}
	return name, intensity, true
}

// RegisterEmotionMarker 注册情绪标记插件。
func RegisterEmotionMarker(registry *streamtransform.Registry) {
	if registry == nil {
		return
	}
	registry.Register(emotionMarkerFactory{})
}

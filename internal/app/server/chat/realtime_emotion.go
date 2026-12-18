package chat

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

var (
	// emoMarkerRe 匹配 [[emo:<情绪>:<强度>]] 形式的标记。
	emoMarkerRe        = regexp.MustCompile(`\[\[emo:[^\]]*\]\]`)
	emoMarkerCaptureRe = regexp.MustCompile(`\[\[emo:([A-Za-z]+):([A-Za-z0-9]+)\]\]`)
)

// stripEmoMarkers 从文本中去掉 [[emo:…]] 标记。
// 实时音频模型没有文本/音频分离的通道，标记一旦出现在 transcript 里
// 大概率被直接念出来，所以显示与历史保存前统一剥离，双保险。
func stripEmoMarkers(s string) string {
	out := emoMarkerRe.ReplaceAllString(s, "")
	for strings.Contains(out, "\n\n\n") {
		out = strings.ReplaceAll(out, "\n\n\n", "\n\n")
	}
	return strings.TrimSpace(out)
}

// parseEmoMarker 解析标记中的情绪与强度，无法识别时返回空。
func parseEmoMarker(t string) (string, int, bool) {
	m := emoMarkerCaptureRe.FindStringSubmatch(t)
	if m == nil {
		return "", 0, false
	}
	emotionMap := map[string]string{
		"happy": "happy", "cheerful": "happy", "joyful": "happy",
		"laughing": "laughing", "ecstatic": "laughing", "excited": "laughing",
		"angry": "angry", "sad": "sad", "thinking": "thinking",
		"surprised": "surprised", "relaxed": "relaxed", "calm": "relaxed",
		"loving": "loving", "confused": "confused",
		"embarrassed": "embarrassed", "playful": "playful", "neutral": "neutral",
	}
	emotion, ok := emotionMap[strings.ToLower(m[1])]
	if !ok {
		return "", 0, false
	}
	intensity := 60
	switch strings.ToLower(m[2]) {
	case "low":
		intensity = 40
	case "medium", "mid":
		intensity = 65
	case "high":
		intensity = 85
	default:
		if n, err := strconv.Atoi(m[2]); err == nil && n >= 0 && n <= 100 {
			intensity = n
		}
	}
	return emotion, intensity, true
}

// sanitizeRealtimeInstructions 清理给实时模型的系统提示词：去掉要求输出
// [[emo]] 标记的行（流水线靠标记驱动表情，但音频模型会把标记念出来），
// 并在最前面加一条强禁令。真正的情绪判定走 classifyRealtimeEmotion。
// 实测该模型无标记规范时也会自发在 transcript 开头生成 [[emo:…]] 并念出，
// 所以禁令必须前置并说明"会被直接朗读"的后果，只靠末尾一句压不住。
func sanitizeRealtimeInstructions(s string) string {
	var keep []string
	for _, line := range strings.Split(s, "\n") {
		if strings.Contains(line, "[[emo") || strings.Contains(line, "表情标记") {
			continue
		}
		keep = append(keep, line)
	}
	ban := "【重要规则】你的每次回复文本都会被直接朗读出来播放给用户听。绝对不要输出任何标记、标签、方括号内容或情绪名称，不要输出英文的情绪分类词，只说对话本身的内容。想表达情绪请直接用说话的语气和用词表达，不要把情绪写成标记。"
	out := strings.TrimSpace(strings.Join(keep, "\n"))
	if out == "" {
		return ban
	}
	return ban + "\n\n" + out
}

// classifyRealtimeEmotion 从实时模型首句 transcript 文本推断情绪。
//
// 流水线模式下情绪来自 LLM 输出的 [[emo:…]] 标记，但实时音频模型没有
// 等价的文本标记通道（让模型在文本里带标记会被直接念出来），所以这里
// 用本地规则对首句做词表+标点判定：零额外延迟，精度低于模型自报，
// 只求覆盖开心/大笑/吃惊等明显语气，平淡语气回落 neutral。
//
// 返回值与固件表情集对齐：happy/laughing/angry/sad/thinking/surprised/
// relaxed/loving/confused/embarrassed/playful/neutral。
func classifyRealtimeEmotion(text string) (string, int) {
	t := strings.TrimSpace(text)
	if t == "" {
		return "neutral", 40
	}

	// 模型若仍输出 [[emo:…]] 标记（指令没拦住），优先按标记判定情绪，
	// 至少让表情对；被念出来的问题由 sanitizeRealtimeInstructions + 显示层剥离兜底。
	if emotion, intensity, ok := parseEmoMarker(t); ok {
		return emotion, intensity
	}

	contains := func(words ...string) bool {
		for _, w := range words {
			if strings.Contains(t, w) {
				return true
			}
		}
		return false
	}
	exclaim := strings.Count(t, "!") + strings.Count(t, "！")
	boost := func(base int) int {
		if exclaim > 0 {
			base += 10
		}
		if base > 90 {
			return 90
		}
		return base
	}

	switch {
	case contains("哈哈", "嘻嘻", "呵呵", "哈哈哈", "笑死"):
		return "laughing", boost(80)
	case contains("生气", "讨厌", "气死", "烦人", "滚蛋"):
		return "angry", boost(70)
	case contains("难过", "伤心", "难受", "想哭", "哭了", "委屈"):
		return "sad", boost(65)
	case contains("不好意思", "害羞", "哎呀呀", "羞死了"):
		return "embarrassed", boost(65)
	case contains("爱你", "想你", "亲爱的", "宝贝"):
		return "loving", boost(75)
	case contains("居然", "竟然", "没想到", "哇", "真的吗", "天呐", "我的天"):
		return "surprised", boost(75)
	case contains("开心", "高兴", "太好了", "太棒", "好主意", "美滋滋", "期待", "赞", "耶", "好耶"):
		return "happy", boost(80)
	case contains("不懂", "不明白", "什么意思", "困惑", "听不懂"):
		return "confused", boost(60)
	case contains("嘿嘿", "逗你", "开玩笑", "游戏", "整活"):
		return "playful", boost(70)
	case contains("放松", "舒服", "惬意", "慢慢来", "不急"):
		return "relaxed", boost(60)
	case contains("让我想想", "想想", "考虑一下", "这个问题", "其实呢", "我觉得"):
		return "thinking", 60
	case strings.Contains(t, "?") || strings.Contains(t, "？"):
		if exclaim > 0 {
			return "surprised", boost(65)
		}
		return "confused", 50
	case exclaim > 0:
		return "happy", boost(70)
	default:
		return "neutral", 40
	}
}

// firstSentenceText 返回文本中第一句（含句末标点）；没有句末标点时返回全文。
func firstSentenceText(text string) string {
	if idx := strings.IndexAny(text, "。！？!?；;\n"); idx >= 0 {
		_, w := utf8.DecodeRuneInString(text[idx:])
		return strings.TrimSpace(text[:idx+w])
	}
	return strings.TrimSpace(text)
}

// hasSentenceBoundary 判断文本是否已出现一句完整的话。
func hasSentenceBoundary(text string) bool {
	return strings.IndexAny(text, "。！？!?；;\n") >= 0
}

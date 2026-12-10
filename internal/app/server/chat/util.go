package chat

import (
	"strings"
	"time"
	"unicode"

	"github.com/spf13/viper"
)

// removePunctuation 移除文本中的标点符号
func removePunctuation(text string) string {
	// 创建一个字符串构建器
	var builder strings.Builder
	builder.Grow(len(text))

	for _, r := range text {
		if !unicode.IsPunct(r) && !unicode.IsSpace(r) {
			builder.WriteRune(r)
		}
	}

	return builder.String()
}

const defaultTtsEchoGuardMS = 3000

func configuredTtsEchoGuard() time.Duration {
	if !viper.IsSet("chat.tts_echo_guard_ms") {
		return defaultTtsEchoGuardMS * time.Millisecond
	}
	ms := viper.GetInt("chat.tts_echo_guard_ms")
	if ms <= 0 {
		return 0
	}
	if ms > 10000 {
		ms = 10000
	}
	return time.Duration(ms) * time.Millisecond
}

const defaultTtsEchoTailGuardMS = 3000

// configuredTtsEchoTailGuard 返回 TTS 停止之后的回声保护窗口。
// 播放期间使用 configuredTtsEchoGuard；停止后窗口必须覆盖“尾音被采回 + 上行 +
// ASR 返回结果”的整条链路延迟（实测 tts stop 到 stt 可达 2s 以上），
// 因此不能只按扬声器尾音长度来设。窗口内只做文本相似度判定，
// 不再硬丢弃短指令，所以窗口长也不会吞掉用户真实输入。
func configuredTtsEchoTailGuard() time.Duration {
	if !viper.IsSet("chat.tts_echo_tail_guard_ms") {
		return defaultTtsEchoTailGuardMS * time.Millisecond
	}
	ms := viper.GetInt("chat.tts_echo_tail_guard_ms")
	if ms <= 0 {
		return 0
	}
	if ms > 10000 {
		ms = 10000
	}
	return time.Duration(ms) * time.Millisecond
}

const defaultRealtimeVadInterruptMS = 360

// configuredRealtimeVadInterruptMS 返回 realtime 模式下 VAD 判定“用户开始说话”
// 并打断当前播报所需的连续语音时长。
func configuredRealtimeVadInterruptMS() int64 {
	if !viper.IsSet("chat.realtime_vad_interrupt_ms") {
		return defaultRealtimeVadInterruptMS
	}
	ms := viper.GetInt64("chat.realtime_vad_interrupt_ms")
	if ms <= 0 {
		return defaultRealtimeVadInterruptMS
	}
	if ms > 5000 {
		ms = 5000
	}
	return ms
}

func normalizeEchoText(text string) string {
	return strings.ToLower(removePunctuation(strings.TrimSpace(text)))
}

func isConfiguredWakeupWord(text string) bool {
	normalized := normalizeEchoText(text)
	if normalized == "" {
		return false
	}
	for _, word := range viper.GetStringSlice("wakeup_words") {
		if normalizeEchoText(word) == normalized {
			return true
		}
	}
	return false
}

func looksLikeEchoFiller(normalizedText string) bool {
	normalizedText = strings.TrimSpace(normalizedText)
	runes := []rune(normalizedText)
	if len(runes) == 0 || len(runes) > 8 {
		return false
	}
	// ASR often emits a very short filler plus a garbled TTS fragment, e.g.
	// "总你好" from "你好..." or "啊没意思" from residual audio. These are much
	// more likely to be echo than a real interruption.
	for _, prefix := range []string{"啊", "哎", "嗯", "呃", "那个", "就是", "然后", "总"} {
		if strings.HasPrefix(normalizedText, prefix) {
			return true
		}
	}
	return false
}

func textLooksLikeTtsEcho(asrText, ttsText string) bool {
	asr := normalizeEchoText(asrText)
	tts := normalizeEchoText(ttsText)
	if asr == "" || tts == "" {
		return false
	}
	asrRunes := []rune(asr)
	ttsRunes := []rune(tts)
	if len(asrRunes) == 1 && len(ttsRunes) >= 2 && strings.Contains(tts, asr) {
		return true
	}
	if len(asrRunes) < 2 || len(ttsRunes) < 2 {
		return false
	}
	if asr == tts {
		return true
	}
	// A short echo fragment often keeps only the beginning or the tail of the
	// spoken sentence, e.g. "你好" from "你好，我是小智，有什么需要帮助的。".
	// The old containment rule required a small length gap and missed this case.
	if len(asrRunes) <= 4 && len(ttsRunes) > len(asrRunes) &&
		(strings.HasPrefix(tts, asr) || strings.HasSuffix(tts, asr)) {
		return true
	}
	if strings.Contains(asr, tts) && len(asrRunes)-len(ttsRunes) <= 4 {
		return true
	}
	if strings.Contains(tts, asr) && len(ttsRunes)-len(asrRunes) <= 4 {
		return true
	}
	return false
}

// isWakeupWord 检查文本是否是唤醒词
func isWakeupWord(text string) bool {
	wakeupWords := viper.GetStringSlice("wakeup_words")
	for _, word := range wakeupWords {
		if text == word {
			return true
		}
	}
	return false
}

func containsCJK(text string) bool {
	for _, r := range text {
		switch {
		case r >= 0x4E00 && r <= 0x9FFF, // CJK Unified Ideographs
			r >= 0x3400 && r <= 0x4DBF, // Extension A
			r >= 0x3000 && r <= 0x303F, // CJK punctuation
			r >= 0xFF00 && r <= 0xFFEF: // Fullwidth forms
			return true
		}
	}
	return false
}

// looksLikeForeignResidue 判断 ASR 文本是否与刚播报的内容语种完全不符。
//
// 设备端 AEC 残留送进 ASR 时，识别器经常凭空凑出几个拉丁字母（日志实测
// 出现过 "You"、"That"）。这类文本与最近播报的中文内容毫无公共字符，
// 文本相似度规则无法覆盖，却足以触发一次错误打断，把正常播报切成半句。
// 保护窗口内直接按残留处理。
func looksLikeForeignResidue(asrText string, recentTtsTexts []string) bool {
	asr := normalizeEchoText(asrText)
	if asr == "" || containsCJK(asr) {
		return false
	}
	if len(recentTtsTexts) == 0 {
		return false
	}
	for _, ttsText := range recentTtsTexts {
		if !containsCJK(normalizeEchoText(ttsText)) {
			return false
		}
	}
	return true
}

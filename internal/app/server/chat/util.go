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

// stripKnownTtsPrefix 把 ASR 文本开头属于最近播报内容的部分剥掉。
// 全双工下上行音频里混着扬声器回声，ASR 会把"机器人说过的话 + 用户插话"
// 连成一句（实测），不剥掉的话用户的话永远排在回声后面，怎么判都不是
// 一个干净的请求。
func stripKnownTtsPrefix(text string, recent []string) string {
	remainder := []rune(normalizeEchoText(text))
	if len(remainder) == 0 {
		return ""
	}
	for round := 0; round < 4; round++ {
		best := 0
		for _, ttsText := range recent {
			want := []rune(normalizeEchoText(ttsText))
			if len(want) < 6 || len(remainder) < 6 {
				continue
			}
			limit := len(want)
			if len(remainder) < limit {
				limit = len(remainder)
			}
			for l := limit; l >= 6; l-- {
				// 允许 20% 的识别差异：回声里常有一两个字听错。
				if editDistanceRunes(remainder[:l], want[:l])*5 <= l {
					if l > best {
						best = l
					}
					break
				}
			}
		}
		if best == 0 {
			break
		}
		remainder = remainder[best:]
	}
	return strings.TrimSpace(string(remainder))
}

// joinRecentTtsTexts 把最近 n 句播报拼成一个串，供跨句回声比较使用。
// 相邻两句之间常没有停顿，设备录回来的回声就是一个连续片段，拆开逐句比会
// 因为多出来的半句把编辑距离顶过阈值。
func joinRecentTtsTexts(recent []string, n int) string {
	if n <= 0 || len(recent) == 0 {
		return ""
	}
	start := len(recent) - n
	if start < 0 {
		start = 0
	}
	return strings.Join(recent[start:], "")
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
	// A misheard echo often changes one or two characters (红色 -> 黑色).
	// For short ASR fragments, compare against every same-length window of
	// the last TTS sentence and accept a closest-window edit distance of 50%
	// or less. Long real commands are skipped so they cannot be swallowed.
	if len(asrRunes) >= 4 && len(asrRunes) <= 10 && len(ttsRunes) >= len(asrRunes) {
		for start := 0; start+len(asrRunes) <= len(ttsRunes); start++ {
			window := ttsRunes[start : start+len(asrRunes)]
			if editDistanceRunes(asrRunes, window)*2 <= len(asrRunes) {
				return true
			}
		}
	}
	return false
}

func editDistanceRunes(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := 0; j <= len(b); j++ {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			deletion := prev[j] + 1
			insertion := curr[j-1] + 1
			substitution := prev[j-1] + cost
			curr[j] = deletion
			if insertion < curr[j] {
				curr[j] = insertion
			}
			if substitution < curr[j] {
				curr[j] = substitution
			}
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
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

// looksLikeStutterHallucination 判断 ASR 文本是否是"同一个字重复多遍"的幻听。
//
// 设备端 AEC 残留是一段近乎平稳的噪声，ASR 遇到它时会输出同一个字连续重复
// 的结果（日志实测出现过 "你你你你你"、"我我我我我"）。这类文本：
//   - 与刚播报的内容没有公共字符，文本相似度规则覆盖不到；
//   - 是中文，语种不符规则也覆盖不到；
//   - 长度超过短片段阈值，同样不会被丢弃。
//
// 因此会一路通过回声保护并触发一次错误打断。真人说话极少把同一个字连说
// 三遍以上，所以保护窗口内按残留处理。
func looksLikeStutterHallucination(asrText string) bool {
	runes := []rune(normalizeEchoText(asrText))
	if len(runes) < 3 {
		return false
	}
	first := runes[0]
	for _, r := range runes {
		if r != first {
			return false
		}
	}
	return true
}

// defaultRealtimeEnergyInterruptRMS 是 realtime 能量打断的门限，单位是归一化
// 幅度（解码后的 float32 PCM，满量程 = 1.0）。
//
// 标定自 my-s3-diy 板子 2026-12-11 的固件实测：设备侧 AEC 修好之后，
// 播报期间 AFE 输出的残差 RMS 是 100~1460（int16 满量程 32767），折算约
// 0.003~0.045；用户真人插话是 11383，折算约 0.35。两者相差近一个数量级，
// 所以取 0.10 作为分界，两侧都留有 2 倍以上余量。
const defaultRealtimeEnergyInterruptRMS = 0.10

// configuredRealtimeEnergyInterruptRMS 返回 realtime 模式下能量打断的 RMS 门限。
// 用归一化幅度而不是 int16，是因为这里的 pcmData 来自 opus.DecodeFloat32。
func configuredRealtimeEnergyInterruptRMS() float64 {
	if !viper.IsSet("chat.realtime_energy_interrupt_rms") {
		return defaultRealtimeEnergyInterruptRMS
	}
	rms := viper.GetFloat64("chat.realtime_energy_interrupt_rms")
	if rms <= 0 {
		return 0
	}
	if rms > 1.0 {
		rms = 1.0
	}
	return rms
}

// configuredInterruptOnVoiceEnergy 是否启用“音量+持续时长”打断通道。
// 默认开启：mode 5 的白名单打断要等 ASR 出文本，实测延迟 240~920ms，
// 而且回声把用户的话和播报内容连成一句时白名单也难命中
// （实测 "算了，你还是不要说了" 被判成纯停止指令直接吞掉）。
func configuredInterruptOnVoiceEnergy() bool {
	if !viper.IsSet("chat.interrupt_on_voice_energy") {
		return true
	}
	return viper.GetBool("chat.interrupt_on_voice_energy")
}

// pcmFrameRMS 计算单帧 PCM 的均方根幅度，输入为归一化 float32 采样。
func pcmFrameRMS(samples []float32) float64 {
	if len(samples) == 0 {
		return 0
	}
	var sum float64
	for _, s := range samples {
		v := float64(s)
		sum += v * v
	}
	return sum / float64(len(samples))
}

// configuredRealtimeVadInterruptMS 返回 realtime 模式下 VAD 判定“用户开始说话”

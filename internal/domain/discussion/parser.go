package discussion

import (
	"sort"
	"strings"
	"unicode"
)

var defaultTriggerKeywords = []string{
	"讨论一下",
	"商量一下",
	"聊一聊",
	"你们说说",
	"讨论",
	"商量",
	"辩论",
	"聊聊",
}

func ParseIntent(text string, devices []Device, opts ParseOptions) (*Intent, bool) {
	trimmedText := strings.TrimSpace(text)
	if trimmedText == "" || len(devices) == 0 {
		return nil, false
	}

	trigger, ok := matchTriggerKeyword(trimmedText, opts.TriggerKeywords)
	if !ok {
		return nil, false
	}

	participants := matchParticipants(trimmedText, devices)
	if len(participants) < 2 {
		return nil, false
	}
	if opts.MaxParticipants > 0 && len(participants) > opts.MaxParticipants {
		participants = participants[:opts.MaxParticipants]
	}

	return &Intent{
		Participants: participants,
		Topic:        extractTopic(trimmedText, trigger),
		RawText:      trimmedText,
	}, true
}

func HasTriggerKeyword(text string, configured []string) bool {
	_, ok := matchTriggerKeyword(text, configured)
	return ok
}

// shortStopUtterances 是讨论中可直接判定为停止意图的短句（去标点/空白后
// 精确匹配）。完整停止词（停止讨论等）走配置关键词匹配，这里补的是实测
// 场景：用户隔着另一台机器人的 TTS 喊话时，云 ASR 经常只听出短片段，
// 如「停。」「停车。」（停止被听成停车），精确长词永远命中不了。
var shortStopUtterances = map[string]struct{}{
	"停":    {},
	"停下":   {},
	"停一下":  {},
	"停下来":  {},
	"停止":   {},
	"别说了":  {},
	"不要说了": {},
	"不用说了": {},
	"别讲了":  {},
	"不要讲了": {},
	"别聊了":  {},
	"不聊了":  {},
	"安静":   {},
}

// IsStopUtterance 判断一句话是否是讨论中的停止意图（短句形态）。
// 除精确短句外，「停」开头且不超过 4 字的短片段（如「停车」「停一停」）
// 也算停止意图——讨论中普通输入本就会被忽略，这类片段只可能来自用户
// 隔着播放中的 TTS 抢话。长句不走这里，避免机器人自身回声里的「停」字
// （如「停电了怎么办」）误触发停止。
func IsStopUtterance(text string) bool {
	normalized := normalizeStopText(text)
	if normalized == "" {
		return false
	}
	if _, ok := shortStopUtterances[normalized]; ok {
		return true
	}
	// 「停车」是实测中「停止（讨论）」被隔着 TTS 听错的常见形态，单独放行；
	// 「停车场」之类三字以上不算，避免话题词误触发。
	if normalized == "停车" {
		return true
	}
	runes := []rune(normalized)
	if len(runes) <= 4 && runes[0] == '停' && strings.ContainsAny(normalized, "止下一") {
		return true
	}
	// 完整停止词被截断的形态：用户喊「别讨论了」，ASR 常丢掉尾字只剩
	// 「别讨论。」（2026-12-15 实测），精确关键词与上面的短句表都命中不了。
	// 以停/别/不要开头且含「讨论」、总长不超过 5 字时按停止意图处理；
	// 「继续讨论」之类以其他词开头不受影响。
	if len(runes) <= 5 && strings.Contains(normalized, "讨论") &&
		(strings.HasPrefix(normalized, "停") || strings.HasPrefix(normalized, "别") ||
			strings.HasPrefix(normalized, "不要")) {
		return true
	}
	return false
}

// normalizeStopText 去掉标点与空白并转小写，便于短句精确匹配。
func normalizeStopText(text string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(text) {
		if unicode.IsPunct(r) || unicode.IsSpace(r) {
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

func ContainsKeyword(text string, keywords []string) bool {
	lowerText := strings.ToLower(text)
	for _, keyword := range keywords {
		keyword = strings.TrimSpace(keyword)
		if keyword != "" && strings.Contains(lowerText, strings.ToLower(keyword)) {
			return true
		}
	}
	return false
}

func matchTriggerKeyword(text string, configured []string) (string, bool) {
	keywords := configured
	if len(keywords) == 0 {
		keywords = defaultTriggerKeywords
	}

	lowerText := strings.ToLower(text)
	best := ""
	for _, keyword := range keywords {
		keyword = strings.TrimSpace(keyword)
		if keyword == "" {
			continue
		}
		if !strings.Contains(lowerText, strings.ToLower(keyword)) {
			continue
		}
		if len([]rune(keyword)) > len([]rune(best)) {
			best = keyword
		}
	}
	return best, best != ""
}

func matchParticipants(text string, devices []Device) []Participant {
	lowerText := strings.ToLower(text)
	type candidate struct {
		participant Participant
		position    int
	}

	candidates := make(map[string]candidate)
	for _, device := range devices {
		aliases := deviceAliases(device)
		matched := false
		position := len(text) + 1
		for _, alias := range aliases {
			if len([]rune(alias)) < 2 {
				continue
			}
			index := strings.Index(lowerText, strings.ToLower(alias))
			if index < 0 {
				continue
			}
			matched = true
			if index < position {
				position = index
			}
		}
		if !matched {
			continue
		}

		displayName := displayNameForDevice(device)
		candidates[device.DeviceID] = candidate{
			participant: Participant{
				DeviceID:    device.DeviceID,
				DisplayName: displayName,
				Aliases:     aliases,
			},
			position: position,
		}
	}

	result := make([]candidate, 0, len(candidates))
	for _, item := range candidates {
		result = append(result, item)
	}
	sort.SliceStable(result, func(i, j int) bool {
		if result[i].position == result[j].position {
			return result[i].participant.DeviceID < result[j].participant.DeviceID
		}
		return result[i].position < result[j].position
	})

	participants := make([]Participant, 0, len(result))
	for _, item := range result {
		participants = append(participants, item.participant)
	}
	return participants
}

func deviceAliases(device Device) []string {
	values := []string{
		device.NickName,
		device.AgentNickname,
		device.AgentName,
		device.DeviceName,
	}
	aliases := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		key := strings.ToLower(value)
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		aliases = append(aliases, value)
	}
	return aliases
}

func displayNameForDevice(device Device) string {
	for _, value := range []string{device.NickName, device.AgentNickname, device.AgentName, device.DeviceName} {
		if value = strings.TrimSpace(value); value != "" {
			return value
		}
	}
	return device.DeviceID
}

func extractTopic(text string, trigger string) string {
	index := strings.LastIndex(strings.ToLower(text), strings.ToLower(trigger))
	if index >= 0 {
		topic := strings.TrimSpace(text[index+len(trigger):])
		topic = strings.TrimLeft(topic, "，,。.!！?？:：;； \t\r\n")
		if topic != "" {
			return topic
		}
	}

	topic := strings.TrimSpace(text)
	for _, separator := range []string{"，", ",", "。", "！", "!", "？", "?"} {
		if idx := strings.Index(topic, separator); idx >= 0 {
			topic = strings.TrimSpace(topic[idx+1:])
		}
	}
	if topic == "" {
		topic = strings.TrimSpace(text)
	}
	return topic
}

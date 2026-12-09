package discussion

import (
	"sort"
	"strings"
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

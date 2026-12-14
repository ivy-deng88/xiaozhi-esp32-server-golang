package discussion

import (
	"fmt"
	"strings"
)

func BuildTurnPrompt(topic string, participants []Participant, current Participant, transcript []string, round, totalRounds int) string {
	var builder strings.Builder
	builder.WriteString("【多人语音讨论】\n")
	builder.WriteString("用户正在旁听，你们要用自然口语进行讨论。\n")
	fmt.Fprintf(&builder, "主题：%s\n", strings.TrimSpace(topic))
	fmt.Fprintf(&builder, "你是：%s\n", current.DisplayName)

	others := make([]string, 0, len(participants))
	for _, participant := range participants {
		if participant.DeviceID == current.DeviceID {
			continue
		}
		others = append(others, participant.DisplayName)
	}
	if len(others) > 0 {
		fmt.Fprintf(&builder, "其他参与者：%s\n", strings.Join(others, "、"))
	}
	if totalRounds > 0 {
		fmt.Fprintf(&builder, "当前轮次：第 %d/%d 轮\n", round, totalRounds)
	}
	builder.WriteString("要求：直接说话，1~2 句话，60 字以内；不要加自己的名字前缀；不要替别人发言；可以回应上一位。\n")
	builder.WriteString("回复最开头按系统提示词的格式输出情绪标记 [[emo:<情绪>:<强度>]]，标记不算发言内容、不要朗读它。\n")

	if len(transcript) > 0 {
		builder.WriteString("\n讨论记录：\n")
		for _, line := range transcript {
			line = strings.TrimSpace(line)
			if line == "" {
				continue
			}
			builder.WriteString(line)
			builder.WriteByte('\n')
		}
	}

	builder.WriteString("\n现在轮到你发言：")
	return builder.String()
}

package discussion

import (
	"strings"
	"testing"
)

func TestBuildTurnPromptIncludesEmotionMarkerInstruction(t *testing.T) {
	participants := []Participant{
		{DeviceID: "device-a", DisplayName: "小明"},
		{DeviceID: "device-b", DisplayName: "小丽"},
	}
	prompt := BuildTurnPrompt("今晚吃什么", participants, participants[0], []string{"用户：讨论一下"}, 1, 2)

	if !strings.Contains(prompt, "[[emo:") {
		t.Fatalf("turn prompt should instruct the [[emo:...]] marker, got:\n%s", prompt)
	}
	if !strings.Contains(prompt, "不要朗读") {
		t.Fatalf("turn prompt should say the marker is not spoken, got:\n%s", prompt)
	}
}

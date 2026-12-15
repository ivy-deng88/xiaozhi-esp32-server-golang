package discussion

import (
	"strings"
	"testing"
)

func TestParseIntentMatchesParticipantsInOrder(t *testing.T) {
	devices := []Device{
		{DeviceID: "dev-a", DeviceName: "aa:bb:cc:dd:ee:01", NickName: "小明", AgentName: "助手A"},
		{DeviceID: "dev-b", DeviceName: "aa:bb:cc:dd:ee:02", NickName: "小丽", AgentName: "助手B"},
		{DeviceID: "dev-c", DeviceName: "aa:bb:cc:dd:ee:03", NickName: "小智", AgentName: "助手C"},
	}

	intent, ok := ParseIntent("小丽和小明，你们讨论一下今晚我应该吃什么", devices, ParseOptions{MaxParticipants: 4})
	if !ok {
		t.Fatal("expected discussion intent")
	}
	if intent.Topic != "今晚我应该吃什么" {
		t.Fatalf("unexpected topic: %q", intent.Topic)
	}
	if len(intent.Participants) != 2 {
		t.Fatalf("expected 2 participants, got %d", len(intent.Participants))
	}
	if intent.Participants[0].DeviceID != "dev-b" || intent.Participants[1].DeviceID != "dev-a" {
		t.Fatalf("expected order dev-b, dev-a, got %s, %s", intent.Participants[0].DeviceID, intent.Participants[1].DeviceID)
	}
}

func TestParseIntentRequiresTwoParticipants(t *testing.T) {
	devices := []Device{
		{DeviceID: "dev-a", NickName: "小明"},
		{DeviceID: "dev-b", NickName: "小丽"},
	}

	if _, ok := ParseIntent("小明，讨论一下今晚吃什么", devices, ParseOptions{}); ok {
		t.Fatal("expected one participant not to trigger discussion")
	}
	if _, ok := ParseIntent("小明和小丽，今晚吃什么", devices, ParseOptions{}); ok {
		t.Fatal("expected missing trigger keyword not to trigger discussion")
	}
}

func TestParseIntentIgnoresShortAliases(t *testing.T) {
	devices := []Device{
		{DeviceID: "dev-a", NickName: "小"},
		{DeviceID: "dev-b", NickName: "小丽"},
	}

	if _, ok := ParseIntent("小和小丽，讨论一下", devices, ParseOptions{}); ok {
		t.Fatal("expected single-character alias not to match")
	}
}

func TestBuildTurnPromptContainsRoleAndTranscript(t *testing.T) {
	participants := []Participant{
		{DeviceID: "dev-a", DisplayName: "小明"},
		{DeviceID: "dev-b", DisplayName: "小丽"},
	}
	prompt := BuildTurnPrompt("今晚吃什么", participants, participants[1], []string{"小明：吃火锅吧"}, 2, 2)

	for _, expected := range []string{"主题：今晚吃什么", "你是：小丽", "其他参与者：小明", "第 2/2 轮", "小明：吃火锅吧"} {
		if !strings.Contains(prompt, expected) {
			t.Fatalf("prompt missing %q:\n%s", expected, prompt)
		}
	}
}

func TestIsStopUtterance(t *testing.T) {
	stopCases := []string{
		"停。",
		"停车。",
		"停下",
		"停一下吧",
		"停止",
		"停止讨论",
		"别说了",
		"不要说了",
		"别讨论。",
		"不要讨论",
		"停讨论",
		"别聊了",
		"安静",
	}
	for _, text := range stopCases {
		if !IsStopUtterance(text) {
			t.Fatalf("expected stop utterance: %q", text)
		}
	}

	nonStopCases := []string{
		"",
		"继续讨论",
		"今晚咱俩吃个火锅吧。",
		"停电了怎么办？",
		"别讨论他腰疼了",
		"停车场在哪里",
		"解放东街是个活雷吗？",
	}
	for _, text := range nonStopCases {
		if IsStopUtterance(text) {
			t.Fatalf("unexpected stop utterance: %q", text)
		}
	}
}

func TestContainsKeyword(t *testing.T) {
	if !ContainsKeyword("请停止讨论吧", []string{"停止讨论"}) {
		t.Fatal("expected keyword match")
	}
	if ContainsKeyword("继续聊", []string{"停止讨论"}) {
		t.Fatal("unexpected keyword match")
	}
}

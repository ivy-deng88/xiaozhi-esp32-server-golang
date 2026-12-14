package chat

import (
	"context"
	"testing"
	"time"

	types_conn "xiaozhi-esp32-server-golang/internal/app/server/types"
	msgdata "xiaozhi-esp32-server-golang/internal/data/msg"
	"xiaozhi-esp32-server-golang/internal/util"
)

func TestSendPeerSpeechSerializesDiscussionMetadata(t *testing.T) {
	manager, conn := newSpeakRequestTestManager(types_conn.TransportTypeWebsocket)

	err := manager.SendPeerSpeech(msgdata.MessageStateSentenceStart, "我觉得火锅不错", PeerSpeechOptions{
		RoomID:         "room-001",
		TurnID:         3,
		OriginDeviceID: "device-a",
		SpeakerName:    "小明",
		PeerID:         "device-b",
		Role:           msgdata.PeerRoleBot,
		Priority:       msgdata.PeerPriorityNormal,
	})
	if err != nil {
		t.Fatalf("SendPeerSpeech returned error: %v", err)
	}

	msg := waitForServerMessage(t, conn, 0)
	if msg.Type != msgdata.ServerMessageTypePeer {
		t.Fatalf("expected peer message type, got %q", msg.Type)
	}
	if msg.State != msgdata.MessageStateSentenceStart {
		t.Fatalf("expected sentence_start state, got %q", msg.State)
	}
	if msg.Text != "我觉得火锅不错" {
		t.Fatalf("unexpected peer text: %q", msg.Text)
	}
	if msg.RoomID != "room-001" || msg.TurnID != 3 {
		t.Fatalf("unexpected room/turn metadata: %q/%d", msg.RoomID, msg.TurnID)
	}
	if msg.OriginDeviceID != "device-a" || msg.SpeakerName != "小明" || msg.PeerID != "device-b" {
		t.Fatalf("unexpected peer identity metadata: %+v", msg)
	}
	if msg.Role != msgdata.PeerRoleBot || msg.Priority != msgdata.PeerPriorityNormal {
		t.Fatalf("unexpected role/priority: %q/%q", msg.Role, msg.Priority)
	}
}

func TestSendPeerSpeechSerializesEmotion(t *testing.T) {
	manager, conn := newSpeakRequestTestManager(types_conn.TransportTypeWebsocket)

	err := manager.SendPeerSpeech(msgdata.MessageStateSentenceStart, "哈哈太好笑了", PeerSpeechOptions{
		RoomID:           "room-001",
		TurnID:           4,
		OriginDeviceID:   "device-a",
		SpeakerName:      "小明",
		PeerID:           "device-b",
		Role:             msgdata.PeerRoleBot,
		Priority:         msgdata.PeerPriorityNormal,
		Emotion:          "laughing",
		EmotionIntensity: 85,
	})
	if err != nil {
		t.Fatalf("SendPeerSpeech returned error: %v", err)
	}

	msg := waitForServerMessage(t, conn, 0)
	if msg.Emotion != "laughing" {
		t.Fatalf("expected peer emotion laughing, got %q", msg.Emotion)
	}
	if msg.EmotionIntensity == nil || *msg.EmotionIntensity != 85 {
		t.Fatalf("expected peer emotion_intensity 85, got %v", msg.EmotionIntensity)
	}
}

func TestSendPeerSpeechRejectsNilManager(t *testing.T) {
	var manager *ChatManager
	if err := manager.SendPeerSpeech(msgdata.MessageStateStart, "", PeerSpeechOptions{}); err == nil {
		t.Fatal("expected error for nil chat manager")
	}
}

func TestAddAsrResultToQueueWithOptionsCarriesTTSTracker(t *testing.T) {
	manager, _ := newSpeakRequestTestManager(types_conn.TransportTypeWebsocket)
	session := &ChatSession{
		clientState:   manager.clientState,
		chatTextQueue: util.NewQueue[AsrResponseChannelItem](1),
	}
	tracker := newTTSTurnTracker()

	if err := session.AddAsrResultToQueueWithOptions("讨论发言", nil, llmResponseChannelOptions{
		ttsTracker: tracker,
	}); err != nil {
		t.Fatalf("AddAsrResultToQueueWithOptions returned error: %v", err)
	}

	item, err := session.chatTextQueue.Pop(context.Background(), time.Duration(-1))
	if err != nil {
		t.Fatalf("expected queued asr item, got %v", err)
	}
	if got := ttsTurnTrackerFromContext(item.ctx); got != tracker {
		t.Fatalf("expected queued item to carry the supplied TTS tracker")
	}
}

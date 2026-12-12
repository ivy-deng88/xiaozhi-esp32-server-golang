package chat

import (
	"context"
	"testing"

	client "xiaozhi-esp32-server-golang/internal/data/client"
	llm_common "xiaozhi-esp32-server-golang/internal/domain/llm/common"
)

func TestEnqueueTtsStopIsOrderedAfterPendingText(t *testing.T) {
	state := &client.ClientState{DeviceID: "test-device"}
	manager := NewTTSManager(state, nil, nil)

	if err := manager.pushTTSQueueItem(TTSQueueItem{
		llmResponse: llm_common.LLMResponseStruct{Text: "第一句"},
	}); err != nil {
		t.Fatalf("push text item: %v", err)
	}
	manager.EnqueueTtsStop(context.Background())

	first, err := manager.ttsQueue.Pop(context.Background(), 0)
	if err != nil {
		t.Fatalf("pop first item: %v", err)
	}
	second, err := manager.ttsQueue.Pop(context.Background(), 0)
	if err != nil {
		t.Fatalf("pop second item: %v", err)
	}
	if first.isStop {
		t.Fatal("TtsStop overtook the pending text item")
	}
	if !second.isStop {
		t.Fatal("TtsStop was not queued after the text item")
	}
}

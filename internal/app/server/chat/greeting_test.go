package chat

import (
	"testing"

	types_conn "xiaozhi-esp32-server-golang/internal/app/server/types"
	msgdata "xiaozhi-esp32-server-golang/internal/data/msg"
)

func TestFormatGreeting(t *testing.T) {
	cases := []struct {
		greeting string
		nickname string
		want     string
	}{
		{"你好，我是{name}，有什么需要帮助的。", "小明", "你好，我是小明，有什么需要帮助的。"},
		{"你好，我是{name}，有什么需要帮助的。", "小丽", "你好，我是小丽，有什么需要帮助的。"},
		{"你好，我是{name}，有什么需要帮助的。", "", "你好，我是小智，有什么需要帮助的。"},
		{"你好，我是{name}，有什么需要帮助的。", " 小明 ", "你好，我是小明，有什么需要帮助的。"},
		{"你好，有什么需要帮助的。", "小明", "你好，有什么需要帮助的。"},
	}
	for _, tc := range cases {
		if got := formatGreeting(tc.greeting, tc.nickname); got != tc.want {
			t.Fatalf("formatGreeting(%q, %q) = %q, want %q", tc.greeting, tc.nickname, got, tc.want)
		}
	}
}

func TestSendListenStopSerializesStopState(t *testing.T) {
	manager, conn := newSpeakRequestTestManager(types_conn.TransportTypeWebsocket)

	if err := manager.SendListenStop(); err != nil {
		t.Fatalf("SendListenStop returned error: %v", err)
	}

	msg := waitForServerMessage(t, conn, 0)
	if msg.Type != msgdata.ServerMessageTypeListen {
		t.Fatalf("expected listen message type, got %q", msg.Type)
	}
	if msg.State != msgdata.MessageStateStop {
		t.Fatalf("expected stop state, got %q", msg.State)
	}
}

func TestGetRandomGreetingWithoutDeviceFallsBackToDefaultName(t *testing.T) {
	setViperValueForTest(t, "greeting_list", []string{"你好，我是{name}，有什么需要帮助的。"})
	session := &ChatSession{}
	if got := session.GetRandomGreeting(); got != "你好，我是小智，有什么需要帮助的。" {
		t.Fatalf("GetRandomGreeting() = %q, want fallback to 小智", got)
	}
}

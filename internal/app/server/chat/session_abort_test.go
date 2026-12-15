package chat

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	client "xiaozhi-esp32-server-golang/internal/data/client"
	msgdata "xiaozhi-esp32-server-golang/internal/data/msg"
	"xiaozhi-esp32-server-golang/internal/util"
)

func TestHandleAbortMessageRealtimeKeepsSessionContext(t *testing.T) {
	session, clientState := newAbortTestSession("realtime")

	sessionCtx := clientState.SessionCtx.Get(clientState.Ctx)
	afterAsrCtx := clientState.AfterAsrSessionCtx.Get(sessionCtx)

	require.NoError(t, session.HandleAbortMessage(&client.ClientMessage{DeviceID: "device-realtime"}))
	require.True(t, clientState.Abort)
	require.NoError(t, sessionCtx.Err())
	require.ErrorIs(t, afterAsrCtx.Err(), context.Canceled)
	require.Equal(t, client.ListenPhaseListening, clientState.GetListenPhase())
}

func TestHandleAbortMessageManualCancelsSessionContext(t *testing.T) {
	session, clientState := newAbortTestSession("manual")

	sessionCtx := clientState.SessionCtx.Get(clientState.Ctx)
	afterAsrCtx := clientState.AfterAsrSessionCtx.Get(sessionCtx)

	require.NoError(t, session.HandleAbortMessage(&client.ClientMessage{DeviceID: "device-manual"}))
	require.True(t, clientState.Abort)
	require.ErrorIs(t, sessionCtx.Err(), context.Canceled)
	require.ErrorIs(t, afterAsrCtx.Err(), context.Canceled)
	require.Equal(t, client.ListenPhaseIdle, clientState.GetListenPhase())
}

func TestHandleAbortMessageDuringTTSStopsActiveTTS(t *testing.T) {
	session, conn, cleanup := newStartedTTSControlTestSession(t)
	defer cleanup()

	session.ttsManager.EnqueueTtsStart(context.Background())
	startMsg := waitForServerMessage(t, conn, 0)
	require.Equal(t, msgdata.MessageStateStart, startMsg.State)

	require.NoError(t, session.HandleAbortMessage(&client.ClientMessage{DeviceID: session.clientState.DeviceID}))
	require.True(t, session.clientState.Abort)

	stopMsg := waitForServerMessage(t, conn, 1)
	require.Equal(t, msgdata.MessageStateStop, stopMsg.State)
}

func newAbortTestSession(listenMode string) (*ChatSession, *client.ClientState) {
	clientState := &client.ClientState{
		Ctx:         context.Background(),
		ListenMode:  listenMode,
		ListenPhase: client.ListenPhaseListening,
	}

	ttsManager := NewTTSManager(clientState, nil, nil)
	session := &ChatSession{
		clientState:   clientState,
		ttsManager:    ttsManager,
		llmManager:    NewLLMManager(clientState, nil, ttsManager, nil, nil),
		chatTextQueue: util.NewQueue[AsrResponseChannelItem](1),
	}

	return session, clientState
}

func newDiscussionAbortTestSession(handler DiscussionStopHandler) *ChatSession {
	clientState := &client.ClientState{
		Ctx:         context.Background(),
		DeviceID:    "device-discussion",
		ListenMode:  "realtime",
		ListenPhase: client.ListenPhaseListening,
	}
	return &ChatSession{
		clientState:           clientState,
		ttsManager:            NewTTSManager(clientState, nil, nil),
		discussionActive:      func() bool { return true },
		discussionStopHandler: handler,
	}
}

func TestHandleAbortMessageDuringDiscussionStopsDiscussion(t *testing.T) {
	var gotDeviceID, gotReason string
	session := newDiscussionAbortTestSession(func(deviceID string, reason string) bool {
		gotDeviceID, gotReason = deviceID, reason
		return true
	})

	// 固件 abort JSON 不带 device_id，处理器应回退到会话设备号。
	require.NoError(t, session.HandleAbortMessage(&client.ClientMessage{}))
	require.Equal(t, "device-discussion", gotDeviceID)
	require.Equal(t, "abort", gotReason)
}

func TestHandleAbortMessageDuringDiscussionFallsBackWhenStopFails(t *testing.T) {
	session := newDiscussionAbortTestSession(func(deviceID string, reason string) bool {
		return false
	})

	require.NoError(t, session.HandleAbortMessage(&client.ClientMessage{DeviceID: "device-discussion"}))
	require.False(t, session.clientState.Abort)
}

func TestHandleAbortMessageOutsideDiscussionDoesNotCallStopHandler(t *testing.T) {
	session, clientState := newAbortTestSession("realtime")
	clientState.DeviceID = "device-realtime"
	called := false
	session.discussionActive = func() bool { return false }
	session.discussionStopHandler = func(deviceID string, reason string) bool {
		called = true
		return true
	}

	require.NoError(t, session.HandleAbortMessage(&client.ClientMessage{DeviceID: "device-realtime"}))
	require.False(t, called)
	require.True(t, clientState.Abort)
}

func TestHandleListenDetectWakeWordDuringDiscussionStopsDiscussion(t *testing.T) {
	var gotDeviceID, gotReason string
	session := newDiscussionAbortTestSession(func(deviceID string, reason string) bool {
		gotDeviceID, gotReason = deviceID, reason
		return true
	})

	require.NoError(t, session.HandleListenDetect(&client.ClientMessage{Text: "小明同学"}))
	require.Equal(t, "device-discussion", gotDeviceID)
	require.Equal(t, "wake_detect", gotReason)
}

func TestHandleListenDetectWithoutWakeWordDuringDiscussionIgnored(t *testing.T) {
	called := false
	session := newDiscussionAbortTestSession(func(deviceID string, reason string) bool {
		called = true
		return true
	})

	require.NoError(t, session.HandleListenDetect(&client.ClientMessage{Text: ""}))
	require.False(t, called)
}

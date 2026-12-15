package chat

import (
	"errors"
	"fmt"
	"testing"
)

func TestIsRecoverableAsrStreamError(t *testing.T) {
	if !isRecoverableAsrStreamError(fmt.Errorf("aliyun funasr task failed: request timeout after 23 seconds")) {
		t.Fatal("expected aliyun request timeout to be recoverable")
	}
	if isRecoverableAsrStreamError(errors.New("connection refused")) {
		t.Fatal("unrelated error must not be treated as a recoverable ASR stream timeout")
	}
}

func TestShouldSuspendAsrStreamTimeout(t *testing.T) {
	timeoutErr := fmt.Errorf("aliyun funasr task failed: request timeout after 23 seconds")

	// Idle cloud ASR timing out while the device is speaking (restart not
	// allowed) must suspend, not fail the session and truncate the turn.
	if !shouldSuspendAsrStreamTimeout(nil, timeoutErr, false) {
		t.Fatal("expected stream timeout with restart disallowed to suspend")
	}
	// When restart is allowed the caller restarts instead of suspending.
	if shouldSuspendAsrStreamTimeout(nil, timeoutErr, true) {
		t.Fatal("expected restart-allowed timeout to not suspend")
	}
	// Non-recoverable errors and canceled contexts keep the fatal path.
	if shouldSuspendAsrStreamTimeout(nil, errors.New("connection refused"), false) {
		t.Fatal("unrelated error must not suspend")
	}
	if shouldSuspendAsrStreamTimeout(fmt.Errorf("context canceled"), timeoutErr, false) {
		t.Fatal("canceled context must not suspend")
	}
}

func TestShouldIgnoreCanceledProviderError(t *testing.T) {
	closedErr := fmt.Errorf("read message failed: read tcp 1.2.3.4:443: use of closed network connection")

	// The previous provider's late error after our own restart/suspend
	// cancel must be swallowed once, not kill the session.
	if !shouldIgnoreCanceledProviderError(closedErr, true) {
		t.Fatal("expected late closed-connection error after self-cancel to be ignored")
	}
	// Without a pending self-cancel, the same error keeps the fatal path.
	if shouldIgnoreCanceledProviderError(closedErr, false) {
		t.Fatal("closed-connection error without self-cancel must not be ignored")
	}
	if shouldIgnoreCanceledProviderError(errors.New("connection refused"), true) {
		t.Fatal("unrelated errors must not be ignored")
	}
	if shouldIgnoreCanceledProviderError(nil, true) {
		t.Fatal("nil error must not be ignored")
	}
}

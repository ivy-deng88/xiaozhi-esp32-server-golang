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

package realtime

import (
	"context"
	"fmt"
	"strings"
)

// ProviderClient is the provider-neutral realtime transport contract used by
// the server audio bridge. Provider adapters normalize their native event
// names into Event so the device protocol does not need provider-specific
// branches.
type ProviderClient interface {
	Start(context.Context) error
	Events() <-chan Event
	SendAudio([]byte) error
	StartAudioActivity() error
	CommitAudio() error
	ClearAudio() error
	CreateResponse() error
	CancelResponse() error
	// InjectText 向模型会话注入一条文本消息并立即生成一次响应。
	// 供讨论编排等服务端驱动的轮次使用（不经过麦克风音频）。
	InjectText(role, text string) error
	Close() error
}

func NewProviderClient(provider string, cfg Config) (ProviderClient, error) {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "", ProviderAliyunQwenRealtime:
		return NewAliyunQwenClient(cfg), nil
	default:
		return nil, fmt.Errorf("暂不支持 realtime provider: %s", provider)
	}
}

func isClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

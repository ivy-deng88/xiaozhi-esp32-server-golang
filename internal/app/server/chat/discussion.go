package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/viper"

	log "xiaozhi-esp32-server-golang/logger"
)

const defaultDiscussionTurnTimeout = 90 * time.Second

type discussionTurnReply struct {
	text string
	err  error
}

func (c *ChatManager) SetDiscussionActive(active bool) {
	if c == nil {
		return
	}
	c.discussionActive.Store(active)
	log.Infof("设备 %s 讨论模式: %v", c.DeviceID, active)
}

func (c *ChatManager) IsDiscussionActive() bool {
	return c != nil && c.discussionActive.Load()
}

// Talk 注入一轮讨论文本，等待 LLM 回复和 TTS 播放收尾，返回本轮 assistant 文本。
func (c *ChatManager) Talk(ctx context.Context, message string) (string, error) {
	if c == nil {
		return "", fmt.Errorf("chat manager is nil")
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return "", fmt.Errorf("discussion message is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c.cancelRetainedSessionCleanup("discussion_talk")
	if err := c.prepareSpeakPathForInjectedSpeech("多人讨论发言", true); err != nil {
		return "", err
	}
	session, err := c.ensureSession()
	if err != nil {
		return "", err
	}

	replyCh := make(chan discussionTurnReply, 1)
	ttsTracker := newTTSTurnTracker()
	options := llmResponseChannelOptions{
		onTTSPlaybackStart: c.newInjectedSpeechStartHook(),
		discussionTurn:     true,
		ttsTracker:         ttsTracker,
		onLLMTurnReply: func(text string, err error) {
			select {
			case replyCh <- discussionTurnReply{text: strings.TrimSpace(text), err: err}:
			default:
			}
		},
	}
	if err := session.AddAsrResultToQueueWithOptions(message, nil, options); err != nil {
		return "", err
	}

	timeout := discussionTurnTimeout()
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case reply := <-replyCh:
		if drainErr := ttsTracker.Wait(waitCtx); drainErr != nil {
			log.Warnf("设备 %s 讨论发言等待 TTS 收尾失败: %v", c.DeviceID, drainErr)
		}
		return reply.text, reply.err
	case <-c.ctx.Done():
		return "", c.ctx.Err()
	case <-waitCtx.Done():
		if waitCtx.Err() == context.DeadlineExceeded {
			return "", fmt.Errorf("讨论发言等待超时: %s", timeout)
		}
		return "", waitCtx.Err()
	}
}

func discussionTurnTimeout() time.Duration {
	seconds := viper.GetInt("discussion.turn_timeout_seconds")
	if seconds <= 0 {
		return defaultDiscussionTurnTimeout
	}
	return time.Duration(seconds) * time.Second
}

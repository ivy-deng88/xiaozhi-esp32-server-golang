package chat

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/cloudwego/eino/schema"
	"github.com/spf13/viper"

	log "xiaozhi-esp32-server-golang/logger"
)

const defaultDiscussionTurnTimeout = 90 * time.Second

type discussionTurnReply struct {
	text      string
	emotion   string
	intensity int
	err       error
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
	text, _, _, err := c.TalkWithEmotion(ctx, message)
	return text, err
}

// TalkWithEmotion 与 Talk 相同，但额外返回本轮回复解析出的情绪标记
// （无标记时 emotion 为空）。发言设备自身已通过 llm 消息收到情绪事件；
// 本返回值供讨论编排把情绪随 peer 事件带给听众设备。
func (c *ChatManager) TalkWithEmotion(ctx context.Context, message string) (string, string, int, error) {
	if c == nil {
		return "", "", 0, fmt.Errorf("chat manager is nil")
	}
	message = strings.TrimSpace(message)
	if message == "" {
		return "", "", 0, fmt.Errorf("discussion message is empty")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	c.cancelRetainedSessionCleanup("discussion_talk")
	if err := c.prepareSpeakPathForInjectedSpeech("多人讨论发言", true); err != nil {
		return "", "", 0, err
	}
	session, err := c.ensureSession()
	if err != nil {
		return "", "", 0, err
	}

	replyCh := make(chan discussionTurnReply, 1)
	emotionCh := make(chan discussionTurnReply, 1)
	ttsTracker := newTTSTurnTracker()
	options := llmResponseChannelOptions{
		onTTSPlaybackStart: c.newInjectedSpeechStartHook(),
		discussionTurn:     true,
		ttsTracker:         ttsTracker,
		onLLMEmotion: func(emotion string, intensity int) {
			select {
			case emotionCh <- discussionTurnReply{emotion: emotion, intensity: intensity}:
			default:
			}
		},
		onLLMTurnReply: func(text string, err error) {
			reply := discussionTurnReply{text: strings.TrimSpace(text), err: err}
			select {
			case captured := <-emotionCh:
				reply.emotion = captured.emotion
				reply.intensity = captured.intensity
			default:
			}
			select {
			case replyCh <- reply:
			default:
			}
		},
	}
	if err := session.AddAsrResultToQueueWithOptions(message, nil, options); err != nil {
		return "", "", 0, err
	}

	timeout := discussionTurnTimeout()
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	select {
	case reply := <-replyCh:
		if drainErr := ttsTracker.Wait(waitCtx); drainErr != nil {
			log.Warnf("设备 %s 讨论发言等待 TTS 收尾失败: %v", c.DeviceID, drainErr)
		}
		return reply.text, reply.emotion, reply.intensity, reply.err
	case <-c.ctx.Done():
		return "", "", 0, c.ctx.Err()
	case <-waitCtx.Done():
		if waitCtx.Err() == context.DeadlineExceeded {
			return "", "", 0, fmt.Errorf("讨论发言等待超时: %s", timeout)
		}
		return "", "", 0, waitCtx.Err()
	}
}

// CanDiscussionPregenerate 报告本会话能否被讨论编排提前预生成下一轮发言。
// 实时多模态会话不走本地 LLM/TTS 队列，不适用预生成+压制这套机制。
func (c *ChatManager) CanDiscussionPregenerate() bool {
	session := c.GetSession()
	return session != nil && !session.isRealtimeAudio()
}

// SetDiscussionPlaybackHoldUntil 把本会话下一轮 TTS 的出声时刻压到 at 之后。
// 预生成启动前由编排层设置，生成在后台进行、音频在截止时间后才开始合成。
func (c *ChatManager) SetDiscussionPlaybackHoldUntil(at time.Time) bool {
	session := c.GetSession()
	if session == nil || session.ttsManager == nil || session.isRealtimeAudio() {
		return false
	}
	session.ttsManager.SetPlaybackHoldUntil(at)
	return true
}

// ClearDiscussionPlaybackHold 清除出声压制（讨论停止时调用，避免残留截止时间
// 拖住停止后的正常对话首轮合成；即便不清，截止时间过期后也会自动失效）。
func (c *ChatManager) ClearDiscussionPlaybackHold() {
	session := c.GetSession()
	if session == nil || session.ttsManager == nil {
		return
	}
	session.ttsManager.SetPlaybackHoldUntil(time.Time{})
}

// AddDiscussionSummaryToHistory 把一场讨论的总结记录写回本设备内存对话历史。
// 讨论中对方的发言原本只以 peer 事件展示、不进本机历史，结束后问「讨论了
// 什么」会答不上来；编排层在结束时注入这条总结。与普通消息不同，它只进
// 内存、不落库：服务端重启后失效，普通对话历史仍按原有机制持久化。
// 历史长度由 ClientState.AddMessage 的上限统一控制。
func (c *ChatManager) AddDiscussionSummaryToHistory(summary string) {
	session := c.GetSession()
	if session == nil || session.IsClosing() {
		return
	}
	session.clientState.AddMessage(&schema.Message{Role: schema.User, Content: summary})
}

func discussionTurnTimeout() time.Duration {
	seconds := viper.GetInt("discussion.turn_timeout_seconds")
	if seconds <= 0 {
		return defaultDiscussionTurnTimeout
	}
	return time.Duration(seconds) * time.Second
}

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

	if session.isRealtimeAudio() {
		// 多模态实时会话：不跑本地 LLM/TTS 流水线，把该轮发言以文本注入
		// 云端会话，等模型说完后拿 transcript 和情绪回来，上行在讨论期间
		// 由 FeedAudio 门控（见 uplinkGated），不依赖麦克风。
		timeout := discussionTurnTimeout()
		waitCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		text, emotion, intensity, speakErr := session.realtimeAudio.SpeakPrompt(waitCtx, message)
		if speakErr != nil {
			if waitCtx.Err() == context.DeadlineExceeded && ctx.Err() == nil {
				return "", "", 0, fmt.Errorf("讨论发言等待超时: %s", timeout)
			}
			return "", "", 0, speakErr
		}
		return text, emotion, intensity, nil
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
		// ttsTracker 只等到合成入队完成，发送端可能还有尾帧没发（2100ms
		// 提前量节奏在走）。再等到 tts stop 真正下发才返回，否则下一轮
		// 注入会和本轮尾音在对面设备上叠在一起（实测第一轮因此重叠）。
		waitTtsSenderDrained(waitCtx, session)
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

// waitTtsSenderDrained 等待发送端把本轮 TTS 音频发完（ttsActive 落回 false）。
// 发送端 finishTtsStop 后 ttsActive=false；无音频的轮次直接通过。
func waitTtsSenderDrained(ctx context.Context, session *ChatSession) {
	if session == nil || session.ttsManager == nil {
		return
	}
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for session.ttsManager.ttsActive.Load() {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func discussionTurnTimeout() time.Duration {
	seconds := viper.GetInt("discussion.turn_timeout_seconds")
	if seconds <= 0 {
		return defaultDiscussionTurnTimeout
	}
	return time.Duration(seconds) * time.Second
}

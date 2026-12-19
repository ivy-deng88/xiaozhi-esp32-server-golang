package chat

import (
	"context"
	"errors"
	"fmt"
	"math/rand"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cloudwego/eino/components/tool"
	"github.com/cloudwego/eino/schema"
	"github.com/spf13/viper"

	. "xiaozhi-esp32-server-golang/internal/data/client"
	"xiaozhi-esp32-server-golang/internal/data/history"
	. "xiaozhi-esp32-server-golang/internal/data/msg"
	chathooks "xiaozhi-esp32-server-golang/internal/domain/chat/hooks"
	"xiaozhi-esp32-server-golang/internal/domain/chat/streamtransform"
	user_config "xiaozhi-esp32-server-golang/internal/domain/config"
	"xiaozhi-esp32-server-golang/internal/domain/config/types"
	"xiaozhi-esp32-server-golang/internal/domain/eventbus"
	"xiaozhi-esp32-server-golang/internal/domain/llm"
	llm_common "xiaozhi-esp32-server-golang/internal/domain/llm/common"
	"xiaozhi-esp32-server-golang/internal/domain/mcp"
	"xiaozhi-esp32-server-golang/internal/domain/memory"
	"xiaozhi-esp32-server-golang/internal/domain/memory/llm_memory"
	"xiaozhi-esp32-server-golang/internal/domain/openclaw"
	"xiaozhi-esp32-server-golang/internal/domain/speaker"
	"xiaozhi-esp32-server-golang/internal/util"
	log "xiaozhi-esp32-server-golang/logger"
)

type AsrResponseChannelItem struct {
	ctx           context.Context
	text          string
	speakerResult *speaker.IdentifyResult
}

const detectLLMDebounceDuration = 300 * time.Millisecond

type detectAction string

const (
	detectActionSilent  detectAction = "silent"
	detectActionWelcome detectAction = "welcome"
	detectActionLLM     detectAction = "llm"
)

type welcomePlaybackResult struct {
	natural bool
}

const (
	chatSessionCloseReasonManagerShutdown     = "manager_shutdown"
	chatSessionCloseReasonExplicitExit        = "explicit_exit"
	chatSessionCloseReasonFatalError          = "fatal_error"
	chatSessionCloseReasonAudioIdleTimeout    = "audio_idle_timeout"
	chatSessionCloseReasonRetainedIdleTimeout = "retained_idle_timeout"
)

type ChatSession struct {
	clientState     *ClientState
	asrManager      *ASRManager
	ttsManager      *TTSManager
	llmManager      *LLMManager
	speakerManager  *SpeakerManager
	mediaPlayer     *SessionMediaPlayer
	realtimeAudio   *realtimeAudioSession
	serverTransport *ServerTransport

	ctx    context.Context
	cancel context.CancelFunc

	chatTextQueue *util.Queue[AsrResponseChannelItem]

	// 声纹识别结果暂存（带锁保护）
	speakerResultMu        sync.RWMutex
	pendingSpeakerResult   *speaker.IdentifyResult
	speakerResultReady     chan struct{} // 仅用于通知就绪，不传数据
	turnSpeakerInterrupted atomic.Bool
	// 本轮是否已经因为 ASR 文本触发过打断，避免重复取消新建的 LLM/TTS 上下文
	turnAsrInterruptDone atomic.Bool
	// 最近一次由暂停词触发打断的时间。暂停词所在的那句话还会以 final 形式
	// 再回来一次，紧跟着的这段尾音不能再开一轮回答。
	lastInterruptAtMs atomic.Int64
	// goodbye 播报期间置位。realtime 模式下设备播报时上行仍然开着， goodbye
	// 的回声会被采回去并被 ASR 识别成一句完整的话；实测 2026-12-12，服务端
	// 正在播“好的，再见！期待下次与您聊天～”时，ASR 从回声里识别出
	// “好的，再见”，命中退出词白名单，反过来把自己的 goodbye 打断
	// （日志：发送再见语失败: TTS 处理上下文已取消）。播放 goodbye 时设备
	// 已经在准备断连，此时不响应任何打断。
	speakingGoodbye atomic.Bool

	vadLoopStarted              bool
	listenStartSeq              atomic.Uint64
	realtimeListenSessionActive atomic.Bool

	// 未激活设备高频触发时，短时间内复用最近一次“未激活”判定，避免频繁打接口。
	activationCheckMu     sync.Mutex
	lastActivationFalseAt time.Time

	// Close 保护，防止多次关闭
	closeOnce sync.Once
	closing   atomic.Bool

	// stopSpeaking 保护，防止与 AddAsrResultToQueue/HandleWelcome 并发冲突
	stopSpeakingMu sync.Mutex

	welcomePlaybackMu     sync.Mutex
	welcomePlaybackDoneCh chan welcomePlaybackResult

	detectLLMDebounceMu    sync.Mutex
	detectLLMDebounceTimer *time.Timer

	openClawStreamMu sync.Mutex
	openClawStreams  map[string]chan llm_common.LLMResponseStruct

	openClawWarmupMu sync.Mutex
	openClawWarmup   *openClawWarmupTask

	hookHub      *chathooks.Hub
	closeHandler func(session *ChatSession, reason string)

	userTextInterceptor   UserTextInterceptor
	discussionStopHandler DiscussionStopHandler
	peerTtsTextsProvider  PeerTtsTextsProvider
	discussionActive      func() bool
}

type ChatSessionOption func(*ChatSession)

func WithChatSessionCloseHandler(handler func(session *ChatSession, reason string)) ChatSessionOption {
	return func(s *ChatSession) {
		s.closeHandler = handler
	}
}

func WithChatSessionUserTextInterceptor(interceptor UserTextInterceptor) ChatSessionOption {
	return func(s *ChatSession) {
		s.userTextInterceptor = interceptor
	}
}

func WithChatSessionDiscussionStopHandler(handler DiscussionStopHandler) ChatSessionOption {
	return func(s *ChatSession) {
		s.discussionStopHandler = handler
	}
}

func WithChatSessionDiscussionActive(active func() bool) ChatSessionOption {
	return func(s *ChatSession) {
		s.discussionActive = active
	}
}

func WithChatSessionPeerTtsTextsProvider(provider PeerTtsTextsProvider) ChatSessionOption {
	return func(s *ChatSession) {
		s.peerTtsTextsProvider = provider
	}
}

func NewChatSession(clientState *ClientState, serverTransport *ServerTransport, hookHub *chathooks.Hub, transformRegistry *streamtransform.Registry, opts ...ChatSessionOption) *ChatSession {
	s := &ChatSession{
		clientState:        clientState,
		serverTransport:    serverTransport,
		chatTextQueue:      util.NewQueue[AsrResponseChannelItem](10),
		speakerResultReady: make(chan struct{}, 1), // 缓冲为1，避免阻塞
		openClawStreams:    make(map[string]chan llm_common.LLMResponseStruct),
		hookHub:            hookHub,
	}
	for _, opt := range opts {
		opt(s)
	}

	s.asrManager = NewASRManager(clientState, serverTransport)
	s.asrManager.session = s // 设置 session 引用
	s.ttsManager = NewTTSManager(clientState, serverTransport, s)
	s.mediaPlayer = NewSessionMediaPlayer(s)
	s.llmManager = NewLLMManager(clientState, serverTransport, s.ttsManager, s, transformRegistry)

	clientState.OnVoiceSilenceMetricCallback = func(ctx context.Context, ts int64) {
		s.TraceVoiceSilence(ctx, ts)
	}

	// 如果启用声纹识别，创建声纹管理器
	if clientState.IsSpeakerEnabled() {
		// 从系统配置（viper）获取声纹服务地址
		baseURL := viper.GetString("voice_identify.base_url")
		if baseURL != "" {
			// 设置服务地址和阈值到配置中
			speakerConfig := map[string]interface{}{
				"base_url": baseURL,
			}
			// 读取阈值配置，如果未配置则使用默认值 0.6
			if viper.IsSet("voice_identify.threshold") {
				threshold := viper.GetFloat64("voice_identify.threshold")
				speakerConfig["threshold"] = threshold
			}

			provider, err := speaker.GetSpeakerProvider(speakerConfig)
			if err != nil {
				log.Warnf("创建声纹识别提供者失败: %v", err)
			} else {
				clientState.SpeakerProvider = provider
				s.speakerManager = NewSpeakerManager(provider)
				log.Debugf("设备 %s 启用声纹识别", clientState.DeviceID)

				// 设置异步获取声纹结果的回调
				clientState.OnVoiceSilenceSpeakerCallback = func(ctx context.Context) {
					log.Debugf("[声纹识别] OnVoiceSilenceSpeakerCallback 被调用, deviceID: %s", clientState.DeviceID)

					// 异步获取声纹结果
					go func() {
						log.Debugf("[声纹识别] 开始异步获取声纹识别结果, deviceID: %s", clientState.DeviceID)

						// 检查 speakerManager 是否激活
						if !s.speakerManager.IsActive() {
							//log.Warnf("[声纹识别] speakerManager 未激活，无法获取识别结果")
							return
						}
						// 清空之前的结果
						s.speakerResultMu.Lock()
						oldResult := s.pendingSpeakerResult
						s.pendingSpeakerResult = nil
						s.speakerResultMu.Unlock()
						if oldResult != nil {
							log.Debugf("[声纹识别] 清空之前的识别结果: identified=%v, speaker_id=%s", oldResult.Identified, oldResult.SpeakerID)
						}

						// 清空就绪通知（非阻塞）
						select {
						case <-s.speakerResultReady:
							log.Debugf("[声纹识别] 清空就绪通知通道")
						default:
							log.Debugf("[声纹识别] 就绪通知通道已为空")
						}

						result, err := s.speakerManager.FinishAndIdentify(ctx)
						if err != nil {
							log.Warnf("[声纹识别] 获取声纹识别结果失败: %v, deviceID: %s", err, clientState.DeviceID)
							// 声纹识别失败不影响主流程，存储 nil 结果
							s.speakerResultMu.Lock()
							s.pendingSpeakerResult = nil
							s.speakerResultMu.Unlock()
							log.Debugf("[声纹识别] 已存储 nil 结果（识别失败）")
						} else if result != nil && result.Identified {
							log.Infof("[声纹识别] 识别到说话人: %s (置信度: %.4f, 阈值: %.4f), deviceID: %s",
								result.SpeakerName, result.Confidence, result.Threshold, clientState.DeviceID)
							log.Debugf("[声纹识别] 识别结果详情: speaker_id=%s, speaker_name=%s, confidence=%.4f, threshold=%.4f",
								result.SpeakerID, result.SpeakerName, result.Confidence, result.Threshold)
							s.speakerResultMu.Lock()
							s.pendingSpeakerResult = result
							s.speakerResultMu.Unlock()
							log.Debugf("[声纹识别] 已存储识别结果（已识别）")
						} else {
							// 未识别到说话人，也存储结果
							if result != nil {
								log.Debugf("[声纹识别] 未识别到说话人: identified=%v, confidence=%.4f, threshold=%.4f, deviceID: %s",
									result.Identified, result.Confidence, result.Threshold, clientState.DeviceID)
							} else {
								log.Debugf("[声纹识别] 识别结果为 nil, deviceID: %s", clientState.DeviceID)
							}
							s.speakerResultMu.Lock()
							s.pendingSpeakerResult = result
							s.speakerResultMu.Unlock()
							log.Debugf("[声纹识别] 已存储识别结果（未识别）")
						}

						// 通知结果就绪
						select {
						case s.speakerResultReady <- struct{}{}:
							log.Debugf("[声纹识别] 已发送结果就绪通知, deviceID: %s", clientState.DeviceID)
						default:
							log.Warnf("[声纹识别] 结果就绪通知通道已满，无法发送通知, deviceID: %s", clientState.DeviceID)
						}
					}()
				}
			}
		}
	}

	// 设置 ASR 文本更新回调（首次文本以及后续文本增长都会触发）
	firstTextTraced := atomic.Bool{}
	clientState.OnAsrFirstTextCallback = func(text string, isFinal bool) {
		clientState.Asr.MarkTextReceived()
		clientState.ClearAudioIdleTimeoutPending()
		clientState.PauseAudioIdleWindow(time.Now())
		if firstTextTraced.CompareAndSwap(false, true) {
			log.Debugf("ASR首次返回字符: device=%s, text=%s, isFinal=%v", clientState.DeviceID, text, isFinal)
			clientState.MarkAsrFirstText()
			s.TraceAsrFirstText(clientState.Ctx, time.Now().UnixMilli())
		}
		if clientState.IsRealTime() {
			realtimeMode := viper.GetInt("chat.realtime_mode")
			// goodbye 播报期不打断：设备此时已在准备断连，而播报回声会被
			// ASR 识别成退出词反过来掐掉 goodbye（实测 2026-12-12）。
			if s.isSpeakingGoodbye() {
				return
			}
			// mode 4：ASR 文本打断
			// mode 5：VAD 语音起点打断 + ASR 文本打断（两者都只在有输出时触发）
			if realtimeMode != 4 && realtimeMode != 5 {
				return
			}
			// 本轮已经打断过一次就不再重复打断，避免反复取消新建的 LLM/TTS 上下文。
			if s.turnAsrInterruptDone.Load() {
				return
			}
			// 播报过程中只有明确的暂停/切换指令能打断。之前是“只要 ASR 识别出
			// 一段不像播报内容的话就打断”，回声随机凑出来的片段（"掏钱这不行"、
			// "您可能把玻璃的"）也会把故事切成半句；改成白名单后这类误打断不再存在。
			// 这里不再先跑回声文本过滤：故事里常出现“停下来”，先做相似度判定会把
			// 用户说的“停”直接当成回声丢掉。
			trimmedText := strings.TrimSpace(text)
			// 上行里混着播报回声时，ASR 会把"机器人说过的话 + 用户插话"连成一句。
			// 先剥掉开头的播报内容，再判断用户这部分是不是暂停指令。
			spokenText := trimmedText
			if recent := s.clientState.GetRecentTtsTexts(); len(recent) > 0 {
				if stripped := stripKnownTtsPrefix(trimmedText, recent); stripped != "" {
					spokenText = stripped
				}
			}
			if !s.isInterruptPhrase(spokenText) {
				log.Debugf("设备 %s ASR 文本不含暂停指令，跳过打断: %q", clientState.DeviceID, trimmedText)
				return
			}
			if s.isRealtimeMcpAudioGateActive() {
				log.Debugf("设备 %s realtime媒体播放门控激活，跳过ASR文本打断: text=%s", clientState.DeviceID, text)
				return
			}
			if !s.isAssistantOutputActive() {
				log.Debugf("设备 %s 当前没有进行中的 LLM/TTS 输出，跳过ASR文本打断: text=%s", clientState.DeviceID, text)
				return
			}
			if !s.turnAsrInterruptDone.CompareAndSwap(false, true) {
				return
			}
			log.Infof("设备 %s ASR 文本触发打断: mode=%d text=%q", clientState.DeviceID, realtimeMode, trimmedText)
			s.markInterruptNow()
			s.StopAssistantOutputAfterAsrWithReason(true, "ChatSession.OnAsrFirstTextCallback realtime ASR text interrupt")
		}
	}

	return s
}

func (s *ChatSession) Start(pctx context.Context) error {
	s.ctx, s.cancel = context.WithCancel(pctx)

	if s.clientState.InputAudioFormat.SampleRate <= 0 || s.clientState.InputAudioFormat.Channels <= 0 {
		return fmt.Errorf("输入音频格式未初始化，请先完成 hello 握手")
	}
	if s.isRealtimeAudio() {
		if err := s.InitMemory(); err != nil {
			return err
		}
		if err := s.initHistoryMessages(); err != nil {
			log.Warnf("初始化 realtime 对话历史失败: %v", err)
		}
		realtimeSession, err := newRealtimeAudioSession(s)
		if err != nil {
			return err
		}
		s.realtimeAudio = realtimeSession
		if err := realtimeSession.Start(s.ctx); err != nil {
			realtimeSession.Close()
			return err
		}
		go s.ttsManager.Start(s.ctx)
		return nil
	}

	err := s.InitAsrLlmTts()
	if err != nil {
		log.Errorf("初始化ASR/LLM/TTS失败: %v", err)
		return err
	}

	// 异步加载历史消息，不阻塞会话启动
	go func() {
		err := s.initHistoryMessages()
		if err != nil {
			log.Errorf("初始化对话历史失败: %v", err)
		}
	}()

	if !s.vadLoopStarted {
		// Session 级 idle watchdog 需要独立于单次 ASR loop 生命周期存在，
		// 这样 auto 模式在一轮成功结束后仍能继续统计连接空闲时间。
		go s.asrManager.runAudioIdleTimeoutWatchdog(s.ctx)
		s.asrManager.ProcessVadAudio(s.ctx)
		s.vadLoopStarted = true
	}

	go s.processChatText(s.ctx)  //处理 asr后 的对话消息
	go s.llmManager.Start(s.ctx) //处理 llm后 的一系列返回消息
	go s.ttsManager.Start(s.ctx) //处理 tts的 消息队列
	if s.mediaPlayer != nil {
		s.mediaPlayer.AttachSession()
	}

	return nil
}

// 初始化历史对话记录到内存中
func (s *ChatSession) initHistoryMessages() error {
	var historyMessages []*schema.Message
	var err error

	if s.clientState.GetMemoryMode() == MemoryModeNone {
		log.Debugf("设备 %s 记忆模式=none，跳过历史消息加载", s.clientState.DeviceID)
		return nil
	}

	// 根据配置选择数据源（无优先级关系，直接选择）
	useRedis := s.shouldUseRedis()
	useManager := s.shouldUseManager()

	// 验证必要字段：DeviceID 不能为空
	if s.clientState.DeviceID == "" {
		log.Debugf("DeviceID 为空，跳过历史消息加载（可能在 hello 消息之前调用）")
		return nil
	}

	// 根据配置选择数据源（无优先级关系，直接选择）
	if useRedis {
		// 从 Redis 加载
		historyMessages, err = llm_memory.Get().GetMessages(
			s.ctx,
			s.clientState.DeviceID,
			s.clientState.AgentID,
			20)
		if err != nil {
			log.Warnf("从 Redis 加载历史消息失败: %v", err)
			return err
		}
		log.Infof("从 Redis 加载了 %d 条历史消息", len(historyMessages))
	} else if useManager {
		// 从 Manager 加载
		historyMessages, err = s.loadFromManager()
		if err != nil {
			log.Warnf("从 Manager 加载历史消息失败: %v", err)
			return err
		}
		log.Infof("从 Manager 加载了 %d 条历史消息", len(historyMessages))
	} else {
		// 两个数据源都未配置，不加载历史消息
		log.Debugf("Redis 和 Manager 都未配置，跳过历史消息加载")
		return nil
	}

	if len(historyMessages) > 0 {
		s.clientState.InitMessages(historyMessages)
		log.Infof("成功加载 %d 条历史消息", len(historyMessages))
	} else {
		log.Debugf("未加载到历史消息（可能没有历史记录）")
	}

	return nil
}

// shouldUseRedis 判断是否使用 Redis 作为数据源
func (s *ChatSession) shouldUseRedis() bool {
	// 根据 config_provider.type 判断
	providerType := viper.GetString("config_provider.type")
	return providerType == "redis"
}

// shouldUseManager 判断是否使用 Manager 作为数据源
func (s *ChatSession) shouldUseManager() bool {
	// 根据 config_provider.type 判断
	providerType := viper.GetString("config_provider.type")
	return providerType == "manager"
}

// loadFromManager 从 Manager 数据库加载历史消息
func (s *ChatSession) loadFromManager() ([]*schema.Message, error) {
	// 创建 HistoryClient
	historyCfg := history.HistoryClientConfig{
		BaseURL:   util.GetBackendURL(),
		AuthToken: util.GetManagerAuthToken(),
		Timeout:   viper.GetDuration("manager.history_timeout"),
		Enabled:   true,
	}
	client := history.NewHistoryClient(historyCfg)

	if s.clientState.DeviceID == "" || s.clientState.AgentID == "" {
		return []*schema.Message{}, nil
	}

	req := &history.GetMessagesRequest{
		DeviceID:  s.clientState.DeviceID,
		AgentID:   s.clientState.AgentID,
		SessionID: s.clientState.SessionID,
		Limit:     20,
	}

	resp, err := client.GetMessages(s.ctx, req)
	if err != nil {
		return nil, err
	}

	// 转换为 schema.Message 格式
	messages := make([]*schema.Message, 0, len(resp.Messages))
	for _, item := range resp.Messages {
		var msg *schema.Message
		switch item.Role {
		case "user":
			msg = schema.UserMessage(item.Content)
		case "assistant":
			msg = schema.AssistantMessage(item.Content, item.ToolCalls)
		case "tool":
			msg = schema.ToolMessage(item.Content, item.ToolCallID)
		case "system":
			msg = schema.SystemMessage(item.Content)
		default:
			log.Warnf("未知的消息角色: %s", item.Role)
			continue
		}

		messages = append(messages, msg)
	}

	for _, msg := range messages {
		log.Debugf("历史消息: %+v", msg)
	}

	return messages, nil
}

// 在mqtt 收到type: listen, state: start后进行
func (c *ChatSession) InitAsrLlmTts() error {
	//初始化asr结构
	c.clientState.InitAsr()
	return c.InitMemory()
}

func (c *ChatSession) InitMemory() error {
	// 初始化memory（memory不在资源池中）
	memoryMode := c.clientState.GetMemoryMode()
	memoryConfig := c.clientState.DeviceConfig.Memory
	memoryType := memory.MemoryType(memoryConfig.Provider)
	if memoryMode != MemoryModeLong {
		memoryType = memory.MemoryTypeNone
	}

	memoryProvider, err := memory.GetProvider(memoryType, memoryConfig.Config)
	if err != nil {
		return fmt.Errorf("创建 Memory 提供者失败: %v", err)
	}
	c.clientState.MemoryProvider = memoryProvider

	if memoryMode == MemoryModeLong {
		// 初始化memory context（仅长记忆模式）
		context, err := memoryProvider.GetContext(c.ctx, c.clientState.GetDeviceIDOrAgentID(), 500)
		if err != nil {
			log.Warnf("初始化memory context失败: %v", err)
		}
		c.clientState.MemoryContext = context
	} else {
		c.clientState.MemoryContext = ""
	}

	return nil
}

// HandleAudioMessage 处理音频消息
func (c *ChatSession) HandleAudioMessage(data []byte) bool {
	if c.isRealtimeAudio() {
		return c.realtimeAudio != nil && c.realtimeAudio.FeedAudio(data)
	}
	select {
	case c.clientState.OpusAudioBuffer <- data:
		return true
	default:
		log.Warnf("音频缓冲区已满, 丢弃音频数据")
	}
	return false
}

// handleListenMessage 处理监听消息
func (s *ChatSession) HandleListenMessage(msg *ClientMessage) error {
	// 根据状态处理
	var err error
	switch msg.State {
	case MessageStateStart:
		err = s.HandleListenStart(msg)
	case MessageStateStop:
		err = s.HandleListenStop()
	case MessageStateDetect:
		err = s.HandleListenDetect(msg)
	}
	if err != nil {
		return err
	}

	// 记录日志
	log.Infof("设备 %s 更新音频监听状态: %s", msg.DeviceID, msg.State)
	return nil
}

func (s *ChatSession) beginListenStart() uint64 {
	startSeq := s.listenStartSeq.Add(1)
	if s.clientState.IsRealTime() {
		s.realtimeListenSessionActive.Store(true)
	}
	s.clientState.SetListenPhase(ListenPhaseStarting)
	return startSeq
}

func (s *ChatSession) invalidateListenStart() {
	s.listenStartSeq.Add(1)
	s.realtimeListenSessionActive.Store(false)
	s.clientState.SetListenPhase(ListenPhaseIdle)
}

func (s *ChatSession) isCurrentListenStart(startSeq uint64) bool {
	return startSeq == s.listenStartSeq.Load()
}

func (s *ChatSession) isRealtimeListenSessionActive() bool {
	return s.realtimeListenSessionActive.Load()
}

func (s *ChatSession) shouldIgnoreListenStartError(startSeq uint64, ctx context.Context, err error) bool {
	if !s.isCurrentListenStart(startSeq) {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	if s.clientState.Ctx.Err() != nil {
		return true
	}
	return errors.Is(err, context.Canceled)
}

func (s *ChatSession) shouldIgnoreAsrLoopError(startSeq uint64, ctx context.Context, err error) bool {
	if !s.isCurrentListenStart(startSeq) {
		return true
	}
	if ctx != nil && ctx.Err() != nil {
		return true
	}
	if s.clientState.Ctx.Err() != nil {
		return true
	}
	return errors.Is(err, context.Canceled)
}

func isAutoListenActive(state *ClientState) bool {
	if state == nil || state.ListenMode != "auto" {
		return false
	}
	phase := state.GetListenPhase()
	return phase == ListenPhaseStarting || phase == ListenPhaseListening
}

func shouldIgnoreListenStartDuringWelcome(mode string, welcomePlaying bool) bool {
	return mode != "realtime" && welcomePlaying
}

func shouldWaitRealtimeListenStartDuringWelcome(mode string, welcomePlaying bool) bool {
	return false
}

func shouldInterruptOutputOnListenStart(mode string, welcomePlaying bool) bool {
	if mode == "realtime" && welcomePlaying {
		return false
	}
	return true
}

func completeWelcomePlaybackWaitCh(ch chan welcomePlaybackResult, natural bool) {
	if ch == nil {
		return
	}
	select {
	case ch <- welcomePlaybackResult{natural: natural}:
	default:
	}
	close(ch)
}

func (s *ChatSession) beginWelcomePlaybackWait() {
	if s == nil {
		return
	}

	s.welcomePlaybackMu.Lock()
	staleCh := s.welcomePlaybackDoneCh
	s.welcomePlaybackDoneCh = make(chan welcomePlaybackResult, 1)
	s.welcomePlaybackMu.Unlock()

	if staleCh != nil {
		completeWelcomePlaybackWaitCh(staleCh, false)
	}
}

func (s *ChatSession) completeWelcomePlaybackWait(natural bool) {
	if s == nil {
		return
	}

	s.welcomePlaybackMu.Lock()
	ch := s.welcomePlaybackDoneCh
	s.welcomePlaybackDoneCh = nil
	s.welcomePlaybackMu.Unlock()

	completeWelcomePlaybackWaitCh(ch, natural)
}

func (s *ChatSession) currentWelcomePlaybackWaitCh() <-chan welcomePlaybackResult {
	if s == nil {
		return nil
	}

	s.welcomePlaybackMu.Lock()
	ch := s.welcomePlaybackDoneCh
	s.welcomePlaybackMu.Unlock()
	return ch
}

func (s *ChatSession) waitForWelcomePlaybackCompletion() bool {
	if s == nil {
		return true
	}

	doneCh := s.currentWelcomePlaybackWaitCh()
	if doneCh == nil {
		return true
	}

	var sessionDone <-chan struct{}
	if s.ctx != nil {
		sessionDone = s.ctx.Done()
	}

	log.Infof("设备 %s realtime listen start 等待欢迎语 TTS 结束", s.clientState.DeviceID)

	select {
	case result, ok := <-doneCh:
		if !ok {
			log.Infof("设备 %s 欢迎语等待通道已关闭，取消 realtime listen start", s.clientState.DeviceID)
			return false
		}
		if !result.natural {
			log.Infof("设备 %s 欢迎语被打断，取消本次 realtime listen start", s.clientState.DeviceID)
			return false
		}
		log.Infof("设备 %s 欢迎语播放完成，继续 realtime listen start", s.clientState.DeviceID)
		return true
	case <-s.clientState.Ctx.Done():
		log.Debugf("设备 %s client ctx 已取消，终止 realtime listen start 等待", s.clientState.DeviceID)
		return false
	case <-sessionDone:
		log.Debugf("设备 %s session ctx 已取消，终止 realtime listen start 等待", s.clientState.DeviceID)
		return false
	}
}

func resolveDetectAction(text string, enableGreeting bool, welcomeAlreadySpoken bool, autoListenActive bool) detectAction {
	if text == "" {
		return detectActionSilent
	}
	if enableGreeting && isWakeupWord(text) {
		if !welcomeAlreadySpoken {
			return detectActionWelcome
		}
		if autoListenActive {
			return detectActionSilent
		}
		return detectActionLLM
	}
	return detectActionLLM
}

func (s *ChatSession) cancelPendingDetectLLM() {
	if s == nil {
		return
	}

	s.detectLLMDebounceMu.Lock()
	timer := s.detectLLMDebounceTimer
	s.detectLLMDebounceTimer = nil
	s.detectLLMDebounceMu.Unlock()

	if timer != nil {
		timer.Stop()
	}
}

func (s *ChatSession) scheduleDetectLLM(text string) {
	if s == nil {
		return
	}

	text = strings.TrimSpace(text)
	if text == "" {
		return
	}

	s.cancelPendingDetectLLM()

	var timer *time.Timer
	timer = time.AfterFunc(detectLLMDebounceDuration, func() {
		s.detectLLMDebounceMu.Lock()
		if s.detectLLMDebounceTimer != timer {
			s.detectLLMDebounceMu.Unlock()
			return
		}
		s.detectLLMDebounceTimer = nil
		s.detectLLMDebounceMu.Unlock()

		if s.IsClosing() || s.clientState == nil {
			return
		}
		if s.clientState.Ctx != nil && s.clientState.Ctx.Err() != nil {
			return
		}

		if phase := s.clientState.GetListenPhase(); phase != ListenPhaseIdle {
			log.Debugf("Detect LLM debounce skipped because listen phase=%s", phase)
			return
		}

		if err := s.AddAsrResultToQueue(text, nil); err != nil {
			log.Errorf("Detect LLM debounce enqueue failed: %v", err)
		}
	})

	s.detectLLMDebounceMu.Lock()
	s.detectLLMDebounceTimer = timer
	s.detectLLMDebounceMu.Unlock()
}

func (s *ChatSession) HandleListenDetect(msg *ClientMessage) error {
	if s.isDiscussionActive() {
		// listen detect 只由固件本地唤醒词检测发出（或板载按键模拟唤醒），
		// 讨论模式下收到它就是用户在主动接管：立刻停掉讨论，而不是等
		// 用户再隔着其他机器人的 TTS 把「停止讨论」完整喊进 ASR final。
		// 无唤醒词文本的 detect 不处理，保持原有忽略行为。
		if strings.TrimSpace(msg.Text) != "" && s.stopDiscussionForIntervention(msg.DeviceID, "wake_detect") {
			log.Infof("设备 %s 讨论模式唤醒停止讨论: %q", msg.DeviceID, openClawLogSnippet(msg.Text, 32))
			return nil
		}
		log.Debugf("设备 %s 讨论模式忽略 listen detect: %q", msg.DeviceID, openClawLogSnippet(msg.Text, 32))
		return nil
	}

	// 新的 detect 到来时，先取消上一条尚未触发的 detect->LLM debounce，
	// 避免旧前导文本在稍后被重复送入 LLM 队列。
	s.cancelPendingDetectLLM()

	// 检查设备激活状态
	isActivated, err := s.CheckDeviceActivated()
	if err != nil {
		log.Errorf("检查设备激活状态失败: %v", err)
		return err
	}
	if !isActivated {
		return nil
	}

	// 先拿“本条 detect 到来前”的命令历史快照，再记录当前 detect，
	// 这样后续日志里看到的 history 才是上一条命令，而不是当前这条 detect 自己。
	now := time.Now()
	prevHistory := s.clientState.GetCommandHistorySnapshot()
	s.clientState.RecordCommandArrival(CommandTypeDetect, now)

	// listen detect 代表“设备检测到一段可能可用的前导文本”，
	// 这里不直接进入正式监听，而是先判断它应该触发欢迎语、静默忽略，还是延迟进入 LLM。
	if msg.Text != "" {
		text := removePunctuation(msg.Text)
		if s.shouldDropTtsEcho(msg.Text) {
			log.Infof("设备 %s detect 阶段丢弃疑似 TTS 回声: %q", msg.DeviceID, text)
			return nil
		}
		if s.clientState != nil && s.clientState.GetTtsStart() && len([]rune(text)) == 1 &&
			!s.checkExitWords(text) && text != "停" {
			log.Infof("设备 %s detect 阶段忽略 TTS 播放中的单字结果: %q", msg.DeviceID, text)
			return nil
		}
		enableGreeting := viper.GetBool("enable_greeting")
		autoListenActive := isAutoListenActive(s.clientState)
		// 对唤醒词的处理分三类：
		// 1. 首次唤醒且允许欢迎语：播欢迎语；
		// 2. 欢迎语播过且当前已在 auto listen：忽略重复唤醒；
		// 3. 其他情况：按普通文本走 detect -> LLM 的缓冲路径。
		action := resolveDetectAction(text, enableGreeting, s.clientState.IsWelcomeSpeaking, autoListenActive)

		log.Debugf(
			"Detect recv: device=%s text=%q action=%s autoListenActive=%v history={%s} welcomeSpeaking=%v welcomePlaying=%v",
			msg.DeviceID,
			text,
			action,
			autoListenActive,
			prevHistory.DebugString(now),
			s.clientState.IsWelcomeSpeaking,
			s.clientState.IsWelcomePlaying,
		)

		if action == detectActionSilent {
			return nil
		}

		// detect 决定要播欢迎语或接管对话时，要先停掉当前残留输出，
		// 避免旧一轮 TTS/LLM 与新一轮 detect 动作交叉。
		s.StopSpeakingWithReason(true, fmt.Sprintf("HandleListenDetect action=%s text=%q", action, text))

		if action == detectActionWelcome {
			s.HandleWelcome()
			return nil
		}

		if action == detectActionLLM {
			// detect 阶段的文本先做一个很短的 debounce；
			// 如果后面马上收到 listen start，就会由正式监听接管。
			s.scheduleDetectLLM(text)
		}
	}
	return nil
}

func (s *ChatSession) HandleNotActivated() {
	configProvider, err := user_config.GetProvider(viper.GetString("config_provider.type"))
	if err != nil {
		log.Errorf("获取配置提供者失败: %v", err)
		return
	}

	code, challenge, message, timeoutMs := configProvider.GetActivationInfo(s.clientState.Ctx, s.clientState.DeviceID, "client_id")
	if code == "" {
		log.Errorf("获取激活信息失败: %v", err)
		return
	}

	log.Infof("激活码: %s, 挑战码: %s, 消息: %s, 超时时间: %d", code, challenge, message, timeoutMs)

	s.ttsManager.EnqueueTtsStartWithReason(s.clientState.Ctx, "HandleNotActivated")
	defer s.ttsManager.EnqueueTtsStopWithReason(s.clientState.Ctx, "HandleNotActivated")

	sessionCtx := s.clientState.SessionCtx.Get(s.clientState.Ctx)
	ctx := s.clientState.AfterAsrSessionCtx.Get(sessionCtx)
	err = s.ttsManager.handleTextResponse(ctx, llm_common.LLMResponseStruct{
		Text: fmt.Sprintf("请在后台添加设备，激活码: %s", code),
	}, false)
	s.ttsManager.RequestTurnEnd(ctx, err)

}

func (s *ChatSession) HandleWelcome() {
	greetingText := s.GetRandomGreeting()

	s.stopSpeakingMu.Lock()
	defer s.stopSpeakingMu.Unlock()

	if s.clientState.Ctx.Err() != nil {
		log.Debugf("HandleWelcome client ctx 已取消，跳过欢迎语")
		return
	}

	sessionCtx := s.clientState.SessionCtx.Get(s.clientState.Ctx)
	ctx := s.clientState.AfterAsrSessionCtx.Get(sessionCtx)
	if ctx.Err() != nil {
		log.Debugf("HandleWelcome afterAsr ctx 已取消，跳过欢迎语")
		return
	}

	s.clientState.IsWelcomeSpeaking = true
	s.clientState.IsWelcomePlaying = true
	s.beginWelcomePlaybackWait()

	go func(ctx context.Context, greetingText string) {
		if ctx.Err() != nil || s.clientState.Ctx.Err() != nil {
			s.completeWelcomePlaybackWait(false)
			return
		}

		s.ttsManager.EnqueueTtsStartWithReason(s.clientState.Ctx, "HandleWelcome")
		err := s.ttsManager.handleTextResponse(ctx, llm_common.LLMResponseStruct{Text: greetingText}, true)
		s.ttsManager.EnqueueTtsStopWithReason(s.clientState.Ctx, "HandleWelcome natural end")
		s.ttsManager.RequestTurnEnd(ctx, err)
	}(ctx, greetingText)
}

var defaultExitWords = []string{
	"再见",
	"拜拜",
	"拜拜啦",
	"拜了",
	"回见",
	"退下吧",
	"退出",
	"退出对话",
}

func configuredExitWords() []string {
	words := viper.GetStringSlice("chat.exit_words")
	if len(words) == 0 {
		words = viper.GetStringSlice("exit_words")
	}
	if len(words) == 0 {
		return defaultExitWords
	}
	return words
}

func (a *ChatSession) checkExitWords(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	for _, word := range configuredExitWords() {
		word = strings.TrimSpace(word)
		if word == "" {
			continue
		}
		if strings.Contains(trimmed, word) {
			return true
		}
	}
	return false
}

func normalizeOpenClawKeywordText(text string) string {
	return removePunctuation(strings.ToLower(strings.TrimSpace(text)))
}

func containsOpenClawKeyword(text string, keywords []string) bool {
	normalizedText := normalizeOpenClawKeywordText(text)
	if normalizedText == "" {
		return false
	}
	for _, keyword := range keywords {
		normalizedKeyword := normalizeOpenClawKeywordText(keyword)
		if normalizedKeyword == "" {
			continue
		}
		if strings.Contains(normalizedText, normalizedKeyword) {
			return true
		}
	}
	return false
}

func (s *ChatSession) isOpenClawEnterKeyword(text string) bool {
	return containsOpenClawKeyword(text, s.clientState.DeviceConfig.OpenClaw.EnterKeywords)
}

func (s *ChatSession) isOpenClawExitKeyword(text string) bool {
	return containsOpenClawKeyword(text, s.clientState.DeviceConfig.OpenClaw.ExitKeywords)
}

func openClawLogSnippet(text string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) <= maxRunes {
		return string(runes)
	}
	return string(runes[:maxRunes]) + "..."
}

func (s *ChatSession) GetRandomGreeting() string {
	greetingList := viper.GetStringSlice("greeting_list")
	if len(greetingList) == 0 {
		return "你好，有啥好玩的."
	}
	rand.Seed(time.Now().UnixNano())
	greeting := greetingList[rand.Intn(len(greetingList))]
	// greeting_list 条目可含 {name} 占位符，用设备昵称替换以实现按设备
	// 定制的欢迎语（如"我是小明"）；取不到昵称时回退为"小智"保持既有行为。
	if strings.Contains(greeting, "{name}") {
		greeting = formatGreeting(greeting, s.deviceNicknameForGreeting())
	}
	return greeting
}

// formatGreeting 把欢迎语模板中的 {name} 替换为设备昵称，昵称为空时回退默认名。
func formatGreeting(greeting string, nickname string) string {
	name := strings.TrimSpace(nickname)
	if name == "" {
		name = "小智"
	}
	return strings.ReplaceAll(greeting, "{name}", name)
}

// deviceNicknameForGreeting 通过配置提供者取本设备的昵称，失败/未命名时返回空。
func (s *ChatSession) deviceNicknameForGreeting() string {
	if s == nil || s.clientState == nil || strings.TrimSpace(s.clientState.DeviceID) == "" {
		return ""
	}
	provider, err := user_config.GetProvider(viper.GetString("config_provider.type"))
	if err != nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg, err := provider.GetUserConfig(ctx, s.clientState.DeviceID)
	if err != nil {
		log.Debugf("欢迎语获取设备昵称失败，回退默认名: device=%s err=%v", s.clientState.DeviceID, err)
		return ""
	}
	return strings.TrimSpace(cfg.DeviceNickname)
}

func (s *ChatSession) AddTextToTTSQueue(text string) error {
	return s.llmManager.AddTextToTTSQueue(text)
}

func (s *ChatSession) AddTextToTTSQueueWithOptions(text string, options llmResponseChannelOptions) error {
	return s.llmManager.AddTextToTTSQueueWithOptions(text, options)
}

func (s *ChatSession) IsTTSActive() bool {
	if s == nil || s.ttsManager == nil {
		return false
	}
	return s.ttsManager.ttsActive.Load()
}

func (s *ChatSession) getOrCreateOpenClawStream(correlationID string) (chan llm_common.LLMResponseStruct, bool, error) {
	correlationID = strings.TrimSpace(correlationID)
	if correlationID == "" {
		return nil, false, fmt.Errorf("missing correlation_id")
	}

	s.openClawStreamMu.Lock()
	if existing, ok := s.openClawStreams[correlationID]; ok {
		s.openClawStreamMu.Unlock()
		return existing, false, nil
	}
	streamChan := make(chan llm_common.LLMResponseStruct, 16)
	s.openClawStreams[correlationID] = streamChan
	s.openClawStreamMu.Unlock()

	sessionCtx := s.clientState.SessionCtx.Get(s.clientState.Ctx)
	ctx := s.clientState.AfterAsrSessionCtx.Get(sessionCtx)
	options := llmResponseChannelOptions{}
	hasWarmup := s.getOpenClawWarmupTask(correlationID) != nil
	if hasWarmup {
		options.disableTTSCommands = true
		options.onEndFunc = func(err error, args ...any) {
			// 暖场接管了 start，正式 OpenClaw 回复收尾时需要在这里补回 stop；
			// 不能放在暖场切换点发送，否则会把主回复中途截断。
			if !s.clientState.IsRealTime() {
				s.ttsManager.EnqueueTtsStopWithReason(ctx, fmt.Sprintf("OpenClaw stream end correlation_id=%s", correlationID))
			}
			s.ttsManager.RequestTurnEnd(ctx, err)
			s.finishOpenClawWarmup(correlationID, false)
		}
	}
	log.Infof("OpenClaw stream created: device=%s correlation_id=%s warmup_attached=%v", s.clientState.DeviceID, correlationID, hasWarmup)
	if err := s.llmManager.HandleLLMResponseChannelAsyncWithOptions(ctx, nil, streamChan, options); err != nil {
		if hasWarmup && !s.clientState.IsRealTime() {
			s.ttsManager.EnqueueTtsStopWithReason(ctx, fmt.Sprintf("OpenClaw stream setup failed correlation_id=%s", correlationID))
		}
		if hasWarmup {
			s.ttsManager.RequestTurnEnd(ctx, err)
		}
		s.openClawStreamMu.Lock()
		delete(s.openClawStreams, correlationID)
		s.openClawStreamMu.Unlock()
		close(streamChan)
		return nil, false, err
	}

	return streamChan, true, nil
}

func (s *ChatSession) closeOpenClawStream(correlationID string) {
	correlationID = strings.TrimSpace(correlationID)
	if correlationID == "" {
		return
	}
	s.openClawStreamMu.Lock()
	delete(s.openClawStreams, correlationID)
	s.openClawStreamMu.Unlock()
}

func (s *ChatSession) clearOpenClawStreams() {
	s.openClawStreamMu.Lock()
	s.openClawStreams = make(map[string]chan llm_common.LLMResponseStruct)
	s.openClawStreamMu.Unlock()
}

func (s *ChatSession) clearPendingSpeakerResult() {
	if s == nil {
		return
	}

	s.speakerResultMu.Lock()
	s.pendingSpeakerResult = nil
	s.speakerResultMu.Unlock()

	for {
		select {
		case <-s.speakerResultReady:
		default:
			return
		}
	}
}

func (s *ChatSession) InjectOpenClawResponse(event openclaw.ResponseDelivery) error {
	correlationID := strings.TrimSpace(event.CorrelationID)
	text := strings.TrimSpace(event.Text)

	// 非流式兜底：没有 correlation_id 时直接按单句注入。
	if correlationID == "" {
		if text == "" {
			return nil
		}
		return s.AddTextToTTSQueue(text)
	}

	// 中间空分片没有意义，直接跳过；结束空分片保留用于收尾。
	if text == "" && !event.IsEnd {
		return nil
	}

	streamChan, created, err := s.getOrCreateOpenClawStream(correlationID)
	if err != nil {
		return err
	}

	isStart := event.IsStart
	if created && !isStart {
		// 若首个到达分片没有标 start，兜底拉起首段。
		isStart = true
	}
	if isStart {
		if task := s.getOpenClawWarmupTask(correlationID); task != nil {
			if text != "" {
				// 仅在第一段真正可播正文到达时才停掉暖场，避免被过短前导分片过早抢占。
				// 暖场自己的首段标记只用于暖场 TTS，不能吞掉正式回复首段的 IsStart，
				// 否则正式回复会降级成单句 TTS，后续 snapshot 也会被当成第二句再次播报。
				s.cancelOpenClawWarmup(correlationID, false)
				s.beginOpenClawSpeech(task)
			} else {
				isStart = false
			}
		}
	} else if event.IsEnd {
		s.cancelOpenClawWarmup(correlationID, false)
	}

	resp := llm_common.LLMResponseStruct{
		Text:    text,
		IsStart: isStart,
		IsEnd:   event.IsEnd,
	}

	select {
	case <-s.ctx.Done():
		return fmt.Errorf("chat session closed")
	case streamChan <- resp:
	}

	if event.IsEnd {
		s.closeOpenClawStream(correlationID)
	}

	return nil
}

// InterruptAndClearTTSQueue 触发 TTS 打断并清空发送队列（供 realtime 模式 VAD 打断等场景调用）
func (s *ChatSession) InterruptAndClearTTSQueue() {
	s.InterruptAndClearTTSQueueWithReason("ChatSession.InterruptAndClearTTSQueue")
}

func (s *ChatSession) InterruptAndClearTTSQueueWithReason(reason string) {
	if s.isDiscussionActive() {
		log.Debugf("讨论模式跳过 TTS 队列打断: device=%s reason=%s", s.clientState.DeviceID, normalizeTTSReason(reason))
		return
	}
	log.Infof("interrupt and clear tts queue requested: device=%s reason=%s state={%s}", s.clientState.DeviceID, normalizeTTSReason(reason), s.ttsManager.debugState())
	if s.mediaPlayer != nil {
		if err := s.mediaPlayer.Suspend(); err != nil && !errors.Is(err, context.Canceled) {
			log.Warnf("挂起媒体播放失败: %v", err)
		}
	}
	s.ttsManager.ClearTTSQueue()
	s.ttsManager.InterruptAndStopWithReason(s.clientState.Ctx, true, context.Canceled, reason)
}

// handleAbortMessage 处理中止消息
func (s *ChatSession) HandleAbortMessage(msg *ClientMessage) error {
	if s.isDiscussionActive() {
		// 固件发 abort 只来自用户动作：唤醒词打断、对话键、开始聆听键，
		// 没有自动触发路径。讨论模式下收到 abort 即用户要接管，直接停
		// 讨论（此前一律忽略，导致用户唤醒/按键后对方继续发言，与
		// 「喊停止讨论被 TTS 盖住」叠加后表现为停不下来）。
		if s.stopDiscussionForIntervention(msg.DeviceID, "abort") {
			log.Infof("设备 %s 讨论模式 abort 停止讨论", msg.DeviceID)
			return nil
		}
		log.Infof("设备 %s 讨论模式忽略 abort，停止讨论请说停止词", msg.DeviceID)
		return nil
	}
	s.cancelPendingDetectLLM()
	if s.isRealtimeAudio() {
		if s.realtimeAudio == nil {
			return errors.New("realtime 会话尚未启动")
		}
		return s.realtimeAudio.Abort()
	}

	// 设置打断状态
	s.clientState.Abort = true

	if s.clientState.IsRealTime() {
		s.StopAssistantOutputAfterAsrWithReason(true, "HandleAbortMessage realtime")
	} else {
		s.StopSpeakingWithReason(true, "HandleAbortMessage auto")
	}

	// 记录日志
	log.Infof("设备 %s abort 会话", msg.DeviceID)
	return nil
}

func (s *ChatSession) CheckDeviceActivated() (bool, error) {
	if viper.GetBool("auth.enable") {
		if !s.clientState.IsActivated {
			const falseCheckThrottle = time.Second
			s.activationCheckMu.Lock()
			lastFalseAt := s.lastActivationFalseAt
			s.activationCheckMu.Unlock()
			if !lastFalseAt.IsZero() && time.Since(lastFalseAt) < falseCheckThrottle {
				log.Debugf("设备 %s 激活状态仍为未激活，跳过重复实时校验", s.clientState.DeviceID)
				return false, nil
			}

			configProvider, err := user_config.GetProvider(viper.GetString("config_provider.type"))
			if err != nil {
				log.Errorf("获取配置提供者失败: %v", err)
				return false, err
			}
			//调用接口再次确认激活状态
			isActivated, err := configProvider.IsDeviceActivated(s.clientState.Ctx, s.clientState.DeviceID, "client_id")
			if err != nil {
				log.Errorf("获取激活状态失败: %v", err)
				return false, err
			}
			if isActivated {
				s.clientState.IsActivated = true
				s.activationCheckMu.Lock()
				s.lastActivationFalseAt = time.Time{}
				s.activationCheckMu.Unlock()
			} else {
				s.activationCheckMu.Lock()
				s.lastActivationFalseAt = time.Now()
				s.activationCheckMu.Unlock()
				s.HandleNotActivated()
				return false, nil
			}
		}
	}
	return true, nil
}

func (s *ChatSession) HandleListenStart(msg *ClientMessage) error {
	s.cancelPendingDetectLLM()

	// 先检查激活状态
	isActivated, err := s.CheckDeviceActivated()
	if err != nil {
		log.Errorf("检查设备激活状态失败: %v", err)
		return err
	}
	if !isActivated {
		return nil
	}
	if s.isRealtimeAudio() {
		if s.realtimeAudio == nil {
			return errors.New("realtime 会话尚未启动")
		}
		s.clientState.ListenMode = msg.Mode
		return s.realtimeAudio.StartListen()
	}

	now := time.Now()
	prevHistory := s.clientState.GetCommandHistorySnapshot()

	// auto/manual 模式下，欢迎语播放期间设备可能会自动补发 listen start；
	// 这类包不应抢占欢迎语，因此欢迎语仍在播放时直接忽略。
	if shouldIgnoreListenStartDuringWelcome(msg.Mode, s.clientState.IsWelcomePlaying) {
		log.Infof("设备 %s 欢迎语播放中，忽略 listen start: history={%s}", msg.DeviceID, prevHistory.DebugString(now))
		return nil
	}

	log.Debugf(
		"ListenStart recv: device=%s mode=%s history={%s} welcomeSpeaking=%v welcomePlaying=%v phase=%s",
		msg.DeviceID,
		msg.Mode,
		prevHistory.DebugString(now),
		s.clientState.IsWelcomeSpeaking,
		s.clientState.IsWelcomePlaying,
		s.clientState.GetListenPhase(),
	)

	// realtime 和 auto/manual 的处理目标不同：
	// realtime 更像“长驻监听会话”，尽量不中断当前链路；
	// auto/manual 更像“开启一轮新的正式拾音”，会重置当前输出并重启 ASR。
	if msg.Mode == "realtime" {
		// 当前 realtime listen 会话尚未走到 listen stop / session cancel / close 时，
		// 重复 listen start 包统一静默忽略，避免打断当前链路。
		if s.clientState.IsRealTime() && s.isRealtimeListenSessionActive() {
			return nil
		}

		// realtime 首次进入时，如果欢迎语还在播，等待它自然结束；
		// 只有欢迎语完整播完，才继续进入 realtime listen。
		if shouldWaitRealtimeListenStartDuringWelcome(msg.Mode, s.clientState.IsWelcomePlaying) {
			if !s.waitForWelcomePlaybackCompletion() {
				return nil
			}
		}

		s.clientState.RecordCommandArrival(CommandTypeListenStart, now)
		if !s.isDiscussionActive() && shouldInterruptOutputOnListenStart(msg.Mode, s.clientState.IsWelcomePlaying) {
			// 非欢迎语保护场景下，listen start 代表新一轮监听接管，
			// 需要主动停止当前 TTS/LLM，避免说和听同时进行。
			s.StopSpeakingWithReason(true, fmt.Sprintf("HandleListenStart mode=%s", msg.Mode))
		}

		s.clientState.ListenMode = msg.Mode
		log.Infof("设备 %s 拾音模式: %s", msg.DeviceID, msg.Mode)

		shouldStartAudioIdleWindow := s.clientState.GetListenPhase() != ListenPhaseListening
		startSeq := s.beginListenStart()
		go func() {
			if err := s.OnListenStart(startSeq, shouldStartAudioIdleWindow); err != nil {
				log.Errorf("设备 %s listen start 启动失败: %v", msg.DeviceID, err)
			}
		}()
		return nil
	}

	if s.clientState.GetListenPhase() == ListenPhaseStarting {
		log.Infof("设备 %s listen start 正在启动中，忽略重复 listen start", msg.DeviceID)
		return nil
	}

	s.clientState.RecordCommandArrival(CommandTypeListenStart, now)

	// auto/manual 模式进入这里时，视为显式开启一轮新的拾音流程：
	// 更新模式、停止旧输出，然后异步拉起 OnListenStart 做 ASR 初始化。
	s.clientState.ListenMode = msg.Mode
	log.Infof("设备 %s 拾音模式: %s", msg.DeviceID, msg.Mode)
	if !s.isDiscussionActive() {
		s.StopSpeakingWithReason(true, fmt.Sprintf("HandleListenStart mode=%s", msg.Mode))
	}

	startSeq := s.beginListenStart()
	go func() {
		if err := s.OnListenStart(startSeq, true); err != nil {
			log.Errorf("设备 %s listen start 启动失败: %v", msg.DeviceID, err)
		}
	}()

	return nil
}

func (s *ChatSession) HandleListenStop() error {
	s.cancelPendingDetectLLM()
	if s.isRealtimeAudio() {
		if s.realtimeAudio == nil {
			return errors.New("realtime 会话尚未启动")
		}
		return s.realtimeAudio.StopListen()
	}
	s.clientState.RecordCommandArrival(CommandTypeListenStop, time.Now())
	/*if s.clientState.ListenMode == "auto" {
		s.clientState.CancelSessionCtx()
	}*/

	//调用
	if s.clientState.IsRealTime() {
		s.invalidateListenStart()
	}
	s.clientState.OnManualStop()

	return nil
}

func (s *ChatSession) OnListenStart(startSeq uint64, shouldStartAudioIdleWindow bool) error {
	log.Debugf("OnListenStart start")
	defer log.Debugf("OnListenStart end")

	if !s.isCurrentListenStart(startSeq) {
		log.Debugf("OnListenStart stale before init, skip")
		return nil
	}

	select {
	case <-s.clientState.Ctx.Done():
		log.Debugf("OnListenStart Ctx done, return")
		if s.isCurrentListenStart(startSeq) {
			s.clientState.SetListenPhase(ListenPhaseIdle)
		}
		return nil
	default:
	}

	// realtime 模式：跳过 Destroy，保持 ASR 持续运行，但清空 AudioBuffer
	var ctx context.Context
	preserveSession := s.clientState.IsRealTime() || s.isDiscussionActive()
	if preserveSession {
		s.clientState.AsrAudioBuffer.ClearAsrAudioData()
	} else {
		s.stopSpeakingMu.Lock()
		if !s.isCurrentListenStart(startSeq) {
			s.stopSpeakingMu.Unlock()
			log.Debugf("OnListenStart stale before destroy, skip")
			return nil
		}
		s.clientState.Destroy()
		if !s.isCurrentListenStart(startSeq) {
			s.stopSpeakingMu.Unlock()
			log.Debugf("OnListenStart stale after destroy, skip")
			return nil
		}

		s.clientState.SetListenPhase(ListenPhaseStarting)
		s.clientState.SetStatus(ClientStatusListening)
		ctx = s.clientState.SessionCtx.Get(s.clientState.Ctx)

		// 初始化 ASR 相关状态需要与会话上下文重建保持一致。
		if s.clientState.ListenMode == "manual" {
			s.clientState.VoiceStatus.SetClientHaveVoice(true)
		}
		s.stopSpeakingMu.Unlock()
	}

	if preserveSession {
		s.clientState.SetListenPhase(ListenPhaseStarting)
		s.clientState.SetStatus(ClientStatusListening)
		ctx = s.clientState.SessionCtx.Get(s.clientState.Ctx)

		//初始化asr相关
		if s.clientState.ListenMode == "manual" {
			s.clientState.VoiceStatus.SetClientHaveVoice(true)
		}
	}

	// 启动asr流式识别，复用 restartAsrRecognition 函数
	if !s.isCurrentListenStart(startSeq) {
		log.Debugf("OnListenStart stale before ASR restart, skip")
		return nil
	}
	err := s.asrManager.RestartAsrRecognition(ctx)
	if err != nil {
		if s.shouldIgnoreListenStartError(startSeq, ctx, err) {
			log.Infof("OnListenStart interrupted during ASR restart, ignore err: %v", err)
			if s.isCurrentListenStart(startSeq) {
				s.clientState.SetListenPhase(ListenPhaseIdle)
			}
			return nil
		}

		log.Errorf("asr流式识别失败: %v", err)
		if s.isCurrentListenStart(startSeq) {
			s.clientState.SetListenPhase(ListenPhaseIdle)
		}
		s.CloseWithReason(chatSessionCloseReasonFatalError)
		return err
	}

	if !s.isCurrentListenStart(startSeq) {
		log.Debugf("OnListenStart stale after ASR restart, cancel current start")
		s.clientState.Asr.CancelWithReason("ChatSession.OnListenStart: stale listen start after ASR restart")
		return nil
	}

	s.clientState.SetListenPhase(ListenPhaseListening)
	if shouldStartAudioIdleWindow {
		s.clientState.StartAudioIdleWindow(time.Now())
	}

	// 定义消息保存回调
	onMessageSave := func(userMsg *schema.Message, messageID string, audioData []float32) {
		// ASR 文本和音频同时获取，一次性保存（不需要两阶段）
		eventbus.Get().Publish(eventbus.TopicAddMessage, &eventbus.AddMessageEvent{
			ClientState: s.clientState,
			Msg:         *userMsg,
			MessageID:   messageID,
			AudioData:   [][]byte{util.Float32SliceToBytes(audioData)}, // 转换为字节数组
			AudioSize:   len(audioData) * 4,                            // float32 = 4 bytes
			SampleRate:  s.clientState.InputAudioFormat.SampleRate,
			Channels:    s.clientState.InputAudioFormat.Channels,
			IsUpdate:    false, // 一次性保存（文本+音频）
			Timestamp:   time.Now(),
		})
	}

	// 定义错误处理回调
	onError := func(err error) {
		if s.shouldIgnoreAsrLoopError(startSeq, ctx, err) {
			log.Infof("ASR识别循环在重置/退出中结束，忽略 err: %v", err)
			return
		}
		log.Errorf("ASR识别循环错误: %v", err)
		s.CloseWithReason(chatSessionCloseReasonFatalError)
	}

	// 启动ASR识别结果处理循环（资源管理在 ASRManager 内部）
	s.asrManager.StartAsrRecognitionLoop(ctx, onMessageSave, onError)

	return nil
}

func (s *ChatSession) ClearTtsEchoGuardAfterAcceptedUserInput() {
	if s == nil || s.clientState == nil {
		return
	}
	if s.clientState.IsTtsEchoGuardActive() {
		s.clientState.ClearTtsEchoGuard()
	}
}

func (s *ChatSession) isCommonShortUserCommand(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if isConfiguredWakeupWord(trimmed) || s.checkExitWords(trimmed) {
		return true
	}
	normalized := normalizeEchoText(trimmed)
	for _, phrase := range []string{
		"停", "停下", "停一下", "停止", "别说了", "不要说了", "等一下", "等一等", "稍等",
		"继续", "换一个", "换个", "讲别的", "不要", "算了", "好的", "好", "可以", "不行", "行", "谢谢",
	} {
		if normalized == phrase {
			return true
		}
	}
	return false
}

// switchPhrases 是"换内容"类指令：它们既要打断当前播报，也要作为新一轮的
// 用户输入继续处理，所以不能像"停/稍等"那样在打断后被丢掉。
var switchPhrases = []string{"换一个", "换个", "讲别的"}

// isStopOnlyInterrupt 判断这句话是否只是让机器人停下（停/稍等/别说了…），
// 而不是要换一个话题。
func (s *ChatSession) isStopOnlyInterrupt(text string) bool {
	if !s.isInterruptPhrase(text) {
		return false
	}
	normalized := normalizeEchoText(strings.TrimSpace(text))
	for _, phrase := range switchPhrases {
		if strings.Contains(normalized, phrase) {
			return false
		}
	}
	// 把暂停词和语气词剥掉，看还剩下多少内容。剩下的是真实请求
	// （"等一下，你还是说回小红帽吧"）就必须继续处理，不能当成打断尾音吞掉；
	// 只剩语气词（"哎，等一下"）才是纯停止指令。
	remainder := normalized
	for _, phrase := range interruptPhrases {
		if len([]rune(phrase)) >= 2 {
			remainder = strings.ReplaceAll(remainder, phrase, "")
		}
	}
	remainder = strings.TrimSuffix(remainder, "停")
	for _, filler := range []string{"哎", "哦", "嗯", "啊", "呀", "好的", "好", "那", "就", "先", "你"} {
		remainder = strings.ReplaceAll(remainder, filler, "")
	}
	return len([]rune(remainder)) <= 2
}

func (s *ChatSession) markInterruptNow() {
	if s == nil {
		return
	}
	s.lastInterruptAtMs.Store(time.Now().UnixMilli())
}

func (s *ChatSession) interruptedWithin(d time.Duration) bool {
	if s == nil {
		return false
	}
	ts := s.lastInterruptAtMs.Load()
	if ts == 0 {
		return false
	}
	return time.Since(time.UnixMilli(ts)) <= d
}

// interruptPhrases 是播报过程中唯一允许打断播报的指令集合。
// 靠“不像播报内容”来判断插话时，回声随机识别出的片段也会被当成用户输入；
// 改成白名单后，误打断的来源就不存在了。
var interruptPhrases = []string{
	"停", "停下", "停一下", "停止", "暂停",
	"别说了", "不要说了", "别讲了", "不要讲了",
	"等一下", "等一等", "稍等",
	"换一个", "换个", "讲别的", "算了",
	"不要", "退出", "拜拜", "再见",
}

// isInterruptPhrase 判断文本里是否包含暂停指令。ASR 常把语气词一起识别出来
// （"哎，等一下"），所以用包含匹配；但限制总长度，避免长句里偶然出现一个
// "停"字就把播报切断。
func (s *ChatSession) isInterruptPhrase(text string) bool {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return false
	}
	if isConfiguredWakeupWord(trimmed) || s.checkExitWords(trimmed) {
		return true
	}
	normalized := normalizeEchoText(trimmed)
	if normalized == "" {
		return false
	}
	// 暂停词通常出现在最后：ASR 会把用户插话和播报回声连成一句
	// （实测 "好的，小红帽。稍等一下"），按长度一刀切会把它整句丢掉，
	// 所以先看结尾，只要最后几个字是暂停词就放行。
	for _, phrase := range interruptPhrases {
		if strings.HasSuffix(normalized, phrase) {
			return true
		}
	}
	// 多字暂停词在句中任意位置都算指令。用户常把暂停词和请求连在一起说
	// （"哎，等一下，我想听三只小猪的故事"），如果只在结尾匹配，
	// 这句话就会一直被判成普通请求，要等到下一句才触发打断。
	// 单字"停"仍然只认结尾，否则"停车""停靠"这类正常词也会触发。
	for _, phrase := range interruptPhrases {
		if len([]rune(phrase)) >= 2 && strings.Contains(normalized, phrase) {
			return true
		}
	}
	return false
}

// peerRecentTtsTexts 返回同用户其他设备在回声保护期内的最近 TTS 文本；
// 未注入提供者时返回 nil（跨设备回声抑制不生效，本机回声逻辑不变）。
func (s *ChatSession) peerRecentTtsTexts() [][]string {
	if s == nil || s.clientState == nil || s.peerTtsTextsProvider == nil {
		return nil
	}
	return s.peerTtsTextsProvider(s.clientState.DeviceID)
}

func (s *ChatSession) shouldDropTtsEcho(text string) bool {
	if s == nil || s.clientState == nil || strings.TrimSpace(text) == "" {
		return false
	}
	if isConfiguredWakeupWord(text) {
		return false
	}
	trimmed := strings.TrimSpace(text)
	normalized := normalizeEchoText(trimmed)
	recentTexts := s.clientState.GetRecentTtsTexts()
	ownGuardActive := s.clientState.IsTtsEchoGuardActive()
	peerTextsList := s.peerRecentTtsTexts()
	if !ownGuardActive && len(peerTextsList) == 0 {
		return false
	}
	if ownGuardActive {
		// 1) 与刚播报的文本相似 → 一定是回声。
		//    必须优先于短指令白名单：欢迎语“你好，我是小智…”的 AEC 残留最常被识别成
		//    “好”，而“好”本身就在短指令白名单里，先做白名单判定会让回声直接变成用户输入。
		for _, ttsText := range recentTexts {
			if textLooksLikeTtsEcho(text, ttsText) {
				log.Infof("设备 %s 丢弃疑似 TTS 回声: asr=%q tts=%q", s.clientState.DeviceID, trimmed, ttsText)
				return true
			}
		}
		// 1b) 回声经常把相邻两句播报连在一起再被识别错几个字，例如
		//     "开始了，这个不是小红帽" ← "开始了，" + "这个故事讲的是小红帽…"。
		//     逐句比较时多出来的那半句刚好把编辑距离顶过阈值，拼起来再比一次。
		//     只拼最近三句：窗口太长会把无关的真实短句也凑成匹配。
		if joined := joinRecentTtsTexts(recentTexts, 3); joined != "" {
			if textLooksLikeTtsEcho(text, joined) {
				log.Infof("设备 %s 丢弃跨句拼接的 TTS 回声: asr=%q", s.clientState.DeviceID, trimmed)
				return true
			}
		}
	}
	// 1c) 跨设备回声：同房间另一台设备正在播 TTS，其声音被本设备麦克风听成
	//     用户输入；两台人设互相点名时还会自发对聊（实测 2026-12-19）。
	//     与本机回声同一套相似度判定，逐台设备逐句 + 最近三句拼接各比一次。
	//     提供者只返回回声保护期内的对端文本，窗口外不参与判定。
	for _, peerTexts := range peerTextsList {
		for _, ttsText := range peerTexts {
			if textLooksLikeTtsEcho(text, ttsText) {
				log.Infof("设备 %s 丢弃疑似跨设备 TTS 回声: asr=%q peer_tts=%q", s.clientState.DeviceID, trimmed, ttsText)
				return true
			}
		}
		if joined := joinRecentTtsTexts(peerTexts, 3); joined != "" && textLooksLikeTtsEcho(text, joined) {
			log.Infof("设备 %s 丢弃疑似跨设备拼接 TTS 回声: asr=%q", s.clientState.DeviceID, trimmed)
			return true
		}
	}
	if !ownGuardActive {
		return false
	}
	// 2) 与播报内容无关的明确短指令（停/换一个/等一下…）始终放行，保证可打断。
	if s.isCommonShortUserCommand(trimmed) {
		return false
	}
	// 3) 与刚播报内容语种完全不符的文本（ASR 从残留里凑出来的 "You"/"That"）。
	if looksLikeForeignResidue(trimmed, recentTexts) {
		log.Infof("设备 %s 回声保护期内丢弃语种不符的残留文本: %q", s.clientState.DeviceID, trimmed)
		return true
	}
	// 4) 同一个字连续重复的幻听（"你你你你你"）。它与播报内容没有公共字符、
	//    是中文、长度也超过短片段阈值，上面几条规则都覆盖不到。
	if looksLikeStutterHallucination(trimmed) {
		log.Infof("设备 %s 回声保护期内丢弃重复字符幻听: %q", s.clientState.DeviceID, trimmed)
		return true
	}
	// 5) 带语气词前缀的残缺片段几乎总是 AEC 残留/TTS 尾音，保护期内一律丢弃。
	if looksLikeEchoFiller(normalized) {
		log.Infof("设备 %s 回声保护期内丢弃语气词片段: %q", s.clientState.DeviceID, trimmed)
		return true
	}
	// 6) 三个字以内的片段在保护期内一律丢弃。
	//    真实的短指令已经在第 2 步白名单放行（停/好/换一个/等一下…），
	//    走到这里说明它既不像刚播报的内容、也不是已知指令，
	//    绝大多数是 AEC 残留被 ASR 硬凑出来的几个字（日志实测出现过“虽。”“You”）。
	if len([]rune(normalized)) <= 3 {
		log.Infof("设备 %s 回声保护期内丢弃短 ASR 片段: %q", s.clientState.DeviceID, trimmed)
		return true
	}
	log.Debugf(
		"设备 %s 回声保护期内保留 ASR: asr=%q recent_texts=%d",
		s.clientState.DeviceID,
		trimmed,
		len(recentTexts),
	)
	return false
}

// startChat 开始对话
func (s *ChatSession) AddAsrResultToQueue(text string, speakerResult *speaker.IdentifyResult) error {
	return s.AddAsrResultToQueueWithOptions(text, speakerResult, llmResponseChannelOptions{})
}

func (s *ChatSession) AddAsrResultToQueueWithOptions(text string, speakerResult *speaker.IdentifyResult, options llmResponseChannelOptions) error {
	log.Debugf("AddAsrResultToQueue text: %s", text)
	// 全双工下 ASR 经常把播报回声和用户插话连成一句。把开头的播报内容剥掉，
	// 后面的历史、LLM 输入、暂停词判定才只看到用户真正说的部分。
	if !options.discussionTurn && s.clientState != nil {
		if recent := s.clientState.GetRecentTtsTexts(); len(recent) > 0 && strings.TrimSpace(text) != "" {
			stripped := stripKnownTtsPrefix(text, recent)
			if stripped == "" {
				log.Debugf("设备 %s ASR 文本全部是播报回声，丢弃: %q", s.clientState.DeviceID, strings.TrimSpace(text))
				return nil
			}
			if stripped != normalizeEchoText(strings.TrimSpace(text)) {
				log.Debugf("设备 %s 剥离播报回声前缀: %q -> %q", s.clientState.DeviceID, strings.TrimSpace(text), stripped)
				text = stripped
			}
		}
	}
	// 播报过程中，除了暂停词以外的文本不开启新回合。全双工下 ASR 会把回声
	// 幻听成一句完整的话（实测 "好的，你让丹丹和欣欣回去。"），以前它会直接
	// 排队成新一轮，机器人就对着自己说起话来。用户想让机器人停下/换内容，
	// 先用暂停词；普通请求等播报结束再说。
	if !options.discussionTurn && s.isAssistantOutputActive() && !s.isInterruptPhrase(text) {
		log.Debugf("设备 %s 播报中收到非暂停指令文本，忽略: %q", s.clientState.DeviceID, strings.TrimSpace(text))
		return nil
	}
	// 用来打断的"停/稍等"本身不是新问题：打断后同一句话还会以 final 形式回来，
	// 不能再当成用户输入触发一轮回答，否则会出现"说停 → 机器人停下 → 两秒后
	// 又回答一句"的现象。只吞停止类指令，"换一个"仍然要继续处理。
	if !options.discussionTurn && s.interruptedWithin(3*time.Second) && s.isStopOnlyInterrupt(text) {
		log.Debugf("设备 %s 打断后的暂停词尾音，跳过作为新输入: %q", s.clientState.DeviceID, strings.TrimSpace(text))
		return nil
	}
	if !options.discussionTurn && s.shouldDropTtsEcho(text) {
		return nil
	}
	if s.clientState != nil && s.clientState.IsTtsEchoGuardActive() {
		s.clientState.ClearTtsEchoGuard()
	}
	if speakerResult != nil && speakerResult.Identified {
		log.Debugf("AddAsrResultToQueue speaker: %s (confidence: %.2f)", speakerResult.SpeakerName, speakerResult.Confidence)
	}

	// 检查 session 是否已被停止（通过尝试获取锁来判断）
	// 如果 StopSpeaking 正在执行，这里会等待；如果已执行完成，tryLock 会立即返回
	if !s.stopSpeakingMu.TryLock() {
		log.Debugf("AddAsrResultToQueue 正在执行 StopSpeaking，丢弃消息")
		return nil
	}
	s.stopSpeakingMu.Unlock()

	sessionCtx := s.clientState.SessionCtx.Get(s.clientState.Ctx)
	// 检查 sessionCtx 是否已取消
	if sessionCtx.Err() != nil {
		log.Debugf("AddAsrResultToQueue sessionCtx 已取消，丢弃消息")
		return nil
	}
	ctx := s.clientState.AfterAsrSessionCtx.Get(sessionCtx)
	if options.ttsTracker != nil {
		ctx = context.WithValue(ctx, ttsTurnTrackerKey, options.ttsTracker)
	}
	ctx = withTTSPlaybackStartHook(ctx, options.onTTSPlaybackStart)
	ctx = withTTSTurnEndPolicy(ctx, options.ttsTurnEndPolicy)
	ctx = withLLMTurnReplyCallback(ctx, options.onLLMTurnReply)
	ctx = withLLMEmotionCallback(ctx, options.onLLMEmotion)
	if options.discussionTurn {
		ctx = withDiscussionTurn(ctx)
	}

	item := AsrResponseChannelItem{
		ctx:           ctx,
		text:          text,
		speakerResult: speakerResult,
	}
	err := s.chatTextQueue.Push(item)
	if err != nil {
		log.Warnf("chatTextQueue 已满或已关闭, 丢弃消息")
	}
	return nil
}

func (s *ChatSession) processChatText(ctx context.Context) {
	log.Debugf("processChatText start")
	defer log.Debugf("processChatText end")

	for {
		item, err := s.chatTextQueue.Pop(ctx, 0)
		if err != nil {
			if err == util.ErrQueueCtxDone {
				return
			}
			continue
		}

		err = s.actionDoChat(item.ctx, item.text, item.speakerResult)
		if err != nil {
			log.Errorf("处理对话失败: %v", err)
			continue
		}
	}
}

func (s *ChatSession) ClearChatTextQueue() {
	s.chatTextQueue.Clear()
}

// DoExitChat 执行退出聊天逻辑（发送再见语并关闭会话）
func (s *ChatSession) DoExitChat() {
	// 友好的再见语
	goodbyeText := "好的，再见！期待下次与您聊天～"

	// 保存一条 assistant 角色的消息
	goodbyeMsg := schema.AssistantMessage(goodbyeText, nil)
	if err := s.llmManager.AddLlmMessage(s.clientState.Ctx, goodbyeMsg); err != nil {
		log.Errorf("保存再见消息失败: %v", err)
	}

	// 获取 context
	sessionCtx := s.clientState.SessionCtx.Get(s.clientState.Ctx)
	ctx := s.clientState.AfterAsrSessionCtx.Get(sessionCtx)

	// 发送 TTS 再见语
	s.ttsManager.EnqueueTtsStartWithReason(ctx, "ChatSession.processGoodbye")

	// goodbye 播放期间屏蔽一切打断：此时上行还是开的，播报回声会被 ASR
	// 识别成一句完整的话并反过来命中退出词，把自己的 goodbye 掐掉。
	s.setSpeakingGoodbye(true)
	defer s.setSpeakingGoodbye(false)

	err := s.ttsManager.handleTextResponse(ctx, llm_common.LLMResponseStruct{
		Text:    goodbyeText,
		IsStart: true,
		IsEnd:   true,
	}, true) // 同步处理，等待TTS完成

	if err != nil {
		log.Errorf("发送再见语失败: %v", err)
	}

	s.ttsManager.RequestTurnEnd(ctx, err)
	s.ttsManager.EnqueueTtsStopWithReason(ctx, "ChatSession.processGoodbye")
	// 关闭会话
	s.CloseWithReason(chatSessionCloseReasonExplicitExit)
}

func (s *ChatSession) Close() {
	s.CloseWithReason(chatSessionCloseReasonManagerShutdown)
}

func (s *ChatSession) IsClosing() bool {
	if s == nil {
		return true
	}
	return s.closing.Load()
}

func (s *ChatSession) CloseWithReason(reason string) {
	s.closing.Store(true)
	s.closeOnce.Do(func() {
		if s.realtimeAudio != nil {
			s.realtimeAudio.Close()
		}
		// 清理ASR资源（资源管理在 ASRManager 内部）
		if s.asrManager != nil {
			s.asrManager.Cleanup()
		}
		deviceID := ""
		if s.clientState != nil {
			deviceID = s.clientState.DeviceID
		}
		log.Debugf("ChatSession.Close() 开始清理会话资源, 设备 %s", deviceID)

		if s.mediaPlayer != nil {
			s.mediaPlayer.DetachSession(true)
		}

		s.cancelPendingDetectLLM()

		// 取消会话级别的上下文
		if s.cancel != nil {
			s.cancel()
		}
		s.finishOpenClawWarmup("", false)

		// 清理聊天文本队列
		s.ClearChatTextQueue()
		s.clearOpenClawStreams()

		// 停止说话和清理音频相关资源。Close 路径前面已经 DetachSession(true)，
		// 这里不要再次 Suspend 媒体，否则会把 resumeOnAttach 清掉。
		s.stopSpeakingWithLock(true, true, false, "ChatSession.Close")

		if s.speakerManager != nil {
			s.speakerManager.Close()
		}

		if s.clientState != nil {
			eventbus.Get().Publish(eventbus.TopicSessionEnd, s.clientState)
		}

		log.Debugf("ChatSession.Close() 会话资源清理完成, 设备 %s", deviceID)

		if s.closeHandler != nil {
			s.closeHandler(s, reason)
		}
	})
}

func (s *ChatSession) actionDoChat(ctx context.Context, text string, speakerResult *speaker.IdentifyResult) error {
	select {
	case <-ctx.Done():
		log.Debugf("actionDoChat ctx done, return")
		return nil
	default:
	}

	agentID := strings.TrimSpace(s.clientState.AgentID)
	deviceID := strings.TrimSpace(s.clientState.DeviceID)
	openclawSessionID := strings.TrimSpace(s.clientState.SessionID)
	trimmedText := strings.TrimSpace(text)
	discussionTurn := isDiscussionTurnContext(ctx)

	if !discussionTurn {
		if s.isDiscussionActive() {
			if s.userTextInterceptor != nil {
				handled, interceptorErr := s.userTextInterceptor(ctx, deviceID, text)
				if interceptorErr != nil {
					log.Warnf("设备 %s 讨论模式拦截处理失败: %v", deviceID, interceptorErr)
				}
				if handled {
					return nil
				}
			}
			log.Infof("设备 %s 处于讨论模式，忽略普通输入: %q", deviceID, openClawLogSnippet(trimmedText, 64))
			return nil
		}

		// 欢迎语播放期间，唤醒词音频被 ASR 转成的最终文本与 detect 路径
		// 重复触发：detect 已决定播欢迎语（见 HandleListenDetect），这条
		// ASR 结果若再走 LLM 会和欢迎语双路抢话并产生第二段回复，直接忽略。
		if (s.clientState.IsWelcomeSpeaking || s.clientState.IsWelcomePlaying) &&
			isWakeupWord(removePunctuation(trimmedText)) {
			log.Infof("设备 %s 忽略唤醒词回声ASR结果（欢迎语进行中）: %q", deviceID, openClawLogSnippet(trimmedText, 64))
			return nil
		}

		if s.userTextInterceptor != nil {
			handled, interceptorErr := s.userTextInterceptor(ctx, deviceID, text)
			if handled {
				return interceptorErr
			}
		}
	}

	if !discussionTurn {
		handledByRealtimeGate, gateErr := s.tryHandleRealtimeMcpAudioASR(ctx, trimmedText)
		if handledByRealtimeGate {
			return gateErr
		}
	}

	openclawManager := openclaw.GetManager()
	if !discussionTurn && s.clientState.DeviceConfig.OpenClaw.Allowed {
		isOpenClawMode := openclawManager.IsModeEnabled(agentID, deviceID)
		isEnterKeyword := s.isOpenClawEnterKeyword(text)
		isExitKeyword := false
		if isOpenClawMode {
			isExitKeyword = s.isOpenClawExitKeyword(text)
		}
		log.Debugf(
			"OpenClaw路由判定: agent=%s device=%s session=%s allowed=%v mode=%v enter_keyword=%v exit_keyword=%v text_len=%d text_trim_len=%d text_snippet=%q",
			agentID,
			deviceID,
			openclawSessionID,
			s.clientState.DeviceConfig.OpenClaw.Allowed,
			isOpenClawMode,
			isEnterKeyword,
			isExitKeyword,
			len(text),
			len(trimmedText),
			openClawLogSnippet(trimmedText, 64),
		)
		if isOpenClawMode {
			if isExitKeyword {
				s.finishOpenClawWarmup("", true)
				exited := openclawManager.ExitMode(agentID, deviceID)
				_ = s.AddTextToTTSQueue("已退出OpenClaw模式")
				log.Infof("设备 %s 退出OpenClaw模式: agent=%s exited=%v", deviceID, agentID, exited)
				return nil
			}

			log.Infof(
				"OpenClaw发送STT: agent=%s device=%s session=%s text_len=%d text_snippet=%q",
				agentID,
				deviceID,
				openclawSessionID,
				len(trimmedText),
				openClawLogSnippet(trimmedText, 64),
			)
			s.finishOpenClawWarmup("", true)
			messageID, err := openclawManager.SendMessage(
				agentID,
				deviceID,
				text,
				openclawSessionID,
			)
			if err != nil {
				log.Warnf(
					"设备 %s OpenClaw消息发送失败，已回退普通模式: agent=%s session=%s text_snippet=%q err=%v",
					deviceID,
					agentID,
					openclawSessionID,
					openClawLogSnippet(trimmedText, 64),
					err,
				)
				openclawManager.ExitMode(agentID, deviceID)
				_ = s.AddTextToTTSQueue("OpenClaw当前不可用，已退出OpenClaw模式")
			} else {
				s.startOpenClawWarmup(messageID, text)
				log.Infof("OpenClaw发送STT成功: agent=%s device=%s session=%s message_id=%s", agentID, deviceID, openclawSessionID, messageID)
			}
			return nil
		}

		if isEnterKeyword {
			if !openclawManager.EnterMode(agentID, deviceID) {
				_ = s.AddTextToTTSQueue("OpenClaw当前不可用，请稍后再试")
				log.Warnf("设备 %s 进入OpenClaw模式失败: agent=%s agent session not ready", deviceID, agentID)
				return nil
			}
			_ = s.AddTextToTTSQueue("已进入OpenClaw模式，请继续说")
			log.Infof("设备 %s 进入OpenClaw模式: agent=%s trigger=%q", deviceID, agentID, openClawLogSnippet(trimmedText, 32))
			return nil
		}
		log.Debugf(
			"OpenClaw未接管当前STT: agent=%s device=%s mode=%v enter_keyword=%v text_snippet=%q",
			agentID,
			deviceID,
			isOpenClawMode,
			isEnterKeyword,
			openClawLogSnippet(trimmedText, 64),
		)
	} else if !discussionTurn {
		s.finishOpenClawWarmup("", false)
		if openclawManager.ExitMode(agentID, deviceID) {
			log.Debugf("OpenClaw配置未开启，已强制退出模式: agent=%s device=%s", agentID, deviceID)
		}
	}

	// goodbye 播报期：播报回声会被 ASR 识别成退出词（实测“好的，再见”），
	// 不能再据此重入退出流程把 goodbye 自己掐掉。
	if !discussionTurn && !s.isSpeakingGoodbye() && s.checkExitWords(text) {
		// 发布退出聊天事件
		eventbus.Get().Publish(eventbus.TopicExitChat, &eventbus.ExitChatEvent{
			ClientState: s.clientState,
			Reason:      "用户主动退出",
			TriggerType: "exit_words",
			UserText:    text,
			Timestamp:   time.Now(),
		})
		return nil
	}

	clientState := s.clientState

	sessionID := clientState.SessionID

	// 声纹识别后动态切换TTS（未识别到时恢复默认TTS）
	if err := s.switchTTSForSpeaker(speakerResult); err != nil {
		log.Warnf("切换TTS失败: %v", err)
		// 不中断流程，继续使用当前TTS
	}

	// 直接创建Eino原生消息
	userMessage := &schema.Message{
		Role:    schema.User,
		Content: text,
	}

	// 获取全局MCP工具列表
	mcpTools, err := mcp.GetToolsByDeviceIdWithTransport(
		clientState.DeviceID,
		clientState.AgentID,
		s.serverTransport.GetTransportType(),
		clientState.DeviceConfig.MCPServiceNames,
	)
	if err != nil {
		log.Errorf("获取设备 %s 的工具失败: %v", clientState.DeviceID, err)
		mcpTools = make(map[string]tool.InvokableTool)
	}
	if !hasAvailableKnowledgeBase(clientState.DeviceConfig.KnowledgeBases) {
		if _, ok := mcpTools["search_knowledge"]; ok {
			delete(mcpTools, "search_knowledge")
			log.Infof("设备 %s 未关联可用知识库，已移除工具 search_knowledge", clientState.DeviceID)
		}
	}

	// 将MCP工具转换为接口格式以便传递给转换函数
	mcpToolsInterface := make(map[string]interface{})
	for name, tool := range mcpTools {
		mcpToolsInterface[name] = tool
	}

	// 转换MCP工具为Eino ToolInfo格式
	einoTools, err := llm.ConvertMCPToolsToEinoTools(ctx, mcpToolsInterface)
	if err != nil {
		log.Errorf("转换MCP工具失败: %v", err)
		einoTools = nil
	}

	toolNameList := make([]string, 0)
	for _, tool := range einoTools {
		toolNameList = append(toolNameList, tool.Name)
	}

	// 发送带工具的LLM请求
	log.Infof("使用 %d 个MCP工具发送LLM请求, tools: %+v", len(einoTools), toolNameList)

	err = s.llmManager.DoLLmRequest(ctx, userMessage, einoTools, true, speakerResult)
	if err != nil {
		log.Errorf("发送带工具的 LLM 请求失败, seesionID: %s, error: %v", sessionID, err)
		return fmt.Errorf("发送带工具的 LLM 请求失败: %v", err)
	}
	return nil
}

// stopDiscussionForIntervention 把讨论模式下的用户主动干预信号（abort、
// 唤醒词 detect）转交给讨论管理器停止讨论。设备侧消息的 DeviceID 通常为空
// （固件 JSON 不带该字段），优先用消息里的值，缺失时回退会话自身的设备号。
func (s *ChatSession) stopDiscussionForIntervention(deviceID string, reason string) bool {
	if s == nil || s.discussionStopHandler == nil {
		return false
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" && s.clientState != nil {
		deviceID = strings.TrimSpace(s.clientState.DeviceID)
	}
	if deviceID == "" {
		return false
	}
	return s.discussionStopHandler(deviceID, reason)
}

func (s *ChatSession) isDiscussionActive() bool {
	if s == nil || s.discussionActive == nil {
		return false
	}
	return s.discussionActive()
}

func hasAvailableKnowledgeBase(knowledgeBases []types.KnowledgeBaseRef) bool {
	for _, kb := range knowledgeBases {
		if strings.EqualFold(strings.TrimSpace(kb.Status), "inactive") {
			continue
		}
		if strings.TrimSpace(kb.ExternalKBID) == "" {
			continue
		}
		return true
	}
	return false
}

func (s *ChatSession) MarkTurnSpeakerInterrupted() {
	if s == nil {
		return
	}
	s.turnSpeakerInterrupted.Store(true)
}

func (s *ChatSession) ConsumeTurnSpeakerInterrupted() bool {
	if s == nil {
		return false
	}
	return s.turnSpeakerInterrupted.Swap(false)
}

func (s *ChatSession) ResetTurnSpeakerInterrupted() {
	if s == nil {
		return
	}
	s.turnSpeakerInterrupted.Store(false)
	s.turnAsrInterruptDone.Store(false)
}

// setSpeakingGoodbye 记录 goodbye 播报期。字面量 bool 而不是翻转，
// 是因为 DoExitChat 用 defer 复位，并发下翻转会出现“置 false 时其实还在播”。
func (s *ChatSession) setSpeakingGoodbye(v bool) {
	if s == nil {
		return
	}
	s.speakingGoodbye.Store(v)
}

// isSpeakingGoodbye 供所有打断路径查询。
func (s *ChatSession) isSpeakingGoodbye() bool {
	if s == nil {
		return false
	}
	return s.speakingGoodbye.Load()
}

// isAssistantOutputActive 判断当前是否有进行中的 LLM/TTS 输出。
// 用于 VAD/ASR 打断：没有输出时不需要打断，避免误取消无关上下文。
func (s *ChatSession) isAssistantOutputActive() bool {
	if s == nil || s.clientState == nil {
		return false
	}
	if s.clientState.GetTtsStart() {
		return true
	}
	switch s.clientState.GetStatus() {
	case ClientStatusLLMStart, ClientStatusTTSStart:
		return true
	default:
		return false
	}
}

// MarkTurnAsrInterruptDone 标记本轮已经由 VAD 起点打断过，
// 避免 ASR 文本回调再重复打断一次。
func (s *ChatSession) MarkTurnAsrInterruptDone() {
	if s == nil {
		return
	}
	s.turnAsrInterruptDone.Store(true)
}

func (s *ChatSession) ShouldAllowSpeakerChat(speakerResult *speaker.IdentifyResult, speakerInterrupted bool) (bool, string) {
	if s == nil || s.clientState == nil {
		return true, ""
	}

	matchedConfiguredSpeaker := s.clientState.HasMatchedConfiguredSpeaker(speakerResult)
	if speakerInterrupted && !matchedConfiguredSpeaker {
		return false, "speaker_interrupt_without_identify"
	}

	if s.clientState.RequireMatchedSpeakerForChat() && !matchedConfiguredSpeaker {
		return false, "speaker_chat_mode_identified_only_not_matched"
	}

	return true, ""
}

// switchTTSForSpeaker 为识别的说话人切换TTS
func (s *ChatSession) switchTTSForSpeaker(speakerResult *speaker.IdentifyResult) error {
	s.clientState.SpeakerTTSConfig = nil

	// 1. 检查 speakerResult 是否为 nil
	if speakerResult == nil {
		log.Debug("speakerResult 为 nil，清空声纹TTS配置")
		return nil
	}

	// 2. 查找声纹组配置
	speakerGroupInfo, found := s.clientState.DeviceConfig.VoiceIdentify[speakerResult.SpeakerName]
	if !found {
		// 未找到配置，清空声纹TTS配置
		log.Debugf("未找到声纹组 %s 的配置，清空声纹TTS配置", speakerResult.SpeakerName)
		return nil
	}

	// 3. 检查是否配置了自定义音色
	if speakerGroupInfo.TTSConfigID == nil || *speakerGroupInfo.TTSConfigID == "" {
		// 未配置自定义音色，清空声纹TTS配置
		log.Debugf("声纹组 %s 未配置自定义TTS，清空声纹TTS配置", speakerResult.SpeakerName)
		return nil
	}

	// 4. 从系统配置（viper）中查找对应的TTS配置
	var targetTTSConfig *types.TtsConfigItem
	ttsConfigsRaw := viper.Get("tts")
	if ttsConfigsRaw == nil {
		return fmt.Errorf("系统配置中未找到 tts")
	}

	// 解析 tts 配置（现在是一个 map，key 是 config_id）
	if ttsConfigsMap, ok := ttsConfigsRaw.(map[string]interface{}); ok {
		// 查找匹配的 config_id
		if configItem, exists := ttsConfigsMap[*speakerGroupInfo.TTSConfigID]; exists {
			if configMap, ok := configItem.(map[string]interface{}); ok {
				// 解析配置项
				ttsItem := &types.TtsConfigItem{
					ConfigID: *speakerGroupInfo.TTSConfigID,
				}
				if name, ok := configMap["name"].(string); ok {
					ttsItem.Name = name
				}
				if provider, ok := configMap["provider"].(string); ok {
					ttsItem.Provider = provider
				}
				if isDefault, ok := configMap["is_default"].(bool); ok {
					ttsItem.IsDefault = isDefault
				}
				// 配置项的其他字段直接作为 config
				ttsItem.Config = make(map[string]interface{})
				for k, v := range configMap {
					if k != "name" && k != "provider" && k != "is_default" && k != "config_id" {
						ttsItem.Config[k] = v
					}
				}
				targetTTSConfig = ttsItem
			}
		}
	}

	if targetTTSConfig == nil {
		return fmt.Errorf("未找到TTS配置 %s", *speakerGroupInfo.TTSConfigID)
	}

	// 5. 复制TTS配置以避免修改原始配置
	ttsConfig := make(map[string]interface{})
	for k, v := range targetTTSConfig.Config {
		ttsConfig[k] = v
	}

	// 6. 如果配置了音色值，覆盖到TTS配置中
	if speakerGroupInfo.Voice != nil && *speakerGroupInfo.Voice != "" {
		// 根据provider设置对应的音色字段
		if targetTTSConfig.Provider == "cosyvoice" {
			ttsConfig["spk_id"] = *speakerGroupInfo.Voice
		} else {
			ttsConfig["voice"] = *speakerGroupInfo.Voice
		}
		log.Debugf("为说话人 %s 设置音色: %s", speakerResult.SpeakerName, *speakerGroupInfo.Voice)
	}
	if targetTTSConfig.Provider == "aliyun_qwen" &&
		speakerGroupInfo.VoiceModelOverride != nil &&
		strings.TrimSpace(*speakerGroupInfo.VoiceModelOverride) != "" {
		overrideModel := strings.TrimSpace(*speakerGroupInfo.VoiceModelOverride)
		ttsConfig["model"] = overrideModel
		log.Debugf("为说话人 %s 覆盖千问模型: %s", speakerResult.SpeakerName, overrideModel)
	}

	// 7. 保存完整的 TTS 配置（深拷贝）
	s.clientState.SpeakerTTSConfig = make(map[string]interface{})
	for k, v := range ttsConfig {
		s.clientState.SpeakerTTSConfig[k] = v
	}
	// 确保 provider 在 config 中
	s.clientState.SpeakerTTSConfig["provider"] = targetTTSConfig.Provider

	log.Infof("✅ 为说话人 %s 切换TTS配置成功 - Provider: %s, ConfigID: %s, Voice: %v",
		speakerResult.SpeakerName,
		targetTTSConfig.Provider,
		targetTTSConfig.ConfigID,
		speakerGroupInfo.Voice)

	return nil
}

func (s *ChatSession) hookContext(ctx context.Context) chathooks.Context {
	sessionID := ""
	deviceID := ""
	if s != nil && s.clientState != nil {
		sessionID = s.clientState.SessionID
		deviceID = s.clientState.DeviceID
	}

	return chathooks.Context{
		Ctx:       ctx,
		SessionID: sessionID,
		DeviceID:  deviceID,
	}
}

func (s *ChatSession) emitMetricStage(ctx context.Context, stage chathooks.MetricStage, ts int64, err error) {
	if s == nil {
		return
	}

	hookErr := s.hookHub.EmitMetric(s.hookContext(ctx), chathooks.MetricData{Stage: stage, Ts: ts, Err: err})
	if hookErr != nil {
		log.Warnf("METRIC hook 执行失败: stage=%s err=%v", stage, hookErr)
	}
}

func (s *ChatSession) TraceTurnStart(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricTurnStart, ts, nil)
}

func (s *ChatSession) TraceTurnEnd(ctx context.Context, ts int64, err error) {
	s.emitMetricStage(ctx, chathooks.MetricTurnEnd, ts, err)
}

func (s *ChatSession) TraceVoiceSilence(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricVoiceSilence, ts, nil)
}

func (s *ChatSession) TraceAsrFirstText(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricAsrFirstText, ts, nil)
}

func (s *ChatSession) TraceAsrFinalText(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricAsrFinalText, ts, nil)
}

func (s *ChatSession) TraceLlmStart(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricLlmStart, ts, nil)
}

func (s *ChatSession) TraceLlmFirstToken(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricLlmFirstToken, ts, nil)
}

func (s *ChatSession) TraceLlmFirstSentence(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricLlmFirstSentence, ts, nil)
}

func (s *ChatSession) TraceLlmEnd(ctx context.Context, ts int64, err error) {
	s.emitMetricStage(ctx, chathooks.MetricLlmEnd, ts, err)
}

func (s *ChatSession) TraceTtsStart(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricTtsStart, ts, nil)
}

func (s *ChatSession) TraceTtsFirstFrame(ctx context.Context, ts int64) {
	s.emitMetricStage(ctx, chathooks.MetricTtsFirstFrame, ts, nil)
}

func (s *ChatSession) TraceTtsStop(ctx context.Context, ts int64, err error) {
	s.emitMetricStage(ctx, chathooks.MetricTtsStop, ts, err)
}

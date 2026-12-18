package chat

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/cloudwego/eino/schema"

	data_client "xiaozhi-esp32-server-golang/internal/data/client"
	domainaudio "xiaozhi-esp32-server-golang/internal/domain/audio"
	"xiaozhi-esp32-server-golang/internal/domain/eventbus"
	"xiaozhi-esp32-server-golang/internal/domain/realtime"
	log "xiaozhi-esp32-server-golang/logger"
)

// realtimeAudioSession bridges Xiaozhi device audio to Qwen's native audio
// conversation. The normal ASR/LLM/TTS generation pipeline is not started.
type realtimeAudioSession struct {
	owner    *ChatSession
	provider realtime.ProviderClient
	cfg      realtime.Config
	ctx      context.Context
	cancel   context.CancelFunc

	inputDecoder   *domainaudio.AudioProcesser
	outputEncoder  *domainaudio.AudioProcesser
	outputMu       sync.Mutex
	outputPCM      []int16
	audioStarted   atomic.Bool
	responseActive atomic.Bool
	skipUntilDone  atomic.Bool
	closeOnce      sync.Once

	assistantText strings.Builder // only accessed by consumeEvents
	pendingText   string

	// 讨论代言轮次（SpeakPrompt）：pendingTurn 非 nil 表示有一轮服务端驱动的
	// 文本注入正在等模型响应完成，结果由 consumeEvents 在 response.done 时送入。
	// pendingResponseID/pendingTurnStarted 记录本轮对应的云端响应，
	// 用来区分被取消的旧响应与本轮响应（防旧 done 误送空结果）。
	turnMu             sync.Mutex
	pendingTurn        chan realtimeTurnResult
	pendingResponseID  string
	pendingTurnStarted bool

	// 首句表情判定状态，仅 consumeEvents goroutine 访问。
	firstSentenceBuf string
	emotionSent      bool
	pendingEmotion   string
	pendingIntensity int
}

// realtimeTurnResult 是 SpeakPrompt 等待的一轮结果，由 consumeEvents 送入。
type realtimeTurnResult struct {
	text      string
	emotion   string
	intensity int
	err       error
}

func (s *ChatSession) isRealtimeAudio() bool {
	return s != nil && s.clientState != nil && s.clientState.DeviceConfig.RealtimeEnabled
}

func newRealtimeAudioSession(owner *ChatSession) (*realtimeAudioSession, error) {
	if owner == nil || owner.clientState == nil {
		return nil, errors.New("realtime 会话状态为空")
	}
	raw := owner.clientState.DeviceConfig.Realtime
	if raw.Provider != realtime.ProviderAliyunQwenRealtime {
		return nil, fmt.Errorf("暂不支持 realtime provider: %s", raw.Provider)
	}
	cfg, err := realtime.ParseAliyunQwenConfig(raw.Config)
	if err != nil {
		return nil, err
	}
	if cfg.Instructions == "" {
		// 实时音频里标记会被念出来，指令要先去掉标记规范并明令禁止输出标记；
		// 情绪改走首句分类（classifyRealtimeEmotion）。
		cfg.Instructions = sanitizeRealtimeInstructions(owner.clientState.SystemPrompt)
	}
	if memory := strings.TrimSpace(owner.clientState.MemoryContext); memory != "" {
		cfg.Instructions = strings.TrimSpace(cfg.Instructions) + "\n用户个性化信息:\n" + memory
	}
	for _, message := range owner.clientState.GetMessages(20) {
		if message == nil || strings.TrimSpace(message.Content) == "" {
			continue
		}
		role := string(message.Role)
		if role == "user" || role == "assistant" || role == "system" {
			cfg.InitialMessages = append(cfg.InitialMessages, realtime.ConversationMessage{Role: role, Text: message.Content})
		}
	}
	client, err := realtime.NewProviderClient(raw.Provider, cfg)
	if err != nil {
		return nil, err
	}
	return &realtimeAudioSession{owner: owner, provider: client, cfg: cfg}, nil
}

func (r *realtimeAudioSession) Start(parent context.Context) error {
	r.ctx, r.cancel = context.WithCancel(parent)
	state := r.owner.clientState
	input := state.InputAudioFormat
	if input.Format == "" {
		input.Format = "opus"
		state.InputAudioFormat = input
	}
	if strings.EqualFold(input.Format, "opus") {
		decoder, err := domainaudio.GetAudioProcesser(input.SampleRate, input.Channels, input.FrameDuration)
		if err != nil {
			return fmt.Errorf("创建 realtime 输入解码器失败: %w", err)
		}
		r.inputDecoder = decoder
	} else if !strings.EqualFold(input.Format, "pcm") {
		return fmt.Errorf("不支持的 realtime 输入格式: %s", input.Format)
	}
	output := state.OutputAudioFormat
	if strings.EqualFold(output.Format, "opus") {
		encoder, err := domainaudio.GetAudioProcesser(output.SampleRate, output.Channels, output.FrameDuration)
		if err != nil {
			return fmt.Errorf("创建 realtime 输出编码器失败: %w", err)
		}
		r.outputEncoder = encoder
	} else if !strings.EqualFold(output.Format, "pcm") {
		return fmt.Errorf("不支持的 realtime 输出格式: %s", output.Format)
	}
	if err := r.provider.Start(r.ctx); err != nil {
		r.cancel()
		return err
	}
	go r.consumeEvents()
	return nil
}

// uplinkGated 半双工门控：讨论进行中、或模型正在生成/播放本轮回复时，
// 不把麦克风音频送进云端会话。这样云端 VAD 不会听到回声和对方机器人的
// 声音而误触发响应，输入音频 token 也只花在用户真正说话的那一段。
// 代价是不能插话打断（全双工放弃），用户仍可通过本地唤醒词停下讨论。
func (r *realtimeAudioSession) uplinkGated() bool {
	if r == nil {
		return true
	}
	if r.owner != nil && r.owner.isDiscussionActive() {
		return true
	}
	return r.responseActive.Load() || r.audioStarted.Load()
}

func (r *realtimeAudioSession) FeedAudio(encoded []byte) bool {
	if r == nil || r.ctx.Err() != nil || len(encoded) == 0 {
		return false
	}
	if r.uplinkGated() {
		return true // 已消费但丢弃：门控期间不上行
	}
	format := r.owner.clientState.InputAudioFormat
	var pcm []int16
	if strings.EqualFold(format.Format, "pcm") {
		pcm = realtimePCM16Samples(encoded)
	} else {
		decoded := make([]int16, format.SampleRate*format.Channels*120/1000)
		n, err := r.inputDecoder.Decoder(encoded, decoded)
		if err != nil {
			log.Warnf("realtime 输入音频解码失败: device=%s err=%v", r.owner.clientState.DeviceID, err)
			return false
		}
		pcm = decoded[:n*format.Channels]
	}
	pcm = realtimeConvertChannels(pcm, format.Channels, 1)
	pcm = realtimeResamplePCM16(pcm, format.SampleRate, 16000)
	if err := r.provider.SendAudio(realtimePCM16Bytes(pcm)); err != nil {
		log.Warnf("realtime 输入音频发送失败: device=%s err=%v", r.owner.clientState.DeviceID, err)
		return false
	}
	return true
}

func (r *realtimeAudioSession) consumeEvents() {
	for {
		select {
		case <-r.ctx.Done():
			return
		case event, ok := <-r.provider.Events():
			if !ok {
				if r.ctx.Err() == nil {
					log.Warnf("Qwen Realtime 事件流意外关闭: device=%s", r.owner.clientState.DeviceID)
					r.owner.CloseWithReason(chatSessionCloseReasonFatalError)
				}
				return
			}
			if event.Err != nil {
				log.Warnf("Qwen Realtime 事件错误: device=%s type=%s err=%v", r.owner.clientState.DeviceID, event.Type, event.Err)
				if event.Fatal {
					r.owner.CloseWithReason(chatSessionCloseReasonFatalError)
					return
				}
			}
			r.handleEvent(event)
		}
	}
}

func (r *realtimeAudioSession) handleEvent(event realtime.Event) {
	switch event.Type {
	case "response.created":
		r.responseActive.Store(true)
		r.assistantText.Reset()
		r.pendingText = ""
		r.firstSentenceBuf = ""
		r.emotionSent = false
		r.pendingEmotion = ""
		r.pendingIntensity = 0
		// 若当前有 SpeakPrompt 在等本轮响应，记下响应 ID 并解除跳过：
		// 上一轮被取消的响应可能还留着 skipUntilDone，本轮是新注入的
		// 有效响应，不能被那个标记误杀（第一轮讨论发言丢失即此因）。
		r.turnMu.Lock()
		if r.pendingTurn != nil {
			r.pendingResponseID = event.ResponseID
			r.pendingTurnStarted = true
			r.skipUntilDone.Store(false)
		}
		r.turnMu.Unlock()
	case "response.audio.delta":
		if !r.skipUntilDone.Load() && len(event.Audio) != 0 {
			r.emitAudio(event.Audio)
		}
	case "response.audio_transcript.delta":
		if !r.skipUntilDone.Load() {
			r.assistantText.WriteString(event.Text)
			r.pendingText += event.Text
			r.emitCompleteSentences()
			r.noteTranscriptDelta(event.Text)
		}
	case "response.audio_transcript.done":
		if !r.skipUntilDone.Load() && r.assistantText.Len() == 0 {
			r.assistantText.WriteString(event.Text)
			r.pendingText += event.Text
			r.emitCompleteSentences()
		}
	case "conversation.item.input_audio_transcription.completed":
		text := strings.TrimSpace(event.Text)
		if text != "" {
			_ = r.owner.serverTransport.SendAsrResult(text)
			r.saveMessage(schema.UserMessage(text))
			r.maybeStartDiscussion(text)
		}
	case "input_audio_buffer.speech_started":
		// In smart_turn this event is provisional: Qwen may later mark the
		// speech as turn_invalid. Keep playing until Qwen cancels the response.
		if r.cfg.TurnDetection == "server_vad" {
			r.interruptLocalPlayback("realtime speech_started")
		}
	case "response.done":
		if event.Status != "cancelled" && event.Status != "failed" && !r.skipUntilDone.Load() {
			r.flushOutput()
			r.emitSentence(stripEmoMarkers(r.pendingText))
			r.pendingText = ""
			text := stripEmoMarkers(r.assistantText.String())
			if text != "" {
				r.saveMessage(schema.AssistantMessage(text, nil))
			}
			r.stopPlayback()
		} else if event.Status == "cancelled" || event.Status == "failed" {
			// The provider has confirmed interruption; discard frames already
			// queued for local playback as well as the partial PCM frame.
			r.interruptLocalPlayback("realtime response " + event.Status)
		} else {
			r.clearOutputBuffer()
			r.stopPlayback()
		}
		r.pendingText = ""
		r.responseActive.Store(false)
		r.skipUntilDone.Store(false)
		r.finishPendingTurn(event.ResponseID)
	}
}

func (r *realtimeAudioSession) emitCompleteSentences() {
	for {
		index := strings.IndexAny(r.pendingText, "。！？!?；;\n")
		if index < 0 {
			return
		}
		_, width := utf8.DecodeRuneInString(r.pendingText[index:])
		if sentence := stripEmoMarkers(r.pendingText[:index+width]); sentence != "" {
			r.emitSentence(sentence)
		}
		r.pendingText = r.pendingText[index+width:]
	}
}

func (r *realtimeAudioSession) emitSentence(sentence string) {
	if sentence == "" {
		return
	}
	_ = r.owner.ttsManager.EnqueueMediaSentenceStart(r.ctx, sentence, nil)
	_ = r.owner.ttsManager.EnqueueMediaSentenceEnd(r.ctx, sentence, nil, nil)
}

func (r *realtimeAudioSession) saveMessage(message *schema.Message) {
	if message == nil {
		return
	}
	r.owner.clientState.AddMessage(message)
	eventbus.Get().Publish(eventbus.TopicAddMessage, &eventbus.AddMessageEvent{
		ClientState: r.owner.clientState, Msg: *message,
		MessageID: fmt.Sprintf("realtime-%s-%d", r.owner.clientState.SessionID, time.Now().UnixNano()),
		Timestamp: time.Now(),
	})
}

func (r *realtimeAudioSession) startPlayback() {
	if r.audioStarted.CompareAndSwap(false, true) {
		r.owner.ttsManager.EnqueueTtsStartWithReason(r.ctx, "realtime response start")
	}
}

func (r *realtimeAudioSession) stopPlayback() {
	if r.audioStarted.CompareAndSwap(true, false) {
		r.owner.ttsManager.EnqueueTtsStopWithReason(r.ctx, "realtime response done")
	}
}

func (r *realtimeAudioSession) emitAudio(raw []byte) {
	state := r.owner.clientState
	pcm := realtimePCM16Samples(raw)
	pcm = realtimeResamplePCM16(pcm, 24000, state.OutputAudioFormat.SampleRate)
	pcm = realtimeConvertChannels(pcm, 1, state.OutputAudioFormat.Channels)
	if strings.EqualFold(state.OutputAudioFormat.Format, "pcm") {
		r.startPlayback()
		_ = r.owner.ttsManager.EnqueueMediaFrame(r.ctx, realtimePCM16Bytes(pcm), nil)
		return
	}
	r.outputMu.Lock()
	defer r.outputMu.Unlock()
	r.outputPCM = append(r.outputPCM, pcm...)
	frameSamples := state.OutputAudioFormat.SampleRate * state.OutputAudioFormat.Channels * state.OutputAudioFormat.FrameDuration / 1000
	for frameSamples > 0 && len(r.outputPCM) >= frameSamples {
		frame := r.outputPCM[:frameSamples]
		r.encodeFrame(frame)
		r.outputPCM = r.outputPCM[frameSamples:]
	}
}

func (r *realtimeAudioSession) encodeFrame(frame []int16) {
	encoded := make([]byte, 4096)
	n, err := r.outputEncoder.Encoder(frame, encoded)
	if err != nil {
		log.Warnf("realtime 输出音频编码失败: %v", err)
		return
	}
	if n > 0 {
		r.startPlayback()
		_ = r.owner.ttsManager.EnqueueMediaFrame(r.ctx, encoded[:n], nil)
	}
}

func (r *realtimeAudioSession) flushOutput() {
	if r.outputEncoder == nil {
		return
	}
	r.outputMu.Lock()
	defer r.outputMu.Unlock()
	if len(r.outputPCM) == 0 {
		return
	}
	format := r.owner.clientState.OutputAudioFormat
	frameSamples := format.SampleRate * format.Channels * format.FrameDuration / 1000
	if frameSamples > 0 {
		frame := make([]int16, frameSamples)
		copy(frame, r.outputPCM)
		r.encodeFrame(frame)
	}
	r.outputPCM = nil
}

func (r *realtimeAudioSession) clearOutputBuffer() {
	r.outputMu.Lock()
	r.outputPCM = nil
	r.outputMu.Unlock()
}

func (r *realtimeAudioSession) interruptLocalPlayback(reason string) {
	if r.responseActive.Load() || r.audioStarted.Load() {
		r.skipUntilDone.Store(true)
	}
	r.clearOutputBuffer()
	if r.audioStarted.Swap(false) {
		r.owner.StopAssistantOutputAfterAsrWithReason(true, reason)
	}
}

// noteTranscriptDelta 在首句文本齐时判定情绪并下发给设备（每轮至多一次）。
// 仅 consumeEvents goroutine 调用。
func (r *realtimeAudioSession) noteTranscriptDelta(delta string) {
	if r.emotionSent || delta == "" {
		return
	}
	r.firstSentenceBuf += delta
	if !hasSentenceBoundary(r.firstSentenceBuf) && len([]rune(r.firstSentenceBuf)) < 24 {
		return
	}
	text := firstSentenceText(r.firstSentenceBuf)
	emotion, intensity := classifyRealtimeEmotion(text)
	r.emotionSent = true
	r.pendingEmotion, r.pendingIntensity = emotion, intensity
	if r.owner != nil && r.owner.serverTransport != nil {
		if err := r.owner.serverTransport.SendLLMEmotion(emotion, intensity); err != nil {
			log.Warnf("发送 realtime llm emotion 失败: device=%s err=%v", r.owner.clientState.DeviceID, err)
		}
	}
}

// finishPendingTurn 在 response.done 时把本轮结果送给 SpeakPrompt。
// assistantText 只在 consumeEvents 访问，故这里读取是安全的。
// doneID 与本轮注入响应对不上时不送：那是被取消的旧响应的 done，
// 送了会把空文本当本轮结果（讨论第一轮丢失即此因之一）。
func (r *realtimeAudioSession) finishPendingTurn(doneID string) {
	r.turnMu.Lock()
	ch := r.pendingTurn
	if ch == nil || !r.pendingTurnStarted {
		r.turnMu.Unlock()
		return
	}
	if r.pendingResponseID != "" && doneID != "" && r.pendingResponseID != doneID {
		r.turnMu.Unlock()
		return
	}
	r.pendingTurn = nil
	r.pendingTurnStarted = false
	r.pendingResponseID = ""
	r.turnMu.Unlock()
	select {
	case ch <- realtimeTurnResult{
		text:      stripEmoMarkers(strings.TrimSpace(r.assistantText.String())),
		emotion:   r.pendingEmotion,
		intensity: r.pendingIntensity,
	}:
	default:
	}
}

// maybeStartDiscussion 用转写文本走与流水线相同的讨论触发入口；触发后取消
// 云端对该句的常规回复，改由讨论编排接管后续轮次。
func (r *realtimeAudioSession) maybeStartDiscussion(text string) {
	if r.owner == nil || r.owner.userTextInterceptor == nil || text == "" {
		return
	}
	if r.owner.isDiscussionActive() {
		return
	}
	deviceID := r.owner.clientState.DeviceID
	handled, err := r.owner.userTextInterceptor(r.ctx, deviceID, text)
	if err != nil {
		log.Warnf("realtime 讨论触发检查失败: device=%s err=%v", deviceID, err)
		return
	}
	if handled {
		_ = r.Abort()
	}
}

// waitIdle 等待没有进行中的响应且不处于跳过状态（上一轮已完全落定）。
func (r *realtimeAudioSession) waitIdle(ctx context.Context, timeout time.Duration) error {
	deadline := time.NewTimer(timeout)
	defer deadline.Stop()
	ticker := time.NewTicker(50 * time.Millisecond)
	defer ticker.Stop()
	for {
		if !r.responseActive.Load() && !r.skipUntilDone.Load() {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-deadline.C:
			return fmt.Errorf("等待超时（responseActive=%v skipUntilDone=%v）", r.responseActive.Load(), r.skipUntilDone.Load())
		case <-ticker.C:
		}
	}
}

// SpeakPrompt 注入一条文本发言并等待模型说完，返回本轮回复文本与情绪。
// 供讨论编排（TalkWithEmotion 的 realtime 分支）使用：注入后模型生成的
// 音频同样走本会话的媒体帧下行，返回时保证本轮音频已播完。
func (r *realtimeAudioSession) SpeakPrompt(ctx context.Context, prompt string) (string, string, int, error) {
	if r == nil || r.provider == nil {
		return "", "", 0, fmt.Errorf("realtime 会话未就绪")
	}
	if r.owner == nil {
		return "", "", 0, fmt.Errorf("realtime 会话 owner 为空")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	// 先等上一轮响应（含刚被 Abort 的触发语句响应）完全落定再注入：
	// 讨论刚触发时云端往往还在生成对触发语的常规回复，这时直接注入会撞上
	// skipUntilDone 把本轮的音频/文本全丢掉。等待上限取 ctx 与 10s 的较小者。
	if err := r.waitIdle(ctx, 10*time.Second); err != nil {
		return "", "", 0, fmt.Errorf("等待 realtime 会话空闲失败: %w", err)
	}

	ch := make(chan realtimeTurnResult, 1)
	r.turnMu.Lock()
	if r.pendingTurn != nil {
		r.turnMu.Unlock()
		return "", "", 0, fmt.Errorf("realtime 代言轮次进行中")
	}
	r.pendingTurn = ch
	r.pendingResponseID = ""
	r.pendingTurnStarted = false
	r.turnMu.Unlock()
	defer func() {
		r.turnMu.Lock()
		if r.pendingTurn == ch {
			r.pendingTurn = nil
			r.pendingTurnStarted = false
			r.pendingResponseID = ""
		}
		r.turnMu.Unlock()
	}()

	// 注册播完等待：本轮 TTS 收尾时 finishTtsStop 会释放该通道。
	r.owner.beginWelcomePlaybackWait()
	if err := r.provider.InjectText("user", prompt); err != nil {
		return "", "", 0, fmt.Errorf("注入讨论发言失败: %w", err)
	}

	var res realtimeTurnResult
	select {
	case res = <-ch:
	case <-ctx.Done():
		_ = r.Abort()
		return "", "", 0, ctx.Err()
	case <-r.ctx.Done():
		return "", "", 0, r.ctx.Err()
	}
	if res.err != nil {
		return "", "", 0, res.err
	}

	// 等音频播完：优先等 TTS 收尾信号；无音频直接结束时轮询兜底，避免挂等。
	waitCh := r.owner.currentWelcomePlaybackWaitCh()
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	for {
		if waitCh != nil {
			select {
			case <-waitCh:
				return res.text, res.emotion, res.intensity, nil
			default:
			}
		}
		if !r.audioStarted.Load() && r.owner.ttsManager != nil && !r.owner.ttsManager.ttsActive.Load() {
			return res.text, res.emotion, res.intensity, nil
		}
		select {
		case <-ctx.Done():
			return res.text, res.emotion, res.intensity, ctx.Err()
		case <-r.ctx.Done():
			return res.text, res.emotion, res.intensity, r.ctx.Err()
		case <-ticker.C:
		}
	}
}

func (r *realtimeAudioSession) StartListen() error {
	state := r.owner.clientState
	state.SetClientVoiceStop(false)
	state.SetStatus(data_client.ClientStatusListening)
	state.SetListenPhase(data_client.ListenPhaseListening)
	state.StartAudioIdleWindow(time.Now())
	return r.provider.StartAudioActivity()
}

func (r *realtimeAudioSession) StopListen() error {
	state := r.owner.clientState
	state.SetClientVoiceStop(true)
	state.SetStatus(data_client.ClientStatusListenStop)
	state.SetListenPhase(data_client.ListenPhaseIdle)
	if r.cfg.TurnDetection == "null" {
		return r.provider.CommitAudio()
	}
	return nil
}

func (r *realtimeAudioSession) Abort() error {
	r.skipUntilDone.Store(true)
	r.interruptLocalPlayback("realtime abort")
	return r.provider.CancelResponse()
}

func (r *realtimeAudioSession) Close() {
	r.closeOnce.Do(func() {
		if r.cancel != nil {
			r.cancel()
		}
		_ = r.provider.Close()
	})
}

func realtimePCM16Samples(raw []byte) []int16 {
	out := make([]int16, len(raw)/2)
	for i := range out {
		out[i] = int16(binary.LittleEndian.Uint16(raw[i*2:]))
	}
	return out
}

func realtimePCM16Bytes(samples []int16) []byte {
	out := make([]byte, len(samples)*2)
	for i, sample := range samples {
		binary.LittleEndian.PutUint16(out[i*2:], uint16(sample))
	}
	return out
}

func realtimeResamplePCM16(samples []int16, sourceRate, targetRate int) []int16 {
	if len(samples) == 0 || sourceRate <= 0 || targetRate <= 0 || sourceRate == targetRate {
		return samples
	}
	targetLength := len(samples) * targetRate / sourceRate
	if targetLength == 0 {
		return nil
	}
	out := make([]int16, targetLength)
	for i := range out {
		position := float64(i) * float64(len(samples)-1) / float64(max(targetLength-1, 1))
		left := int(position)
		right := min(left+1, len(samples)-1)
		out[i] = int16(float64(samples[left]) + (float64(samples[right])-float64(samples[left]))*(position-float64(left)))
	}
	return out
}

func realtimeConvertChannels(samples []int16, sourceChannels, targetChannels int) []int16 {
	if sourceChannels <= 0 || targetChannels <= 0 || sourceChannels == targetChannels {
		return samples
	}
	out := make([]int16, len(samples)/sourceChannels*targetChannels)
	for frame := 0; frame < len(out)/targetChannels; frame++ {
		for channel := 0; channel < targetChannels; channel++ {
			out[frame*targetChannels+channel] = samples[frame*sourceChannels+min(channel, sourceChannels-1)]
		}
	}
	return out
}

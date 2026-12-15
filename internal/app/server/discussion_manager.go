package server

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"xiaozhi-esp32-server-golang/internal/app/server/chat"
	msgdata "xiaozhi-esp32-server-golang/internal/data/msg"
	"xiaozhi-esp32-server-golang/internal/domain/discussion"
	log "xiaozhi-esp32-server-golang/logger"

	"github.com/google/uuid"
	"github.com/spf13/viper"
)

var defaultDiscussionStopKeywords = []string{
	"停止讨论",
	"结束讨论",
	"别讨论了",
	"不要讨论了",
	"讨论结束",
}

type discussionRun struct {
	id           string
	initiator    string
	requestText  string
	topic        string
	participants []discussion.Participant
	cancel       context.CancelFunc
}

type DiscussionManager struct {
	app    *App
	roster *deviceRosterClient

	mu     sync.Mutex
	active map[string]*discussionRun
}

func NewDiscussionManager(app *App) *DiscussionManager {
	return &DiscussionManager{
		app:    app,
		roster: newDeviceRosterClient(),
		active: make(map[string]*discussionRun),
	}
}

func (m *DiscussionManager) TryHandle(ctx context.Context, deviceID, text string) (bool, error) {
	if m == nil || !discussionEnabled() {
		return false, nil
	}

	// 停止意图两种形态：配置的完整停止词（停止讨论等），以及实测中隔着
	// TTS 抢话被 ASR 听成的短句（停。/停车。等）。后者在讨论中普通输入
	// 本就会被忽略，短句判定收紧在领域层 IsStopUtterance。
	if discussion.ContainsKeyword(text, discussionStopKeywords()) || discussion.IsStopUtterance(text) {
		if m.StopDiscussionForDevice(deviceID, "stop_keyword") {
			return true, nil
		}
		return false, nil
	}

	if !discussion.HasTriggerKeyword(text, discussionTriggerKeywords()) {
		return false, nil
	}

	devices, err := m.roster.List(ctx, deviceID)
	if err != nil {
		log.Warnf("设备 %s 获取讨论设备名册失败，回退普通对话: %v", deviceID, err)
		return false, nil
	}
	intent, ok := discussion.ParseIntent(text, devices, discussion.ParseOptions{
		TriggerKeywords: discussionTriggerKeywords(),
		MaxParticipants: discussionMaxParticipants(),
	})
	if !ok {
		return false, nil
	}

	participants := m.onlineParticipants(intent.Participants)
	if len(participants) < 2 {
		m.speakNotice(deviceID, "参与讨论的机器人至少需要两台在线")
		log.Warnf("设备 %s 发起讨论失败，在线参与者不足: requested=%d online=%d", deviceID, len(intent.Participants), len(participants))
		return true, nil
	}

	m.start(deviceID, intent.RawText, intent.Topic, participants)
	return true, nil
}

func (m *DiscussionManager) start(initiator, requestText, topic string, participants []discussion.Participant) {
	ctx, cancel := context.WithCancel(context.Background())
	run := &discussionRun{
		id:           uuid.NewString(),
		initiator:    initiator,
		requestText:  requestText,
		topic:        topic,
		participants: append([]discussion.Participant(nil), participants...),
		cancel:       cancel,
	}

	requested := map[string]struct{}{initiator: {}}
	for _, participant := range participants {
		requested[participant.DeviceID] = struct{}{}
	}

	m.mu.Lock()
	m.active[run.id] = run
	conflicts := make([]*discussionRun, 0)
	for _, existing := range m.active {
		if existing.id == run.id {
			continue
		}
		if discussionRunTouches(existing, requested) {
			conflicts = append(conflicts, existing)
		}
	}
	m.mu.Unlock()

	for _, existing := range conflicts {
		m.stopRunAudio(existing, "discussion_replaced")
		existing.cancel()
	}
	m.setDiscussionMode(run, true)
	log.Infof("讨论开始: id=%s initiator=%s topic=%q participants=%v", run.id, run.initiator, run.topic, participantNames(run.participants))
	go m.run(ctx, run)
}

func (m *DiscussionManager) run(ctx context.Context, run *discussionRun) {
	defer func() {
		m.mu.Lock()
		delete(m.active, run.id)
		m.mu.Unlock()
		if ctx.Err() == nil {
			m.stopRunAudio(run, "discussion_end")
		}
		m.setDiscussionMode(run, false)
		run.cancel()
		log.Infof("讨论结束: id=%s initiator=%s", run.id, run.initiator)
	}()

	transcript := []string{"用户：" + strings.TrimSpace(run.requestText)}
	rounds := discussionMaxRounds()
	for round := 1; round <= rounds; round++ {
		for index, participant := range run.participants {
			if ctx.Err() != nil {
				return
			}

			manager, ok := m.app.GetChatManager(participant.DeviceID)
			if !ok || manager == nil || manager.GetTransportType() == "" {
				log.Warnf("讨论 id=%s 跳过离线参与者: %s(%s)", run.id, participant.DisplayName, participant.DeviceID)
				transcript = append(transcript, fmt.Sprintf("%s：（离线）", participant.DisplayName))
				continue
			}

			turnID := uint64((round-1)*len(run.participants) + index + 1)
			m.sendPeerSpeech(run, participant, turnID, msgdata.MessageStateStart, "", "", 0)

			prompt := discussion.BuildTurnPrompt(run.topic, run.participants, participant, transcript, round, rounds)
			reply, emotion, emotionIntensity, err := manager.TalkWithEmotion(ctx, prompt)
			if err != nil {
				log.Warnf("讨论 id=%s 第 %d 轮 %s 发言失败: %v", run.id, round, participant.DisplayName, err)
				m.sendPeerSpeech(run, participant, turnID, msgdata.MessageStateAbort, "", "", 0)
				if ctx.Err() != nil {
					return
				}
				continue
			}
			reply = trimDiscussionReply(reply, discussionTranscriptReplyMaxChars())
			if reply == "" {
				log.Warnf("讨论 id=%s 第 %d 轮 %s 回复为空，跳过", run.id, round, participant.DisplayName)
				m.sendPeerSpeech(run, participant, turnID, msgdata.MessageStateStop, "", "", 0)
				continue
			}

			m.sendPeerSpeech(run, participant, turnID, msgdata.MessageStateSentenceStart, reply, emotion, emotionIntensity)
			transcript = append(transcript, fmt.Sprintf("%s：%s", participant.DisplayName, reply))
			log.Infof("讨论发言: id=%s round=%d speaker=%s emotion=%s text=%q", run.id, round, participant.DisplayName, emotion, reply)
			m.sendPeerSpeech(run, participant, turnID, msgdata.MessageStateStop, "", "", 0)

			// 间隔需覆盖所有轮次边界（包括轮末->下一轮首位）：上一位尾音
			// 还在设备解码队列里（发送端提前量数百毫秒）时，若直接进入
			// 下一轮，听感上就是上一位没说完下一位就开讲、且尾音被截。
			isLastTurn := round == rounds && index == len(run.participants)-1
			if !isLastTurn {
				if err := sleepDiscussionGap(ctx); err != nil {
					return
				}
			}
		}
	}
}

func (m *DiscussionManager) onlineParticipants(participants []discussion.Participant) []discussion.Participant {
	result := make([]discussion.Participant, 0, len(participants))
	for _, participant := range participants {
		manager, ok := m.app.GetChatManager(participant.DeviceID)
		if !ok || manager == nil || manager.GetTransportType() == "" {
			continue
		}
		result = append(result, participant)
	}
	return result
}

// StopDiscussionForDevice 停止该设备参与的讨论并播报通知，是所有
// 用户主动停止路径（停止词、abort、唤醒词 detect）的统一入口。
// StopForDevice 只负责取消与停音频，通知由这里统一发出，
// 避免 abort 路径漏播报。返回是否真的停止了一场活动讨论。
func (m *DiscussionManager) StopDiscussionForDevice(deviceID, reason string) bool {
	if m == nil || !discussionEnabled() {
		return false
	}
	if !m.StopForDevice(deviceID, reason) {
		return false
	}
	m.speakNotice(deviceID, "讨论已停止")
	return true
}

func (m *DiscussionManager) StopForDevice(deviceID, reason string) bool {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return false
	}

	m.mu.Lock()
	toCancel := make([]*discussionRun, 0)
	for _, run := range m.active {
		if discussionRunHasDevice(run, deviceID) {
			toCancel = append(toCancel, run)
		}
	}
	m.mu.Unlock()

	for _, run := range toCancel {
		log.Infof("停止讨论: id=%s device=%s reason=%s", run.id, deviceID, reason)
		m.stopRunAudio(run, reason)
		run.cancel()
	}
	return len(toCancel) > 0
}

func (m *DiscussionManager) stopRunAudio(run *discussionRun, reason string) {
	if run == nil {
		return
	}
	initiator := discussion.Participant{DeviceID: run.initiator}
	m.sendPeerSpeech(run, initiator, 0, msgdata.MessageStateAbort, "", "", 0)
	seen := make(map[string]struct{}, len(run.participants)+1)
	devices := append([]discussion.Participant{{DeviceID: run.initiator}}, run.participants...)
	for _, participant := range devices {
		if _, ok := seen[participant.DeviceID]; ok {
			continue
		}
		seen[participant.DeviceID] = struct{}{}
		manager, ok := m.app.GetChatManager(participant.DeviceID)
		if !ok || manager == nil {
			continue
		}
		session := manager.GetSession()
		if session == nil || session.IsClosing() {
			continue
		}
		session.StopSpeakingWithReason(true, "discussion_stop:"+reason)
	}
}

func (m *DiscussionManager) IsDeviceActive(deviceID string) bool {
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, run := range m.active {
		if discussionRunHasDevice(run, deviceID) {
			return true
		}
	}
	return false
}

// SyncDeviceDiscussionMode 在设备重连后恢复讨论状态。与讨论开始/结束使用同一把锁，
// 避免恢复标志与讨论结束并发时残留 discussion_active。
func (m *DiscussionManager) SyncDeviceDiscussionMode(deviceID string, set func(bool)) {
	if m == nil || set == nil {
		return
	}
	deviceID = strings.TrimSpace(deviceID)
	if deviceID == "" {
		return
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	for _, run := range m.active {
		if discussionRunHasDevice(run, deviceID) {
			set(true)
			return
		}
	}
	set(false)
}

func (m *DiscussionManager) setDiscussionMode(run *discussionRun, active bool) {
	m.mu.Lock()
	devices := make(map[string]struct{}, len(run.participants)+1)
	devices[run.initiator] = struct{}{}
	for _, participant := range run.participants {
		devices[participant.DeviceID] = struct{}{}
	}
	var managers []*chat.ChatManager
	for deviceID := range devices {
		if !active && m.deviceInActiveRunLocked(deviceID, run.id) {
			continue
		}
		if manager, ok := m.app.GetChatManager(deviceID); ok && manager != nil {
			managers = append(managers, manager)
		}
	}
	m.mu.Unlock()

	for _, manager := range managers {
		manager.SetDiscussionActive(active)
		if !active {
			// 讨论结束：让设备退出聆听回待机，否则实时聆听会话会一直开着
			// 麦克风，把房间回声/环境声当成用户输入继续自问自答。
			if err := manager.SendListenStop(); err != nil {
				log.Warnf("讨论结束向 %s 发送 listen stop 失败: %v", manager.GetDeviceId(), err)
			}
		}
	}
}

func (m *DiscussionManager) deviceInActiveRunLocked(deviceID, exceptRunID string) bool {
	for id, run := range m.active {
		if id == exceptRunID {
			continue
		}
		if discussionRunHasDevice(run, deviceID) {
			return true
		}
	}
	return false
}

// sendPeerSpeech notifies every participant except the current speaker that a
// robot-to-robot turn started, produced text, or finished. The speaker itself
// continues through the normal LLM/TTS path and does not receive a peer event.
// emotion/intensity 只在 sentence_start 时携带（发言者情绪），随字幕一起
// 发给听众，让听众设备同步演出发言者的表情。
func (m *DiscussionManager) sendPeerSpeech(run *discussionRun, speaker discussion.Participant, turnID uint64, state, text, emotion string, emotionIntensity int) {
	if m == nil || run == nil || !discussionPeerEventsEnabled() {
		return
	}
	options := chat.PeerSpeechOptions{
		RoomID:           run.id,
		TurnID:           turnID,
		OriginDeviceID:   speaker.DeviceID,
		SpeakerName:      speaker.DisplayName,
		Role:             msgdata.PeerRoleBot,
		Priority:         msgdata.PeerPriorityNormal,
		Emotion:          emotion,
		EmotionIntensity: emotionIntensity,
	}
	for _, peer := range run.participants {
		if peer.DeviceID == speaker.DeviceID {
			continue
		}
		manager, ok := m.app.GetChatManager(peer.DeviceID)
		if !ok || manager == nil {
			continue
		}
		peerOptions := options
		peerOptions.PeerID = peer.DeviceID
		if err := manager.SendPeerSpeech(state, text, peerOptions); err != nil {
			log.Warnf("讨论 id=%s 向 %s(%s) 发送 peer %s 失败: %v",
				run.id, peer.DisplayName, peer.DeviceID, state, err)
		}
	}
}

func (m *DiscussionManager) speakNotice(deviceID, text string) {
	manager, ok := m.app.GetChatManager(deviceID)
	if !ok || manager == nil || strings.TrimSpace(text) == "" {
		return
	}
	go func() {
		if err := manager.InjectMessage(text, true, true); err != nil {
			log.Warnf("设备 %s 播放讨论提示失败: %v", deviceID, err)
		}
	}()
}

func discussionRunTouches(run *discussionRun, devices map[string]struct{}) bool {
	if _, ok := devices[run.initiator]; ok {
		return true
	}
	for _, participant := range run.participants {
		if _, ok := devices[participant.DeviceID]; ok {
			return true
		}
	}
	return false
}

func discussionRunHasDevice(run *discussionRun, deviceID string) bool {
	if run == nil {
		return false
	}
	if run.initiator == deviceID {
		return true
	}
	for _, participant := range run.participants {
		if participant.DeviceID == deviceID {
			return true
		}
	}
	return false
}

func participantNames(participants []discussion.Participant) []string {
	names := make([]string, 0, len(participants))
	for _, participant := range participants {
		names = append(names, participant.DisplayName)
	}
	return names
}

func trimDiscussionReply(text string, maxChars int) string {
	text = strings.TrimSpace(text)
	if maxChars <= 0 {
		return text
	}
	runes := []rune(text)
	if len(runes) <= maxChars {
		return text
	}
	return string(runes[:maxChars])
}

func sleepDiscussionGap(ctx context.Context) error {
	gap := time.Duration(viper.GetInt("discussion.gap_ms")) * time.Millisecond
	if gap <= 0 {
		gap = 400 * time.Millisecond
	}
	timer := time.NewTimer(gap)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func discussionEnabled() bool {
	if !viper.IsSet("discussion.enabled") {
		return true
	}
	return viper.GetBool("discussion.enabled")
}

func discussionPeerEventsEnabled() bool {
	if !viper.IsSet("discussion.send_peer_events") {
		return true
	}
	return viper.GetBool("discussion.send_peer_events")
}

func discussionMaxRounds() int {
	rounds := viper.GetInt("discussion.max_rounds")
	if rounds <= 0 {
		return 2
	}
	return rounds
}

func discussionMaxParticipants() int {
	count := viper.GetInt("discussion.max_participants")
	if count <= 0 {
		return 4
	}
	return count
}

func discussionTranscriptReplyMaxChars() int {
	count := viper.GetInt("discussion.transcript_reply_max_chars")
	if count <= 0 {
		return 200
	}
	return count
}

func discussionTriggerKeywords() []string {
	keywords := viper.GetStringSlice("discussion.trigger_keywords")
	if len(keywords) == 0 {
		return nil
	}
	return keywords
}

func discussionStopKeywords() []string {
	keywords := viper.GetStringSlice("discussion.stop_keywords")
	if len(keywords) == 0 {
		return defaultDiscussionStopKeywords
	}
	return keywords
}

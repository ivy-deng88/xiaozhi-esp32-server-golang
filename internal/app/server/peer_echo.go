package server

import (
	"context"
	"time"

	log "xiaozhi-esp32-server-golang/logger"
)

// peerRecentTtsTextsForDevice 返回同用户其他设备最近播报的 TTS 文本（每台
// 设备一个列表），供跨设备回声抑制判定使用。
//
// 同房间两台设备同时处于聆听会话时，一台的 TTS 会被另一台麦克风听成用户
// 输入；若人设互相点名（例如两个虫子角色），就会自发对聊。本机回声抑制
// 只比对自己的播报文本，管不到对方，所以这里按讨论名册取同用户设备，
// 只收集仍在回声保护期内的对端文本——保护期外对端没有在播报，不参与判定。
// 名册走 deviceRosterClient 的短缓存，正常路径不产生额外请求；查询失败
// 时返回 nil，退化为仅本机回声抑制，不影响正常对话。
func (a *App) peerRecentTtsTextsForDevice(excludeDeviceID string) [][]string {
	if a == nil || a.discussionManager == nil || a.discussionManager.roster == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	devices, err := a.discussionManager.roster.List(ctx, excludeDeviceID)
	if err != nil {
		log.Debugf("设备 %s 获取同用户设备名册失败，跳过跨设备回声抑制: %v", excludeDeviceID, err)
		return nil
	}
	var out [][]string
	for _, device := range devices {
		if device.DeviceID == "" || device.DeviceID == excludeDeviceID {
			continue
		}
		manager, ok := a.chatManagers.Get(device.DeviceID)
		if !ok || manager == nil {
			continue
		}
		clientState := manager.GetClientState()
		if clientState == nil || !clientState.IsTtsEchoGuardActive() {
			continue
		}
		if texts := clientState.GetRecentTtsTexts(); len(texts) > 0 {
			out = append(out, texts)
		}
	}
	return out
}

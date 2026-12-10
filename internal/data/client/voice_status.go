package client

type VoiceStatus struct {
	HaveVoice            bool  //上次是否有说话
	HaveVoiceLastTime    int64 //最后说话时间
	VoiceStop            bool  //是否停止说话
	SilenceThresholdTime int64 //无声音持续时间阈值
}

func (v *VoiceStatus) Reset() {
	v.HaveVoice = false
	v.HaveVoiceLastTime = 0
	v.VoiceStop = false
}

// ResetVoiceDetected 只清除“是否检测到语音”的状态，保留 VoiceStop。
// OnVoiceSilence 之后必须复位 HaveVoice，否则 VAD 循环会把 clientHaveVoice
// 一直当成 true：静音帧和 TTS 回声会绕过 VAD 门控无条件送进 ASR，
// 并且“首帧语音裁剪”逻辑永远不会再触发。
func (v *VoiceStatus) ResetVoiceDetected() {
	v.HaveVoice = false
	v.HaveVoiceLastTime = 0
}

func (v *VoiceStatus) IsSilence(diffMilli int64) bool {
	return diffMilli > v.SilenceThresholdTime
}

func (v *VoiceStatus) GetClientHaveVoice() bool {
	return v.HaveVoice
}

func (v *VoiceStatus) SetClientHaveVoice(haveVoice bool) {
	v.HaveVoice = haveVoice
}

func (v *VoiceStatus) GetClientHaveVoiceLastTime() int64 {
	return v.HaveVoiceLastTime
}

func (v *VoiceStatus) SetClientHaveVoiceLastTime(lastTime int64) {
	v.HaveVoiceLastTime = lastTime
}

func (v *VoiceStatus) GetClientVoiceStop() bool {
	return v.VoiceStop
}

func (v *VoiceStatus) SetClientVoiceStop(voiceStop bool) {
	v.VoiceStop = voiceStop
}

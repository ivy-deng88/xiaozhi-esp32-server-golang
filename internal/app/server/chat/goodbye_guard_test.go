package chat

import (
	"testing"

	data_client "xiaozhi-esp32-server-golang/internal/data/client"
)

// 回归测试：goodbye 播报期间不能被打断。
//
// 实测 2026-12-12：设备说“拜拜”后服务端开始播“好的，再见！期待下次与您聊天～”，
// realtime 模式下上行仍然开着，这段播报的回声被 ASR 识别成“好的，再见”，
// 命中退出词白名单，反过来 stopSpeaking 掐掉了正在播的 goodbye
// （日志：发送再见语失败: TTS 处理上下文已取消），设备表现是话没说完就断连。
func TestGoodbyeGuardSuppressesInterrupts(t *testing.T) {
	session := &ChatSession{clientState: &data_client.ClientState{}}

	if session.isSpeakingGoodbye() {
		t.Fatal("goodbye flag must start clear")
	}

	session.setSpeakingGoodbye(true)
	if !session.isSpeakingGoodbye() {
		t.Fatal("goodbye flag must be set")
	}
	// 显式置 false 而不是翻转，保证 defer 复位语义正确。
	session.setSpeakingGoodbye(false)
	if session.isSpeakingGoodbye() {
		t.Fatal("goodbye flag must be cleared by an explicit false")
	}

	// nil session 上的查询必须安全返回 false，所有打断路径都要先过这一关。
	var nilSession *ChatSession
	if nilSession.isSpeakingGoodbye() {
		t.Fatal("nil session must report not speaking goodbye")
	}
	nilSession.setSpeakingGoodbye(true)
}

// 打断语在 goodbye 期内也必须被识别为打断语本身（白名单逻辑不受影响），
// 只是调用方必须自己检查 isSpeakingGoodbye 再决定是否执行打断。
func TestGoodbyeGuardDoesNotChangePhraseMatching(t *testing.T) {
	session := &ChatSession{clientState: &data_client.ClientState{}}
	session.setSpeakingGoodbye(true)

	// “好的，再见”正是实测中把 goodbye 自己掐掉的那句回声。
	if !session.checkExitWords("好的，再见") {
		t.Fatal("exit-word matching must stay unchanged; the guard lives in the caller")
	}
	if !session.isInterruptPhrase("停") {
		t.Fatal("interrupt-phrase matching must stay unchanged; the guard lives in the caller")
	}
}

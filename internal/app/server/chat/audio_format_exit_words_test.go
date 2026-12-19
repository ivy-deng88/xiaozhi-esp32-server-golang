package chat

import (
	"testing"
	"time"

	data_audio "xiaozhi-esp32-server-golang/internal/data/audio"
	data_client "xiaozhi-esp32-server-golang/internal/data/client"
	utypes "xiaozhi-esp32-server-golang/internal/domain/config/types"
)

func TestApplyOutputAudioFormatForHelloUses24kForAecDevice(t *testing.T) {
	clientState := &data_client.ClientState{
		DeviceConfig: utypes.UConfig{},
	}

	applyOutputAudioFormatForHello(clientState, &data_client.ClientMessage{
		Features: map[string]bool{"aec": true},
		AudioParams: &data_audio.AudioFormat{
			SampleRate:    data_audio.SampleRate,
			FrameDuration: data_audio.FrameDuration,
			Format:        data_audio.Format,
		},
	})

	if clientState.OutputAudioFormat.SampleRate != 24000 {
		t.Fatalf("sample rate = %d, want 24000", clientState.OutputAudioFormat.SampleRate)
	}
	if clientState.OutputAudioFormat.FrameDuration != data_audio.FrameDuration {
		t.Fatalf("frame duration = %d, want %d", clientState.OutputAudioFormat.FrameDuration, data_audio.FrameDuration)
	}
}

func TestApplyOutputAudioFormatForTTSKeepsHello24kAfterReload(t *testing.T) {
	clientState := &data_client.ClientState{
		DeviceConfig:           utypes.UConfig{},
		HelloSupports24kOutput: true,
	}

	applyOutputAudioFormatForTTS(clientState)

	if clientState.OutputAudioFormat.SampleRate != 24000 {
		t.Fatalf("sample rate = %d, want 24000", clientState.OutputAudioFormat.SampleRate)
	}
}

func TestShouldDropTtsEchoAfterTtsStop(t *testing.T) {
	setViperValueForTest(t, "wakeup_words", []string{"你好小智"})
	state := &data_client.ClientState{}
	state.AddRecentTtsText("你好！")
	state.AddRecentTtsText("你好，我是小智，有什么需要帮助的。")
	state.ArmTtsEchoGuard(1500 * time.Millisecond)
	session := &ChatSession{clientState: state}

	if !session.shouldDropTtsEcho("总你好。") {
		t.Fatal("expected garbled echo of TTS text to be dropped")
	}
	if !session.shouldDropTtsEcho("你。") {
		t.Fatal("expected one-character echo of TTS text to be dropped")
	}
	if !session.shouldDropTtsEcho("你好。") {
		t.Fatal("expected short prefix echo of long welcome text to be dropped")
	}
	if !session.shouldDropTtsEcho("啊，没意思。") {
		t.Fatal("expected short unrelated ASR during echo guard to be dropped")
	}
	if session.shouldDropTtsEcho("停") {
		t.Fatal("explicit stop command should not be dropped")
	}
	if session.shouldDropTtsEcho("拜拜") {
		t.Fatal("exit word should not be dropped")
	}
	if session.shouldDropTtsEcho("今天天气怎么样") {
		t.Fatal("unrelated ASR should not be dropped")
	}
	if session.shouldDropTtsEcho("你好小智") {
		t.Fatal("wakeup word should not be dropped")
	}
}

func TestTtsEchoGuardKeepsRecentTextsAndFiltersPlaybackAsr(t *testing.T) {
	setViperValueForTest(t, "wakeup_words", []string{"你好小智"})
	state := &data_client.ClientState{}
	state.AddRecentTtsText("你好，我是小智，很高兴认识你。")
	state.ArmTtsEchoGuard(3 * time.Second)
	state.SetTtsStart(true)
	session := &ChatSession{clientState: state}

	if session.shouldDropTtsEcho("你要是不放，我就来。") {
		t.Fatal("normal ASR during TTS playback should be allowed to interrupt")
	}
	if session.shouldDropTtsEcho("换一个") {
		t.Fatal("common short command should be allowed during TTS playback")
	}
	if session.shouldDropTtsEcho("等一下") {
		t.Fatal("explicit interrupt should be allowed during TTS playback")
	}
	if !session.shouldDropTtsEcho("啊，没意思。") {
		t.Fatal("filler-prefixed echo fragment should be dropped")
	}

	state.ClearTtsEchoGuard()
	if len(state.GetRecentTtsTexts()) != 1 {
		t.Fatal("clearing echo guard should keep recent TTS texts")
	}
}

func TestShouldDropTtsEchoRequiresActiveGuard(t *testing.T) {
	state := &data_client.ClientState{}
	state.AddRecentTtsText("你好！")
	session := &ChatSession{clientState: state}

	if session.shouldDropTtsEcho("总你好。") {
		t.Fatal("echo filter should be inactive before TTS stop")
	}
}

func TestShouldDropTtsEchoCrossDevice(t *testing.T) {
	setViperValueForTest(t, "wakeup_words", []string{"你好小智", "你好小黄", "你好小红"})
	state := &data_client.ClientState{DeviceID: "device-b"}
	session := &ChatSession{
		clientState: state,
		peerTtsTextsProvider: func(excludeDeviceID string) [][]string {
			if excludeDeviceID != "device-b" {
				t.Fatalf("provider excludeDeviceID = %q, want device-b", excludeDeviceID)
			}
			return [][]string{{"哼！", "又是你这个蠢货！", "小黄？你怎么突然变成小黄了！"}}
		},
	}

	// 本机无播报（无回声保护期）时，对端正在播报的文本被本机听到也应丢弃。
	if !session.shouldDropTtsEcho("又是你这个蠢货") {
		t.Fatal("peer TTS echo should be dropped without own echo guard")
	}
	// 与对端播报无关的用户输入放行。
	if session.shouldDropTtsEcho("今天天气怎么样") {
		t.Fatal("unrelated user input should be allowed")
	}
	// 唤醒词豁免：不会被当成对端回声丢弃。
	if session.shouldDropTtsEcho("你好小红") {
		t.Fatal("wakeup word should not be dropped as peer echo")
	}

	session.peerTtsTextsProvider = nil
	if session.shouldDropTtsEcho("又是你这个蠢货") {
		t.Fatal("without peer provider, peer-like text should be allowed")
	}
}

func TestCheckExitWordsUsesConfiguredWordsAndDefaults(t *testing.T) {
	session := &ChatSession{clientState: &data_client.ClientState{}}

	if !session.checkExitWords("拜拜") {
		t.Fatal("default exit words should contain 拜拜")
	}

	setViperValueForTest(t, "chat.exit_words", []string{"收工"})
	setViperValueForTest(t, "exit_words", []string{})

	if !session.checkExitWords("好的，收工") {
		t.Fatal("configured exit word should be recognized")
	}
	if session.checkExitWords("拜拜") {
		t.Fatal("default exit words should not be used when configured words exist")
	}
}

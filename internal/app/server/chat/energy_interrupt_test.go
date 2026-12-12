package chat

import (
	"math"
	"testing"

	"github.com/spf13/viper"
)

// 音量打断的门限标定自固件实测，这里把它对 normalized float32 PCM 的行为钉住：
// 残差（0.003~0.045）必须被挡住，真人插话（约 0.35）必须放行。
func TestConfiguredRealtimeEnergyInterruptRMS(t *testing.T) {
	restore := func(key string) {
		old := viper.Get(key)
		t.Cleanup(func() { viper.Set(key, old) })
	}

	t.Run("default", func(t *testing.T) {
		restore("chat.realtime_energy_interrupt_rms")
		viper.Set("chat.realtime_energy_interrupt_rms", nil)
		if got := configuredRealtimeEnergyInterruptRMS(); math.Abs(got-defaultRealtimeEnergyInterruptRMS) > 1e-9 {
			t.Fatalf("default gate = %v, want %v", got, defaultRealtimeEnergyInterruptRMS)
		}
	})

	t.Run("clamped", func(t *testing.T) {
		restore("chat.realtime_energy_interrupt_rms")
		viper.Set("chat.realtime_energy_interrupt_rms", 2.5)
		if got := configuredRealtimeEnergyInterruptRMS(); math.Abs(got-1.0) > 1e-9 {
			t.Fatalf("gate = %v, want clamped to 1.0", got)
		}
	})

	t.Run("disabled by zero", func(t *testing.T) {
		restore("chat.realtime_energy_interrupt_rms")
		viper.Set("chat.realtime_energy_interrupt_rms", 0.0)
		if got := configuredRealtimeEnergyInterruptRMS(); got != 0 {
			t.Fatalf("gate = %v, want 0 (channel disabled)", got)
		}
	})
}

func TestPcmFrameRMS(t *testing.T) {
	// 满量程方波：RMS 必须等于 1。
	if got := pcmFrameRMS([]float32{1, -1, 1, -1}); math.Abs(got-1.0) > 1e-9 {
		t.Fatalf("full-scale square rms^2 = %v, want 1", got)
	}
	// 固件实测的残差带上界：int16 RMS 1460 / 32767 ≈ 0.0446。
	quiet := make([]float32, 1024)
	for i := range quiet {
		quiet[i] = 0.0446
	}
	if got := math.Sqrt(pcmFrameRMS(quiet)); got >= defaultRealtimeEnergyInterruptRMS {
		t.Fatalf("residue rms = %v must stay below gate %v", got, defaultRealtimeEnergyInterruptRMS)
	}
	// 真人插话：int16 RMS 11383 / 32767 ≈ 0.347。
	loud := make([]float32, 1024)
	for i := range loud {
		loud[i] = 0.347
	}
	if got := math.Sqrt(pcmFrameRMS(loud)); got < defaultRealtimeEnergyInterruptRMS {
		t.Fatalf("speech rms = %v must pass gate %v", got, defaultRealtimeEnergyInterruptRMS)
	}
	if got := pcmFrameRMS(nil); got != 0 {
		t.Fatalf("empty frame rms = %v, want 0", got)
	}
}

func TestConfiguredInterruptOnVoiceEnergy(t *testing.T) {
	old := viper.Get("chat.interrupt_on_voice_energy")
	t.Cleanup(func() { viper.Set("chat.interrupt_on_voice_energy", old) })

	viper.Set("chat.interrupt_on_voice_energy", nil)
	if !configuredInterruptOnVoiceEnergy() {
		t.Fatal("channel must default to enabled")
	}
	viper.Set("chat.interrupt_on_voice_energy", false)
	if configuredInterruptOnVoiceEnergy() {
		t.Fatal("channel must be disabled when config says false")
	}
}

package mqtt_server

import (
	"encoding/json"
	"testing"

	mqttServer "github.com/mochi-mqtt/server/v2"
	"github.com/mochi-mqtt/server/v2/packets"
	"github.com/spf13/viper"

	client "xiaozhi-esp32-server-golang/internal/data/msg"
)

func testDeviceClient() *mqttServer.Client {
	return &mqttServer.Client{
		ID:         "GID_test@@@c4_9e_7e_1f_c8_5c@@@b296dcd2-705a-415d-b522-3e0c631df413",
		Properties: mqttServer.ClientProperties{Username: []byte("device-user")},
	}
}

func TestDeviceHookACLAllowsDevicePublishAndLifecycle(t *testing.T) {
	viper.Reset()
	defer viper.Reset()
	viper.Set("mqtt_server.username", "admin")
	viper.Set("mqtt.client_id", "xiaozhi_server")

	hook := &DeviceHook{}
	cl := testDeviceClient()

	if !hook.OnACLCheck(cl, client.MDeviceMockPubTopicPrefix, true) {
		t.Fatalf("device-server publish should be allowed")
	}
	// 固件连接后向生命周期主题发布 online/offline，必须放行，否则 broker 会以 not authorized 断开设备。
	if !hook.OnACLCheck(cl, client.MDeviceLifecycleTopic, true) {
		t.Fatalf("lifecycle publish should be allowed for authenticated devices")
	}
	if hook.OnACLCheck(cl, "/p2p/device_public/c4:9e:7e:1f:c8:5c", true) {
		t.Fatalf("direct device_public publish should stay denied")
	}
	if !hook.OnACLCheck(cl, "/p2p/device_sub/c4_9e_7e_1f_c8_5c", false) {
		t.Fatalf("own device_sub subscribe should be allowed")
	}
	if hook.OnACLCheck(cl, "/p2p/device_sub/aa_bb_cc_dd_ee_ff", false) {
		t.Fatalf("other device subscribe should stay denied")
	}
}

func TestDeviceHookOnPublishLifecycleValidation(t *testing.T) {
	viper.Reset()
	defer viper.Reset()
	viper.Set("mqtt_server.username", "admin")
	viper.Set("mqtt.client_id", "xiaozhi_server")

	hook := &DeviceHook{}
	cl := testDeviceClient()

	// 本机身份一致的生命周期事件：不改名直通（主程序按该主题分发处理）。
	ownPayload, _ := json.Marshal(client.MqttLifecycleEvent{
		Type:     client.MqttLifecycleType,
		DeviceID: "c4:9e:7e:1f:c8:5c",
		State:    client.MqttLifecycleStateOnline,
		ClientID: cl.ID,
		Ts:       0,
	})
	pk, err := hook.OnPublish(cl, packets.Packet{
		TopicName: client.MDeviceLifecycleTopic,
		Payload:   ownPayload,
	})
	if err != nil {
		t.Fatalf("own lifecycle publish error: %v", err)
	}
	if pk.TopicName != client.MDeviceLifecycleTopic {
		t.Fatalf("own lifecycle topic rewritten to %q", pk.TopicName)
	}

	// 冒充其他设备的生命周期事件：改投到无人订阅的丢弃主题。
	spoofPayload, _ := json.Marshal(client.MqttLifecycleEvent{
		Type:     client.MqttLifecycleType,
		DeviceID: "aa:bb:cc:dd:ee:ff",
		State:    client.MqttLifecycleStateOffline,
		ClientID: cl.ID,
	})
	pk, err = hook.OnPublish(cl, packets.Packet{
		TopicName: client.MDeviceLifecycleTopic,
		Payload:   spoofPayload,
	})
	if err != nil {
		t.Fatalf("spoofed lifecycle publish error: %v", err)
	}
	if pk.TopicName == client.MDeviceLifecycleTopic {
		t.Fatalf("spoofed lifecycle event must not reach lifecycle topic")
	}

	// 普通 device-server 发布：行为不变，仍转发到 /p2p/device_public/{mac}。
	pk, err = hook.OnPublish(cl, packets.Packet{
		TopicName: client.MDeviceMockPubTopicPrefix,
		Payload:   []byte(`{"type":"hello"}`),
	})
	if err != nil {
		t.Fatalf("device-server publish error: %v", err)
	}
	if want := client.MDevicePubTopicPrefix + "c4_9e_7e_1f_c8_5c"; pk.TopicName != want {
		t.Fatalf("device-server forward topic = %q, want %q", pk.TopicName, want)
	}
}

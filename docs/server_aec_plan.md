# Server-AEC 方案设计

## 1. 背景

当前 `my-s3-diy` 固件使用 device-side AEC：

```text
CONFIG_USE_DEVICE_AEC=y
CONFIG_USE_LOW_COST_DEVICE_AEC=y
```

设备 hello 中上报：

```text
features.aec=false
```

固件内部 AFE 链路为：

```text
AEC(FD_LOW_COST, NLP_VERY_AGGRESSIVE) -> VAD(WebRTC) -> WakeNet
```

实际运行时仍然会出现：

```text
AFE voice out rms=9732 vad=1
```

即 AEC 后仍有残留声音被本地 VAD 判成语音，并上传服务端。服务端 ASR 将 TTS 尾音识别成 `你好。`、`你` 等文本，导致自问自答。

当前项目已经用以下方式兜底：

- 固件在 TTS 结束后的 800ms 内 hard-mute 上行。
- 服务端在 TTS stop 后的 3 秒内，根据最近播放的 TTS 文本过滤相似 ASR。
- 服务端 hello 按设备能力下发 24kHz。

这些方案能缓解问题，但不是真正的回声抵消。**server-AEC 是更接近根治的方向。**

## 2. 目标

实现一个可选的服务端 AEC 链路：

```text
设备切换到 server-AEC
  -> 服务端下发带 timestamp 的 TTS 音频
  -> 设备播放时记录 timestamp
  -> 设备上行麦克风音频时带回对应 timestamp
  -> 服务端找到同一时刻播放的 TTS 参考音频
  -> 在 VAD/ASR 前抵消回声
```

最终目标：

1. TTS 回声不再进入 ASR。
2. 用户仍可在 TTS 播放中打断。
3. 不依赖文本相似度兜底。
4. device-AEC 与 server-AEC 二者可选，默认保持 device-AEC。

## 3. 当前协议基础

### 3.1 固件能力上报

固件在 hello 中通过 `features.aec` 表示是否启用 server-AEC：

```text
CONFIG_USE_SERVER_AEC=y -> features.aec=true
CONFIG_USE_SERVER_AEC=n -> features.aec=false
```

当前设备日志：

```text
features=map[aec:false ...]
```

说明当前没有启用 server-AEC。

### 3.2 device-AEC 与 server-AEC 互斥

固件里有明确约束：

```cpp
#if CONFIG_USE_DEVICE_AEC && CONFIG_USE_SERVER_AEC
#error "CONFIG_USE_DEVICE_AEC and CONFIG_USE_SERVER_AEC cannot be enabled at the same time"
#elif CONFIG_USE_DEVICE_AEC
    aec_mode_ = kAecOnDeviceSide;
#elif CONFIG_USE_SERVER_AEC
    aec_mode_ = kAecOnServerSide;
#else
    aec_mode_ = kAecOff;
#endif
```

所以启用 server-AEC 时必须同时关闭 device-AEC。

### 3.3 固件已有 timestamp 队列

固件在 `CONFIG_USE_SERVER_AEC` 下会把服务端下发的 TTS 包 timestamp 记录到队列：

```cpp
timestamp_queue_.push_back(task.timestamp);
```

随后上行麦克风音频时，从队列取出 timestamp 写入上行包：

```cpp
if (type == kAudioTaskTypeEncodeToSendQueue && !timestamp_queue_.empty()) {
    task.timestamp = timestamp_queue_.front();
    timestamp_queue_.pop_front();
}
```

### 3.4 MQTT UDP 包头已有 timestamp 字段

固件协议：

```text
|type 1u|flags 1u|payload_len 2u|ssrc 4u|timestamp 4u|sequence 4u|
|payload payload_len|
```

所以协议层不需要重新设计，只需要服务端正确使用。

### 3.5 Go 服务端目前没有使用 timestamp

当前 Go 端 UDP 解密只读取 sequence：

```go
seqNum := binary.BigEndian.Uint32(data[12:16])
s.RemoteSeq = seqNum
```

下行加密时只写入 length / nonce / sequence，没有写入明确的 TTS timestamp：

```go
encrypted[0] = 0x01
binary.BigEndian.PutUint16(encrypted[2:], uint16(len(data)))
copy(encrypted[4:12], s.Nonce[:])
binary.BigEndian.PutUint32(encrypted[12:], s.LocalSeq)
```

所以 server-AEC 需要先打通 timestamp 通道。

## 4. 总体架构

推荐架构：

```text
                 ┌──────────────────────┐
                 │ TTS Provider / PCM   │
                 └──────────┬───────────┘
                            │
                 保存参考 PCM + timestamp
                            │
                            v
                 ┌──────────────────────┐
                 │ TTS Reference Buffer │
                 └──────────┬───────────┘
                            │
Opus 编码下行 ──────────────┤
                            v
                         设备播放
                            │
                 带回 playback timestamp
                            v
             上行音频包 timestamp -> 服务端解析
                            │
                            v
                 ┌──────────────────────┐
                 │ AEC Processor        │
                 │ mic - reference      │
                 └──────────┬───────────┘
                            v
                   VAD / ASR / LLM
```

## 5. 分阶段实施

### 阶段 1：timestamp 通道

目标：验证设备能正确回传服务端写入的 timestamp。

服务端改动：

1. `UdpSession.Encrypt` 写入下行 timestamp。
2. `UdpSession.Decrypt` 解析上行 timestamp。
3. 上行 timestamp 随音频帧传到 `ASRManager.ProcessVadAudio`。
4. 增加 debug 日志，打印：

```text
device_id
downlink_timestamp
uplink_timestamp
sequence
```

固件改动：

1. 临时可以保持 device-AEC，只观察字段。
2. 后续切到 server-AEC 后再验证 timestamp 队列。

验收标准：

```text
服务端能看到上行音频帧带回非零 timestamp
timestamp 与最近下发的 TTS 帧有关联
```

### 阶段 2：TTS 参考音频缓存

目标：服务端保存可用于 AEC 的原始 PCM。

需要在 TTS 生成流程中保存：

```text
device_id
session_id
timestamp
sample_rate=16000 的 PCM 数据
frame_duration
写入时间
```

注意：

- 当前下发是 24kHz Opus。
- 上行 mic 是 16kHz。
- AEC 参考 PCM 需要重采样到 16kHz。
- 缓存长度建议 5~10 秒。
- 按设备隔离，避免多设备串音。

涉及文件：

```text
internal/app/server/chat/tts.go
internal/app/server/chat/server_transport.go
internal/domain/audio/
```

### 阶段 3：接入 AEC 算法

推荐不要手写简单减法，优先接成熟库：

候选：

```text
WebRTC AEC
SpeexDSP AEC
其他 C/C++ AEC 库，通过 cgo 接入
```

当前项目已经有 CGO 环境，新增 cgo 依赖可行。

新增包建议：

```text
internal/domain/audio/aec/
```

接口建议：

```go
type Processor interface {
    CancelEcho(micPCM []int16, refPCM []int16) []int16
    Reset()
    Close()
}
```

处理位置：

```text
Opus 解码后的 PCM
  -> AEC
  -> VAD
  -> ASR
```

不要放在 ASR 结果文本层，文本层只能兜底，不能真正抵消。

### 阶段 4：固件切换到 server-AEC

修改固件 board 配置：

```text
CONFIG_USE_DEVICE_AEC=n
CONFIG_USE_LOW_COST_DEVICE_AEC=n
CONFIG_USE_SERVER_AEC=y
```

然后重新编译并烧录。

设备 hello 应显示：

```text
features.aec=true
```

服务端 hello 协商仍应下发：

```text
output_sample_rate=24000
frame_duration=60
```

### 阶段 5：开关与灰度

建议增加配置：

```yaml
server_aec:
  enable: false
```

或放到后台聊天设置：

```text
启用 Server-AEC
AEC 算法
AEC 滤波长度
AEC 双讲阈值
参考音频缓存时长
```

灰度策略：

1. 默认关闭。
2. 设备 `features.aec=true` 且配置开启时启用。
3. 否则继续走现有 device-AEC + 文本过滤。

## 6. 风险点

### 6.1 双讲

用户和 TTS 同时说话时，AEC 可能把用户声音也抵消。  
需要算法支持 double-talk detection。

### 6.2 采样率与帧对齐

当前链路：

```text
TTS: 24kHz / 60ms
Mic: 16kHz / 60ms
```

AEC 前必须统一到 16kHz，并按 timestamp 对齐。

### 6.3 UDP 丢包/乱序

日志里曾出现：

```text
wrong sequence: 100, expected: 98
```

这会影响参考音频对齐。AEC 模块需要容忍短时丢包，必要时插入静音帧或复用上一帧。

### 6.4 WebSocket 协议版本

WebSocket v2 才有 timestamp，v3 没有。  
当前设备主要用 MQTT UDP。若未来切 WebSocket，需要让固件使用 v2 或扩展协议。

### 6.5 CPU 成本

AEC 是实时信号处理。单设备可以接受，多设备讨论场景下需要评估 CPU 占用。

## 7. 验证方法

### 7.1 日志验证

服务端应打印：

```text
server AEC enabled: device=... hello_features.aec=true
TTS reference cached: timestamp=... frames=...
uplink timestamp=... reference matched=true
AEC suppressed echo: device=... residual_before=... residual_after=...
```

### 7.2 功能验证

固定测试语句：

```text
你好小智
```

观察：

- TTS 播放“你好，我是小智，有什么需要帮助的。”
- 播放结束后设备不应上报 `>> 你好。`
- 用户立即说“今天天气怎么样”应正常识别。

### 7.3 打断验证

TTS 播放过程中说：

```text
停一下
```

期望：

- AEC 不应抵消用户声音。
- 服务端应正常识别打断。
- 当前 TTS 被停止。

### 7.4 多设备验证

两台设备同时在线时：

- AEC reference buffer 必须按 device_id 隔离。
- 一台设备播放不应影响另一台设备的上行音频。

## 8. 当前结论

server-AEC 可行，但属于中等偏大的改造，不应在当前文本过滤方案稳定前贸然切换。

推荐顺序：

```text
保持 device-AEC + 文本回声过滤作为当前方案
  -> 先实现 timestamp 通道与日志
  -> 再实现 TTS reference buffer
  -> 再接 AEC 算法
  -> 最后切换固件到 CONFIG_USE_SERVER_AEC
```

这样可以分阶段验证风险，避免一次性同时改固件和核心音频链路。

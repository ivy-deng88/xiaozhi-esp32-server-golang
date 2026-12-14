# 机器人对端状态事件（peer）

讨论进行中，服务端会向除当前发言者以外的参与设备下发 `type: peer` JSON 控制消息。
该消息用于端侧识别当前发言机器人、显示名称和讨论轮次。

## 1. 消息字段

| 字段 | 说明 |
| --- | --- |
| `state` | `start` / `sentence_start` / `stop` / `abort` |
| `text` | `sentence_start` 时携带本轮回复文本 |
| `room_id` | 当前讨论实例 ID |
| `turn_id` | 当前轮次序号 |
| `origin_device_id` | 当前发言机器人 device_id |
| `speaker_name` | 当前发言机器人显示名 |
| `peer_id` | 接收事件的目标设备 device_id |
| `role` | 当前为 `bot` |
| `priority` | 当前为 `normal` |
| `emotion` | `sentence_start` 时可选，发言者本轮回复的情绪名（由回复开头的 `[[emo:...]]` 标记解析）；发言者自身通过 `llm` 消息同步收到同一情绪 |
| `emotion_intensity` | 可选，0–100 的情绪强度；缺省时固件用该表情的默认强度 |

该事件只承载控制信息和文本，不复制发言机器人的 TTS 音频流。
可通过 `discussion.send_peer_events: false` 关闭该事件下发。

## 2. 实现状态

> **2026-12-12 更新：v0.0.1 版本说明中"固件侧尚未处理 peer 事件；当前固件会忽略
> 未知消息类型"已过期。**

固件侧现已实现完整处理，位置 `xiaozhi-esp32/main/application.cc`：

| 服务端 `state` | 固件行为 |
| --- | --- |
| `start` | `HandlePeerMessage` → `BeginPeerSpeech()`，置 `peer_speaking_`，display 显示发言者名称，表情转 `neutral` |
| `sentence_start` | `UpdatePeerSpeechText()` 把对端回复文本推送到屏幕；若带 `emotion` 字段，同步调用 `SetEmotion()` 让听众设备演出发言者的表情（强度见 `emotion_intensity`） |
| `stop` | `IsCurrentPeerTurn()` 校验后 `EndPeerSpeech(false)` |
| `abort` | `IsCurrentPeerTurn()` 校验后 `EndPeerSpeech(true)` |

`BeginPeerSpeech()` 还会做几件事，端侧调试时值得注意：

- 若设备正在 `kDeviceStateNotifying`，先 `StopNotification()` 再进入对端发言。
- 非 `idle` / `listening` / `speaking` 状态直接拒绝并打日志（`Ignore peer speech start in state ...`）。
- 清掉 `play_popup_on_listening_` 和 `pending_listening_start_`，避免对端发言被打断。
- `display->SetStatus(peer_speaker_name_)` 直接显示对端名字。

旧固件不认识 `peer` 类型时只会记录 unknown message，不影响原有讨论和人机对话——
这一条兼容性描述在 v0.0.1 时成立，现在新旧固件可混用。

## 3. 相关文档

- 讨论能力总览与配置：[discussion.md](discussion.md)
- 设备端行为细节见固件仓库 `main/boards/my-s3-diy/docs/`

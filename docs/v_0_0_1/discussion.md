# 多设备机器人讨论（v0.0.1 MVP）

本篇记录 v0.0.1 新增的**多设备机器人讨论**能力：功能设计、使用方式、技术流程、
内部接口和配置项。版本元信息和总索引见 [README.md](README.md)。

> 本文是 2026-12-09 的版本实现记录，内容按当时代码状态描述。
> 2026-12-12 固件侧已实现 `peer` 事件处理，见 [peer-events.md](peer-events.md) 的状态说明。

## 1. 功能设计

### 1.1 多机器人讨论

- 从用户文本中识别讨论触发词。
- 根据设备昵称、智能体昵称、智能体名称和设备标识匹配参与者。
- 参与者发言顺序按昵称在用户原话中首次出现的位置决定。
- 支持按轮次轮流发言，默认 2 轮，即每位参与者最多发言 2 次。
- 每轮发言会把当前主题和已有讨论记录加入 prompt，供下一位机器人参考。
- 参与设备必须属于同一用户且处于在线状态；在线参与者少于 2 台时不会启动讨论。
- 新讨论如果与正在进行的讨论涉及同一设备，将停止旧讨论并由新讨论接管。

### 1.2 可等待的发言注入

新增 `ChatManager.Talk(ctx, message)`：

1. 复用现有主动播报和 `speak_request` 准备逻辑。
2. 把讨论文本注入设备的正常对话队列。
3. 等待本轮 LLM 回复和 TTS 播放收尾。
4. 返回本轮 assistant 的完整文本，供讨论编排器写入上下文并驱动下一位。
5. 单轮默认超时 90 秒，避免某个设备异常时永久阻塞。

### 1.3 回声抑制

机器人扬声器播放 TTS 时，其他机器人可能通过麦克风再次识别到这段语音。本版本通过"讨论模式"抑制这种回声循环：

- 讨论开始后，发起设备和所有参与者进入讨论模式。
- 讨论模式下的普通 ASR 输入会被忽略，不会触发新的普通 LLM 回复。
- 讨论注入的发言带有专用上下文标记，不会被上述规则拦截。
- 讨论模式下同步抑制 VAD/ASR 打断、`listen detect` 和 `abort` 对当前讨论的干扰。
- TTS 播放结束后不会因为 MQTT `auto_listen=false` 而立即进入 goodbye 流程。

### 1.4 停止讨论

讨论期间用户介入有三条信号路径，任意一条都会取消整场讨论：

1. **唤醒任意参与设备**（用它自己的唤醒词）或**按对话键打断发言中的设备**：
   唤醒词 detect / abort 是本地确定性信号，不依赖云 ASR，隔着另一台机器人的
   TTS 也能触发。固件只从用户动作发 abort（唤醒打断、对话键、开始聆听键），
   没有自动路径。
2. **说完整停止词**（对已进入聆听的参与设备说）：停止讨论、结束讨论、
   别讨论了、不要讨论了、讨论结束。
3. **短促停止语**：停、停下、停止、别说了、安静等，以及被截断的完整词形态
   （别讨论、不要讨论、停讨论）。实测中隔着 TTS 喊话时 ASR 常把「停止讨论」
   听成「停。」「停车。」或把「别讨论了」丢尾字听成「别讨论。」，精确长词
   命中不了，故短句单独判定（收紧在 `discussion.IsStopUtterance`，长句中的
   「停」字不算）。

停止后会取消当前讨论协程、停止参与设备的 TTS、向参与者发送
`{"type":"listen","state":"stop"}` 回待机，并在操作设备上播报"讨论已停止"。
讨论模式下除上述信号外的普通输入仍会被忽略。

### 1.5 设备名册查询

主服务需要知道当前设备所属用户下有哪些机器人。本版本在控制台新增内部设备名册接口，并做 60 秒短缓存，避免每次讨论都查询数据库。

设备名称匹配顺序：

1. `Device.NickName`
2. `Agent.Nickname`
3. `Agent.Name`
4. `Device.DeviceName`

用于显示的机器人名称优先级为：

1. `Device.NickName`
2. `Agent.Nickname`
3. `Agent.Name`
4. `Device.DeviceName`

昵称少于 2 个字符时不会参与别名匹配，避免单字名称误命中普通文本。

## 2. 使用方式

### 2.1 前置条件

- 两台或更多 ESP32 机器人已激活。
- 设备绑定到同一用户。
- 设备昵称已经在控制台设置，例如"小明""小丽"。
- 参与设备当前在线。
- 主服务和 `manager` 控制台后端使用的是包含本版本代码的版本。

### 2.2 开启配置

主服务配置中新增 `discussion` 配置块。配置不写时默认启用；如需关闭，将 `enabled` 设置为 `false`。

```yaml
discussion:
  enabled: true
  send_peer_events: true
  max_rounds: 2
  max_participants: 4
  turn_timeout_seconds: 90
  roster_cache_seconds: 60
  gap_ms: 2400
  transcript_reply_max_chars: 200
  trigger_keywords: ["讨论一下", "商量一下", "聊一聊", "你们说说", "讨论", "商量", "辩论", "聊聊"]
  stop_keywords: ["停止讨论", "结束讨论", "别讨论了", "不要讨论了", "讨论结束"]
```

### 2.3 发起讨论

对任意一台在线机器人说：

```text
小明和小丽，你们讨论一下今晚我应该吃什么
```

预期行为：

1. 服务端命中讨论触发词。
2. 从名册中匹配到"小明""小丽"。
3. 提取主题"今晚我应该吃什么"。
4. 小明先发言，小丽基于小明的发言继续，按默认轮次交替。
5. 用户可以旁听，不需要持续说话。

### 2.4 停止讨论

对参与讨论的任意设备说（或用它自己的唤醒词唤醒它、按对话键打断它，
停止信号说明见 1.4 节）：

```text
停止讨论
```

预期当前 TTS 停止，后续轮次取消，并播报"讨论已停止"。

本地源码启动见 [local-run.md](local-run.md)；本文不重复启动步骤。

## 3. 技术流程

```text
用户语音
  -> ASR
  -> ChatSession.actionDoChat
  -> UserTextInterceptor
       |-- 非讨论请求：继续原有 LLM 流程
       |-- 讨论请求：解析参与者与主题，交给 DiscussionManager

DiscussionManager
  -> 查询同一用户下的在线设备名册
  -> 匹配参与者
  -> 进入讨论模式
  -> 小明发言：peer start -> Talk(prompt) -> peer sentence_start -> peer stop
  -> 小丽发言：peer start -> Talk(prompt + 小明回复) -> peer sentence_start -> peer stop
  -> 小明第二轮
  -> ...
  -> peer abort，停止 TTS，向参与者发送 listen stop（设备回待机），退出讨论模式
```

每个机器人仍然使用自己的 LLM、TTS 和音频通道；讨论编排器只负责决定"谁在什么时候说什么"，不直接替机器人生成音频。

## 4. 内部接口

### 4.1 查询讨论设备名册

```http
GET /api/internal/discussion/devices?device_id=<当前设备ID>
Authorization: Bearer <manager.auth_token>
```

成功响应示例：

```json
{
  "data": {
    "devices": [
      {
        "device_id": "aa:bb:cc:dd:ee:01",
        "device_name": "aa:bb:cc:dd:ee:01",
        "nick_name": "小明",
        "agent_id": 1,
        "agent_name": "聊天助手A",
        "agent_nickname": "小明"
      }
    ]
  }
}
```

行为说明：

- 接口只返回同一用户下已激活的设备。
- 未绑定用户的设备只返回自身，避免跨用户读取设备信息。
- 接口使用内部服务 Token 鉴权。
- 主服务查询失败时不会启动讨论，会回退到普通对话流程。

## 5. 配置项

| 配置项 | 默认值 | 说明 |
| --- | --- | --- |
| `discussion.enabled` | `true` | 是否启用多设备讨论 |
| `discussion.send_peer_events` | `true` | 是否向其他参与设备下发 `type: peer` 状态事件 |
| `discussion.max_rounds` | `2` | 最大讨论轮数，每位参与者最多发言轮数 |
| `discussion.max_participants` | `4` | 单次讨论最大参与者数量 |
| `discussion.turn_timeout_seconds` | `90` | 单台设备单轮发言等待超时 |
| `discussion.roster_cache_seconds` | `60` | 设备名册缓存时间 |
| `discussion.gap_ms` | `400` | 两位机器人发言之间的间隔 |
| `discussion.transcript_reply_max_chars` | `200` | 讨论记录中单条回复最多保留字符数 |
| `discussion.trigger_keywords` | 见配置示例 | 讨论触发词 |
| `discussion.stop_keywords` | 见配置示例 | 停止词 |

配置建议：

- 设备数量较多时，适当降低 `max_participants`，避免单次讨论过长。
- `gap_ms` 必须大于等于 TTS 发送端的提前量（`tts.go` 中 `cacheFrameCount` 对应
  的 2100ms）再加回声/playback 收口余量，否则上一位尾音还在设备解码队列里
  （最长约 3 秒）时下一位就已开口，听感是重叠与截尾。实测 2400ms。注意字幕
  也按相同提前量延迟下发（发送后 2100ms 才显示对应句子）。
- 讨论结束时服务端向全部参与者发送 `{"type":"listen","state":"stop"}`，
  设备据此停上行、回待机；若无此消息，设备会留在 realtime 聆听并把房间
  回声误判为用户输入。固件侧对该消息的处理见固件仓库 `application.cc`
  的 listen/stop 分支。
- 发言方等待收尾以服务端发送时间线为准（无设备播放完成回执）；WiFi 交付
  成簇延迟（实测 1–2 秒）靠上述提前量余量吸收，固件每轮汇总日志
  `TTS turn summary` 的 `drop_full / underrun / push_gap_max` 可用于确认。
- 如果模型响应较慢，可以增大 `turn_timeout_seconds`，但会增加异常设备的等待时间。

# 多设备机器人讨论 MVP 方案

## 1. 场景

用户对一台在线机器人说：

> 小明和小丽，你们讨论一下今晚我应该吃什么

期望系统能够：

1. 识别出用户希望参与讨论的机器人是“小明”和“小丽”。
2. 从用户话中提取讨论主题“今晚我应该吃什么”。
3. 让小明先发言，再把小明的发言作为上下文交给小丽。
4. 按配置轮转若干轮，最终让用户旁听一场自然的双机器人语音讨论。
5. 讨论期间避免机器人互相听到对方 TTS 后再次触发普通对话，形成回声循环。
6. 用户说“停止讨论 / 结束讨论”时，可以取消正在进行的讨论。

人机 1v1 对话继续复用现有 ASR -> LLM -> TTS 链路；多机器人讨论只是在现有链路之上增加编排层。

## 2. 现有基础

- 文本/语音主动注入：`internal/app/server/chat/chat.go` 中的 `ChatManager.InjectMessage`。
- 管理端消息注入接口：`manager/backend/controllers/user.go` 中的 `InjectMessage`。
- 设备在线管理与 `ChatManager` 查询：`internal/app/server/app.go` 中的 `App.GetChatManager`。
- 设备昵称、智能体名称/昵称：`manager/backend/models/models.go` 中的 `Device.NickName`、`Agent.Name`、`Agent.Nickname`。
- ASR 后主流程：`internal/app/server/chat/session.go` 中的 `ChatSession.actionDoChat`。
- LLM 同步回复收尾：`internal/app/server/chat/llm.go` 中的 `HandleLLMResponseChannelSync`。

现有 `InjectMessage` 能把文本注入某个设备并走 LLM + TTS，但存在两个限制：

- 不返回 LLM 的完整回复文本，无法驱动“小明说完给小丽”的轮转。
- MQTT 设备在 `auto_listen=false` 时 TTS 结束后可能触发 goodbye，多轮讨论需要保持会话存活。

## 3. 总体架构

```text
用户语音
  -> ASR
  -> ChatSession.actionDoChat
  -> UserTextInterceptor
       |-- 不是多人讨论：继续原有 LLM 流程
       |-- 是多人讨论：解析参与者与主题，交给 DiscussionManager

DiscussionManager
  -> 查询同一用户下的设备名册
  -> 匹配“小明 / 小丽”等昵称
  -> 小明: ChatManager.Talk(prompt)
  -> 小丽: ChatManager.Talk(prompt + 小明回复)
  -> 小明: 第二轮
  -> ...
```

每个机器人仍然走自己的 LLM、TTS 和音频通道，从自己的扬声器发声。讨论编排层只负责：

- 解析参与者与主题。
- 构造每一轮注入 prompt。
- 等待当前机器人回复完成。
- 把回复写入讨论记录，再驱动下一位。
- 设置/取消参与设备的讨论模式，抑制回声。
- 在其他参与设备上发送 `type: peer` 状态事件，用于标识当前发言机器人和轮次。

当前 `peer` 事件只承载控制信息和文本，不复制当前发言机器人的 TTS 音频流。

## 4. 模块划分

### 4.1 设备名册

主服务需要知道当前设备所属用户下有哪些机器人，以及它们的可识别名称。

新增控制台内部接口：

```http
GET /api/internal/discussion/devices?device_id=<当前设备ID>
Authorization: Bearer <manager.auth_token>
```

返回同一用户下已激活设备的精简列表：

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

名称匹配优先级：

1. `Device.NickName`
2. `Agent.Nickname`
3. `Agent.Name`

主服务对名册做短 TTL 缓存，避免每次触发讨论都访问控制台。

### 4.2 可等待回复注入

为 `ChatManager` 增加：

```go
func (c *ChatManager) Talk(ctx context.Context, message string) (string, error)
```

行为：

1. 复用主动播报链路准备逻辑。
2. 以 `auto_listen=true` 注入文本，避免讨论中途关闭会话。
3. 把文本放入 `chatTextQueue`，走正常 LLM + TTS。
4. 在 LLM 同步收尾时通过 context 回调返回完整 assistant 文本。
5. 等待本轮 TTS 队列收尾后再返回，确保 peer `stop` 事件不会早于 TTS 播放下发。
6. 单轮设置超时，默认 90 秒。

LLM 回调使用一次性 notifier，避免工具调用嵌套导致同一轮回调多次。TTS 收尾通过 `ttsTurnTracker` 实现，并随注入上下文传入 LLM/TTS 队列。

### 4.3 讨论编排

`DiscussionManager` 负责单机进程内的讨论生命周期：

```text
start
  -> resolve roster
  -> parse intent
  -> mark participants discussion_active
  -> for round in 1..N
       for participant in order
         -> peer start -> other participants
         -> Talk(prompt)
         -> peer sentence_start(text) -> other participants
         -> append transcript
         -> peer stop -> other participants
         -> sleep gap
  -> peer abort on stop/cancel
  -> clear discussion_active
```

默认参数：

- 最大轮数：2
- 最大参与设备数：4
- 单轮超时：90 秒
- 轮次间隔：400ms
- 讨论记录中单条回复最多保留 200 个字符

### 4.4 触发解析

触发条件：

- 文本中匹配到至少两个已知设备昵称。
- 文本命中讨论触发词，例如“讨论”“商量”“辩论”“聊聊”“你们说说”。

示例：

```text
小明和小丽，你们讨论一下今晚我应该吃什么
```

解析结果：

```json
{
  "participants": ["小明", "小丽"],
  "topic": "今晚我应该吃什么"
}
```

参与者顺序按名字在用户文本中出现的先后顺序决定。

### 4.5 Prompt 构造

每轮注入 prompt 包含：

- 当前主题。
- 参与者列表。
- 当前机器人身份。
- 讨论记录。
- 发言长度和风格约束。

示例：

```text
【多人语音讨论】
用户正在旁听，你们要用自然口语进行讨论。
主题：今晚我应该吃什么
你是：小明
其他参与者：小丽
要求：直接说话，1~2 句话，60 字以内；不要加“小明：”前缀；不要替别人发言；可以回应上一位。

讨论记录：
用户：小明和小丽，你们讨论一下今晚我应该吃什么
小丽：我觉得火锅不错，热闹一点。

现在轮到你发言：
```

### 4.6 回声抑制与停止

讨论开始时，将发起设备和所有参与者标记为 `discussion_active`。

`actionDoChat` 中：

- 普通 ASR 文本在讨论模式下直接丢弃，避免机器人听到别人 TTS 后再次回复。
- 带 `discussionTurn` 标记的注入文本绕过该限制，正常走 LLM。
- 命中停止词时调用 `DiscussionManager.StopForDevice` 取消讨论并清除讨论模式。

默认停止词：

- 停止讨论
- 结束讨论
- 别讨论了
- 不要讨论了
- 讨论结束

### 4.7 机器人对端状态事件（peer）

讨论进行中，服务端会向除当前发言者以外的参与设备下发 `type: "peer"` JSON 消息。该消息用于端侧识别“当前是谁在发言”，并显示对端机器人身份和讨论轮次。

字段定义：

| 字段 | 说明 |
| --- | --- |
| `type` | 固定为 `peer` |
| `state` | `start` / `sentence_start` / `stop` / `abort` |
| `text` | `sentence_start` 时携带本轮回复文本 |
| `room_id` | 当前讨论实例 ID |
| `turn_id` | 当前轮次序号，从 1 开始 |
| `origin_device_id` | 当前发言机器人的 device_id |
| `speaker_name` | 当前发言机器人显示名 |
| `peer_id` | 接收该事件的参与设备 device_id |
| `role` | 当前固定为 `bot` |
| `priority` | 当前固定为 `normal` |

示例：

```json
{
  "type": "peer",
  "state": "sentence_start",
  "text": "我觉得火锅不错，热闹一点。",
  "room_id": "b3f1c8b0-9f9f-4d3e-9d5f-7c4a7e0c1f21",
  "turn_id": 2,
  "origin_device_id": "aa:bb:cc:dd:ee:01",
  "speaker_name": "小明",
  "peer_id": "aa:bb:cc:dd:ee:02",
  "role": "bot",
  "priority": "normal"
}
```

端侧建议行为：

- `start`：进入“对端机器人发言”状态，显示发言者名称，抑制普通上行，防止把对端 TTS 当成用户输入。
- `sentence_start`：显示对端文本。
- `stop`：退出对端发言状态。
- `abort`：讨论被取消或停止时立即退出对端发言状态。

旧版本固件不认识 `peer` 类型时只会记录 unknown message，不影响原有讨论和人机对话。

## 5. MVP 代码改动

### 主服务

- `internal/app/server/chat/chat.go`
  - 增加用户文本拦截器配置。
  - 增加讨论模式状态。
  - 增加 `Talk` 方法。
  - 增加 `SendPeerSpeech` 入口。
- `internal/app/server/chat/session.go`
  - `actionDoChat` 接入拦截器。
  - 讨论模式下抑制普通 ASR。
  - 讨论注入文本绕过 OpenClaw、退出词和回声抑制。
  - 注入队列支持携带外部 `ttsTurnTracker`。
- `internal/app/server/chat/llm.go`
  - 增加 LLM 回复完成回调。
  - `llmResponseChannelOptions` 支持外部 `ttsTurnTracker`。
- `internal/app/server/chat/server_transport.go`
  - 增加 `PeerSpeechOptions` 和 `SendPeerSpeech`，统一序列化 peer 消息。
- `internal/data/msg/message_types.go`
  - 增加 `ServerMessageTypePeer`、peer 角色/优先级常量和房间/轮次字段。
- `internal/app/server/chat/peer_speech_test.go`
  - peer 消息序列化和 TTS tracker 上下文测试。
- `internal/domain/discussion/`
  - 意图解析、名称匹配、prompt 构造。
- `internal/app/server/discussion_*.go`
  - 名册 HTTP 客户端、讨论管理器、App 接入和 peer 事件下发。

### 控制台

- `manager/backend/controllers/discussion.go`
  - 新增设备名册内部接口。
- `manager/backend/router/router.go`
  - 注册内部路由。

### 配置

```yaml
discussion:
  enabled: true
  send_peer_events: true
  max_rounds: 2
  max_participants: 4
  turn_timeout_seconds: 90
  roster_cache_seconds: 60
  gap_ms: 400
  transcript_reply_max_chars: 200
  trigger_keywords: ["讨论一下", "商量一下", "聊一聊", "你们说说", "讨论", "商量", "辩论", "聊聊"]
  stop_keywords: ["停止讨论", "结束讨论", "别讨论了", "不要讨论了", "讨论结束"]
```

## 6. MVP 验收流程

准备两台已激活、绑定同一用户且同时在线的机器人，分别设置昵称为“小明”“小丽”。

1. 对任意一台机器人说：“小明和小丽，你们讨论一下今晚我应该吃什么”。
2. 预期日志出现“讨论开始”，参与者包含小明和小丽，topic 为“今晚我应该吃什么”。
3. 预期小明先说话，小丽后说话，按默认 2 轮交替；每次发言前会带上上一轮讨论记录。
4. 讨论期间机器人扬声器播放的 TTS 不会触发新的普通 ASR 对话，避免回声循环。
5. 抓取小丽设备的下行消息，预期在小明的每一轮看到 `type: peer` 的 `start`、`sentence_start`、`stop` 事件，且 `origin_device_id`/`speaker_name` 指向小明，`turn_id` 按顺序递增。
6. 对参与讨论的任一机器人说“停止讨论”，预期立即停止当前 TTS 和后续轮次，并下发 `peer` `abort` 事件，同时播报“讨论已停止”。
7. 对单台机器人正常说“你好”等普通内容，仍走原有 ASR -> LLM -> TTS，人机对话不受影响。

控制台侧可单独验证名册接口：

```bash
curl -H "Authorization: Bearer xiaozhi_admin_secret_key" \
  "http://127.0.0.1:8080/api/internal/discussion/devices?device_id=<设备ID>"
```

## 7. 边界与后续演进

MVP 边界：

- 只支持单主服务实例内的在线设备讨论。
- 参与者顺序由名字出现顺序决定，不做智能轮次调度。
- 使用规则解析，不引入额外意图分类模型。
- 讨论期间参与者上的普通用户对话会被抑制，只保留停止词。
- `peer` 事件只下发控制信息和文本，不复制发言机器人的 TTS 音频流。
- 固件侧尚未处理 `peer` 事件；当前固件会忽略未知消息类型。
- 没有持久化的 `room/peer` 关系表，讨论实例只在主服务进程内维护。
- 没有“人类插话优先于机器人讨论”的抢占逻辑，用户目前仅能通过停止词结束讨论。

尚未实现，后续演进：

- 固件侧实现 `peer` 消息处理：显示对端机器人、设置 `peer_speaking_`、抑制普通上行、`abort` 时清状态。
- 将发言机器人的 TTS 帧定向复制给其他参与设备，实现真正的 peer 音频播放。
- 引入 `room_id/peer_id/turn_id/priority/role` 的持久化会话模型和多实例调度。
- 增加“人类唤醒词/插话 > 机器人讨论”的优先级抢占，同时继续避免扬声器回声误触发。
- 多实例部署时，用 Redis Pub/Sub 或统一调度服务传递讨论轮次事件。
- 支持“小明先说”“小丽总结”等顺序控制。
- 支持用户追加主题和指定发言对象。
- 为讨论记录单独建会话/消息维度，避免长期记忆被讨论 prompt 污染。
- 增加讨论质量评估、轮次上限和 token 预算控制。

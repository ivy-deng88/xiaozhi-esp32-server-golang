# v0.0.1 版本说明：多设备机器人讨论 MVP

| 项目 | 内容 |
| --- | --- |
| 版本号 | `v0.0.1` |
| 分支 | `v0.0.1` |
| 文档日期 | 2026-12-09 |
| 版本状态 | 开发分支 MVP，尚未创建 Git tag 或正式 Release |
| 核心目标 | 验证“用户触发、服务端编排、多台机器人轮流发言”的多人语音讨论链路 |

## 1. 版本概述

本版本新增多设备机器人讨论 MVP。

用户可以对一台在线机器人说出参与讨论的设备昵称和讨论主题，例如：

> 小明和小丽，你们讨论一下今晚我应该吃什么

服务端会解析“小明”“小丽”和主题“今晚我应该吃什么”，然后让两台机器人按顺序轮流调用各自的 LLM 和 TTS，从各自扬声器发声。后发言的机器人可以基于前面的讨论记录继续发言。

本版本同时保留并复用原有的人机 1v1 对话链路：

- 人机对话：仍走现有 `ASR -> LLM -> TTS` 流程。
- 机器人讨论：在现有链路之上增加服务端讨论编排层。
- 当前不是机器人端自主监听、自主组网或 P2P 对话；讨论节奏由主服务统一控制。

## 2. 新增能力

### 2.1 多机器人讨论

- 从用户文本中识别讨论触发词。
- 根据设备昵称、智能体昵称、智能体名称和设备标识匹配参与者。
- 参与者发言顺序按昵称在用户原话中首次出现的位置决定。
- 支持按轮次轮流发言，默认 2 轮，即每位参与者最多发言 2 次。
- 每轮发言会把当前主题和已有讨论记录加入 prompt，供下一位机器人参考。
- 参与设备必须属于同一用户且处于在线状态；在线参与者少于 2 台时不会启动讨论。
- 新讨论如果与正在进行的讨论涉及同一设备，会停止旧讨论并由新讨论接管。

### 2.2 可等待的发言注入

新增 `ChatManager.Talk(ctx, message)`：

1. 复用现有主动播报和 `speak_request` 准备逻辑。
2. 把讨论文本注入设备的正常对话队列。
3. 等待本轮 LLM 回复和 TTS 播放收尾。
4. 返回本轮 assistant 的完整文本，供讨论编排器写入上下文并驱动下一位。
5. 单轮默认超时 90 秒，避免某个设备异常时永久阻塞。

### 2.3 回声抑制

机器人扬声器播放 TTS 时，其他机器人可能通过麦克风再次识别到这段语音。本版本通过“讨论模式”抑制这种回声循环：

- 讨论开始后，发起设备和所有参与者进入讨论模式。
- 讨论模式下的普通 ASR 输入会被忽略，不会触发新的普通 LLM 回复。
- 讨论注入的发言带有专用上下文标记，不会被上述规则拦截。
- 讨论模式下同步抑制 VAD/ASR 打断、`listen detect` 和 `abort` 对当前讨论的干扰。
- TTS 播放结束后不会因为 MQTT `auto_listen=false` 而立即进入 goodbye 流程。

### 2.4 停止讨论

对参与讨论的任意设备说以下内容可以停止讨论：

- 停止讨论
- 结束讨论
- 别讨论了
- 不要讨论了
- 讨论结束

停止后会取消当前讨论协程、停止参与设备的 TTS，并播报“讨论已停止”。

### 2.5 设备名册查询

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

### 2.6 Go 工具链固定

本版本将项目开发、CI 和 Docker 构建使用的 Go 版本统一为 **Go 1.24.11**。

新增或更新：

- `.go-version`：版本声明文件。
- `.envrc`：为当前项目设置 `GOTOOLCHAIN=go1.24.11`，默认使用 `https://goproxy.cn,direct`。
- `Makefile`：提供统一的版本检查、依赖下载、测试和构建入口。
- CI 和 Dockerfile：从旧版本统一到 `1.24.11`。
- `README.md`、`doc/compile_deploy.md`：补充版本和构建说明。

这套配置只影响当前项目，不会替换或修改本机其他项目使用的 Go 版本。

### 2.7 机器人对端状态事件（peer）

讨论进行中，服务端会向除当前发言者以外的参与设备下发 `type: peer` JSON 控制消息。该消息用于端侧识别当前发言机器人、显示名称和讨论轮次。

消息字段包括：

- `state`：`start` / `sentence_start` / `stop` / `abort`
- `text`：`sentence_start` 时携带本轮回复文本
- `room_id`：当前讨论实例 ID
- `turn_id`：当前轮次序号
- `origin_device_id`：当前发言机器人 device_id
- `speaker_name`：当前发言机器人显示名
- `peer_id`：接收事件的目标设备 device_id
- `role`：当前为 `bot`
- `priority`：当前为 `normal`

该事件只承载控制信息和文本，不复制发言机器人的 TTS 音频流。旧固件不认识 `peer` 类型时只会记录 unknown message，不影响原有讨论和人机对话。

可通过 `discussion.send_peer_events: false` 关闭该事件下发。

## 3. 使用方式

### 3.1 前置条件

- 两台或更多 ESP32 机器人已激活。
- 设备绑定到同一用户。
- 设备昵称已经在控制台设置，例如“小明”“小丽”。
- 参与设备当前在线。
- 主服务和 `manager` 控制台后端使用的是包含本版本代码的版本。

### 3.2 开启配置

主服务配置中新增 `discussion` 配置块。配置不写时默认启用；如需关闭，将 `enabled` 设置为 `false`。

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

### 3.3 发起讨论

对任意一台在线机器人说：

```text
小明和小丽，你们讨论一下今晚我应该吃什么
```

预期行为：

1. 服务端命中讨论触发词。
2. 从名册中匹配到“小明”“小丽”。
3. 提取主题“今晚我应该吃什么”。
4. 小明先发言，小丽基于小明的发言继续，按默认轮次交替。
5. 用户可以旁听，不需要持续说话。

### 3.4 停止讨论

对参与讨论的任意设备说：

```text
停止讨论
```

预期当前 TTS 停止，后续轮次取消，并播报“讨论已停止”。

### 3.5 本地源码启动脚本

对于修改过源码、无法直接使用官方一键启动包的 fork，可使用：

```bash
./scripts/run_local.sh all
```

该脚本会：

- 加载 `.envrc` 固定 Go 1.24.11；
- 自动修复本机 Go `GOTMPDIR` 临时目录缺失问题；
- 从 `config/config.yaml` 读取 manager token；
- 基于 `build/common/manager.json` 生成 `manager.local.json`；
- 使用 SQLite 数据库 `data/xiaozhi.db`；
- 分别编译并启动 manager 后端与主服务；
- 将 PID 和日志写入 `run/local/`、`logs/`。

常用命令：

```bash
./scripts/run_local.sh manager   # 只启动 manager
./scripts/run_local.sh server    # 只启动主服务
./scripts/run_local.sh stop      # 停止全部服务
./scripts/run_local.sh restart   # 重启全部服务
./scripts/run_local.sh status    # 查看状态
./scripts/run_local.sh logs      # 查看日志
```

已有二进制时可跳过编译：

```bash
SKIP_BUILD=1 ./scripts/run_local.sh all
```

`config/config.yaml`、`manager.local.json`、`bin/local/`、`run/local/`、`logs/` 均已加入 `.gitignore`。其中 `config.yaml` 包含 API Key 和 Token，不应提交到仓库。

脚本不构建控制台前端；如果 `manager/backend/static/dist` 为空，Web 控制台不可用，但 manager HTTP API 仍可使用。后台已保存的系统配置会覆盖 `config/config.yaml`，排查配置不生效时需要检查 manager 数据库中的系统配置。

## 4. 技术流程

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
  -> peer abort，停止 TTS，退出讨论模式
```

每个机器人仍然使用自己的 LLM、TTS 和音频通道；讨论编排器只负责决定“谁在什么时候说什么”，不直接替机器人生成音频。

## 5. 内部接口

### 5.1 查询讨论设备名册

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

## 6. 配置项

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
- 如果 TTS 尾音较长或设备拾音延迟明显，可以适当增大 `gap_ms`。
- 如果模型响应较慢，可以增大 `turn_timeout_seconds`，但会增加异常设备的等待时间。

## 7. 兼容性与升级说明

### 7.1 数据库

本版本没有新增数据库表或字段，不需要执行数据库迁移。

### 7.2 主服务与控制台

讨论功能依赖主服务和 `manager` 控制台后端同时更新：

- 主服务新增讨论编排和 `Talk` 能力。
- `manager` 新增设备名册内部接口。

只更新主服务、但不更新控制台时，名册查询可能失败，讨论不会启动，普通对话仍可继续。

### 7.3 Go 版本

推荐直接使用项目根目录提供的配置：

```bash
source .envrc
make go-version
```

预期输出：

```text
go version go1.24.11 linux/amd64
```

没有 `direnv` 时也可以直接执行：

```bash
GOTOOLCHAIN=go1.24.11 GOPROXY=https://goproxy.cn,direct go test ./...
```

### 7.4 本地编译依赖

主服务包含 CGO、Opus 和 ONNX Runtime 依赖。完整构建前需要准备：

- `libopus-dev`
- `libopusfile-dev`
- `pkg-config`
- ONNX Runtime 头文件和库

具体安装步骤见 `README.md` 的“本地编译”章节。Go 工具链版本正确不代表原生音频依赖会自动安装。

## 8. 验证记录

本版本已验证：

```bash
make go-version
make test-discussion
make test-manager
GOTOOLCHAIN=go1.24.11 go test ./internal/domain/asr/doubao/request -run '^$' -count=1
GOTOOLCHAIN=go1.24.11 go test ./internal/data/msg ./internal/domain/discussion -count=1
```

验证结果：

- Go 工具链实际输出 `go1.24.11 linux/amd64`。
- 讨论领域包测试通过。
- `manager/backend` 全部测试通过。
- 依赖 `github.com/bytedance/sonic` 的包在 Go 1.24.11 下编译通过，Go 1.27.3 下的 `GoMapIterator` 兼容性问题不再出现。
- peer 消息字段所在的 `internal/data/msg` 包编译通过，`internal/domain/discussion` 测试通过。
- `gofmt -l`、`git diff --check` 和 IDE lint 检查未发现新增问题。

当前开发环境未完成 `internal/app/server/chat` 和主服务完整 `go test ./...` / `go build`，原因是本机缺少 Opus/Opusfile/ONNX Runtime 原生开发依赖。部署环境需要先安装这些依赖后再做完整构建验证；`peer_speech_test.go` 也需要在该环境中运行。

## 9. 当前 MVP 边界

- 只支持单主服务实例内编排讨论，不支持多实例共享讨论状态。
- 讨论由用户语音或文本触发，不支持机器人自主发起、自主监听和 P2P 对话。
- 使用规则匹配昵称和触发词，没有引入额外意图分类模型。
- 讨论期间会抑制参与者上的普通用户对话；用户暂时只能通过停止词结束讨论，不能自然插话。
- `peer` 事件只下发控制信息和文本，不复制发言机器人的 TTS 音频流。
- 固件侧尚未处理 `peer` 事件；当前固件会忽略未知消息类型。
- 没有持久化的 `room/peer` 关系表，讨论实例只在主服务进程内维护。
- 停止词只对当前讨论的发起设备或参与设备生效。
- 设备名册有 60 秒缓存，刚修改的昵称、绑定关系或在线状态最多可能延迟一个缓存周期生效。
- 讨论回复会进入各设备原有的普通聊天历史，尚无独立的讨论会话或讨论记忆隔离。
- TTS 回声抑制已做服务端门控，但真实设备仍需根据麦克风灵敏度、VAD 阈值和 TTS 尾音长度进行现场调优。
- 在线参与者少于 2 台时不会启动讨论，会通过发起设备播报提示。

## 10. 回滚方案

如果不需要多人讨论功能，可以优先使用配置回滚：

```yaml
discussion:
  enabled: false
```

该配置会关闭讨论拦截和讨论启动，人机 1v1 对话继续使用原有链路。若需要完全回滚，则回退主服务、`manager` 控制台和对应配置文件到本版本之前的状态。

## 11. 后续计划

- 固件侧实现 `peer` 事件处理：显示对端机器人、设置 `peer_speaking_`、抑制普通上行、`abort` 时清状态。
- 将发言机器人的 TTS 帧定向复制给其他参与设备，实现真正的 peer 音频播放。
- 引入 `room_id/peer_id/turn_id/priority/role` 的持久化会话模型和多实例调度。
- 增加“人类唤醒词/插话 > 机器人讨论”的优先级抢占，同时继续避免扬声器回声误触发。
- 支持多实例部署下的 Redis Pub/Sub 或统一讨论调度。
- 支持“小明先说”“小丽总结”等发言顺序控制。
- 支持用户追加主题和指定发言对象。
- 为讨论记录建立独立会话维度，避免污染普通长期记忆。
- 增加讨论轮次、token 预算和总时长控制。
- 增强 TTS 回声识别和设备端拾音/VAD 联合调优。

## 12. 主要变更文件

### 讨论领域

- `internal/domain/discussion/types.go`
- `internal/domain/discussion/parser.go`
- `internal/domain/discussion/prompt.go`
- `internal/domain/discussion/parser_test.go`

### 主服务

- `internal/app/server/discussion_manager.go`
- `internal/app/server/discussion_roster.go`
- `internal/app/server/chat/discussion.go`
- `internal/app/server/chat/chat.go`
- `internal/app/server/chat/server_transport.go`
- `internal/app/server/chat/session.go`
- `internal/app/server/chat/llm.go`
- `internal/app/server/chat/asr.go`
- `internal/app/server/chat/peer_speech_test.go`
- `internal/app/server/app.go`
- `internal/data/msg/message_types.go`

### 控制台

- `manager/backend/controllers/discussion.go`
- `manager/backend/controllers/discussion_test.go`
- `manager/backend/router/router.go`

### 配置与构建

- `config/config.yaml`
- `build/common/main_config.yaml`
- `.envrc`
- `.go-version`
- `Makefile`
- `scripts/run_local.sh`
- `.gitignore`
- `.github/workflows/build-release.yml`
- `docker/Dockerfile`
- `docker/Dockerfile.main`
- `docker/Dockerfile.linux`
- `docker/Dockerfile.windows`
- `docker/Dockerfile.backend`
- `manager/backend/Dockerfile`

### 文档

- `ai_doc/multi_device_discussion_plan.md`
- `doc/release_notes_v0.0.1.md`
- `README.md`
- `doc/compile_deploy.md`

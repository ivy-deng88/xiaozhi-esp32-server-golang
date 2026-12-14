# 兼容性与升级说明（v0.0.1）

## 1. 数据库

本版本没有新增数据库表或字段，不需要执行数据库迁移。

## 2. 主服务与控制台

讨论功能依赖主服务和 `manager` 控制台后端同时更新：

- 主服务新增讨论编排和 `Talk` 能力。
- `manager` 新增设备名册内部接口。

只更新主服务、但不更新控制台时，名册查询可能失败，讨论不会启动，普通对话仍可继续。

## 3. 固件版本混用

`peer` 事件对旧固件向后兼容：不识别 `peer` 类型的固件只会记录 unknown message，
不影响原有讨论和人机对话。

2026-12-12 起固件侧已完整实现 `peer` 处理（见 [peer-events.md](peer-events.md)），
新旧固件可在同一次讨论中混用。

补充（2026-12-12，`llm` 情绪消息）：主服务现在会随回复发送
`{"type":"llm","emotion":"happy","emotion_intensity":80}`。`emotion` 是固件
早已支持的字段，`emotion_intensity`（0–100）是可选扩展：旧固件会忽略它
只取情绪名按默认强度演出，不带该字段的固件则保持原行为。情绪由 LLM 回复
开头的 `[[emo:<情绪>:<强度>]]` 标记承载，标记在服务端流式管线中被剥离，
不会进入 TTS 文本和聊天历史；模型不输出标记时按无情绪正常播报。
多设备讨论时同一情绪还会随 `peer` 的 `sentence_start` 字段
（`emotion` / `emotion_intensity`，见 [peer-events.md](peer-events.md)）
发给听众设备，发言者自身则走正常的 `llm` 消息。

## 4. 回滚方案

如果不需要多人讨论功能，可以优先使用配置回滚：

```yaml
discussion:
  enabled: false
```

该配置会关闭讨论拦截和讨论启动，人机 1v1 对话继续使用原有链路。若需要完全回滚，则回退主服务、`manager` 控制台和对应配置文件到本版本之前的状态。

> 注意：回滚 `discussion.enabled` 只影响讨论链路，不会回退 `chat.*` 下的打断与回声
> 相关配置。这些配置在 v0.0.1 之后仍在演进，`chat.*` 的取值以 `config/config.yaml`
> 实际内容和代码默认值为准；设备侧回声参数见固件仓库
> `xiaozhi-esp32/main/boards/my-s3-diy/docs/AF_ECHO_FIX.md` 6.1.5 节。

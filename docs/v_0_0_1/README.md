# v0.0.1 版本说明：多设备机器人讨论 MVP

| 项目 | 内容 |
| --- | --- |
| 版本号 | `v0.0.1` |
| 分支 | `v0.0.1` |
| 文档日期 | 2026-12-09 |
| 拆分整理 | 2026-12-12 |
| 版本状态 | 开发分支 MVP，尚未创建 Git tag 或正式 Release |
| 核心目标 | 验证"用户触发、服务端编排、多台机器人轮流发言"的多人语音讨论链路 |

## 文档索引

原 `doc/release_notes_v0.0.1.md` 已按内容性质拆分为下列文档：

| 文档 | 内容 |
| :--- | :--- |
| [discussion.md](discussion.md) | 多设备讨论的功能设计、使用方式、技术流程、内部接口、配置项 |
| [peer-events.md](peer-events.md) | `type: peer` 协议字段与端侧实现状态 |
| [local-run.md](local-run.md) | 本地源码启动脚本、Go 工具链固定、原生编译依赖 |
| [compatibility.md](compatibility.md) | 数据库/主服务/固件兼容性与回滚方案 |
| [verification.md](verification.md) | 验证记录与已知的环境性失败 |
| [mvp-scope.md](mvp-scope.md) | MVP 边界清单与后续计划（含已完成项） |
| [changes.md](changes.md) | v0.0.1 主要变更文件快照 |

相关但不属于本版本范围的文档：

| 文档 | 内容 |
| :--- | :--- |
| [../local_build_and_run.md](../local_build_and_run.md) | 本地编译与启动的完整环境清单（独立维护，比 local-run.md 更详细） |
| [../server_aec_plan.md](../server_aec_plan.md) | server-AEC 方案设计 |
| [../../doc/compile_deploy.md](../../doc/compile_deploy.md) | 编译与部署 |

## 版本概述

本版本新增多设备机器人讨论 MVP。

用户可以对一台在线机器人说出参与讨论的设备昵称和讨论主题，例如：

> 小明和小丽，你们讨论一下今晚我应该吃什么

服务端会解析"小明""小丽"和主题"今晚我应该吃什么"，然后让两台机器人按顺序轮流调用各自的 LLM 和 TTS，从各自扬声器发声。后发言的机器人可以基于前面的讨论记录继续发言。

本版本同时保留并复用原有的人机 1v1 对话链路：

- 人机对话：仍走现有 `ASR -> LLM -> TTS` 流程。
- 机器人讨论：在现有链路之上增加服务端讨论编排层。
- 当前不是机器人端自主监听、自主组网或 P2P 对话；讨论节奏由主服务统一控制。

详细设计见 [discussion.md](discussion.md)。

## 一句话导读

- 想跑起来看效果 → [discussion.md](discussion.md) 的"使用方式" + [local-run.md](local-run.md)
- 想接 `peer` 事件 → [peer-events.md](peer-events.md)
- 想知道哪些还没做 → [mvp-scope.md](mvp-scope.md)
- 回滚 → [compatibility.md](compatibility.md)

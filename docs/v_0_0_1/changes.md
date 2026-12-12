# 主要变更文件（v0.0.1）

> 本节是 2026-12-09 的快照，用于回溯 v0.0.1 的改动范围。
> 当前精确的改动请用 `git log` / `git diff` 查询，不要以本文为准。

## 讨论领域

- `internal/domain/discussion/types.go`
- `internal/domain/discussion/parser.go`
- `internal/domain/discussion/prompt.go`
- `internal/domain/discussion/parser_test.go`

## 主服务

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

## 控制台

- `manager/backend/controllers/discussion.go`
- `manager/backend/controllers/discussion_test.go`
- `manager/backend/router/router.go`

## 配置与构建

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

## 文档

- `ai_doc/multi_device_discussion_plan.md`
- `doc/release_notes_v0.0.1.md`（2026-12-12 已拆分为 [docs/v_0_0_1/](.) 下多篇）
- `README.md`
- `doc/compile_deploy.md`

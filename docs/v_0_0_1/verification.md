# 验证记录（v0.0.1，2026-12-09）

## 1. 已执行的验证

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

## 2. 当时未完成的验证

当前开发环境未完成 `internal/app/server/chat` 和主服务完整 `go test ./...` / `go build`，原因是本机缺少 Opus/Opusfile/ONNX Runtime 原生开发依赖。部署环境需要先安装这些依赖后再做完整构建验证；`peer_speech_test.go` 也需要在该环境中运行。

## 3. 2026-12-12 补测结果

原生依赖补齐后，`internal/app/server/chat` 已可完整编译并跑通测试。执行方式：

```bash
CGO_CFLAGS="-I/usr/local/include/onnxruntime" \
CGO_LDFLAGS="-L/usr/local/lib -lonnxruntime" \
LD_LIBRARY_PATH=$PWD/lib/ten-vad/lib/Linux/x64:$PWD/build/linux \
GOTOOLCHAIN=go1.24.11 go test ./internal/app/server/... 
```

结果：`internal/app/server/chat` 全部通过。

已知的环境性失败（与本次改动无关，勿误判）：

- `internal/domain/asr/aliyun_funasr`、`aliyun_qwen3`：测试用 `httptest.NewServer`，
  在禁止监听端口的沙箱里必然 panic。
- `internal/domain/config`、`internal/domain/llm/eino_llm`、`internal/domain/llm/test`：
  `[build failed]`，测试文件引用了包内不存在的符号（如 `NewUserConfigAdapter`、
  `DefaultConfig`），属预先存在的问题。
- `internal/domain/realtime`、`memory/memos`：同类环境依赖失败。

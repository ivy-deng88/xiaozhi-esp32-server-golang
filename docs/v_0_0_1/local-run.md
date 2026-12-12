# 本地源码启动与编译依赖

## 1. 统一入口

对于修改过源码、无法直接使用官方一键启动包的 fork，使用：

```bash
./scripts/run_local.sh all
```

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

## 2. 脚本做了什么

- 加载 `.envrc` 固定 Go 1.24.11；
- 自动修复本机 Go `GOTMPDIR` 临时目录缺失问题；
- 从 `config/config.yaml` 读取 manager token；
- 基于 `build/common/manager.json` 生成 `manager.local.json`；
- 使用 SQLite 数据库 `data/xiaozhi.db`；
- 分别编译并启动 manager 后端与主服务；
- 将 PID 和日志写入 `run/local/`、`logs/`。

> **2026-12-12 实测提醒**：PID 文件只对由该脚本启动的进程有效。若服务是用别的方式
> 拉起的，`run/local/*.pid` 会残留死 PID，`status` 显示 stopped 但端口仍在监听。
> 排障时以端口探测为准（脚本的 `port_open` 就是这么做的），不要只看 PID 文件。

## 3. Go 工具链

v0.0.1 将开发、CI 和 Docker 构建统一为 **Go 1.24.11**：

- `.go-version`：版本声明文件。
- `.envrc`：设置 `GOTOOLCHAIN=go1.24.11`，默认使用 `https://goproxy.cn,direct`。
- `Makefile`：提供统一的版本检查、依赖下载、测试和构建入口。
- CI 与 Dockerfile：从旧版本统一到 `1.24.11`。

验证：

```bash
source .envrc
make go-version
```

预期输出 `go version go1.24.11 linux/amd64`。没有 `direnv` 时：

```bash
GOTOOLCHAIN=go1.24.11 GOPROXY=https://goproxy.cn,direct go test ./...
```

> **重要：Go 版本必须是 1.24.11。** 2026-12-12 在本机 Go 1.27.3 下编译
> `github.com/bytedance/sonic` 会直接失败：
> `sonic/internal/rt/stubs.go:33: undefined: GoMapIterator`
> （Go 1.26 起收紧了 `//go:linkname` 规则，sonic 1.13.2 的写法失效。）
> 该错误看起来像代码问题，实际是工具链不匹配。跑 `go build` / `go test` 前先确认
> `GOTOOLCHAIN=go1.24.11`。

## 4. 原生编译依赖

主服务包含 CGO、Opus 和 ONNX Runtime 依赖。完整构建前需要准备：

- `libopus-dev`
- `libopusfile-dev`
- `pkg-config`
- ONNX Runtime 头文件和库
- libc++ / libc++abi 开发包

具体安装步骤见 [../local_build_and_run.md](../local_build_and_run.md) 的"原生库依赖"章节，
本篇不再重复。Go 工具链版本正确不代表原生音频依赖会自动安装。

## 5. 相关文档

- 环境准备完整清单：[../local_build_and_run.md](../local_build_and_run.md)
- 编译部署：[../../doc/compile_deploy.md](../../doc/compile_deploy.md)

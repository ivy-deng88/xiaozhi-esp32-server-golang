# 本地编译与启动依赖清单

本文档整理在当前 Linux 环境下从源码编译并启动 `xiaozhi-esp32-server-golang` 所需的系统依赖、工具链、启动脚本行为和常见排障方法。

项目已有的历史文档主要放在 `doc/` 目录。本文档按当前约定放在 `docs/`，用于集中记录本地启动前需要准备的环境。

## 1. 结论

本地源码启动主服务（`/cmd/server`）不是纯 Go 项目，它依赖 CGO，并需要以下原生库：

- Go `1.24.11`
- GCC / CGO 编译环境
- Opus / Opusfile
- ONNX Runtime `1.21.0`
- libc++ / libc++abi 开发包
- Python 3（启动脚本生成 manager 配置时使用）
- 项目自带的 ten-vad 动态库

推荐直接使用仓库提供的统一启动脚本：

```bash
./scripts/run_local.sh all
```

`scripts/run_local.sh` 已经自动设置 ONNX Runtime 和 ten-vad 相关的 `CGO_CFLAGS`、`CGO_LDFLAGS` 和 `LD_LIBRARY_PATH`，正常情况下不需要手动 `export`。

## 2. 工具链依赖

### 2.1 Go 版本

项目固定使用 Go `1.24.11`。

```bash
source .envrc
make go-version
```

预期输出：

```text
go version go1.24.11 linux/amd64
```

`.envrc` 当前内容：

```bash
export GOTOOLCHAIN=go1.24.11
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"
```

`scripts/run_local.sh` 会自动加载 `.envrc`，所以直接运行脚本时不一定需要先 `source`。

### 2.2 基础构建工具

Ubuntu / Debian：

```bash
sudo apt-get update
sudo apt-get install -y \
  build-essential \
  pkg-config \
  git \
  python3
```

用途：

- `build-essential`：提供 `gcc`、链接器等 CGO 编译工具。
- `pkg-config`：Opus 相关 Go 包用于定位系统库。
- `git`：拉取代码和子模块。
- `python3`：`scripts/run_local.sh` 用它从 `config/config.yaml` 生成 `manager.local.json`。

## 3. 原生库依赖

### 3.1 Opus / Opusfile

主服务和音频处理链路需要 Opus 编解码库。

```bash
sudo apt-get install -y \
  libopus0 \
  libopus-dev \
  libopusfile-dev
```

验证：

```bash
pkg-config --modversion opus
pkg-config --modversion opusfile
```

### 3.2 ONNX Runtime 1.21.0

Silero VAD 相关工作使用 `github.com/hackers365/silero-vad-go`，其 CGO 代码会寻找 `onnxruntime_c_api.h` 并链接 `-lonnxruntime`。

在 x86_64 Linux 上安装：

```bash
cd /tmp

wget https://github.com/microsoft/onnxruntime/releases/download/v1.21.0/onnxruntime-linux-x64-1.21.0.tgz
tar -xzf onnxruntime-linux-x64-1.21.0.tgz

sudo mkdir -p /usr/local/include/onnxruntime
sudo cp -r onnxruntime-linux-x64-1.21.0/include/* /usr/local/include/onnxruntime/
sudo cp -r onnxruntime-linux-x64-1.21.0/lib/* /usr/local/lib/
sudo ldconfig
```

验证：

```bash
test -f /usr/local/include/onnxruntime/onnxruntime_c_api.h && echo "onnxruntime header ok"

ls -l /usr/local/lib/libonnxruntime*
ldconfig -p | grep onnxruntime
```

预期能看到类似：

```text
libonnxruntime.so (libc6,x86-64) => /usr/local/lib/libonnxruntime.so
libonnxruntime.so.1 (libc6,x86-64) => /usr/local/lib/libonnxruntime.so.1
```

如果是 ARM64 机器，需要下载对应的 `onnxruntime-linux-aarch64-1.21.0.tgz`，并通过环境变量覆盖默认路径：

```bash
ONNXRUNTIME_INCLUDE_DIR=/your/path/include/onnxruntime \
ONNXRUNTIME_LIB_DIR=/your/path/lib \
./scripts/run_local.sh all
```

### 3.3 libc++ / libc++abi

项目自带 ten-vad 库链接时需要 `-lc++` 和 `-lc++abi`。

只安装运行库不够，必须安装开发包：

```bash
sudo apt-get install -y \
  libc++1 \
  libc++abi1 \
  libc++-dev \
  libc++abi-dev
```

如果编译链接阶段报以下错误，说明这里没装全：

```text
找不到 -lc++
找不到 -lc++abi
```

### 3.4 项目自带的原生资源

以下文件已经在仓库中，不需要另行下载：

- `lib/ten-vad/lib/Linux/x64/libten_vad.so`
- `config/models/vad/silero_vad.onnx`

启动脚本和 CGO 链接参数会引用它们。

## 4. 启动脚本做了什么

脚本位置：

```text
scripts/run_local.sh
```

主要行为：

1. 加载 `.envrc`。
2. 自动配置 ONNX Runtime 和 ten-vad 的 CGO / 运行时参数：
   - `CGO_ENABLED=1`
   - `CGO_CFLAGS=-I/usr/local/include/onnxruntime`
   - `CGO_LDFLAGS=-L/usr/local/lib -lonnxruntime -lm`
   - `LD_LIBRARY_PATH` 追加 `/usr/local/lib`
   - `LD_LIBRARY_PATH` 追加 `lib/ten-vad/lib/Linux/x64`
3. 修复不存在的 Go `GOTMPDIR` 目录。
4. 从 `config/config.yaml` 读取 manager token。
5. 基于 `build/common/manager.json` 生成 `manager.local.json`。
6. 强制使用 SQLite 数据库 `data/xiaozhi.db`。
7. 编译 manager 后端和主服务。
8. 使用 `nohup` 启动服务。
9. 将 PID 和日志写入固定目录。

主要产物路径：

| 类型 | 路径 |
| --- | --- |
| manager 二进制 | `bin/local/manager_server` |
| 主服务二进制 | `bin/local/xiaozhi_server` |
| manager PID | `run/local/manager.pid` |
| 主服务 PID | `run/local/server.pid` |
| manager 日志 | `logs/manager.log` |
| 主服务日志 | `logs/server.log` |
| manager 本地配置 | `manager.local.json` |
| SQLite 数据库 | `data/xiaozhi.db` |

## 5. 快速启动

在项目根目录执行：

```bash
./scripts/run_local.sh all
```

常用命令：

```bash
./scripts/run_local.sh manager   # 只启动 manager
./scripts/run_local.sh server    # 只启动主服务
./scripts/run_local.sh all       # 启动 manager + 主服务
./scripts/run_local.sh stop      # 停止全部
./scripts/run_local.sh restart   # 重启全部
./scripts/run_local.sh status    # 查看状态
./scripts/run_local.sh logs      # 查看日志
./scripts/run_local.sh build     # 只编译
```

已有二进制时跳过编译：

```bash
SKIP_BUILD=1 ./scripts/run_local.sh all
```

指定其他配置文件：

```bash
CONFIG_FILE=config/config.yaml ./scripts/run_local.sh all
```

## 6. 配置注意事项

### 6.1 `config/config.yaml` 不要提交

`config/config.yaml` 包含 API Key、Token 等敏感信息，项目已将其加入忽略规则，不应提交到 Git。

### 6.2 后台配置可能覆盖 YAML

当前默认配置：

```yaml
config_provider:
  type: "manager"
```

manager 后台已保存的系统配置可能覆盖 `config/config.yaml`。如果修改 YAML 后不生效，需要检查 manager 数据库中的系统配置。

### 6.3 Web 控制台

这里有两种运行模式，不要把本地开发模式和发布部署模式混在一起。

#### 本地开发模式（推荐）

`scripts/run_local.sh all` 只负责启动后端服务：

- manager HTTP API：8080
- 主服务 WebSocket：8989
- manager HTTP API 不包含前端页面

因此本地开发时访问 `http://127.0.0.1:8080/` 返回 `404 page not found` 是正常的。

前端应该单独启动 Vite 开发服务器：

```bash
sudo apt-get install -y nodejs npm

cd manager/frontend
npm ci
npm run dev
```

然后打开：

```text
http://127.0.0.1:3000
```

前端请求会通过 Vite 代理转发到 manager：

```js
// manager/frontend/vite.config.js
proxy: {
  '/api': {
    target: process.env.VITE_API_TARGET || 'http://127.0.0.1:8080',
    changeOrigin: true
  }
}
```

如果 manager 不在 `127.0.0.1:8080`，可以设置：

```bash
VITE_API_TARGET=http://127.0.0.1:8080 npm run dev
```

#### 发布部署模式

生产环境通常有两种做法：

1. 前端 `npm run build` 后放到 Nginx 静态目录，由 Nginx 托管页面并代理 `/api` 到 manager 后端。
2. 使用 AIO / 单文件发布模式，把前端产物放进 `manager/backend/static/dist`，manager 通过 `-tags embed_ui` 把页面嵌入二进制。

如果使用第二种方式：

```bash
cd manager/frontend
npm ci
npm run build

mkdir -p ../backend/static/dist
cp -r dist/* ../backend/static/dist/

cd ../..
./scripts/run_local.sh restart
```

当 `manager/backend/static/dist/index.html` 存在时，`scripts/run_local.sh` 会自动使用 `-tags embed_ui` 编译 manager。此时访问 `http://127.0.0.1:8080/` 才会返回 Web 页面。

首次使用 Web 控制台前，还需要通过页面或 `/api/setup/status`、`/api/setup/initialize` 初始化管理员账号。

## 7. 启动前检查清单

建议在第一次启动前逐项确认：

```bash
# Go 版本
make go-version

# ONNX Runtime 头文件
test -f /usr/local/include/onnxruntime/onnxruntime_c_api.h && echo "header ok"

# ONNX Runtime 动态库
ldconfig -p | grep onnxruntime

# libc++ 链接文件
ls /usr/lib/x86_64-linux-gnu/libc++.so
ls /usr/lib/x86_64-linux-gnu/libc++abi.so

# Opus
pkg-config --modversion opus
pkg-config --modversion opusfile

# 启动脚本语法
bash -n scripts/run_local.sh
```

然后启动：

```bash
./scripts/run_local.sh all
```

启动后检查：

```bash
./scripts/run_local.sh status
./scripts/run_local.sh logs 100
```

## 8. 常见问题

### 8.1 `onnxruntime_c_api.h: No such file or directory`

原因：ONNX Runtime 头文件没有安装，或路径不在 `CGO_CFLAGS` 中。

处理：

```bash
sudo mkdir -p /usr/local/include/onnxruntime
sudo cp -r /path/to/onnxruntime-linux-x64-1.21.0/include/* /usr/local/include/onnxruntime/
```

如果使用自定义路径：

```bash
ONNXRUNTIME_INCLUDE_DIR=/your/path/include/onnxruntime ./scripts/run_local.sh build
```

### 8.2 `cannot find -lonnxruntime`

原因：链接器找不到 `libonnxruntime.so`。

处理：

```bash
sudo cp -r /path/to/onnxruntime-linux-x64-1.21.0/lib/* /usr/local/lib/
sudo ldconfig
```

确认符号链接：

```bash
ls -l /usr/local/lib/libonnxruntime*
```

### 8.3 `找不到 -lc++` 或 `找不到 -lc++abi`

原因：只装了运行库，没有装开发包。

处理：

```bash
sudo apt-get install -y libc++-dev libc++abi-dev
```

### 8.4 `libten_vad.so: cannot open shared object file`

原因：编译成功，但运行时动态库搜索路径没有包含 ten-vad 库目录。

当前 `scripts/run_local.sh` 会自动把 `lib/ten-vad/lib/Linux/x64` 追加到 `LD_LIBRARY_PATH`。如果仍报错，可手动确认：

```bash
ls -l lib/ten-vad/lib/Linux/x64/libten_vad.so

TEN_VAD_LIB_DIR="$PWD/lib/ten-vad/lib/Linux/x64" ./scripts/run_local.sh restart
```

### 8.5 Opus 相关链接或 `pkg-config` 报错

处理：

```bash
sudo apt-get install -y pkg-config libopus0 libopus-dev libopusfile-dev
```

### 8.6 manager 没监听 8080

查看日志：

```bash
tail -n 100 logs/manager.log
```

常见原因：

- `manager.local.json` 没生成成功。
- `config/config.yaml` 缺少 `manager.auth_token` 或 `manager.endpoint_auth_token`。
- 8080 端口被其他进程占用。

### 8.7 主服务没监听 8989

查看日志：

```bash
tail -n 100 logs/server.log
```

常见原因：

- 原生依赖未装全。
- `config/config.yaml` 配置不完整。
- manager 未启动或 `manager.backend_url` 配置错误。
- 8989 端口被其他进程占用。

## 9. 参考资料

- `README.md`
- `doc/compile_deploy.md`
- [v_0_0_1/](v_0_0_1/) 版本文档（讨论 MVP 拆分版，原 `doc/release_notes_v0.0.1.md` 内容已迁入）
- `scripts/run_local.sh`
- `config/config.yaml.example`

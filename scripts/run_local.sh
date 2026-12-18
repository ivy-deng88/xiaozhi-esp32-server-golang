#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT_DIR"

CONFIG_FILE="${CONFIG_FILE:-build/common/main_config.yaml}"
MANAGER_TEMPLATE="${MANAGER_TEMPLATE:-build/common/manager.json}"
MANAGER_CONFIG="${MANAGER_CONFIG:-manager.local.json}"

BIN_DIR="$ROOT_DIR/bin/local"
RUN_DIR="$ROOT_DIR/run/local"
LOG_DIR="$ROOT_DIR/logs"

MANAGER_BIN="$BIN_DIR/manager_server"
SERVER_BIN="$BIN_DIR/xiaozhi_server"
MANAGER_PID="$RUN_DIR/manager.pid"
SERVER_PID="$RUN_DIR/server.pid"
MANAGER_LOG="$LOG_DIR/manager.log"
SERVER_LOG="$LOG_DIR/server.log"

ONNXRUNTIME_INCLUDE_DIR="${ONNXRUNTIME_INCLUDE_DIR:-/usr/local/include/onnxruntime}"
ONNXRUNTIME_LIB_DIR="${ONNXRUNTIME_LIB_DIR:-/usr/local/lib}"
TEN_VAD_LIB_DIR="${TEN_VAD_LIB_DIR:-$ROOT_DIR/lib/ten-vad/lib/Linux/x64}"

if [[ -f "$ROOT_DIR/.envrc" ]]; then
    set -a
    # shellcheck disable=SC1091
    . "$ROOT_DIR/.envrc"
    set +a
fi
export GOTOOLCHAIN="${GOTOOLCHAIN:-go1.24.11}"
export GOPROXY="${GOPROXY:-https://goproxy.cn,direct}"

GO_TMP_DIR="$(go env GOTMPDIR 2>/dev/null || true)"
if [[ -n "$GO_TMP_DIR" && "$GO_TMP_DIR" != "/tmp" && ! -d "$GO_TMP_DIR" ]]; then
    if ! mkdir -p "$GO_TMP_DIR" 2>/dev/null; then
        export GOTMPDIR="${TMPDIR:-/tmp}"
    fi
fi

log() {
    echo "[run_local] $*"
}

die() {
    echo "[run_local] ERROR: $*" >&2
    exit 1
}

setup_cgo_env() {
    if [[ ! -f "$ONNXRUNTIME_INCLUDE_DIR/onnxruntime_c_api.h" ]]; then
        log "WARNING: ONNX Runtime header not found: $ONNXRUNTIME_INCLUDE_DIR/onnxruntime_c_api.h"
        log "WARNING: main server build may fail; set ONNXRUNTIME_INCLUDE_DIR and ONNXRUNTIME_LIB_DIR if needed"
        return
    fi

    export CGO_ENABLED="${CGO_ENABLED:-1}"

    case ":${CGO_CFLAGS:-}:" in
        *":-I${ONNXRUNTIME_INCLUDE_DIR}:"*) ;;
        *) export CGO_CFLAGS="${CGO_CFLAGS:+$CGO_CFLAGS }-I${ONNXRUNTIME_INCLUDE_DIR}" ;;
    esac

    case ":${CGO_LDFLAGS:-}:" in
        *":-L${ONNXRUNTIME_LIB_DIR}:"*) ;;
        *) export CGO_LDFLAGS="${CGO_LDFLAGS:+$CGO_LDFLAGS }-L${ONNXRUNTIME_LIB_DIR}" ;;
    esac
    case ":${CGO_LDFLAGS:-}:" in
        *":-lonnxruntime:"*) ;;
        *) export CGO_LDFLAGS="${CGO_LDFLAGS:+$CGO_LDFLAGS }-lonnxruntime" ;;
    esac
    case ":${CGO_LDFLAGS:-}:" in
        *":-lm:"*) ;;
        *) export CGO_LDFLAGS="${CGO_LDFLAGS:+$CGO_LDFLAGS }-lm" ;;
    esac

    local lib_dir
    for lib_dir in "$ONNXRUNTIME_LIB_DIR" "$TEN_VAD_LIB_DIR"; do
        [[ -d "$lib_dir" ]] || continue
        case ":${LD_LIBRARY_PATH:-}:" in
            *":${lib_dir}:"*) ;;
            *) export LD_LIBRARY_PATH="${lib_dir}${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}" ;;
        esac
    done
}

setup_cgo_env

ensure_dirs() {
    mkdir -p "$BIN_DIR" "$RUN_DIR" "$LOG_DIR" "$ROOT_DIR/data"
}

port_open() {
    local port="$1"
    python3 - "$port" <<'PY' >/dev/null 2>&1
import socket
import sys

port = int(sys.argv[1])
try:
    with socket.create_connection(("127.0.0.1", port), timeout=0.3):
        pass
except OSError:
    raise SystemExit(1)
PY
}

# 端口一律从配置文件读，不要再写死 8080/8989：本地改过端口后旧写法会误判未启动。
manager_port() {
    python3 - "$MANAGER_CONFIG" "$MANAGER_TEMPLATE" <<'PY'
import json, sys
for path in sys.argv[1:]:
    try:
        with open(path, encoding="utf-8") as f:
            port = json.load(f).get("server", {}).get("port")
        if port:
            print(port)
            break
    except Exception:
        continue
PY
}

server_port() {
    python3 - "$CONFIG_FILE" <<'PY'
import re, sys
section = None
try:
    with open(sys.argv[1], encoding="utf-8") as f:
        for raw_line in f:
            line = raw_line.rstrip("\n")
            stripped = line.strip()
            if not stripped or stripped.startswith("#"):
                continue
            if not line.startswith((" ", "\t")):
                m = re.match(r"^([A-Za-z0-9_.-]+):", stripped)
                section = m.group(1) if m else None
                continue
            if section == "websocket":
                m = re.match(r"^\s+port:\s*(\d+)\s*(?:#.*)?$", line)
                if m:
                    print(m.group(1))
                    break
except Exception:
    pass
PY
}

is_running() {
    local pid_file="$1"
    [[ -f "$pid_file" ]] || return 1
    local pid
    pid="$(cat "$pid_file" 2>/dev/null || true)"
    [[ -n "$pid" ]] && kill -0 "$pid" 2>/dev/null
}

wait_for_port() {
    local port="$1"
    local name="$2"
    local pid_file="$3"
    local log_file="$4"
    local i

    for i in $(seq 1 50); do
        if port_open "$port"; then
            log "$name is listening on $port"
            return 0
        fi
        if ! is_running "$pid_file"; then
            die "$name exited during startup, check $log_file"
        fi
        sleep 0.2
    done

    die "$name did not listen on $port in time, check $log_file"
}

generate_manager_config() {
    [[ -f "$CONFIG_FILE" ]] || die "config not found: $CONFIG_FILE"
    [[ -f "$MANAGER_TEMPLATE" ]] || die "manager template not found: $MANAGER_TEMPLATE"

    python3 - "$CONFIG_FILE" "$MANAGER_TEMPLATE" "$MANAGER_CONFIG" <<'PY'
import json
import os
import re
import sys

config_path, template_path, output_path = sys.argv[1:4]

auth_token = None
endpoint_auth_token = None
section = None

with open(config_path, encoding="utf-8") as f:
    for raw_line in f:
        line = raw_line.rstrip("\n")
        stripped = line.strip()
        if not stripped or stripped.startswith("#"):
            continue
        if not line.startswith((" ", "\t")):
            top_level = re.match(r"^([A-Za-z0-9_.-]+):", stripped)
            section = top_level.group(1) if top_level else None
            continue
        if section != "manager":
            continue

        match = re.match(r"^\s+auth_token:\s*(.+?)\s*$", line)
        if match:
            auth_token = match.group(1).split("#", 1)[0].strip().strip("\"'")
            continue

        match = re.match(r"^\s+endpoint_auth_token:\s*(.+?)\s*$", line)
        if match:
            endpoint_auth_token = match.group(1).split("#", 1)[0].strip().strip("\"'")

if not auth_token or not endpoint_auth_token:
    raise SystemExit(
        "manager.auth_token or manager.endpoint_auth_token missing in " + config_path
    )

with open(template_path, encoding="utf-8") as f:
    config = json.load(f)

config.setdefault("database", {})["type"] = "sqlite"
config["database"].setdefault("sqlite", {})["file_path"] = "./data/xiaozhi.db"
config["internal_auth_token"] = auth_token
config["endpoint_auth_token"] = endpoint_auth_token

with open(output_path, "w", encoding="utf-8") as f:
    json.dump(config, f, ensure_ascii=False, indent=2)
    f.write("\n")

os.chmod(output_path, 0o600)
PY

    log "generated manager config: $MANAGER_CONFIG"
}

build_manager() {
    if [[ "${SKIP_BUILD:-0}" == "1" && -x "$MANAGER_BIN" ]]; then
        log "skip manager build"
        return
    fi

    log "building manager backend..."
    local build_args=()
    if [[ -f "$ROOT_DIR/manager/backend/static/dist/index.html" ]]; then
        build_args=(-tags embed_ui)
        log "frontend dist found, enabling embed_ui"
    else
        log "INFO: no embedded frontend dist; local dev can use 'npm run dev' in manager/frontend"
    fi
    (
        cd "$ROOT_DIR/manager/backend"
        go build "${build_args[@]}" -o "$MANAGER_BIN" .
    )
}

build_server() {
    if [[ "${SKIP_BUILD:-0}" == "1" && -x "$SERVER_BIN" ]]; then
        log "skip server build"
        return
    fi

    log "building main server..."
    go build -o "$SERVER_BIN" ./cmd/server
}

start_manager() {
    ensure_dirs
    generate_manager_config

    if is_running "$MANAGER_PID"; then
        log "manager already running, pid=$(cat "$MANAGER_PID")"
        return
    fi

    build_manager

    log "starting manager: $MANAGER_LOG"
    nohup "$MANAGER_BIN" -c "$MANAGER_CONFIG" >>"$MANAGER_LOG" 2>&1 &
    echo $! >"$MANAGER_PID"

    local mport
    mport="$(manager_port)"
    [[ -n "$mport" ]] || die "cannot determine manager port from $MANAGER_CONFIG"
    wait_for_port "$mport" "manager" "$MANAGER_PID" "$MANAGER_LOG"
}

start_server() {
    ensure_dirs

    if is_running "$SERVER_PID"; then
        log "server already running, pid=$(cat "$SERVER_PID")"
        return
    fi

    local mport sport
    mport="$(manager_port)"
    if [[ -z "$mport" ]] || ! port_open "$mport"; then
        log "WARNING: no service detected on 127.0.0.1:${mport:-?} (manager); start manager first"
    fi

    build_server

    log "starting main server: $SERVER_LOG"
    nohup "$SERVER_BIN" -c "$CONFIG_FILE" >>"$SERVER_LOG" 2>&1 &
    echo $! >"$SERVER_PID"

    sport="$(server_port)"
    [[ -n "$sport" ]] || die "cannot determine server websocket.port from $CONFIG_FILE"
    wait_for_port "$sport" "server" "$SERVER_PID" "$SERVER_LOG"
}

stop_service() {
    local name="$1"
    local pid_file="$2"

    if ! is_running "$pid_file"; then
        rm -f "$pid_file"
        log "$name is not running"
        return
    fi

    local pid
    pid="$(cat "$pid_file")"
    log "stopping $name, pid=$pid"
    kill "$pid" 2>/dev/null || true

    for _ in $(seq 1 50); do
        if ! kill -0 "$pid" 2>/dev/null; then
            rm -f "$pid_file"
            log "$name stopped"
            return
        fi
        sleep 0.1
    done

    kill -9 "$pid" 2>/dev/null || true
    rm -f "$pid_file"
    log "$name force stopped"
}

stop_all() {
    stop_service "server" "$SERVER_PID"
    stop_service "manager" "$MANAGER_PID"
}

status() {
    if is_running "$MANAGER_PID"; then
        log "manager: running, pid=$(cat "$MANAGER_PID")"
    else
        log "manager: stopped"
    fi

    if is_running "$SERVER_PID"; then
        log "server:  running, pid=$(cat "$SERVER_PID")"
    else
        log "server:  stopped"
    fi

    local mport sport
    mport="$(manager_port)"
    sport="$(server_port)"
    if [[ -n "$mport" ]]; then
        port_open "$mport" && log "port $mport (manager): open" || log "port $mport (manager): closed"
    else
        log "port (manager): unknown"
    fi
    if [[ -n "$sport" ]]; then
        port_open "$sport" && log "port $sport (server): open" || log "port $sport (server): closed"
    else
        log "port (server): unknown"
    fi
}

show_logs() {
    local lines="${1:-80}"
    echo "--- manager.log ---"
    tail -n "$lines" "$MANAGER_LOG" 2>/dev/null || true
    echo "--- server.log ---"
    tail -n "$lines" "$SERVER_LOG" 2>/dev/null || true
}

usage() {
    cat <<'EOF'
Usage: scripts/run_local.sh <command> [options]

Commands:
  manager       生成 manager.local.json、编译并启动 manager 后端
  server        编译并启动主服务
  all           依次启动 manager 和主服务
  stop          停止主服务和 manager
  restart       停止后重新启动全部服务
  status        查看进程和端口状态
  build         只编译 manager 和主服务
  config        只生成 manager.local.json
  logs [N]      查看最近 N 行日志，默认 80 行
  help          显示帮助

Environment:
  SKIP_BUILD=1                 跳过编译，直接启动已有二进制
  CONFIG_FILE                  指定主服务配置文件，默认 build/common/main_config.yaml
  ONNXRUNTIME_INCLUDE_DIR      ONNX Runtime 头文件目录，默认 /usr/local/include/onnxruntime
  ONNXRUNTIME_LIB_DIR          ONNX Runtime 库目录，默认 /usr/local/lib
  TEN_VAD_LIB_DIR              ten-vad 动态库目录，默认 lib/ten-vad/lib/Linux/x64
EOF
}

case "${1:-help}" in
    manager) start_manager ;;
    server) start_server ;;
    all)
        start_manager
        start_server
        ;;
    stop) stop_all ;;
    restart)
        stop_all
        start_manager
        start_server
        ;;
    status) status ;;
    build)
        ensure_dirs
        build_manager
        build_server
        ;;
    config)
        ensure_dirs
        generate_manager_config
        ;;
    logs) show_logs "${2:-80}" ;;
    help|-h|--help) usage ;;
    *)
        usage
        die "unknown command: $1"
        ;;
esac

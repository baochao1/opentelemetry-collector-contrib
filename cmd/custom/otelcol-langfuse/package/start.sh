#!/bin/sh
# OpenTelemetry Collector 启动脚本 - otelcol-langfuse 发行包
# 用法: ./start.sh [LANGFUSE_HOST LANGFUSE_PUBLIC_KEY LANGFUSE_SECRET_KEY]
#   或通过环境变量: LANGFUSE_HOST=... LANGFUSE_PUBLIC_KEY=... LANGFUSE_SECRET_KEY=... ./start.sh

set -e

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
cd "$SCRIPT_DIR"

BIN="$SCRIPT_DIR/otelcol-langfuse"
CONF="$SCRIPT_DIR/config/otel-collector-config.yaml"
LOG_DIR="$SCRIPT_DIR/logs"
PID_FILE="$SCRIPT_DIR/otelcol.pid"

mkdir -p "$LOG_DIR" "$SCRIPT_DIR/data"

# 支持命令行参数覆盖: start.sh <host> <public_key> <secret_key>
if [ $# -ge 3 ]; then
    export LANGFUSE_HOST="$1"
    export LANGFUSE_PUBLIC_KEY="$2"
    export LANGFUSE_SECRET_KEY="$3"
fi

# 校验必填环境变量
if [ -z "$LANGFUSE_HOST" ] || [ -z "$LANGFUSE_PUBLIC_KEY" ] || [ -z "$LANGFUSE_SECRET_KEY" ]; then
    echo "[ERROR] 缺少 Langfuse 配置。请设置环境变量或传参:"
    echo "  LANGFUSE_HOST       Langfuse 地址，如 https://langfuse.example.com"
    echo "  LANGFUSE_PUBLIC_KEY Langfuse Public Key"
    echo "  LANGFUSE_SECRET_KEY Langfuse Secret Key"
    echo "或: ./start.sh <host> <public_key> <secret_key>"
    exit 1
fi

if [ -f "$PID_FILE" ] && kill -0 "$(cat "$PID_FILE")" 2>/dev/null; then
    echo "[WARN] Collector 已在运行 (PID $(cat "$PID_FILE"))"
    exit 0
fi

echo "[INFO] 启动 OpenTelemetry Collector..."
echo "  Langfuse: $LANGFUSE_HOST"
echo "  OTLP gRPC: 0.0.0.0:3000"
echo "  OTLP HTTP: 0.0.0.0:3001"
echo "  本地落盘: $SCRIPT_DIR/data/"

nohup "$BIN" --config "$CONF" >> "$LOG_DIR/collector.log" 2>&1 &
echo $! > "$PID_FILE"

sleep 2
if kill -0 "$(cat "$PID_FILE")" 2>/dev/null; then
    echo "[OK] 启动成功 (PID $(cat "$PID_FILE"))"
    echo "  日志: $LOG_DIR/collector.log"
    echo "  指标: http://127.0.0.1:8888/metrics"
else
    echo "[ERROR] 启动失败，请查看日志: $LOG_DIR/collector.log"
    tail -n 20 "$LOG_DIR/collector.log" || true
    rm -f "$PID_FILE"
    exit 1
fi

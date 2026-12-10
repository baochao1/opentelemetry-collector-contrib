#!/bin/sh
# OpenTelemetry Collector 停止脚本 - otelcol-langfuse 发行包

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
PID_FILE="$SCRIPT_DIR/otelcol.pid"

if [ ! -f "$PID_FILE" ]; then
    echo "[WARN] 未找到 PID 文件，Collector 可能未运行"
    exit 0
fi

PID=$(cat "$PID_FILE")
if kill -0 "$PID" 2>/dev/null; then
    echo "[INFO] 停止 Collector (PID $PID)..."
    kill "$PID"
    # 等待进程退出，最多 10 秒
    i=0
    while kill -0 "$PID" 2>/dev/null && [ $i -lt 10 ]; do
        sleep 1
        i=$((i + 1))
    done
    if kill -0 "$PID" 2>/dev/null; then
        echo "[WARN] 进程未退出，强制终止..."
        kill -9 "$PID"
    fi
    echo "[OK] 已停止"
else
    echo "[INFO] 进程 $PID 已不存在"
fi
rm -f "$PID_FILE"

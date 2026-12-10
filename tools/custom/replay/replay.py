#!/usr/bin/env python3
"""OTLP NDJSON 回放脚本。

把 collector 本地落盘的 telemetry-*.json（NDJSON，每行一个 OTLP JSON batch）
逐行 POST 到 Langfuse 的 OTLP 端点，用于清库后的数据回放。

用法:
    python3 replay.py --host http://127.0.0.1:3000 --pk pk-lf-xxx --sk sk-lf-xxx \
        /path/to/telemetry-*.json

可选参数:
    --delay 0.01     每行间隔秒数（默认 0，全速回放）
    --signal traces  traces / metrics / logs（默认 traces）
    --dry-run        只统计不发送

验证方式（与 10.98.3.23 部署一致）:
    curl http://127.0.0.1:8888/metrics | grep exporter_sent_spans
"""

import argparse
import base64
import glob
import json
import sys
import time
import urllib.error
import urllib.request

BATCH = 200  # 每 N 行合并成一个 HTTP 请求（Langfuse 支持标准 OTLP JSON body）


def build_auth(pk: str, sk: str) -> str:
    return base64.b64encode(f"{pk}:{sk}".encode()).decode()


def send(url: str, auth: str, body: bytes) -> int:
    req = urllib.request.Request(
        url,
        data=body,
        headers={
            "Content-Type": "application/json",
            "Content-Encoding": "gzip",
            "Authorization": f"Basic {auth}",
        },
        method="POST",
    )
    try:
        with urllib.request.urlopen(req, timeout=60) as resp:
            return resp.status
    except urllib.error.HTTPError as e:
        print(f"[WARN] HTTP {e.code}: {e.read()[:200]}", file=sys.stderr)
        return e.code
    except urllib.error.URLError as e:
        print(f"[ERROR] 连接失败: {e.reason}", file=sys.stderr)
        return 0


def main():
    ap = argparse.ArgumentParser(description="OTLP NDJSON 回放到 Langfuse")
    ap.add_argument("files", nargs="+", help="telemetry-*.json 文件（支持 glob）")
    ap.add_argument("--host", required=True, help="Langfuse 地址，如 http://127.0.0.1:3000")
    ap.add_argument("--pk", required=True, help="Langfuse Public Key")
    ap.add_argument("--sk", required=True, help="Langfuse Secret Key")
    ap.add_argument("--signal", default="traces", choices=["traces", "metrics", "logs"])
    ap.add_argument("--delay", type=float, default=0.0, help="每行间隔秒数")
    ap.add_argument("--dry-run", action="store_true")
    args = ap.parse_args()

    url = f"{args.host.rstrip('/')}/api/public/otel/v1/{args.signal}"
    auth = build_auth(args.pk, args.sk)

    paths = []
    for f in args.files:
        paths.extend(sorted(glob.glob(f)))
    if not paths:
        print("[ERROR] 没有匹配到文件", file=sys.stderr)
        sys.exit(1)

    total = sent = failed = 0
    buf = []
    body = []
    key = {"traces": "resourceSpans", "metrics": "resourceMetrics", "logs": "resourceLogs"}[args.signal]

    def flush():
        nonlocal sent, failed
        if not buf:
            return
        payload = json.dumps({key: buf}).encode()
        status = send(url, auth, payload)
        if 200 <= status < 300:
            sent += len(buf)
        else:
            failed += len(buf)
        buf.clear()

    for path in paths:
        print(f"[INFO] 回放 {path}")
        with open(path, "r", encoding="utf-8") as fh:
            for line in fh:
                line = line.strip()
                if not line:
                    continue
                total += 1
                try:
                    obj = json.loads(line)
                except json.JSONDecodeError:
                    failed += 1
                    continue
                items = obj.get(key)
                if not items:
                    continue
                buf.extend(items)
                if len(buf) >= BATCH:
                    if args.dry_run:
                        sent += len(buf)
                        buf.clear()
                    else:
                        flush()
                        time.sleep(args.delay)

    flush()
    print(f"[DONE] 共 {total} 行 batch，发送 {sent}，失败 {failed}")


if __name__ == "__main__":
    main()

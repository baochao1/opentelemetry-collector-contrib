# OpenTelemetry Collector - NginxOS 发行包

接收 OTel 数据（OTLP gRPC + HTTP），转发到 Langfuse，同时本地落盘一份（NDJSON），为后续适配做准备。

## 包内容

```
otelcol-nginxos/
├── otelcol-minimal              # Collector 二进制 (linux/amd64, CGO disabled)
├── config/
│   └── otel-collector-config.yaml  # 主配置
├── start.sh                     # 启动脚本
├── stop.sh                      # 停止脚本
├── data/                        # 本地落盘目录（运行时生成）
└── logs/                        # 运行日志（运行时生成）
```

## 快速开始

```bash
tar -xzf otelcol-nginxos-<version>-linux-amd64.tar.gz
cd otelcol-nginxos
chmod +x otelcol-minimal start.sh stop.sh

# 方式一：环境变量（发送端口写在 HOST 里，如 http://host:13000）
export LANGFUSE_HOST="http://langfuse.example.com:13000"
export LANGFUSE_PUBLIC_KEY="pk-lf-..."
export LANGFUSE_SECRET_KEY="sk-lf-..."
./start.sh

# 方式二：命令行传参
./start.sh http://langfuse.example.com:13000 pk-lf-... sk-lf-...
```

## 数据流

```
                    ┌─────────────────────────────┐
   OTLP/gRPC :3000  │                             │──> Langfuse (OTLP/HTTP + Basic)
   OTLP/HTTP :3001 ─>  batch  ──> 双路导出          │
                    │                             │──> 本地文件 ./data/telemetry.json
                    └─────────────────────────────┘
```

- **接收**：OTLP gRPC (3000) + OTLP HTTP (3001)，traces / metrics / logs 三信号
- **转发 Langfuse**：OTLP/HTTP，Basic 认证（Public Key + Secret Key），gzip 压缩，带重试与发送队列
- **本地落盘**：NDJSON（OTLP JSON，每行一个 batch），按 100MB 轮转，保留 30 天 / 最多 100 个备份

## Langfuse 端点

配置按 Langfuse v3+ 原生 OTLP 端点拼接：

| 信号    | 端点                                        |
|---------|---------------------------------------------|
| traces  | `{LANGFUSE_HOST}/api/public/otel/v1/traces`  |
| metrics | `{LANGFUSE_HOST}/api/public/otel/v1/metrics` |
| logs    | `{LANGFUSE_HOST}/api/public/otel/v1/logs`    |

认证使用项目 API Key（Basic，`base64(public_key:secret_key)`），在 Langfuse 项目设置 → API Keys 中获取。

## 本地数据回读

落盘文件为 newline-delimited OTLP JSON，可用 `otlpjsonfile` receiver 读回 collector（后续适配用），或直接用 jq 分析：

```bash
# 查看一条 trace 数据结构
head -n 1 data/telemetry.json | jq '.resourceSpans[0].resource.attributes'
```

> **关于原始 pb 数据**：发送方用 protobuf 发送时，落盘 JSON 是 collector 从内部 pdata 重新序列化的标准 OTLP JSON——语义字段无损（可完整转回 pb），但不是原始字节（traceId/spanId 变 hex、字段名 camelCase）。若适配需要精确回放原始 pb 编码，把配置中 `file/local` 的 `format: json` 改为 `format: proto`（长度前缀 protobuf 帧），并建议将 `path` 改为 `./data/telemetry.pb`。

## 运维

```bash
./stop.sh                                    # 停止
tail -f logs/collector.log                   # 日志
curl -s http://127.0.0.1:8888/metrics        # Prometheus 指标
```

## 数据回放

本地落盘的 `data/telemetry-*.json` 是 NDJSON（每行一个 OTLP JSON batch），可用包内 `replay.py` 回放到任意 Langfuse 环境：

```bash
# 回放 traces（把 <host>/<pk>/<sk> 换成目标环境实际值）
python3 replay.py --host http://langfuse.example.com:13000 \
    --pk pk-lf-xxx --sk sk-lf-xxx \
    data/telemetry-*.json

# 回放 metrics / logs
python3 replay.py --host ... --pk ... --sk ... --signal metrics data/telemetry-*.json
python3 replay.py --host ... --pk ... --sk ... --signal logs   data/telemetry-*.json

# 只统计不发送
python3 replay.py --host ... --pk ... --sk ... --dry-run data/telemetry-*.json
```

说明：

- 脚本每 200 个 resourceSpans 合并为一个请求，gzip 压缩 + Basic 认证发送到 `{host}/api/public/otel/v1/<signal>`
- 回放期间用 `curl http://127.0.0.1:8888/metrics | grep exporter_sent_spans` 观察发送量；在 Langfuse 侧用 traces/observations 数量变化确认入库
- 大 payload 回放注意 Langfuse 侧 Kafka `max.message.bytes`（单条消息过大时 worker 会丢弃记录，需按 topic 调大上限）

## 端口清单

| 端口 | 用途                     |
|------|--------------------------|
| 3000 | OTLP gRPC 接收           |
| 3001 | OTLP HTTP 接收           |
| 8888 | Prometheus 自监控指标（仅 127.0.0.1） |

> 发送到 Langfuse 的端口由 `LANGFUSE_HOST` 决定，例如 `http://host:13000` 即发送到 13000 端口。

## 版本

- Collector: otelcol-minimal v0.165.1-dev（基于 OpenTelemetry Collector v0.165.0 core + contrib fileexporter v0.165.1）
- 内置自定义 `langfuse_tree` processor：从 GENERATION span 的 `output.tool_calls` 自动合成 TOOL 子 span（Langfuse observations 中 type=TOOL）
- 构建信息: CGO_ENABLED=0, linux/amd64, -trimpath -ldflags "-s -w"
- 构建日期: 2026-12-08

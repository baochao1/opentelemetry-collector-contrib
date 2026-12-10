# otelcol-langfuse 定制发行版

基于 OpenTelemetry Collector v0.165.0 + contrib v0.165.1 的最小发行版，内置自研
`langfuse_tree` processor，把 Agent 遥测按 Langfuse 数据模型落库。

完整的定制说明（涉及哪些模块、目录约定、踩坑）见仓库根目录 [`CUSTOM.md`](../../../CUSTOM.md)。

## 目录

```
cmd/custom/otelcol-langfuse/
├── builder-config.yaml     # ocb 构建描述（组件清单 + 本地 processor 引用）
├── README.md               # 本文件：构建指导
└── package/                # 打进 tar.gz 的素材
    ├── config/otel-collector-config.yaml
    ├── start.sh
    ├── stop.sh
    └── README.md           # 面向使用方的部署/运行/回放文档
```

## 构建

前置：Go（见 `pkg/custom/langfuseprocessor/go.mod`，当前 go 1.26.0）与 ocb。

```bash
# ocb 安装后二进制名是 builder（不是 ocb），脚本会自动找到它
go install go.opentelemetry.io/collector/cmd/builder@v0.165.0
```

一条命令完成 生成 → 交叉编译 → 打包：

```bash
# Linux / macOS
./build/custom.sh

# Windows
powershell -File build/custom.ps1
```

等价的手工步骤（便于排错，**必须在仓库根目录执行**）：

```bash
# 1) 生成源码到 .build/ocb/otelcol-langfuse
#    output_path 相对当前工作目录解析；且 ocb 非递归 mkdir，父目录要先建好
mkdir -p .build/ocb
builder --config cmd/custom/otelcol-langfuse/builder-config.yaml

# 2) 交叉编译（GOOS/GOARCH 不可省）
cd .build/ocb/otelcol-langfuse
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
  go build -trimpath -ldflags "-s -w" -o otelcol-langfuse-linux-amd64 .
```

校验配置（无 `--dry-run` flag，用 `validate` 子命令）：

```bash
LANGFUSE_HOST=http://127.0.0.1:3000 LANGFUSE_PUBLIC_KEY=pk LANGFUSE_SECRET_KEY=sk \
  otelcol-langfuse validate --config config/otel-collector-config.yaml
```

产物：

```
.build/otelcol-langfuse-0.165.1-linux-amd64.tar.gz
.build/otelcol-langfuse-0.165.1-linux-amd64.tar.gz.sha256
```

## 组件清单

| 类别 | 组件 |
|---|---|
| receiver | `otlp`（gRPC :3000 / HTTP :3001） |
| processor | `langfuse_tree`（自研）、`batch`、`transform` |
| exporter | `otlphttp`、`otlp`、`file`、`debug` |
| extension | `basicauth` |

`langfuse_tree` 通过 `builder-config.yaml` 的 `path: ./pkg/custom/langfuseprocessor`
引用，ocb 会在生成的 `go.mod` 里写入对应的 `replace` 指令——改了 processor 源码后
重新执行 `ocb` 即可，不需要手工维护 `go.mod`。

## 改代码之后

```bash
cd pkg/custom/langfuseprocessor && go test ./...
```

再重跑构建，部署后确认指标：

```bash
curl -s http://127.0.0.1:8888/metrics | grep -E 'exporter_sent_spans|receiver_accepted_spans'
```

## 部署提示

- 上传新二进制时**换新文件名**再 mv 覆盖（FTP 写账号通常无法覆盖同名文件）
- 传输后先校验 sha256，再 `stop.sh` / `start.sh`
- 需要 `LANGFUSE_HOST`、`LANGFUSE_PUBLIC_KEY`、`LANGFUSE_SECRET_KEY` 三个环境变量

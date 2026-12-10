# 定制说明（Customization Overview）

本仓库在 OpenTelemetry Collector Contrib 之上做了一层**定制发行版**：把自研的
`langfuse_tree` processor 编进一个最小 collector，用于把 Agent 遥测按 Langfuse
的数据模型（traces / observations）落库，并配套一套回放与打包工具。

> 目标读者：后续接手这个定制分支的同学。看完这一页就应该知道「改了哪些模块、
> 东西在哪、怎么构建、怎么验证、怎么避免踩坑」。

---

## 1. 一句话架构

```
Agent 遥测 (OTLP gRPC/HTTP)
        │
        ▼
otelcol-langfuse（定制发行版）
   接收 otlp → langfuse_tree（自研，重写 span 树/属性）→ batch
        ├──▶ otlphttp/langfuse   {LANGFUSE_HOST}/api/public/otel/v1/traces
        └──▶ file/local          ./data/telemetry-*.json（NDJSON，可回放）
```

---

## 2. 定制涉及的模块（清单）

### 2.1 自研组件：`langfuse_tree` processor（**核心定制点**）

- 源码：`pkg/custom/langfuseprocessor/`
- Go module：`github.com/open-telemetry/opentelemetry-collector-contrib/local/langfuseprocessor`
- 组件类型名：`langfuse_tree`（`processor.go` 中 `component.MustNewType`）
- 文件职责：

  | 文件 | 职责 |
  |---|---|
  | `processor.go` | 工厂注册、`Config`/`Validate`、`normalize` 主流程、generation 字段归一、按 run 重算 trace/span ID、合成 TOOL 子 span |
  | `projection.go` | 上游属性 → Langfuse v1 共享字段映射（`SourceConfig.projectV1`，如 `workspace.id` → `langfuse.observation.metadata.workspace_id`） |
  | `realtime.go` | 实时链路：run envelope 收敛、root span 标记为 `agent`、trace I/O 预览、异常时间戳拒绝（`realtimeClockSkew`） |
  | `processor_test.go` | 单元测试，**改逻辑必须先跑它** |

- 它做了什么（按处理顺序）：

  1. **属性归一**：`langfuse.observation.type` 统一小写（`agent`/`event`/`tool`/`generation`）；
     大写会被 Langfuse 降级为 `SPAN`，`gen_ai.operation.name=execute_tool` 也能推导为 `TOOL`。
  2. **run 分组**：`grouping.mode=standalone_generations` 时，按 `run_attribute` + `tenant_attribute`
     计算稳定 trace ID，把同一 run 的多个 generation 收进同一 trace，并把原始 ID 记到
     `langfuse.observation.metadata.original_otel_trace_id/_span_id`。
  3. **trace I/O 投影**：顶层 generation 用 `input`/`output` 填充 `langfuse.trace.input/output`；
     为 `null` 时显式写 `"null"` 抑制 Langfuse v3 的回退行为。
  4. **TOOL 子 span 合成**：从 GENERATION 的 `output.tool_calls` 逐个生成子 span，
     `type=tool`，span ID 由 `(trace, span, 序号, call_id)` 哈希去重，天然幂等。
  5. **实时链路收敛**（`realtime_trace_io: true`）：把同一 run 多个批次的 span 收敛成一个
     `agent` 根 span，`realtimeRetention=30m` 过期清理，`maxRealtimeRuns=1024` 上限，
     超前 wall clock 一小时以上的时间戳会被拒绝（防止 ReplacingMergeTree 无法收敛）。

### 2.2 定制发行版定义

- `cmd/custom/otelcol-langfuse/builder-config.yaml`
  - 只收 4 个 exporter / 3 个 processor / 1 receiver / 1 extension，二进制体积可控
  - 通过 `path: ./pkg/custom/langfuseprocessor` 引用本地组件，ocb 自动写 `replace`
  - 产物输出到 `.build/ocb/otelcol-langfuse`（`name: otelcol-langfuse`）

### 2.3 发行包素材（进 tar.gz 的内容）

`cmd/custom/otelcol-langfuse/package/`

| 文件 | 说明 |
|---|---|
| `config/otel-collector-config.yaml` | 主配置，traces pipeline 挂 `langfuse_tree`；三信号双导出；8888 暴露自监控指标 |
| `start.sh` / `stop.sh` | 启停，支持环境变量或三参数传入 `LANGFUSE_HOST/PUBLIC_KEY/SECRET_KEY` |
| `README.md` | **面向使用者**的部署/运行/回放文档（随包分发） |

### 2.4 回放工具

`tools/custom/replay/`（两个脚本职责不同，别混用）

| 脚本 | 用途 | 输入 |
|---|---|---|
| `replay.py` | **原样重放** collector 落盘的 NDJSON 到任意 Langfuse | `telemetry-*.json`（OTLP JSON NDJSON） |
| `run_replay.py` | **语义重建**：从归档 JSONL 重建独立 Agent generation（改属性、补 replay_batch 标记） | 归档目录，dry-run 优先 |
| `test_run_replay.py` | `run_replay.py` 的单元测试 | — |

### 2.5 构建脚本

`build/custom.sh`（Linux/macOS）、`build/custom.ps1`（Windows）
子命令：默认全流程 / `package`（仅打包）/ `clean`（清 `.build/`）。

---

## 3. 目录约定

| 路径 | 内容 | 进版本控制 |
|---|---|---|
| `pkg/custom/langfuseprocessor/` | 自研 processor 源码 | 是 |
| `cmd/custom/otelcol-langfuse/` | 发行版定义 + 包素材 | 是 |
| `tools/custom/replay/` | 回放脚本 | 是 |
| `build/` | 构建/打包脚本 | 是 |
| `.build/` | ocb 生成源码、二进制、tar.gz | **否**（gitignore） |
| `output/` | 旧路径，仅存历史产物 | **否**（gitignore，已废弃） |

原则：**源码在 `pkg/custom` / `cmd/custom` 这类纯新增路径下**，不修改上游任何文件，
所以从上游 rebase 时几乎零冲突。

---

## 4. 构建流程

```bash
# 0) 前置：Go（pkg/custom/langfuseprocessor/go.mod 要求 go 1.26.0）+ ocb
go install go.opentelemetry.io/collector/cmd/builder@v0.165.0

# 1) 一条命令：ocb 生成 → 交叉编译 linux/amd64 → 组装 → tar.gz → sha256
./build/custom.sh            # Windows: powershell -File build/custom.ps1

# 2) 只重新打包（二进制已存在）
./build/custom.sh package

# 3) 清理
./build/custom.sh clean
```

产物：
```
.build/otelcol-langfuse-0.165.1-linux-amd64.tar.gz
.build/otelcol-langfuse-0.165.1-linux-amd64.tar.gz.sha256
```

> **必须交叉编译**：`GOOS=linux GOARCH=amd64 CGO_ENABLED=0`。脚本已内置；
> 手工编译时遗漏会产出 Windows PE，部署到 Linux 报「无法执行二进制文件」。

### 与上游同步（rebase）

本仓库是 fork，定制代码全部位于纯新增路径，同步 upstream 时冲突面极小。

```bash
git remote add upstream https://github.com/open-telemetry/opentelemetry-collector-contrib.git  # 仅首次
git fetch upstream main          # 只同步 main，不拉 tags
git rebase upstream/main
```

**已知唯一冲突点**：`cmd/otelcontribcol/builder-config.yaml`（上游文件，被本地改为
`otelcol-minimal`）。解决方式：

```bash
git checkout upstream/main -- cmd/otelcontribcol/builder-config.yaml
# 然后只改两行：name: otelcol-minimal、output_path: ./cmd/otelcol-minimal
git add cmd/otelcontribcol/builder-config.yaml && git rebase --continue
```

**同步后必须做的版本对齐**（否则构建会失败或混版本）：

1. `cmd/custom/otelcol-langfuse/builder-config.yaml` 里所有组件版本升到与新 upstream 一致
2. `pkg/custom/langfuseprocessor/go.mod` 同步升级：
   ```bash
   cd pkg/custom/langfuseprocessor
   go get go.opentelemetry.io/collector/component@v<新> \
          go.opentelemetry.io/collector/consumer@v<新> \
          go.opentelemetry.io/collector/pdata@v<新> \
          go.opentelemetry.io/collector/processor@v<新> \
          go.opentelemetry.io/collector/processor/processorhelper@v<新>
   go mod tidy && go test -count=1 ./...
   ```
3. 构建脚本会**自动**从 `dist.version` 取版本号，无需手改。（实测：从 v0.165.x 同步到 v0.167.0 后，`go test` 全通过，无 API 破坏。）

### 两个版本坑（实测）

1. **`otlpreceiver` 走 1.x 版本线**（v1.73.0），不是 v0.167.0。写错会报
   `unknown revision receiver/otlpreceiver/v0.167.0`。
2. **contrib 组件的 dev 版本尚未发布到远端**（如 `transformprocessor@v0.167.0`
   在 upstream 处于 dev 周期时不存在）。因此构建脚本会仿照 `make genotelcontribcol`
   的做法，把仓库内所有本地 `go.mod` 注入 `replaces:`，让 contrib 组件使用
   本地工作副本。`builder-config.yaml` 末尾预留了空的 `replaces:` 供追加。

### 构建脚本的两个必要细节（实测踩坑）

1. **`output_path` 相对当前工作目录解析**，不是相对 `builder-config.yaml`。
   因此必须在仓库根目录执行 `ocb`，脚本已 `cd` 到根目录；配置里写 `./.build/...`。
2. **ocb 用非递归 `mkdir` 创建 `output_path` 末级目录**，父目录不存在会报
   `failed to create output path: mkdir ...: The system cannot find the path specified`。
   脚本会预先创建 `.build/ocb`。
3. **ocb 的可执行文件名是 `builder`**（`go install .../cmd/builder` 的产物），不是 `ocb`。
   脚本按 `ocb` → `ocb.exe` → `builder` → `builder.exe` → `$GOPATH/bin` 依次查找。

### 实测构建结果（2026-12-10，rebase 到 upstream main 后）

| 项 | 值 |
|---|---|
| 上游基线 | upstream/main（collector v0.167.0-dev, confmap v1.73.0） |
| ocb 版本 | v0.165.0 |
| Go | go1.27.1 windows/amd64 |
| 注入 replaces | 364 个本地模块 |
| 产物 | `.build/otelcol-langfuse-0.167.0-linux-amd64.tar.gz`，16.2 MB |
| 二进制 | ELF 64-bit LSB x86-64，`CGO_ENABLED=0` |
| 解析版本 | pdata v1.73.0、otlpreceiver v1.73.0、fileexporter v0.167.0（本地） |
| 配置校验 | `otelcol-langfuse validate --config ...` 返回 0 |
| 组件确认 | 二进制中含 `langfuse_tree` / `basicauth` / `fileexporter` / `otlphttp` |
| 单元测试 | `go test -count=1 ./...` 通过 |

> 注意：`otelcol-langfuse` 没有 `--dry-run` flag，校验配置用 `validate` 子命令。

---

## 5. 修改定制逻辑后的验证

```bash
# processor 单元测试（改 normalize / realtime / projection 后必跑）
cd pkg/custom/langfuseprocessor && go test ./...

# 回放脚本测试
cd tools/custom/replay && python3 -m unittest test_run_replay.py
```

部署后运行时验证：
```bash
curl -s http://127.0.0.1:8888/metrics | grep -E 'exporter_sent_spans|receiver_accepted_spans'
```
再在 Langfuse 侧确认 traces / observations 数量与 `type` 分布
（应出现 `AGENT` / `GENERATION` / `TOOL`，不应出现被降级的 `SPAN`）。

---

## 6. 已知限制与踩坑（务必先读）

1. **单请求多 span 会静默丢**：HTTP 返 200 但同一请求里只有部分 span 入库。
   回放必须 **1 请求 = 1 span**，不要用批量换吞吐。
2. **大字段会丢**：单个 span 的 `input` 曾达 293KB 导致丢弃；字段截断到 **8KB**、
   span 整体压到 **12KB** 内可稳定入库。
3. **发送过快会丢**：0 间隔连发 20 个小 span 全丢；保留 **0.15~0.25s** 间隔，
   用 **4~8 路并发** 换吞吐（不要靠无间隔灌）。
4. **Kafka 消息过大**：worker 报 `Message size too large` 并 drop 记录。
   cp-kafka 容器的 `message.max.bytes` 无法通过改 `server.properties` 持久化，
   必须用 topic 级配置：
   `kafka-configs --alter --entity-type topics --entity-name <T> --add-config max.message.bytes=52428800`
5. **type 大小写**：`langfuse.observation.type` 必须小写，大写降级为 `SPAN`。
6. **时间戳超前**：`realtimeClockSkew`（1h）之外的 span 会被拒绝，
   否则会把 root 顶到未来且 ReplacingMergeTree 无法收敛。
7. **部署覆盖**：远端 pip/二进制安装场景下，替换文件后务必校验 sha256 并备份。

---

## 7. 快速索引

| 我想…… | 去看 |
|---|---|
| 理解处理器逻辑 | `pkg/custom/langfuseprocessor/processor.go` |
| 改属性映射 | `pkg/custom/langfuseprocessor/projection.go` |
| 改实时 run 收敛 | `pkg/custom/langfuseprocessor/realtime.go` |
| 增删组件 | `cmd/custom/otelcol-langfuse/builder-config.yaml` |
| 改运行配置 | `cmd/custom/otelcol-langfuse/package/config/otel-collector-config.yaml` |
| 打包/构建 | `build/custom.sh` / `build/custom.ps1` |
| 回放数据 | `tools/custom/replay/replay.py` |
| 部署给使用方看 | `cmd/custom/otelcol-langfuse/package/README.md` |

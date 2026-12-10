#!/usr/bin/env bash
# 构建定制发行版 otelcol-langfuse 并打包 tar.gz
#
# 用法（在仓库根目录执行）:
#   ./build/custom.sh            # 生成的 collector 二进制
#   ./build/custom.sh package    # 仅重新打包（跳过编译）
#   ./build/custom.sh clean      # 清空 .build/
#
# 全流程：ocb 生成 -> 交叉编译 linux/amd64 -> 组装 -> tar.gz -> sha256
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
DIST_NAME="otelcol-langfuse"
BUILD_DIR="$ROOT/.build"
# 版本号从 builder-config.yaml 的 dist.version 读取，避免与配置文件漂移
VERSION="$(grep -E '^[[:space:]]+version:' "$ROOT/cmd/custom/$DIST_NAME/builder-config.yaml" | head -1 | sed -E 's/.*version:[[:space:]]*//' | sed -E 's/-dev$//')"
OCB_DIR="$BUILD_DIR/ocb/$DIST_NAME"
STAGE_DIR="$BUILD_DIR/stage/$DIST_NAME"
PKG_SRC="$ROOT/cmd/custom/$DIST_NAME/package"
TARBALL="$BUILD_DIR/$DIST_NAME-$VERSION-linux-amd64.tar.gz"

TASK="${1:-build}"

if [ "$TASK" = "clean" ]; then
    rm -rf "$BUILD_DIR"
    echo "[OK] 已清空 $BUILD_DIR"
    exit 0
fi

if [ "$TASK" != "package" ]; then
    echo "==> [1/3] ocb 生成源码到 $OCB_DIR"
    # ocb 的可执行文件由 `go install .../cmd/builder` 产出，文件名为 builder；
    # 优先用 PATH 里的 ocb，其次 builder，最后回落到 $GOPATH/bin。
    OCB=""
    for name in ocb builder; do
        if command -v "$name" >/dev/null 2>&1; then OCB="$(command -v "$name")"; break; fi
    done
    if [ -z "$OCB" ]; then
        GO_BIN="$(go env GOPATH)/bin"
        for name in ocb builder; do
            if [ -x "$GO_BIN/$name" ]; then OCB="$GO_BIN/$name"; break; fi
        done
    fi
    if [ -z "$OCB" ]; then
        echo "[ERROR] 未找到 ocb/builder，请先安装："
        echo "  go install go.opentelemetry.io/collector/cmd/builder@v0.167.0"
        exit 1
    fi
    echo "    使用: $OCB"
    rm -rf "$OCB_DIR"
    # ocb 用非递归 mkdir 创建 output_path 的末级目录，父目录必须预先存在
    mkdir -p "$(dirname "$OCB_DIR")"

    # contrib 组件处于 dev 周期时其 v0.167.0 标签尚未发布，必须把仓库内的本地模块
    # replace 进去，否则 ocb 会去远端找不存在的标签。做法与 make genotelcontribcol 一致。
    CFG_IN="$ROOT/cmd/custom/$DIST_NAME/builder-config.yaml"
    CFG_RESOLVED="$BUILD_DIR/builder-config-replaced.yaml"
    cp "$CFG_IN" "$CFG_RESOLVED"

    # replace 路径相对“ocb 生成模块所在目录”解析，按目录层级回退到仓库根
    DEPTH=$(echo "${OCB_DIR#$ROOT/}" | awk -F/ '{print NF}')
    PREFIX=""
    for _ in $(seq 1 "$DEPTH"); do PREFIX="$PREFIX../"; done

    MOD_COUNT=0
    while IFS= read -r mod_file; do
        mod_dir=$(dirname "${mod_file#$ROOT}")
        echo "  - github.com/open-telemetry/opentelemetry-collector-contrib$mod_dir => $PREFIX$mod_dir" >> "$CFG_RESOLVED"
        MOD_COUNT=$((MOD_COUNT + 1))
    done < <(find "$ROOT" -name go.mod -type f | sort -u)
    echo "    注入 replaces: $MOD_COUNT 个本地模块"

    ( cd "$ROOT" && "$OCB" --config "$CFG_RESOLVED" )

    echo "==> [2/3] 交叉编译 linux/amd64"
    (
        cd "$OCB_DIR"
        # GOOS/GOARCH 必须显式指定：遗漏会产出 Windows PE，部署到 Linux 报“无法执行二进制文件”
        GOOS=linux GOARCH=amd64 CGO_ENABLED=0 \
            go build -trimpath -ldflags "-s -w" \
            -o "$DIST_NAME-linux-amd64" .
    )
fi

echo "==> [3/3] 组装并打包 $TARBALL"
BIN="$OCB_DIR/$DIST_NAME-linux-amd64"
[ -f "$BIN" ] || { echo "[ERROR] 未找到二进制: $BIN"; exit 1; }

rm -rf "$STAGE_DIR"
mkdir -p "$STAGE_DIR"
cp "$BIN" "$STAGE_DIR/$DIST_NAME"
chmod +x "$STAGE_DIR/$DIST_NAME"
cp -r "$PKG_SRC/config" "$STAGE_DIR/"
cp "$PKG_SRC/start.sh" "$PKG_SRC/stop.sh" "$PKG_SRC/README.md" "$STAGE_DIR/"
cp "$ROOT/tools/custom/replay/replay.py" "$STAGE_DIR/"
chmod +x "$STAGE_DIR/start.sh" "$STAGE_DIR/stop.sh"

mkdir -p "$BUILD_DIR"
rm -f "$TARBALL"
tar -czf "$TARBALL" -C "$(dirname "$STAGE_DIR")" "$DIST_NAME"

sha256sum "$TARBALL" > "$TARBALL.sha256"
echo "[DONE] $TARBALL"
ls -lh "$TARBALL" "$TARBALL.sha256"

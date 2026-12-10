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
VERSION="0.165.1"
BUILD_DIR="$ROOT/.build"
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
        echo "  go install go.opentelemetry.io/collector/cmd/builder@v0.165.0"
        exit 1
    fi
    echo "    使用: $OCB"
    rm -rf "$OCB_DIR"
    # ocb 用非递归 mkdir 创建 output_path 的末级目录，父目录必须预先存在
    mkdir -p "$(dirname "$OCB_DIR")"
    ( cd "$ROOT" && "$OCB" --config "$ROOT/cmd/custom/$DIST_NAME/builder-config.yaml" )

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

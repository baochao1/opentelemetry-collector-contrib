# 打包 NginxOS tar.gz 发行包
# 用法: 在仓库根目录执行  powershell -File output/package/build-tarball.ps1
$ErrorActionPreference = "Stop"

$root = Split-Path -Parent $PSScriptRoot   # output/
$pkgDir = Join-Path $root "package"
$stage = Join-Path $root "otelcol-nginxos"
$binSrc = Join-Path $root "otelcol-minimal\otelcol-minimal-linux-amd64"

if (-not (Test-Path $binSrc)) {
    Write-Error "未找到 Linux 二进制: $binSrc，请先执行交叉编译"
}

# 组装暂存目录
if (Test-Path $stage) { Remove-Item $stage -Recurse -Force }
New-Item -ItemType Directory -Path $stage | Out-Null

Copy-Item $binSrc (Join-Path $stage "otelcol-minimal")
Copy-Item (Join-Path $pkgDir "config") $stage -Recurse
Copy-Item (Join-Path $pkgDir "start.sh") $stage
Copy-Item (Join-Path $pkgDir "stop.sh") $stage
Copy-Item (Join-Path $pkgDir "README.md") $stage
Copy-Item (Join-Path $pkgDir "replay.py") $stage

# 打 tar.gz（tar 会保留文件内容；权限由安装说明 chmod 处理）
$version = "0.165.1"
$outTar = Join-Path $root "otelcol-nginxos-$version-linux-amd64.tar.gz"
if (Test-Path $outTar) { Remove-Item $outTar -Force }

tar -czf $outTar -C $root "otelcol-nginxos"

Write-Host "打包完成: $outTar"
Get-Item $outTar | Select-Object Name, @{N='SizeMB';E={[math]::Round($_.Length/1MB,1)}}

# 构建定制发行版 otelcol-langfuse 并打包 tar.gz（Windows 版）
#
# 用法（在仓库根目录执行）:
#   powershell -File build/custom.ps1            # 生成 + 编译 + 打包
#   powershell -File build/custom.ps1 package    # 仅重新打包（跳过编译）
#   powershell -File build/custom.ps1 clean      # 清空 .build/
$ErrorActionPreference = "Stop"

$root = Split-Path -Parent $PSScriptRoot
$distName = "otelcol-langfuse"
$version = "0.165.1"
$buildDir = Join-Path $root ".build"
$ocbDir = Join-Path $buildDir "ocb\$distName"
$stageDir = Join-Path $buildDir "stage\$distName"
$pkgSrc = Join-Path $root "cmd\custom\$distName\package"
$tarball = Join-Path $buildDir "$distName-$version-linux-amd64.tar.gz"

$task = if ($args.Count -gt 0) { $args[0] } else { "build" }

if ($task -eq "clean") {
    if (Test-Path $buildDir) { Remove-Item $buildDir -Recurse -Force }
    Write-Host "[OK] 已清空 $buildDir"
    exit 0
}

if ($task -ne "package") {
    Write-Host "==> [1/3] ocb 生成源码到 $ocbDir"
    # ocb 的可执行文件由 `go install .../cmd/builder` 产出，文件名为 builder(.exe)；
    # 优先用 PATH 里的 ocb，其次 ocb.exe / builder，最后回落到 $GOPATH/bin。
    $ocbCmd = $null
    foreach ($name in @("ocb", "ocb.exe", "builder", "builder.exe")) {
        $found = Get-Command $name -ErrorAction SilentlyContinue
        if ($found) { $ocbCmd = $found.Source; break }
    }
    if (-not $ocbCmd) {
        $goBin = (& go env GOPATH) + "\bin"
        foreach ($name in @("ocb.exe", "builder.exe", "ocb", "builder")) {
            $candidate = Join-Path $goBin $name
            if (Test-Path $candidate) { $ocbCmd = $candidate; break }
        }
    }
    if (-not $ocbCmd) {
        Write-Error "未找到 ocb/builder，请先安装: go install go.opentelemetry.io/collector/cmd/builder@v0.165.0"
    }
    Write-Host "    使用: $ocbCmd"
    if (Test-Path $ocbDir) { Remove-Item $ocbDir -Recurse -Force }
    # ocb 用非递归 mkdir 创建 output_path 的末级目录，父目录必须预先存在
    New-Item -ItemType Directory -Path (Split-Path -Parent $ocbDir) -Force | Out-Null
    Push-Location $root
    try {
        & $ocbCmd --config (Join-Path $root "cmd\custom\$distName\builder-config.yaml")
    } finally {
        Pop-Location
    }
    if ($LASTEXITCODE -ne 0) { Write-Error "ocb 生成失败" }

    Write-Host "==> [2/3] 交叉编译 linux/amd64"
    Push-Location $ocbDir
    try {
        # GOOS/GOARCH 必须显式指定：遗漏会产出 Windows PE，部署到 Linux 报“无法执行二进制文件”
        $env:GOOS = "linux"; $env:GOARCH = "amd64"; $env:CGO_ENABLED = "0"
        go build -trimpath -ldflags "-s -w" -o "$distName-linux-amd64" .
        if ($LASTEXITCODE -ne 0) { Write-Error "编译失败" }
    } finally {
        Remove-Item Env:GOOS, Env:GOARCH, Env:CGO_ENABLED -ErrorAction SilentlyContinue
        Pop-Location
    }
}

Write-Host "==> [3/3] 组装并打包 $tarball"
$bin = Join-Path $ocbDir "$distName-linux-amd64"
if (-not (Test-Path $bin)) { Write-Error "未找到二进制: $bin" }

if (Test-Path $stageDir) { Remove-Item $stageDir -Recurse -Force }
New-Item -ItemType Directory -Path $stageDir -Force | Out-Null

Copy-Item $bin (Join-Path $stageDir $distName)
Copy-Item (Join-Path $pkgSrc "config") $stageDir -Recurse
foreach ($f in @("start.sh", "stop.sh", "README.md")) {
    Copy-Item (Join-Path $pkgSrc $f) $stageDir
}
Copy-Item (Join-Path $root "tools\custom\replay\replay.py") $stageDir

New-Item -ItemType Directory -Path $buildDir -Force | Out-Null
if (Test-Path $tarball) { Remove-Item $tarball -Force }
tar -czf $tarball -C (Split-Path -Parent $stageDir) $distName
if ($LASTEXITCODE -ne 0) { Write-Error "打包失败" }

$hash = (Get-FileHash $tarball -Algorithm SHA256).Hash.ToLower()
"$hash  $(Split-Path -Leaf $tarball)" | Out-File -FilePath "$tarball.sha256" -Encoding ASCII
Write-Host "[DONE] $tarball"
Write-Host "  sha256: $hash"
Write-Host "  size:   $([math]::Round((Get-Item $tarball).Length / 1MB, 1)) MB"

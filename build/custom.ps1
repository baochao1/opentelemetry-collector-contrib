# 构建定制发行版 otelcol-langfuse 并打包 tar.gz（Windows 版）
#
# 用法（在仓库根目录执行）:
#   powershell -File build/custom.ps1            # 生成 + 编译 + 打包
#   powershell -File build/custom.ps1 package    # 仅重新打包（跳过编译）
#   powershell -File build/custom.ps1 clean      # 清空 .build/
$ErrorActionPreference = "Stop"

$root = Split-Path -Parent $PSScriptRoot
$distName = "otelcol-langfuse"
$buildDir = Join-Path $root ".build"

# 版本号从 builder-config.yaml 的 dist.version 读取，避免与配置文件漂移
$distVersion = (Select-String -Path (Join-Path $root "cmd\custom\$distName\builder-config.yaml") -Pattern '^\s*version:\s*(\S+)').Matches[0].Groups[1].Value
$version = ($distVersion -replace '-dev$', '')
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
        Write-Error "未找到 ocb/builder，请先安装: go install go.opentelemetry.io/collector/cmd/builder@v0.167.0"
    }
    Write-Host "    使用: $ocbCmd"
    if (Test-Path $ocbDir) { Remove-Item $ocbDir -Recurse -Force }
    # ocb 用非递归 mkdir 创建 output_path 的末级目录，父目录必须预先存在
    New-Item -ItemType Directory -Path (Split-Path -Parent $ocbDir) -Force | Out-Null

    # contrib 组件处于 dev 周期时其 v0.167.0 标签尚未发布，必须把仓库内的本地模块
    # replace 进去，否则 ocb 会去远端找不存在的标签。做法与 make genotelcontribcol 一致。
    $cfgIn = Join-Path $root "cmd\custom\$distName\builder-config.yaml"
    $cfgResolved = Join-Path $buildDir "builder-config-replaced.yaml"
    Copy-Item $cfgIn $cfgResolved -Force
    $modDirs = Get-ChildItem $root -Recurse -Filter go.mod -File |
        ForEach-Object { $_.Directory.FullName.Substring($root.Length).Replace('\', '/') } |
        Sort-Object -Unique
    # replace 路径相对“ocb 生成模块所在目录”（即 $ocbDir）解析，需按目录层级回退到仓库根
    $depth = ($ocbDir.Substring($root.Length).Split([char[]]@('\', '/'), [StringSplitOptions]::RemoveEmptyEntries)).Count
    $prefix = ("../" * $depth).TrimEnd('/')
    foreach ($modDir in $modDirs) {
        "  - github.com/open-telemetry/opentelemetry-collector-contrib$modDir => $prefix$modDir" |
            Add-Content -Path $cfgResolved -Encoding utf8
    }
    Write-Host "    注入 replaces: $($modDirs.Count) 个本地模块"

    Push-Location $root
    try {
        & $ocbCmd --config $cfgResolved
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

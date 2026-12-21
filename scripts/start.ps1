# Baiz one-click launcher for Windows.
# It checks the toolchain, builds only what is stale, then starts the workbench.
[CmdletBinding()]
param(
  [switch]$Rebuild,
  [switch]$NoOpen,
  [string]$Addr,
  [string]$DataDir
)

$ErrorActionPreference = 'Stop'
$Root = Split-Path -Parent $PSScriptRoot
Set-Location $Root

function Write-Step([string]$Message) {
  Write-Host ""
  Write-Host "==> $Message" -ForegroundColor Cyan
}

function Write-Ok([string]$Message) {
  Write-Host "  OK  $Message" -ForegroundColor Green
}

function Fail([string]$Message) {
  Write-Host ""
  Write-Host "[错误] $Message" -ForegroundColor Red
  exit 1
}

function Get-CommandOrNull([string]$Name) {
  return Get-Command $Name -ErrorAction SilentlyContinue
}

# Make a standard MSYS2 MinGW-w64 installation usable without a reboot.
if (-not (Get-CommandOrNull 'gcc')) {
  $mingwCandidates = @(
    'C:\msys64\mingw64\bin',
    'C:\msys64\ucrt64\bin',
    'C:\msys64\clang64\bin'
  )
  foreach ($dir in $mingwCandidates) {
    if (Test-Path (Join-Path $dir 'gcc.exe')) {
      $env:Path = "$dir;$env:Path"
      break
    }
  }
}

if (-not (Get-CommandOrNull 'go')) {
  Fail '未找到 Go。请安装 Go 1.25 或更高版本：https://go.dev/dl/'
}
if (-not (Get-CommandOrNull 'node')) {
  Fail '未找到 Node.js。请安装 Node.js 22.13 或更高版本：https://nodejs.org/'
}
if (-not (Get-CommandOrNull 'npm.cmd')) {
  Fail '未找到 npm.cmd。请重新安装 Node.js，并确认其目录已加入 PATH。'
}
$compiler = $env:CC
if (-not $compiler) {
  $compiler = 'gcc'
}
if (-not (Get-CommandOrNull $compiler)) {
  Fail @'
未找到 gcc（go-sqlite3 需要 CGO）。
请安装 MinGW-w64 GCC：
  1. 安装 MSYS2：https://www.msys2.org/
  2. 在 MSYS2 终端执行：pacman -S --needed base-devel mingw-w64-x86_64-gcc
  3. 把 C:\msys64\mingw64\bin 加入 PATH，或直接重新运行本脚本（会自动查找）。
'@
}

$goRaw = (& go version) 2>$null
if ($goRaw -notmatch 'go(\d+)\.(\d+)') {
  Fail "无法识别 Go 版本：$goRaw"
}
$goMajor = [int]$Matches[1]
$goMinor = [int]$Matches[2]
if ($goMajor -lt 1 -or ($goMajor -eq 1 -and $goMinor -lt 25)) {
  Fail "需要 Go 1.25+，当前为：$goRaw"
}
Write-Ok "Go $($Matches[0])"

$nodeRaw = (& node -v).Trim()
if ($nodeRaw -notmatch '^v(\d+)\.(\d+)') {
  Fail "无法识别 Node.js 版本：$nodeRaw"
}
$nodeMajor = [int]$Matches[1]
$nodeMinor = [int]$Matches[2]
if ($nodeMajor -lt 22 -or ($nodeMajor -eq 22 -and $nodeMinor -lt 13)) {
  Fail "需要 Node.js 22.13+，当前为：$nodeRaw"
}
Write-Ok "Node.js $nodeRaw"

$env:CGO_ENABLED = '1'
$env:CC = $compiler

function Test-AnyNewer([string]$Path, [string]$Reference) {
  if (-not (Test-Path $Path)) { return $false }
  if (-not (Test-Path $Reference)) { return $true }
  $referenceTime = (Get-Item $Reference).LastWriteTimeUtc
  $newer = Get-ChildItem -Path $Path -Recurse -File -ErrorAction SilentlyContinue |
    Where-Object { $_.LastWriteTimeUtc -gt $referenceTime } |
    Select-Object -First 1
  return [bool]$newer
}

function Test-FileNewer([string]$Path, [string]$Reference) {
  if (-not (Test-Path $Path) -or -not (Test-Path $Reference)) { return $false }
  return (Get-Item $Path).LastWriteTimeUtc -gt (Get-Item $Reference).LastWriteTimeUtc
}

$webIndex = Join-Path $Root 'web\dist\index.html'
$webStale = -not (Test-Path $webIndex)
if (-not $webStale) {
  foreach ($path in @('web\src', 'web\public')) {
    if (Test-AnyNewer (Join-Path $Root $path) $webIndex) { $webStale = $true }
  }
  foreach ($path in @('web\index.html', 'web\package.json', 'web\package-lock.json', 'web\vite.config.ts', 'web\tsconfig.json', 'internal\platform\provider-presets.json')) {
    if (Test-FileNewer (Join-Path $Root $path) $webIndex) { $webStale = $true }
  }
}

$binary = Join-Path $Root 'bin\baiz.exe'
$goStale = -not (Test-Path $binary)
if (-not $goStale) {
  foreach ($path in @('cmd', 'internal')) {
    if (Test-AnyNewer (Join-Path $Root $path) $binary) { $goStale = $true }
  }
  foreach ($path in @('go.mod', 'go.sum')) {
    if (Test-FileNewer (Join-Path $Root $path) $binary) { $goStale = $true }
  }
}

if ($Rebuild) {
  $webStale = $true
  $goStale = $true
}

$depsStamp = Join-Path $Root 'web\node_modules\.baiz-dependency-key'
$depsKey = & node scripts/web-dependency-key.cjs
if ($LASTEXITCODE -ne 0) {
  Fail '无法读取前端依赖清单。'
}
$depsChanged = -not (Test-Path -LiteralPath $depsStamp -PathType Leaf) -or
  [System.IO.File]::ReadAllText($depsStamp) -cne $depsKey
if ($depsChanged) {
  $webStale = $true
  if (Test-Path -LiteralPath $depsStamp) {
    Remove-Item -LiteralPath $depsStamp -Force
  }
  Write-Step '根据锁文件同步前端依赖...'
  & npm.cmd --prefix web ci
  if ($LASTEXITCODE -ne 0) {
    Fail '前端依赖同步失败。请检查 npm 输出后重试。'
  }
}

if ($webStale) {
  Write-Step '构建前端...'
  & npm.cmd --prefix web run build
  if ($LASTEXITCODE -ne 0) {
    Fail '前端构建失败。请查看上方输出。'
  }
  if ($depsChanged) {
    [System.IO.File]::WriteAllText($depsStamp, $depsKey)
  }
  Write-Ok '前端已构建'
} else {
  Write-Ok '前端已是最新'
}

if ($goStale) {
  Write-Step '编译 Baiz（首次约 1 分钟）...'
  $buildVer = 'dev'
  try {
    $gitTag = (& git describe --tags --exact-match HEAD 2>$null)
    if ($LASTEXITCODE -eq 0 -and $gitTag) { $buildVer = $gitTag.Trim() }
    else {
      $gitDesc = (& git describe --tags --always --dirty 2>$null)
      if ($LASTEXITCODE -eq 0 -and $gitDesc) { $buildVer = $gitDesc.Trim() }
    }
  } catch {}
  & go build -trimpath -ldflags "-X baiz/internal/platform.AppVersion=$buildVer" -o $binary .\cmd\baiz
  if ($LASTEXITCODE -ne 0) {
    Fail 'Go 编译失败。请确认 gcc 在 PATH 中，且 Go 版本不低于 1.25。'
  }
  Write-Ok 'Baiz 已编译'
} else {
  Write-Ok 'Baiz 可执行文件已是最新'
}

if (-not (Test-Path $binary)) {
  Fail '构建完成但未找到 bin\baiz.exe。'
}

$baizArgs = @()
if ($Addr) { $baizArgs += @('-addr', $Addr) }
if ($DataDir) { $baizArgs += @('-data-dir', $DataDir) }
if (-not $NoOpen) { $baizArgs += '-open' }

Write-Step '启动 Baiz...'
Write-Host '保持此窗口打开；关闭窗口会停止 Baiz。' -ForegroundColor Yellow
& $binary @baizArgs
exit $LASTEXITCODE

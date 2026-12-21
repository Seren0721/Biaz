#!/usr/bin/env bash
# Baiz one-click launcher for macOS and Linux.
# It checks the toolchain, builds only what is stale, then starts the workbench.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

BOLD=''
RED=''
GREEN=''
YELLOW=''
RESET=''
if [ -t 1 ]; then
  BOLD=$'\033[1m'
  RED=$'\033[31m'
  GREEN=$'\033[32m'
  YELLOW=$'\033[33m'
  RESET=$'\033[0m'
fi

say() { printf '\n%s%s%s\n' "$BOLD" "$*" "$RESET"; }
ok() { printf '%s✓%s %s\n' "$GREEN" "$RESET" "$*"; }
warn() { printf '%s!%s %s\n' "$YELLOW" "$RESET" "$*"; }
die() {
  printf '\n%s✗ %s%s\n' "$RED" "$*" "$RESET" >&2
  exit 1
}

usage() {
  cat <<'EOF'
Baiz 一键启动（macOS / Linux）

用法:
  ./start.command [选项]
  ./scripts/start.sh [选项]

选项:
  --rebuild          强制重新构建前端和 Go 程序
  --no-open          启动后不自动打开浏览器
  --addr HOST:PORT   监听地址，默认 127.0.0.1:39190
  --data-dir DIR     数据目录，默认仓库下的 work/
  -h, --help         显示帮助

首次运行会检查 Go / Node.js / C 编译器，安装前端依赖并构建。
EOF
}

REBUILD=0
OPEN=1
ADDR=''
DATA_DIR=''

while [ $# -gt 0 ]; do
  case "$1" in
    --rebuild) REBUILD=1; shift ;;
    --no-open) OPEN=0; shift ;;
    --addr)
      [ $# -ge 2 ] || die '--addr 需要一个 HOST:PORT 参数'
      ADDR="$2"
      shift 2
      ;;
    --data-dir)
      [ $# -ge 2 ] || die '--data-dir 需要一个目录参数'
      DATA_DIR="$2"
      shift 2
      ;;
    -h | --help) usage; exit 0 ;;
    *) die "未知参数：$1（使用 --help 查看帮助）" ;;
  esac
done

need() {
  command -v "$1" >/dev/null 2>&1 || die "未找到 $1。$2"
}

need go '请安装 Go 1.25 或更高版本：https://go.dev/dl/'
need node '请安装 Node.js 22.13 或更高版本：https://nodejs.org/'
need npm 'npm 应随 Node.js 一起安装，请检查 PATH。'

version_ge() {
  awk -v have="$1" -v want="$2" 'BEGIN {
    split(have, h, ".");
    split(want, w, ".");
    if (h[1] + 0 > w[1] + 0) exit 0;
    if (h[1] + 0 < w[1] + 0) exit 1;
    exit (h[2] + 0 >= w[2] + 0) ? 0 : 1;
  }'
}

GO_RAW="$(go version 2>/dev/null || true)"
GO_VER="$(printf '%s\n' "$GO_RAW" | sed -n 's/.*go\([0-9][0-9]*\.[0-9][0-9]*\).*/\1/p' | head -1)"
[ -n "$GO_VER" ] || die "无法识别 Go 版本：${GO_RAW:-go 不在 PATH 中}"
version_ge "$GO_VER" '1.25' || die "需要 Go 1.25+，当前为 $GO_VER。"
ok "Go $GO_VER"

NODE_VER="$(node -v 2>/dev/null | sed 's/^v//')"
[ -n "$NODE_VER" ] || die '无法识别 Node.js 版本。'
version_ge "$NODE_VER" '22.13' || die "需要 Node.js 22.13+，当前为 $NODE_VER。"
ok "Node.js $NODE_VER"

if ! cc --version >/dev/null 2>&1 && ! clang --version >/dev/null 2>&1 && ! gcc --version >/dev/null 2>&1; then
  if [ "$(uname -s)" = 'Darwin' ]; then
    die '未找到 C 编译器。请先运行：xcode-select --install'
  fi
  die '未找到 C 编译器（cc / clang / gcc）。请安装 gcc 或 build-essential。'
fi
ok 'C 编译器可用'

# Rebuild the SPA when its sources, config or lockfile are newer than the build.
WEB_STALE=0
if [ ! -f web/dist/index.html ]; then
  WEB_STALE=1
elif [ -n "$(find web/src web/public -type f -newer web/dist/index.html -print -quit 2>/dev/null || true)" ]; then
  WEB_STALE=1
else
  for file in web/index.html web/package.json web/package-lock.json web/vite.config.ts web/tsconfig.json internal/platform/provider-presets.json; do
    if [ -f "$file" ] && [ "$file" -nt web/dist/index.html ]; then
      WEB_STALE=1
      break
    fi
  done
fi

# Rebuild the Go binary when any Go source or module file is newer.
GO_STALE=0
if [ ! -x bin/baiz ]; then
  GO_STALE=1
elif [ -n "$(find cmd internal go.mod go.sum -type f -newer bin/baiz -print -quit 2>/dev/null || true)" ]; then
  GO_STALE=1
fi

if [ "$REBUILD" = 1 ]; then
  WEB_STALE=1
  GO_STALE=1
fi

deps_stamp=web/node_modules/.baiz-dependency-key
deps_key="$(node scripts/web-dependency-key.cjs)"
deps_changed=0
if [ ! -f "$deps_stamp" ] || [ "$(cat "$deps_stamp")" != "$deps_key" ]; then
  deps_changed=1
  WEB_STALE=1
  rm -f "$deps_stamp"
  say '根据锁文件同步前端依赖…'
  (cd web && npm ci)
fi

if [ "$WEB_STALE" = 1 ]; then
  say '构建前端…'
  (cd web && npm run build)
  if [ "$deps_changed" = 1 ]; then
    printf '%s' "$deps_key" > "$deps_stamp"
  fi
  ok '前端已构建'
else
  ok '前端已是最新'
fi

if [ "$GO_STALE" = 1 ]; then
  say '编译 Baiz（首次约 1 分钟）…'
  BUILD_VER="$(git describe --tags --exact-match HEAD 2>/dev/null || git describe --tags --always --dirty 2>/dev/null || printf 'dev')"
  CGO_ENABLED=1 go build -trimpath -ldflags "-X baiz/internal/platform.AppVersion=$BUILD_VER" -o bin/baiz ./cmd/baiz
  ok 'Baiz 已编译'
else
  ok 'Baiz 可执行文件已是最新'
fi

[ -x bin/baiz ] || die '构建完成但未找到 bin/baiz。'

set --
if [ -n "$ADDR" ]; then
  set -- "$@" -addr "$ADDR"
fi
if [ -n "$DATA_DIR" ]; then
  set -- "$@" -data-dir "$DATA_DIR"
fi
if [ "$OPEN" = 1 ]; then
  set -- "$@" -open
fi

say '启动 Baiz…'
warn '保持此终端窗口打开；关闭窗口会停止 Baiz。'
exec ./bin/baiz "$@"

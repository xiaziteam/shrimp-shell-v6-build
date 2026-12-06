#!/usr/bin/env bash
# GitHub Actions 上的六端打包入口：所有输入资产来自公开 release，产物不含任何凭证。
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"

# 凭证闸门：公共仓里出现这些模式就立刻失败，绝不发版。
if grep -rI -l -E "(ghp_[A-Za-z0-9]{20,}|sk-[A-Za-z0-9]{20,}|BEGIN [A-Z ]*PRIVATE KEY|CF_API_TOKEN=[\"']?[A-Za-z0-9_-]{12,})" \
    xieke-client/cli xieke-client/docs scripts .github; then
  echo "公共构建仓里发现疑似凭证，拒绝继续" >&2
  exit 1
fi

export BINS="$ROOT/.build/bins"
export OUTPUT_DIR="$ROOT/dist"
mkdir -p "$OUTPUT_DIR"

# 正控夹具：全假值，放在 runner 临时目录（不在仓内、不在待扫目录），
# 只用来证明"凭证扫描器会响"；公共仓本来就没有真凭证可当正控。
FAKE="${RUNNER_TEMP:-/tmp}/xieke-ci-fake-creds.json"
printf '%s\n' '{"id":"00000000-0000-0000-0000-000000000000","publicKey":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=","shortId":"abcdef12","CF_API_TOKEN":"FAKETOKEN000000000000"}' > "$FAKE"
chmod 600 "$FAKE"
export XIEKE_SCAN_TRUTH_FILE="$FAKE"
export XIEKE_POS_CONTROL_FILE="$FAKE"

version="$(tr -d '[:space:]' < xieke-client/VERSION)"
echo "🦐 虾壳 $version — GitHub Actions 六端构建（$(date -u '+%Y-%m-%d %H:%M:%SZ')）"

bash xieke-client/cli/package-all.sh

# Release 资产统一用 ASCII 文件名（gh 会把中文前缀剥掉，导致 "-v6.0.0-..." 这种坏名字）。
(cd "$OUTPUT_DIR" && for f in 虾壳-${version}-*.tar.gz 虾壳-${version}-*.zip; do
    [ -e "$f" ] || continue
    mv "$f" "xieke-${f#虾壳-}"
  done
  sha256sum xieke-${version}-* > SHA256SUMS-all.txt)
echo "--- dist ---"
ls -lh "$OUTPUT_DIR"

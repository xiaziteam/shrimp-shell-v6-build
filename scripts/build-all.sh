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

version="$(tr -d '[:space:]' < xieke-client/VERSION)"
echo "🦐 虾壳 $version — GitHub Actions 六端构建（$(date -u '+%Y-%m-%d %H:%M:%SZ')）"

bash xieke-client/cli/package-all.sh

(cd "$OUTPUT_DIR" && sha256sum 虾壳-v*.tar.gz 虾壳-v*.zip > SHA256SUMS-all.txt)
echo "--- dist ---"
ls -lh "$OUTPUT_DIR"

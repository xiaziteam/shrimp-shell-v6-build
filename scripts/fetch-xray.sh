#!/usr/bin/env bash
# 从 XTLS/Xray-core 官方 release 下载六端 xray 资产，逐个用官方 .dgst 的 SHA2-256 验真。
# 这里没有任何凭证：全是公开资产，配置模板也永远是 *.example.*。
set -euo pipefail

XRAY_VERSION="${XRAY_VERSION:-26.3.27}"
BASE="https://github.com/XTLS/Xray-core/releases/download/v${XRAY_VERSION}"
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
BINS="$ROOT/.build/bins"
mkdir -p "$BINS"

declare -A ASSET=(
  [macos-amd64]="Xray-macos-64.zip"
  [macos-arm64]="Xray-macos-arm64-v8a.zip"
  [linux-amd64]="Xray-linux-64.zip"
  [linux-arm64]="Xray-linux-arm64-v8a.zip"
  [windows-amd64]="Xray-windows-64.zip"
  [android-arm64]="Xray-android-arm64-v8a.zip"
)

for plat in macos-amd64 macos-arm64 linux-amd64 linux-arm64 windows-amd64 android-arm64; do
  name="${ASSET[$plat]}"
  tmp="/tmp/$name"
  echo "--- [$plat] 下载 $name"
  curl -fsSL --retry 3 "$BASE/$name" -o "$tmp"
  expect="$(curl -fsSL --retry 3 "$BASE/$name.dgst" | awk -F'= *' '/^SHA2-256=/{print $2; exit}' | tr -d '\r')"
  actual="$(sha256sum "$tmp" | awk '{print $1}')"
  if [ -z "$expect" ] || [ "$expect" != "$actual" ]; then
    echo "SHA2-256 不一致：$name expect=$expect actual=$actual" >&2
    exit 1
  fi
  echo "    SHA2-256 OK ${actual:0:16}…"
  rm -rf "$BINS/$plat"
  mkdir -p "$BINS/$plat"
  unzip -oq "$tmp" -d "$BINS/$plat"
done

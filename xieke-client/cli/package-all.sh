#!/bin/bash
# 虾壳跨平台产物打包（Fork3-B：一个 Go 内核 + 各端薄入口，不做逐端脚本移植）
# 产物**一律无凭证**：只有 config.example.json / *.example.* 占位符，真实 key 永远留本机（Fork4）。
set -e

CLI_DIR="$(cd "$(dirname "$0")" && pwd)"
ROOT_DIR="$(cd "$CLI_DIR/.." && pwd)"
VERSION="$(tr -d '[:space:]' < "$ROOT_DIR/VERSION")"
[ -n "$VERSION" ] || { echo "❌ VERSION 为空：$ROOT_DIR/VERSION"; exit 1; }
BINS="${BINS:-$(cd "$ROOT_DIR/.." && pwd)/.build/bins}"
STAGE="${STAGE:-$HOME/.xieke-dist-stage}"
OUTPUT_DIR="${OUTPUT_DIR:-$CLI_DIR/pkgs}"
LINES_EXAMPLE="$ROOT_DIR/shrimp-lines.example.json"

TARGETS="darwin_amd64:macos-amd64 darwin_arm64:macos-arm64 linux_amd64:linux-amd64 linux_arm64:linux-arm64 windows_amd64:windows-amd64 android_arm64:android-arm64"

echo "🦐 虾壳 $VERSION — 交叉编译 + 六端打包（$(date '+%H:%M:%S')）"
[ -d "$BINS" ] || { echo "❌ 找不到 xray 二进制目录 $BINS"; exit 1; }
[ -s "$LINES_EXAMPLE" ] || { echo "❌ 缺线路样例 $LINES_EXAMPLE"; exit 1; }
cd "$CLI_DIR"
UNFORMATTED="$(gofmt -l .)"
[ -z "$UNFORMATTED" ] || { echo "❌ 未 gofmt：$UNFORMATTED"; exit 1; }
go vet ./...
go test ./... > /dev/null
echo "   vet + test 全绿"

rm -rf "$STAGE"
mkdir -p "$STAGE" "$OUTPUT_DIR"
chmod 700 "$STAGE"

build_one() {
    goosarch="$1"; plat="$2"
    goos="${goosarch%%_*}"; goarch="${goosarch##*_}"
    d="$STAGE/虾壳-$VERSION-$plat"
    mkdir -p "$d"
    exe="xieke"; [ "$goos" = "windows" ] && exe="xieke.exe"
    echo "--- [$plat] 编译内核"
    CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build \
        -trimpath -ldflags "-s -w -X main.Version=$VERSION" -o "$d/$exe" .

    src="$BINS/$plat"
    [ -d "$src" ] || { echo "❌ 缺 $src（该端 xray 未备好）"; exit 1; }
    if [ "$goos" = "windows" ]; then
        cp "$src/xray.exe" "$d/xray.exe"
        cp "$src/wintun.dll" "$d/wintun.dll"
        cp "$src/LICENSE-wintun.txt" "$d/LICENSE-wintun.txt"
    else
        cp "$src/xray" "$d/xray"; chmod 755 "$d/xray"
    fi
    cp "$src/geoip.dat" "$src/geosite.dat" "$src/LICENSE" "$d/"

    # 无凭证模板件
    cp "$CLI_DIR/config.base.json" "$d/config.example.json"
    cp "$LINES_EXAMPLE" "$d/shrimp-lines.example.json"
    cat > "$d/shrimp-endpoint.conf" << 'EP'
# 虾壳控制面端点 —— 域名固定、VPS IP 可变；换绑只改这一处 + 一条 DNS 记录
API_HOST="tokyo.locatenotify.online"
# 解析兜底：本机 DNS 与 DoH 都失败时才用（bootstrap 用途，这是唯一故意保留的裸 IP）
API_FALLBACK_IP="167.179.94.252"
API_PORT="8444"
# 1=走 443 TLS（默认，证书按域名校验，绝不跳过）；0 只是回滚逃生阀
API_TLS="1"
EP
    cat > "$d/shrimp-rebind.example.conf" << 'RB'
# 换绑参数 —— 复制成 ~/.xieke/shrimp-rebind.conf 后 chmod 600
# 🔴 CF API token 是账户凭证：只填本机这份，永远不进包、不进 git
CF_API_TOKEN=""
CF_ZONE_NAME=""
RECORD_NAME="tokyo.locatenotify.online"
DATA_PORT="443"
CTRL_PORT="8444"
CONVERGE_MAX="180"
RB

    # 各端薄入口：只把参数原样交给装好的内核（平台差异全收敛在这几行）
    case "$goos" in
    darwin)
        printf '#!/bin/bash\nexec "$HOME/.xieke/xieke" "$@"\n' > "$d/虾壳.command"
        cp "$CLI_DIR/install.sh" "$d/安装.command"; chmod +x "$d/虾壳.command" "$d/安装.command"
        install_hint="双击 安装.command（或 bash 安装.command）"
        run_hint='bash 虾壳.command list   →   bash 虾壳.command use tokyo'
        ;;
    linux)
        printf '#!/bin/sh\nB="$HOME/.xieke/xieke"\n[ -x "$B" ] || B="$(cd "$(dirname "$0")" && pwd)/.xieke/xieke"\nXIEKE_DIR="$(dirname "$B")"\nexport XIEKE_DIR\nexec "$B" "$@"\n' > "$d/虾壳.sh"
        cp "$CLI_DIR/install.sh" "$d/安装.sh"; chmod +x "$d/虾壳.sh" "$d/安装.sh"
        install_hint="sh 安装.sh（安卓没有 bash，同一条 sh 命令即可）"
        run_hint='~/.xieke/xieke list   →   ~/.xieke/xieke use tokyo'
        ;;
    windows)
        printf '@echo off\r\n"%%USERPROFILE%%\\.xieke\\xieke.exe" %%*\r\n' > "$d/虾壳.bat"
        # install.bat 必须是纯 ASCII + CRLF：
        #   1) cmd.exe 只认 CRLF，LF 结尾会把相邻行粘成一条命令（真实故障：BAT_EXIT=1）
        #   2) 批处理里的中文会被 GBK 代码页错解成乱码字节，破坏引号配对
        #   3) 目标路径结尾的 \ 紧贴 " 会被 cmd 当作转义，把下一行吞掉 —— 故用 DIR\ 变量承接
        printf '%s\r\n' \
'@echo off' \
'setlocal' \
'set "SRC=%~dp0"' \
'set "DIR=%USERPROFILE%\.xieke"' \
'if not exist "%DIR%" mkdir "%DIR%"' \
'copy /Y "%SRC%xieke.exe" "%DIR%\xieke.exe"' \
'copy /Y "%SRC%xray.exe" "%DIR%\xray.exe"' \
'copy /Y "%SRC%wintun.dll" "%DIR%\wintun.dll"' \
'copy /Y "%SRC%geoip.dat" "%DIR%\geoip.dat"' \
'copy /Y "%SRC%geosite.dat" "%DIR%\geosite.dat"' \
'if not exist "%DIR%\shrimp-endpoint.conf" copy /Y "%SRC%shrimp-endpoint.conf" "%DIR%\shrimp-endpoint.conf"' \
'copy /Y "%SRC%shrimp-lines.example.json" "%DIR%\shrimp-lines.example.json"' \
'copy /Y "%SRC%config.example.json" "%DIR%\config.example.json"' \
'echo.' \
'echo Installed. Now fill in your line credentials:' \
'echo   copy "%DIR%\shrimp-lines.example.json" "%DIR%\shrimp-lines.json"' \
'echo Then run: "%DIR%\xieke.exe" list   /   use tokyo' \
'endlocal' > "$d/install.bat"
        install_hint="双击 install.bat"
        run_hint='%USERPROFILE%\.xieke\xieke.exe list   →   ... use tokyo'
        ;;
    esac

    # 安卓走与 linux 同一条 sh 薄入口（adb shell / Termux 没有 bash）
    if [ "$goos" = "android" ]; then
        printf '#!/bin/sh\nB="$HOME/.xieke/xieke"\n[ -x "$B" ] || B="$(cd "$(dirname "$0")" && pwd)/.xieke/xieke"\nXIEKE_DIR="$(dirname "$B")"\nexport XIEKE_DIR\nexec "$B" "$@"\n' > "$d/虾壳.sh"
        cp "$CLI_DIR/install.sh" "$d/安装.sh"; chmod +x "$d/虾壳.sh" "$d/安装.sh"
        install_hint="sh 安装.sh（adb shell / Termux 同一条命令）"
        run_hint='~/.xieke/xieke list   →   ~/.xieke/xieke use tokyo'
    fi

    {
        printf '╔══════════════════════════════════════╗\n'
        printf '║  🦐 虾壳 %s  —  %s\n' "$VERSION" "$plat"
        printf '║  单一 Go 内核 + 本端薄入口（非逐端脚本移植）\n'
        printf '╚══════════════════════════════════════╝\n\n'
        printf '本版（%s）新增：\n' "$VERSION"
        cat << 'TXT'
- 四端同一内核：start / stop / restart / use / switch / list / status / probe /
  preflight / rebind / enroll / watch / test-config。
  旧版 osascript、launchctl、bash 那套平台绑定不再往 Windows、Linux 上复制三份，
  维护面收敛成同一个二进制（架构裁决 Fork3-B）。
- 控制面解析三层：本机 DNS → DoH(Cloudflare/Google) → API_FALLBACK_IP。
  拿到 IP 后仍按**域名**发 SNI 并正常校验证书（没有 -k、没有跳过验证），
  所以换 VPS 只改一条 A 记录，各端产物都不必重新下载。
- 切线有闸门：写盘前先 `xray -test`，起来后验出口，不通自动回退原配置并留备份。
  停止实例只认 lock 里记录的 PID 且校验镜像名，绝不匹配式杀进程（不 pkill / killall）。
- 配置写入全部原子化：同目录临时文件 → fsync → rename → 目录 fsync，权限 0600，
  断电/杀进程不会留下半截 config。
- 发条内聚进内核：`watch` 子命令做间隔巡检 + 拉起 + 可选故障切换 + 日志封顶，
  不再依赖各端自己的定时器写法。

本包平台：
TXT
        printf '  %s\n\n' "$plat"
        printf '装：\n  %s\n\n' "$install_hint"
        printf '用（装完之后）：\n  %s\n\n' "$run_hint"
        cat << 'TXT'
本包**不含任何节点凭证**：config.example.json 与 shrimp-lines.example.json 全是占位符。
真实 uuid / Reality 密钥 / CF token 只写进本机 ~/.xieke/ 下的对应文件并 chmod 600，
不要提交进仓库、不要发到聊天里、不要带出本机。

分流语义与路由器 passwall2 一致：国内直连、国外走节点、私址直连、BT 拦截、
QUIC(udp:443) 黑洞。装完跑一次 `preflight`，全绿即为可用；`probe` 只验出口不动配置。

有问题联系：support@locatenotify.online
TXT
    } > "$d/README.txt"

    ( cd "$d" && find . -type f ! -name SHA256SUMS.txt -print0 \
        | xargs -0 shasum -a 256 | sed 's|  \./|  |' | sort -k2 > SHA256SUMS.txt )
    echo "   文件 $(wc -l < "$d/SHA256SUMS.txt" | tr -d ' ') 个已入清单"
}

for t in $TARGETS; do build_one "${t%%:*}" "${t##*:}"; done

# ── 凭证扫描：先用真值证明扫描器会响（正控），再要求产物零命中 ──────────
echo "--- 凭证扫描"
# 扫描样本必须放在待扫目录**之外**，否则它自己就是那个"命中"（真值写盘 = 又一次泄露面）
SCAN="$HOME/.xieke-package-scan-vals"
trap 'rm -f "$SCAN"' EXIT
: > "$SCAN"; chmod 600 "$SCAN"
python3 - "$SCAN" << 'PY'
import os, re, sys, pathlib
paths = ["~/.xieke/shrimp-build.conf", "~/.xieke/config.json", "~/.xieke/shrimp-lines.json"]
# 公共构建仓（GitHub Actions）本机没有真凭证可当正控，允许注入合成真值（假值，
# 只用于证明扫描器会响；不入仓、不入产物、只放 runner 临时目录）。
if os.environ.get("XIEKE_SCAN_TRUTH_FILE"):
    paths.append(os.environ["XIEKE_SCAN_TRUTH_FILE"])
out = []
for p in paths:
    f = pathlib.Path(os.path.expanduser(p))
    if not f.is_file():
        continue
    s = f.read_text(errors="ignore")
    out += re.findall(r'"id"\s*:\s*"([0-9a-fA-F-]{36})"', s)
    out += re.findall(r'"publicKey"\s*:\s*"([A-Za-z0-9+/=_-]{20,})"', s)
    out += re.findall(r'"shortId"\s*:\s*"([0-9a-fA-F]{4,16})"', s)
    for k, v in re.findall(r'^\s*(VLESS_UUID|REALITY_PUBKEY|REALITY_SHORTID|CF_API_TOKEN)\s*=\s*"?([^"\s<][^"\n]*)', s, re.M):
        out.append(v.strip('"'))
seen, vals = set(), []
for v in out:
    v = v.strip()
    if len(v) >= 8 and v not in seen and not v.startswith("<"):
        seen.add(v); vals.append(v)
pathlib.Path(sys.argv[1]).write_text("\n".join(vals) + "\n")
print("   真值样本 %d 条（uuid/公钥/shortId/token，值本身不外传）" % len(vals))
PY
[ -s "$SCAN" ] || { echo "❌ 没拿到真值样本，扫描等于没做，不判通过"; exit 1; }

# 正控：同样这批真值拿去扫**本机含凭证的文件**，必须命中，否则扫描器是坏的
# 公共构建仓没有本机 config.json，正控目标可用 XIEKE_POS_CONTROL_FILE 指向夹具本身。
POS_TARGET="${XIEKE_POS_CONTROL_FILE:-$HOME/.xieke/config.json}"
POS=$(grep -rIlF -f "$SCAN" "$POS_TARGET" 2>/dev/null | wc -l | tr -d ' ')
[ "$POS" -ge 1 ] || { echo "❌ 正控失败：连本机含凭证的 config.json 都扫不出来，扫描器不可信"; exit 1; }
echo "   ✅ 正控：扫描器对本机凭证文件命中（$POS 个）"

HITS="$(grep -rIlF -f "$SCAN" "$STAGE" 2>/dev/null || true)"
if [ -n "$HITS" ]; then
    echo "❌ 产物里扫到真凭证："; printf '%s\n' "$HITS"; exit 1
fi
echo "   ✅ 六端产物目录零命中真凭证"

# ── 归档 ────────────────────────────────────────────────
echo "--- 打包"
cd "$STAGE"
for t in $TARGETS; do
    plat="${t##*:}"
    d="虾壳-$VERSION-$plat"
    rm -f "$OUTPUT_DIR/$d.tar.gz" "$OUTPUT_DIR/$d.zip"
    if [ "${plat%%-*}" = "windows" ]; then
        zip -qr "$OUTPUT_DIR/$d.zip" "$d"
    else
        tar czf "$OUTPUT_DIR/$d.tar.gz" "$d"
    fi
done
ls -la "$OUTPUT_DIR"
echo ""
echo "✅ 产物目录：$OUTPUT_DIR"

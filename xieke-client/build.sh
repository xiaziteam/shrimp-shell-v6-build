#!/bin/bash
set -e

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
# 构建沙箱**禁止放 /tmp**：里面的 config.json 含真实 uuid/shortId/publicKey，
# /tmp 默认 0755/0644 = 同机任何进程（含别的 agent）可读。可用 BUILD_DIR 覆盖。
BUILD_DIR="${BUILD_DIR:-$HOME/.xieke-build}"
# 产物目录可覆盖：默认打出来的包是给麦克用的，测试构建不该把它顶掉
OUTPUT_DIR="${OUTPUT_DIR:-$SCRIPT_DIR}"
# 🔴 版本号单一真源 = xieke-client/VERSION（凯利代锅底 2026-10-15 15:47 裁 Fork2-A）。
#    旧状：v1.2 在「变量 / README 横幅 / 变更说明」三处各写一遍，改一次漏两次，
#    于是包上写的号和实际能力对不上——正是麦克说的"区分不了这些功能"。
#    现在只改 VERSION 文件；文件缺失直接终止，不静默回落到旧号。
VERSION="$(tr -d '[:space:]' < "$SCRIPT_DIR/VERSION")"
[ -n "$VERSION" ] || { echo "❌ VERSION 文件是空的：$SCRIPT_DIR/VERSION"; exit 1; }
# 平台段由构建时实测得出，不许写死：包名带它，否则四端同名会互相覆盖
case "$(uname -s)" in
    Darwin) OS="macos" ;;
    Linux)  OS="linux" ;;
    *)      OS="$(uname -s | tr '[:upper:]' '[:lower:]')" ;;
esac
# ARCH 取**真正打进包里的那个 xray 二进制**的架构，不取 uname -m：
# 在 arm64 mac 上打一个 x86_64 的 xray，uname 会说 arm64，包却跑的是 amd64 的核。
# 下面 [1/5] 拷完 xray 才赋值（在此之前 ARCH 为空，用它的地方必须在那之后）。
ARCH=""

# ─── 节点参数（域名固定 + VPS IP 可变）────────────────────
# 包里地址用**域名**：换 VPS 只改一条 DNS 记录，客户端既不重打包、也不必重新取配置。
# xray 会在建隧道**之前**用 dns 段里的 DoH 解析这个域名（DoH 服务器 IP 已钉在 hosts 里，
# 所以不存在"解析自己"的环）；Reality 的 SNI 伪装域(serverName)与这个是两回事，别混改。
# 需要临时指别的出口：NODE_ADDR=... NODE_PORT=... bash build.sh
NODE_ADDR="${NODE_ADDR:-tokyo.locatenotify.online}"
NODE_PORT="${NODE_PORT:-443}"
# 🔴 节点凭证（uuid / shortId / 公钥）一律不进仓库，从本机 0600 文件读：
#    ~/.xieke/shrimp-build.conf（路径可用 XIEKE_BUILD_CONF 覆盖，模板见 shrimp-build.example.conf）。
#    该文件用 ${VAR:=值} 写法，所以 `VLESS_UUID=... bash build.sh` 这类临时覆盖仍然优先。
BUILD_CONF="${XIEKE_BUILD_CONF:-$HOME/.xieke/shrimp-build.conf}"
if [ -f "$BUILD_CONF" ]; then
    . "$BUILD_CONF"
fi
VLESS_UUID="${VLESS_UUID:-}"
REALITY_SHORTID="${REALITY_SHORTID:-}"
REALITY_PUBKEY="${REALITY_PUBKEY:-}"
# ⚠️ serverName 必须命中服务端 realitySettings.serverNames，否则 Reality 握手直接失败
#    （旧版写死 www.microsoft.com 就是错的，服务端只认 www.cloudflare.com，已实测）
REALITY_SERVERNAME="${REALITY_SERVERNAME:-www.cloudflare.com}"

# 缺凭证就中止，不许静默打出一个连不上节点的包
_missing=""
[ -n "$VLESS_UUID" ] || _missing="$_missing VLESS_UUID"
[ -n "$REALITY_SHORTID" ] || _missing="$_missing REALITY_SHORTID"
[ -n "$REALITY_PUBKEY" ] || _missing="$_missing REALITY_PUBKEY"
if [ -n "$_missing" ]; then
    echo "✗ 缺少节点凭证:$_missing" >&2
    echo "  凭证从本机读，文件路径: ${BUILD_CONF}" >&2
    echo "  没有这个文件就 cp xieke-client/shrimp-build.example.conf 过去、填上真实值、chmod 600" >&2
    echo "  （真实 uuid/密钥不落仓库，也不要在终端回显；也可临时用环境变量传入）" >&2
    exit 3
fi

# 控制面（key 校验/心跳）端点 —— 与数据面节点是两回事
# T5 定案：沿用 Cloudflare zone locatenotify.online 的 DNS-only A 记录（TTL 120s），
# 换绑=只改这一条记录，客户端不重打包。实测 2026-10-13 三通道 UDP@8.8.8.8 / UDP@1.1.1.1 /
# DoH 各 5 轮全绿，权威 NS 亦指向同 IP（早先"tokyo. 被按名丢弃"未再复现，见工单§十一 T5）
EP_HOST="${EP_HOST:-tokyo.locatenotify.online}"
EP_FALLBACK_IP="${EP_FALLBACK_IP:-167.179.94.252}"   # 全仓唯一故意保留的裸 IP：bootstrap 兜底就是它的职责
EP_PORT="${EP_PORT:-8444}"

# 本地代理入口端口（默认 1080/1081；本机若被 ssh -D / 别的 xray 占了，打包时换掉）
SOCKS_PORT="${SOCKS_PORT:-1080}"
HTTP_PORT="${HTTP_PORT:-1081}"

# DNS 面（照抄路由器已验证的分工：国内域名本地解析、其余走远端加密解析）
# 两边都用 DoH：明文 UDP 会把国外域名也送给国内 DNS（实测 xray 会先问第一台）
DNS_CN="${DNS_CN:-https://dns.alidns.com/dns-query}"
DNS_CN_HOST="${DNS_CN_HOST:-dns.alidns.com}"   # DoH 域名要写死 IP，否则自举成环
DNS_CN_IP="${DNS_CN_IP:-223.5.5.5}"
DNS_REMOTE="${DNS_REMOTE:-https://1.1.1.1/dns-query}"

echo "🦐 虾壳打包工具 ${VERSION}（平台段见文末产物名）"
echo "==================================="

rm -rf "$BUILD_DIR"
mkdir -p "$BUILD_DIR"
chmod 700 "$BUILD_DIR"

# xray 二进制（按优先级找：显式指定 → 家目录 → PATH → 旧位置）
XRAY_SRC=""
for c in "${XRAY_BIN:-}" "$HOME/.xieke/xray" "$(command -v xray 2>/dev/null)" "/Users/apple/bin/xray"; do
    [ -n "$c" ] && [ -f "$c" ] && { XRAY_SRC="$c"; break; }
done
if [ -n "$XRAY_SRC" ]; then
    echo "[1/5] 拷贝 xray 二进制... ($XRAY_SRC)"
    cp "$XRAY_SRC" "$BUILD_DIR/xray"
    chmod +x "$BUILD_DIR/xray"
    "$BUILD_DIR/xray" version 2>/dev/null | head -1 | sed 's/^/   /'
    XRAY_FILE="$(file "$BUILD_DIR/xray")"
    case "$XRAY_FILE" in
        *arm64*|*aarch64*) ARCH="arm64" ;;
        *x86_64*|*amd64*)  ARCH="amd64" ;;
        *)                 ARCH="$(uname -m)" ;;
    esac
else
    echo "❌ 未找到 xray 二进制（可设 XRAY_BIN=/path/to/xray）"
    exit 1
fi

# geo 资源（routing 里的 geosite:/geoip: 规则没有 .dat 就整条静默失效 → 国内站也走东京）
echo "[2/5] 拷贝 geo 资源..."
for a in geoip.dat geosite.dat; do
    FOUND=""
    for c in "${XRAY_ASSET_DIR:-}/$a" "$HOME/.xieke/$a" "$(dirname "$XRAY_SRC")/$a"; do
        [ -n "$c" ] && [ -f "$c" ] && { FOUND="$c"; break; }
    done
    if [ -z "$FOUND" ]; then
        echo "❌ 缺少 ${a}（分流规则会全部失效）；可设 XRAY_ASSET_DIR=/path/to/geo"
        exit 1
    fi
    cp "$FOUND" "$BUILD_DIR/$a"
    echo "   $a ← $FOUND ($(ls -lh "$BUILD_DIR/$a" | awk '{print $5}'))"
done

# 配置文件
echo "[3/5] 写入配置文件..."
cat > "$BUILD_DIR/config.json" << 'CONFIG_EOF'
{
  "log": { "loglevel": "warning" },
  "inbounds": [
    {
      "tag": "socks5-in", "port": __SOCKS_PORT__, "listen": "127.0.0.1",
      "protocol": "socks", "settings": { "auth": "noaccounts", "udp": true }
    },
    {
      "tag": "http-in", "port": __HTTP_PORT__, "listen": "127.0.0.1",
      "protocol": "http", "settings": {}
    }
  ],
  "outbounds": [
    {
      "tag": "proxy",
      "protocol": "vless",
      "settings": {
        "vnext": [{
          "address": "__NODE_ADDR__", "port": __NODE_PORT__,
          "users": [{
            "id": "__VLESS_UUID__",
            "flow": "xtls-rprx-vision", "encryption": "none"
          }]
        }]
      },
      "streamSettings": {
        "network": "tcp", "security": "reality",
        "realitySettings": {
          "serverName": "__REALITY_SERVERNAME__",
          "fingerprint": "chrome",
          "spiderX": "/",
          "shortId": "__REALITY_SHORTID__",
          "publicKey": "__REALITY_PUBKEY__"
        }
      }
    },
    { "tag": "direct", "protocol": "freedom", "settings": {} },
    { "tag": "block",  "protocol": "blackhole", "settings": {} }
  ],
  "sniffing": {
    "enabled": true,
    "destOverride": ["http", "tls"]
  },
  "dns": {
    "tag": "dns",
    "queryStrategy": "UseIPv4",
    "hosts": {
      "__DNS_CN_HOST__": "__DNS_CN_IP__",
      "cloudflare-dns.com": "1.1.1.1",
      "dns.google": "8.8.8.8"
    },
    "servers": [
      {
        "address": "__DNS_CN__",
        "domains": ["geosite:cn"],
        "expectIPs": ["geoip:cn"]
      },
      "__DNS_REMOTE__"
    ]
  },
  "routing": {
    "domainStrategy": "IPOnDemand",
    "domainMatcher": "hybrid",
    "rules": [
      { "type": "field", "ip": ["geoip:private"], "outboundTag": "direct" },
      { "type": "field", "domain": ["geosite:private"], "outboundTag": "direct" },
      { "type": "field", "protocol": ["bittorrent"], "outboundTag": "block" },
      { "type": "field", "network": "udp", "port": "443", "outboundTag": "block" },
      { "type": "field", "domain": [
          "geosite:cn",
          "domain:baidu.com", "domain:qq.com", "domain:tencent.com",
          "domain:weixin.qq.com", "domain:wechat.com", "domain:aliyun.com",
          "domain:alicdn.com", "domain:taobao.com", "domain:jd.com",
          "domain:volces.com", "domain:volcengine.com", "domain:doubao.com",
          "domain:feishu.cn", "domain:larksuite.com", "domain:bilibili.com",
          "domain:zhihu.com", "domain:weibo.com", "domain:163.com"
        ], "outboundTag": "direct" },
      { "type": "field", "ip": ["geoip:cn"], "outboundTag": "direct" },
      { "type": "field", "domain": ["geosite:geolocation-!cn"], "outboundTag": "proxy" },
      { "type": "field", "network": "tcp,udp", "outboundTag": "proxy" }
    ]
  }
}
CONFIG_EOF

# 用节点参数替换模板占位符（heredoc 是 quoted 的，不能直接展开）
NODE_ADDR="$NODE_ADDR" NODE_PORT="$NODE_PORT" VLESS_UUID="$VLESS_UUID" \
SOCKS_PORT="$SOCKS_PORT" HTTP_PORT="$HTTP_PORT" DNS_CN="$DNS_CN" DNS_REMOTE="$DNS_REMOTE" \
DNS_CN_HOST="$DNS_CN_HOST" DNS_CN_IP="$DNS_CN_IP" \
REALITY_SHORTID="$REALITY_SHORTID" REALITY_PUBKEY="$REALITY_PUBKEY" REALITY_SERVERNAME="$REALITY_SERVERNAME" \
python3 - "$BUILD_DIR/config.json" << 'SUB_EOF'
import os, sys, pathlib
p = pathlib.Path(sys.argv[1]); s = p.read_text(encoding="utf-8")
pairs = {
    "__NODE_ADDR__": os.environ["NODE_ADDR"],
    "__NODE_PORT__": os.environ["NODE_PORT"],
    "__VLESS_UUID__": os.environ["VLESS_UUID"],
    "__REALITY_SHORTID__": os.environ["REALITY_SHORTID"],
    "__REALITY_PUBKEY__": os.environ["REALITY_PUBKEY"],
    "__REALITY_SERVERNAME__": os.environ["REALITY_SERVERNAME"],
    "__SOCKS_PORT__": os.environ["SOCKS_PORT"],
    "__HTTP_PORT__": os.environ["HTTP_PORT"],
    "__DNS_CN__": os.environ["DNS_CN"],
    "__DNS_REMOTE__": os.environ["DNS_REMOTE"],
    "__DNS_CN_HOST__": os.environ["DNS_CN_HOST"],
    "__DNS_CN_IP__": os.environ["DNS_CN_IP"],
}
for k, v in pairs.items():
    if k in s:
        s = s.replace(k, v)
p.write_text(s, encoding="utf-8")
leftover = [k for k in pairs if k in s]
if leftover:
    raise SystemExit("占位符未替换完: %s" % leftover)
import json
cfg = json.loads(s)
if not (cfg.get("outbounds") and cfg["outbounds"][0]["settings"]["vnext"][0]["address"]):
    raise SystemExit("config.json 解析后节点地址为空")
if cfg["outbounds"][0]["streamSettings"]["realitySettings"].get("serverName") in (None, ""):
    raise SystemExit("Reality serverName 为空（必须命中服务端 serverNames）")
print("   节点: %s:%s  SNI伪装=%s" % (
    cfg["outbounds"][0]["settings"]["vnext"][0]["address"],
    cfg["outbounds"][0]["settings"]["vnext"][0]["port"],
    cfg["outbounds"][0]["streamSettings"]["realitySettings"]["serverName"]))
print("   入口: SOCKS5=127.0.0.1:%s HTTP=127.0.0.1:%s  分流规则=%d 条" % (
    cfg["inbounds"][0]["port"], cfg["inbounds"][1]["port"],
    len(cfg["routing"]["rules"])))
d = cfg.get("dns") or {}
if not d.get("servers"):
    raise SystemExit("dns 段缺失/无 servers（分流会退化成系统 DNS，国内站解析可能被污染）")
print("   DNS: 国内=%s (hosts钉 %s→%s)  远端=%s  策略=%s" % (
    d["servers"][0].get("address"), os.environ["DNS_CN_HOST"],
    os.environ["DNS_CN_IP"], d["servers"][-1], d.get("queryStrategy")))
SUB_EOF
# 含节点凭证的产物一律 0600（构建沙箱已在 ~/.xieke-build，0700）
chmod 600 "$BUILD_DIR/config.json"

# 控制面端点配置（换绑时只动这个文件，客户端不重打包）
cat > "$BUILD_DIR/shrimp-endpoint.conf" << EP_EOF
# 虾壳控制面端点 — 放到家目录的 .xieke/shrimp-endpoint.conf 即可覆盖
API_HOST="$EP_HOST"
API_FALLBACK_IP="$EP_FALLBACK_IP"
API_PORT="$EP_PORT"
# TLS 恒走 443（haproxy SNI → nginx → Flask）；API_PORT 只在 API_TLS=0 逃生阀生效时用
API_TLS="1"
EP_EOF

# 客户端脚本
echo "[4/5] 拷贝客户端脚本..."
for f in endpoint.sh heartbeat.sh preflight.sh 虾壳切换.command 虾壳换绑.command 虾壳.command 虾壳停止.command 虾壳巡检.command 虾壳安卓导出.command 卸载.command; do
    cp "$SCRIPT_DIR/client/$f" "$BUILD_DIR/$f"
    chmod +x "$BUILD_DIR/$f"
done
# launchd 模板**故意不 chmod +x**：它是给人看、要 sed 换 __HOME__ 的文本，
# 装不装由那台机器的主人决定（新机器默认仍是纯手动形态，不静默获得自动切线能力）
cp "$SCRIPT_DIR/client/虾壳巡检.plist.example" "$BUILD_DIR/虾壳巡检.plist.example"

# 多出口线路库样例（T7/T12）——**只放占位符，真实 uuid/密钥一律不进仓库**
# 正本 = xieke-client/shrimp-lines.example.json（四端打包脚本 cli/package-all.sh 同源复制，
# 避免同一份样例在两个脚本里各写一遍、改一处漏一处）
cp "$SCRIPT_DIR/shrimp-lines.example.json" "$BUILD_DIR/shrimp-lines.example.json"
if [ ! -s "$BUILD_DIR/shrimp-lines.example.json" ]; then
    echo "❌ shrimp-lines.example.json 缺失或为空：$SCRIPT_DIR/shrimp-lines.example.json"
    exit 1
fi
python3 -c "import json,sys; json.load(open(sys.argv[1]))" \
    "$BUILD_DIR/shrimp-lines.example.json" || { echo "❌ 线路样例不是合法 JSON"; exit 1; }

# 换绑参数样例（T9）——**只有占位符**：CF API token 绝不进仓库、绝不进 tar 包
cat > "$BUILD_DIR/shrimp-rebind.example.conf" << RB_EOF
# 虾壳换绑参数 — 复制成 ~/.xieke/shrimp-rebind.conf 后 chmod 600
# 用法：bash 虾壳换绑.command 体检 / 预演 <新IP> / 换绑 <新IP> / 撤销
# 🔴 token 是 Cloudflare 账户凭证，只留本机；这个文件的真实版永远不进 git
CF_API_TOKEN=""                  # 只 换绑/撤销/读权威 需要；体检/现况/自检/收敛 全程用不到
CF_ZONE_NAME=""                  # 留空=取记录名后两级；.com.cn / .co.uk 这类必须显式写 zone 名
RECORD_NAME="$EP_HOST"          # 要改的那条 A 记录（DNS-only 灰云，不是橙云）
DATA_PORT="443"                  # Reality 数据面端口
CTRL_PORT="$EP_PORT"            # 控制面 /ping 端口（当前是明文 HTTP，TLS 归 T8）
CONVERGE_MAX="180"               # 收敛轮询上限（秒），TTL 120 时一轮内应能收敛
# CF_SOCKS="127.0.0.1:1080"      # 本机到 Cloudflare 的 443 不通时借隧道；也可到目标 VPS 上跑本脚本
RB_EOF

# 说明
echo "[5/5] 写说明文件..."
# 横幅与「本版变更」的**号**必须从 VERSION 生成——旧状是把 v1.2 当字面量写死在这里，
# 包换号、说明不换，麦克问「新版有没有带版本号」时我拿不出可信答案。
# 变更**条目**仍是人工写的：升号时要同步改这一段（号自动、内容手动，别再假装能自动生成历史）。
{
    printf '╔══════════════════════════════════════╗\n'
    printf '║     🦐 虾壳代理 — 自家测试版 %s   ║\n' "$VERSION"
    printf '║   平台 %s-%s ／ 包名 虾壳-%s-%s-%s.tar.gz   ║\n' "$OS" "$ARCH" "$VERSION" "$OS" "$ARCH"
    printf '╚══════════════════════════════════════╝\n'
    printf '\n本版（%s）变更：\n' "$VERSION"
    printf '%s\n' \
      '- 四端改用**同一个 Go 内核**（xieke）：list/use/switch/start/stop/restart/status/probe/preflight/rebind/enroll/watch/test-config。Windows、Linux 不再复制 osascript/launchctl 那套平台绑定（架构裁决 Fork3-B：单内核 + 各端薄入口，不做逐端脚本移植）。本包仍是 mac 上的人双击形态，内核版在 cli/pkgs/ 的各端产物里。'
    printf '%s\n' \
      '- 内核把配置写入改成原子操作（同目录临时文件 → fsync → rename → 目录 fsync，0600），停实例只认运行记录里的 PID 且校验镜像名，绝不 pkill/killall/匹配式杀。'
    printf '%s\n' \
      '- 控制面解析三层：本机 DNS → DoH → API_FALLBACK_IP；拿到 IP 后仍按域名发 SNI 并正常验证书。换 VPS 只改一条 A 记录，各端产物不重下、不重打包。'
    printf '\n上一版（v1.3.0）变更，本包原样带着：\n'
    printf '%s\n' \
      '- 新增「虾壳安卓导出.command」：把本机已有线路导出成 vless:// 链接 + 二维码 + 安卓可导入的完整 xray 配置（复用本包已验证的 dns 与 geo 分流段）。手机装 v2rayNG / NekoBox 即可导入，默认导东京与鬼子虾3号两条线，手动切换用（Fork1-A）。'
    printf '%s\n' \
      '- 版本号收敛到单一真源文件 xieke-client/VERSION；包名带平台段（虾壳-号-系统-架构），四端产物不再同名互相覆盖（Fork2-A）。'
    printf '%s\n' \
      '- src-tauri/ 是另一个产品（账号登录 + 起 Chrome + CDP 注入，它的隧道段至今是桩、从未 bundle 出任何 .app），与虾壳代理**不共用版本命名空间**：它 tauri.conf.json 里的 2.0.0 与本包 '"$VERSION"' 无关，别对着读。'
    printf '%s\n' \
      '- 安卓侧没有虾壳本体，因此没有自动切线发条；发条只在 mac 上（虾壳巡检.command，以及内核版 `xieke watch`）。手机端一条线不通就手动切另一条。'
    printf '\n以下能力 v1.2 及此前已具备，本包原样带着：\n'
} > "$BUILD_DIR/README.txt"
cat >> "$BUILD_DIR/README.txt" << 'README_EOF'

使用说明：
1. 双击「虾壳.command」启动
2. 选择连接方式：自家 VPS / 机场订阅
3. 选 VPS → 输入 key → 自动验证 → 开用
4. 不用了 → 双击「虾壳停止.command」

代理地址：见文末「本次打包实际端口」（打包时按 SOCKS_PORT/HTTP_PORT 写入真实值）

变更（历史累积）：
- key 校验改为公网直连（不再依赖隧道/内网地址，普通网络与手机热点可用）
- 分流下沉到本机：国内直连、国外走东京、局域网私址直连、BT/QUIC 拦截
  （与路由器 passwall2 同语义，不再需要 OpenWrt 也能分流）
- 换 VPS 只改 shrimp-endpoint.conf 与一条 DNS 记录，不重装不重打包
- 双节点冗余（东京 + 第二台，手动/自动都能切）：把随包的 shrimp-lines.example.json
  复制成 ~/.xieke/shrimp-lines.json（chmod 600）填好线路，然后
      bash 虾壳切换.command list       看有哪些线、当前在哪条
      bash 虾壳切换.command 探测       逐条打 Reality 握手：绿/黄/红，不起实例、不断流
      bash 虾壳切换.command 状态       当前是哪条线、这条线现在通不通
      bash 虾壳切换.command tokyo      手动切到 tokyo（xray -test 闸门 + 验出口 + 不通自动回退）
      bash 虾壳切换.command 故障切换   当前线不通就自动切到下一条活线；通着则零动作
  只重启虾壳自己那一份实例，不碰本机其它 xray，路由器侧零改动
  手动切换会有约 4-7 秒断流（实测四次 3.8/4.9/5.7/6.8 秒）；路由器侧 passwall2
  换线路是 sleep 5 且全家重启，量级相同，但虾壳只影响本机
  自动切换实测：一条死线 ~44 秒落到活线；两条死线 ~69 秒；全部死 ~82 秒后如实报错并
  把原配置重启回去（不会假装成功）。
  常驻保活的发条随包给了（工单 T18-a）：「虾壳巡检.command」只调度、不含任何切换逻辑，
  三道闸——① 虾壳没在跑就绝不动配置（双击停止是明确意图，定时器不替你改主意）
  ② 目录锁防两轮撞车 ③ touch ~/.xieke/巡检关闭 立刻停手，不必懂 launchd。
  装机（默认**不装**；这台机器要不要自动切线，由这台机器的主人决定）：
      sed "s|__HOME__|$HOME|g" 虾壳巡检.plist.example > ~/Library/LaunchAgents/com.shrimp.xieke-watch.plist
      launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.shrimp.xieke-watch.plist
  线路活着时一轮就是一次探活（秒回、零模型调用），什么都不做；要**连续两轮**判死
  才调「故障切换」——笔电睡醒那一下 Wi-Fi 还没起来必然判死，单轮就切会白切一刀
  （代价：真挂时最坏多等一个 tick ≈ 3 分钟，比误切划算）。
  停：launchctl bootout gui/$(id -u)/com.shrimp.xieke-watch
  看它记了些什么：bash 虾壳巡检.command 状态 ；日志 ~/.xieke/巡检.log（自动封顶 400 行）
  🔴 跨节点的那条线必须自带全套参数（见 shrimp-lines.example.json 的 "_跨节点"），
     只写 address 会被拒绝：实测那样会拿着上一台的 uuid 去连这一台，永远不通
- 换绑 VPS（域名固定 + IP 可变）：把随包的 shrimp-rebind.example.conf 复制成
  ~/.xieke/shrimp-rebind.conf（chmod 600）填 CF token，然后
      bash 虾壳换绑.command 体检        只读红绿灯，不需要 token，随时能跑
      bash 虾壳换绑.command 自检        证明客户端没把 IP 写死（换绑不破功的机制证据）
      bash 虾壳换绑.command 预演 <新IP> 除不改 DNS 外全跑，有红灯就拒绝（返回非 0）
      bash 虾壳换绑.command 换绑 <新IP> 真改那条 A 记录，收敛不达标自动改回
      bash 虾壳换绑.command 撤销        一条命令回到换绑前的旧 IP
  换绑动作 = 只改 Cloudflare 的一条 A 记录；客户端不重装、不重打包、不改代码
  每台节点各占一条 A 记录（RECORD_NAME 指哪条就换绑哪台），双节点冗余时两台独立换绑，
  线路库里两条线都写域名坐标 ⇒ 任何一台搬家都不用重打这个包
  注意：实测本机到 Cloudflare 的 443 不通（api.cloudflare.com 直接 TCP 超时），
  真改记录请到目标 VPS 上跑本脚本，或设 CF_SOCKS="127.0.0.1:<端口>" 借隧道
彻底删除：双击「卸载.command」

⚠️ key 不输入 15 分钟后自动解绑，VPS 全自动管理
README_EOF

# 端口告知必须与实际打包值同源：SOCKS_PORT/HTTP_PORT 覆盖过就不能再写死 1080/1081
{
  echo ""
  echo "本次打包实际端口：SOCKS5 127.0.0.1:${SOCKS_PORT} / HTTP 127.0.0.1:${HTTP_PORT}"
  echo "（本机若已有服务占这俩端口，用 SOCKS_PORT=/HTTP_PORT= 覆盖后重打一份即可，互不影响。）"
} >> "$BUILD_DIR/README.txt"

# 打包
# 包名带平台段（Fork2-A）：旧名 虾壳测试版_v1.2.tar.gz 不含系统/架构，
# Windows / Linux / 安卓一旦同名就互相覆盖，落到 2TB 盘上分不出谁是谁
ARTIFACT="虾壳-${VERSION}-${OS}-${ARCH}.tar.gz"
cd "$BUILD_DIR"
tar czf "$OUTPUT_DIR/$ARTIFACT" \
    xray config.json geoip.dat geosite.dat shrimp-endpoint.conf shrimp-lines.example.json \
    shrimp-rebind.example.conf \
    endpoint.sh heartbeat.sh preflight.sh \
    虾壳切换.command 虾壳换绑.command 虾壳.command 虾壳停止.command 虾壳巡检.command \
    虾壳安卓导出.command \
    虾壳巡检.plist.example 卸载.command README.txt
# tar 里含 config.json（真实 uuid/shortId/publicKey）⇒ 产物本身也必须 0600
chmod 600 "$OUTPUT_DIR/$ARTIFACT"
cd "$OUTPUT_DIR"
rm -rf "$BUILD_DIR"

FILESIZE=$(ls -lh "$OUTPUT_DIR/$ARTIFACT" | awk '{print $5}')
echo ""
echo "✅ 打包完成！ $OUTPUT_DIR/$ARTIFACT ($FILESIZE)"

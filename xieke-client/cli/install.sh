#!/bin/sh
# 虾壳安装（五端同一份：mac 双击 安装.command / linux|安卓 sh 安装.sh）
# 用 /bin/sh 不用 bash：安卓/HarmonyOS 的 mksh 里根本没有 bash，装到手机上这一步会直接
# "bash: inaccessible or not found"（坑 107）。本脚本没有 bash 专有语法，改动只有这行。
# 🔴 只铺二进制与模板，**绝不覆盖**本机已有的 config.json / shrimp-lines.json / shrimp-rebind.conf
#    —— 那三个文件里是真实 uuid/密钥，覆盖一次这台机器的授权就全废了。
set -e
SRC="$(cd "$(dirname "$0")" && pwd)"
D="$HOME/.xieke"
# 安卓 adb shell / HarmonyOS 的 HOME 是 "/"（shell 用户没有家目录），照抄 ~/.xieke 会
# 拼出 /.xieke → mkdir: read-only file system，手机等于开箱不可用（坑 106）。
if [ -z "$HOME" ] || [ "$HOME" = "/" ]; then
    D="$SRC/.xieke"
fi
[ -n "${XIEKE_DIR:-}" ] && D="$XIEKE_DIR"

mkdir -p "$D"
chmod 700 "$D"

# 正在跑的实例是自己起的才允许换二进制；别人的实例不动，只报告
if [ -f "$D/xray.lock" ]; then
    echo "检测到虾壳在运行（$D/xray.lock），先停一下再装：~/.xieke/xieke stop"
fi

cp "$SRC/xray"   "$D/xray"   2>/dev/null || cp "$SRC/xray.exe" "$D/xray.exe"
[ -f "$SRC/xieke" ] && cp "$SRC/xieke" "$D/xieke" || cp "$SRC/xieke.exe" "$D/xieke.exe"
chmod 755 "$D/xieke" 2>/dev/null || true
chmod 755 "$D/xieke.exe" 2>/dev/null || true
cp "$SRC/geoip.dat" "$SRC/geosite.dat" "$D/"
[ -f "$SRC/wintun.dll" ] && cp "$SRC/wintun.dll" "$D/"

# 端点配置：已存在就不动（换绑过的机器上它记着当前该连哪台）
if [ ! -f "$D/shrimp-endpoint.conf" ]; then
    cp "$SRC/shrimp-endpoint.conf" "$D/shrimp-endpoint.conf"
    echo "   已写入 $D/shrimp-endpoint.conf"
else
    echo "   保留已有 shrimp-endpoint.conf（未被安装覆盖）"
fi
cp "$SRC/shrimp-lines.example.json"  "$D/shrimp-lines.example.json"
cp "$SRC/shrimp-rebind.example.conf" "$D/shrimp-rebind.example.conf"
cp "$SRC/config.example.json"        "$D/config.example.json"

if [ ! -f "$D/shrimp-lines.json" ]; then
    echo ""
    echo "⚠️ 还没有 $D/shrimp-lines.json（线路库，含真实 uuid/密钥）"
    echo "   cp $D/shrimp-lines.example.json $D/shrimp-lines.json && chmod 600 $D/shrimp-lines.json"
    echo "   然后把占位符换成真值；这一步只能你自己在机器上做，凭证不出本机。"
else
    echo "   线路库已存在，未改动：$D/shrimp-lines.json"
fi

BIN="$D/xieke"
[ -f "$BIN" ] || BIN="$D/xieke.exe"
echo ""
echo "✅ 装好了：$BIN"
"$BIN" version
echo "下一步：$BIN list   然后   $BIN use <线路名>"
echo "（想让 \`xieke\` 直接可用：把 $D 加进 PATH，或 ln -s $BIN /usr/local/bin/xieke）"

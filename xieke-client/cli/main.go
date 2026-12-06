package main

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"

	"xieke/mesh"
)

var Version = "dev"

const usage = `虾壳 xieke %s —— 跨平台代理内核（start/stop/switch/status/rebind/probe + 发条内聚）

  xieke list                     列线路
  xieke use <线路>               首次装载：写配置 + 起实例 + 验出口
  xieke switch <线路|auto|状态>   切线路（xray test 闸门 + 验出口 + 不通自动回退）
  xieke start | stop | restart   管自己那一份实例（按运行记录精确停，绝不匹配式杀）
                                 加 --force 才覆盖"无法确认"的状态（会打警告，可能双启/误杀）
  xieke status                   线路/实例/端口/控制面/登记 一屏看全
  xieke probe                    验出口：国外要换 IP，国内要还是本机直连
  xieke preflight                体检，退出码非 0 = 有硬失败
  xieke selfcheck                只读体检：内核/出口/发条/PAC 四层（含 PAC 端口漂移）
  xieke activate <激活码> [--server URL]
                                 激活：换 uuid + 写本机（api_key 只此一份，0600 不外传）
  xieke heartbeat [--server URL] 向账号服务报一次心跳（设备在线由服务端会话表判定）
  xieke refresh [--server URL]   换一份新的隧道配置（uuid 轮换后用）
  xieke mesh status               只读探测 Tailscale，输出 JSON
  xieke mesh plan [flags]        只读生成 mesh 路由建议，绝不改路由或 Xray 配置
  xieke rebind [--to <新IP>]     验"域名固定+IP可变"链路；--to 只探测不改 A 记录
  xieke enroll <key>             向控制面登记本机（可选）
  xieke watch [--interval 180s] [--failover] [--log-cap-mb 8]
                                 发条：巡检 + 拉起 + 心跳 + 日志封顶（替代 launchd/cron 外挂件）
  xieke version

端口/巡检等开关要写在子命令之后、线路名之前（Go 的 flag 解析遇到第一个非 flag 参数就停）：
  xieke use --socks 1190 --http 1191 tokyo
  xieke watch --interval 120s --failover

数据目录：${XIEKE_DIR:-~/.xieke}；xray 路径：${XIEKE_XRAY:-<数据目录>/xray}
运行锁：${XIEKE_LOCK_DIR:-<数据目录>}/xieke.run.lock（数据目录在网络盘/共享挂载上时，必把它指到本地盘）`

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "[虾壳] %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 {
		fmt.Printf(usage, Version)
		return nil
	}
	name, rest := args[0], args[1:]
	if name == "__runlock" {
		return runLockKeeper(rest)
	}
	if name == "mesh" {
		return cmdMesh(rest, mesh.ExecRunner{Timeout: 10 * time.Second}, os.Stdout)
	}
	// 激活相关命令自带 --server 参数，不能走通用 flag 解析（会因未知 flag 报错），
	// 所以在 fs.Parse 之前单独分发。
	switch name {
	case "activate":
		return cmdActivate(rest)
	case "heartbeat":
		return cmdHeartbeat(rest)
	case "refresh":
		return cmdRefresh(rest)
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	interval := &durationFlag{d: 180 * time.Second}
	fs.Var(interval, "interval", "发条间隔（180 或 180s/3m）")
	failover := fs.Bool("failover", false, "当前线不通时自动切到下一条活线")
	logCap := fs.Int64("log-cap-mb", 8, "xray 日志封顶 MB")
	to := fs.String("to", "", "rebind 探测的新 IP")
	verify := fs.Duration("verify", 30*time.Second, "切换后验出口的等待上限")
	socks := fs.Int("socks", 0, "覆盖本机 SOCKS 端口（默认 1080）")
	httpPort := fs.Int("http", 0, "覆盖本机 HTTP 代理端口（默认 1081）")
	force := fs.Bool("force", false, "显式覆盖无法确认的实例状态（会打印警告；仅在 start/stop/restart 有效）")
	if err := fs.Parse(rest); err != nil {
		return err
	}
	if *socks > 0 {
		portOverride.Socks = *socks
	}
	if *httpPort > 0 {
		portOverride.HTTP = *httpPort
	}
	pos := fs.Args()

	if err := os.MkdirAll(dataDir(), 0o700); err != nil {
		return err
	}

	switch name {
	case "version", "--version", "-v":
		fmt.Printf("虾壳 xieke %s（%s-%s）\n", Version, runtime.GOOS, runtime.GOARCH)
	case "list":
		return cmdList()
	case "status":
		return cmdStatus()
	case "probe":
		return cmdProbe()
	case "preflight":
		return cmdPreflight()
	case "selfcheck":
		return cmdSelfcheck()
	case "start":
		if err := startInstance(nameOf(ActiveLine(mustLines())), *force); err != nil {
			return err
		}
		msg, ok := waitReady(ActiveLine(mustLines()), *verify)
		fmt.Println(msg)
		if !ok {
			os.Exit(1)
		}
	case "stop":
		return Stop(*force)
	case "restart":
		if err := Stop(*force); err != nil {
			return err
		}
		if err := startInstance(nameOf(ActiveLine(mustLines())), *force); err != nil {
			return err
		}
		msg, ok := waitReady(ActiveLine(mustLines()), *verify)
		fmt.Println(msg)
		if !ok {
			os.Exit(1)
		}
	case "use":
		if len(pos) < 1 {
			return fmt.Errorf("用法：xieke use <线路>")
		}
		return SwitchTo(pos[0], *verify)
	case "switch":
		if len(pos) < 1 {
			return fmt.Errorf("用法：xieke switch <线路|auto|状态>")
		}
		return SwitchTo(pos[0], *verify)
	case "rebind":
		return cmdRebind(*to)
	case "enroll":
		if len(pos) < 1 {
			return fmt.Errorf("用法：xieke enroll <key>")
		}
		return enroll(pos[0])
	case "watch":
		return Watch(interval.d, *failover, *logCap)
	case "test-config":
		p := pathOf("config.json")
		if len(pos) > 0 {
			p = pos[0]
		}
		if err := XrayTest(p); err != nil {
			return err
		}
		fmt.Println("Configuration OK")
	default:
		return fmt.Errorf("没有这个命令 %q（xieke 看用法）", name)
	}
	return nil
}

func goos() string   { return runtime.GOOS }
func goarch() string { return runtime.GOARCH }

// durationFlag 兼容裸整数秒：旧文档写 --interval 180，Go 原生 Duration 会直接
// 报 "missing unit in duration"，看着像参数坏了。这里把裸整数当秒，其余交给 time.ParseDuration，
// 非法值给一句能照着改的提示。
type durationFlag struct{ d time.Duration }

func (f *durationFlag) String() string { return f.d.String() }

func (f *durationFlag) Set(s string) error {
	raw := strings.TrimSpace(s)
	if n, err := strconv.Atoi(raw); err == nil {
		if n <= 0 {
			return fmt.Errorf("间隔必须大于 0：%q", s)
		}
		f.d = time.Duration(n) * time.Second
		return nil
	}
	v, err := time.ParseDuration(raw)
	if err != nil {
		return fmt.Errorf("间隔 %q 不合法：写 180（秒）或 180s、3m", s)
	}
	if v <= 0 {
		return fmt.Errorf("间隔必须大于 0：%q", s)
	}
	f.d = v
	return nil
}

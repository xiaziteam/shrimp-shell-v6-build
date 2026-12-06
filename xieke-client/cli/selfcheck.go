package main

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// selfcheck 把 ~/.xieke/V5自检.command 的四层体检固化进内核：
// 1 内核 / 2 实例与出口 / 3 发条守护 / 4 PAC 与分流。
// 全程只读，不改配置、不动进程；退出码 0=无红项，1=有红项（与 V5 脚本同口径）。
// 端口漂移是本工具的重点：PAC URL 指向的端口连不上就明确报"端口漂移"。

type selfCheckItem struct {
	sect  string
	name  string
	level int // 0=OK 1=WARN 2=FAIL
	msg   string
}

func cmdSelfcheck() error {
	items := runSelfcheck()
	lastSect := ""
	green, red := 0, 0
	for _, it := range items {
		if it.sect != lastSect {
			fmt.Printf("\n【%s】\n", it.sect)
			lastSect = it.sect
		}
		switch it.level {
		case 0:
			green++
			fmt.Printf("  [OK] %s\n", it.msg)
		case 1:
			fmt.Printf("  [WARN] %s\n", it.msg)
		case 2:
			red++
			fmt.Printf("  [FAIL] %s\n", it.msg)
		}
	}
	fmt.Printf("\n════════ 结果：✅ %d 通过 / 🔴 %d 失败 ════════\n", green, red)
	if red > 0 {
		return fmt.Errorf("selfcheck 有 %d 项红项，按上面提示排查", red)
	}
	fmt.Println("全链路健康。")
	return nil
}

func runSelfcheck() []selfCheckItem {
	var out []selfCheckItem
	add := func(sect, name string, level int, msg string) {
		out = append(out, selfCheckItem{sect: sect, name: name, level: level, msg: msg})
	}

	// ── 1 内核 ─────────────────────────────────────────────
	kern := pathOf("xieke")
	if st, err := os.Stat(kern); err != nil || st.Mode()&0o111 == 0 {
		add("1/4 内核", "内核就位", 2, "缺 "+kern+" 或不可执行")
	} else {
		v := strings.TrimSpace(runCapture(kern, "version"))
		add("1/4 内核", "内核就位", 0, v)
		if !strings.Contains(v, "v6") {
			add("1/4 内核", "内核版本", 1, "当前内核不是 v6（"+v+"），升级后再复跑")
		}
	}

	// ── 2 实例与出口 ───────────────────────────────────────
	ports := CurrentPorts()
	if portOpen(ports.Socks) {
		add("2/4 实例与出口", "SOCKS 监听", 0, fmt.Sprintf("SOCKS %d 在监听", ports.Socks))
	} else {
		add("2/4 实例与出口", "SOCKS 监听", 2, fmt.Sprintf("SOCKS %d 无监听（实例可能挂了）", ports.Socks))
	}
	if portOpen(ports.HTTP) {
		add("2/4 实例与出口", "HTTP 监听", 0, fmt.Sprintf("HTTP %d 在监听", ports.HTTP))
	} else {
		add("2/4 实例与出口", "HTTP 监听", 2, fmt.Sprintf("HTTP %d 无监听（实例可能挂了）", ports.HTTP))
	}
	// 只要拿到任何 HTTP 响应就说明 TLS 握手与隧道都通了；429/403 是目标站限流，
	// 不代表出口不通（V5 脚本只认 200/302，会在 Google 限流时误报红）。
	if code, err := httpStatusViaSocks(ports.Socks, "https://www.google.com"); err == nil && code > 0 {
		add("2/4 实例与出口", "国外出口", 0, fmt.Sprintf("国外出口通 google=%d", code))
	} else {
		add("2/4 实例与出口", "国外出口", 2, fmt.Sprintf("国外出口不通 google=%d（%v）", code, err))
	}
	if code, err := httpStatusDirect("https://www.baidu.com"); err == nil && code == 200 {
		add("2/4 实例与出口", "国内直连", 0, "国内直连通（baidu HTTP=200）")
	} else {
		add("2/4 实例与出口", "国内直连", 1, fmt.Sprintf("国内直连=%d（%v）", code, err))
	}

	// ── 3 发条守护 ─────────────────────────────────────────
	if runtime.GOOS == "darwin" {
		state := launchdState("com.shrimp.xieke-watch-v5")
		if strings.Contains(state, "running") {
			add("3/4 发条守护", "watch 发条", 0, fmt.Sprintf("watch 发条 state=running（%s）", state))
		} else {
			add("3/4 发条守护", "watch 发条", 2, fmt.Sprintf("watch 发条未运行（%s）", state))
		}
		if launchctlLoaded("com.shrimp.xieke-xray") {
			add("3/4 发条守护", "旧守护", 2, "旧 com.shrimp.xieke-xray 复活了（端口冲突隐患）")
		} else {
			add("3/4 发条守护", "旧守护", 0, "旧 xray 守护未复活")
		}
	} else {
		add("3/4 发条守护", "watch 发条", 1, "非 macOS：launchd 发条检查跳过")
	}
	if b, err := os.ReadFile(pathOf("watchdog.lock")); err == nil {
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		if pid > 0 && processAlive(pid, "xieke") {
			add("3/4 发条守护", "watchdog 锁", 0, fmt.Sprintf("watchdog.lock 持有者 PID=%d 存活", pid))
		} else {
			add("3/4 发条守护", "watchdog 锁", 1, fmt.Sprintf("watchdog.lock 陈旧（PID=%d 已死，发条会接管）", pid))
		}
	} else {
		add("3/4 发条守护", "watchdog 锁", 1, "无 watchdog.lock（发条可能刚启动）")
	}

	// ── 4 PAC 与网络分流（macOS 专有；其余平台跳过）──────────
	if runtime.GOOS != "darwin" {
		add("4/4 PAC 与分流", "PAC 检查", 1, "非 macOS：PAC/系统代理检查跳过")
		return out
	}
	wifiPAC := networkServicePAC("Wi-Fi")
	switch {
	case wifiPAC == "":
		add("4/4 PAC 与分流", "Wi-Fi PAC 类型", 2, "Wi-Fi 未配置 PAC（URL 为空）")
	case isFiverrPAC(wifiPAC):
		add("4/4 PAC 与分流", "Wi-Fi PAC 类型", 2, "Wi-Fi PAC 是 Fiverr 专用（会打不开别的外网）："+wifiPAC)
	case !strings.Contains(wifiPAC, "proxy.pac"):
		add("4/4 PAC 与分流", "Wi-Fi PAC 类型", 2, "Wi-Fi PAC 不是 proxy.pac："+wifiPAC)
	default:
		add("4/4 PAC 与分流", "Wi-Fi PAC 类型", 0, "Wi-Fi 用通用 PAC："+wifiPAC)
	}

	wifiPort := parsePACPort(wifiPAC)
	checkPACPort := func(label, pacURL string) int {
		p := parsePACPort(pacURL)
		if p <= 0 {
			add("4/4 PAC 与分流", label, 1, "无法解析端口："+pacURL)
			return 0
		}
		code, err := pacEndpointStatus(pacURL)
		if err != nil || code != 200 {
			add("4/4 PAC 与分流", label, 2, fmt.Sprintf("端口漂移！PAC URL 指向 %d 但连不上（HTTP=%d，%v）", p, code, err))
		} else {
			add("4/4 PAC 与分流", label, 0, fmt.Sprintf("PAC 端口 %d 服务正常（HTTP=200）", p))
		}
		return p
	}
	checkPACPort("Wi-Fi PAC 端口", wifiPAC)

	sysPAC := systemPACURL()
	sysPort := 0
	if sysPAC != "" {
		sysPort = checkPACPort("系统生效 PAC 端口", sysPAC)
	}
	if wifiPort > 0 && sysPort > 0 && wifiPort != sysPort {
		add("4/4 PAC 与分流", "PAC 端口一致性", 1,
			fmt.Sprintf("Wi-Fi PAC=%d 与系统生效 PAC=%d 不一致（漂移前兆，两端口当前都在服务）", wifiPort, sysPort))
	}

	if wifiPAC != "" {
		if body, err := httpBody(wifiPAC); err != nil {
			add("4/4 PAC 与分流", "PAC 内容", 2, "取不到 PAC 内容："+err.Error())
		} else if strings.Contains(body, fmt.Sprintf("SOCKS5 127.0.0.1:%d", ports.Socks)) {
			add("4/4 PAC 与分流", "PAC 内容", 0, fmt.Sprintf("gfw 域名指向 SOCKS5 127.0.0.1:%d", ports.Socks))
		} else {
			add("4/4 PAC 与分流", "PAC 内容", 2, fmt.Sprintf("PAC 未指向 SOCKS5 127.0.0.1:%d", ports.Socks))
		}
	}

	// 多网卡 PAC 必须一致，否则换网络（USB/雷雳/Tailscale）就掉代理。
	expect := wifiPort
	if expect <= 0 {
		expect = sysPort
	}
	if expect > 0 {
		bad := 0
		for _, svc := range networkServices() {
			u := networkServicePAC(svc)
			if parsePACPort(u) != expect {
				bad++
			}
		}
		if bad == 0 {
			add("4/4 PAC 与分流", "多网卡一致", 0, fmt.Sprintf("所有网络服务 PAC 一致（%d）", expect))
		} else {
			add("4/4 PAC 与分流", "多网卡一致", 1, fmt.Sprintf("%d 个网络服务 PAC 不是 %d", bad, expect))
		}
	}
	return out
}

// ── 纯函数（可单测）────────────────────────────────────────

var pacPortRe = regexp.MustCompile(`:([0-9]{4,5})/`)

func parsePACPort(pacURL string) int {
	m := pacPortRe.FindStringSubmatch(pacURL)
	if len(m) < 2 {
		return 0
	}
	p, _ := strconv.Atoi(m[1])
	return p
}

func isFiverrPAC(pacURL string) bool {
	return strings.Contains(strings.ToLower(pacURL), "fiverr")
}

// pacEndpointStatus 探测 PAC URL 指向的本机端口是否真的在提供 proxy.pac。
// 这是"端口漂移"的核心判据：URL 写得再对，端口没人听就是漂移。
func pacEndpointStatus(pacURL string) (int, error) {
	p := parsePACPort(pacURL)
	if p <= 0 {
		return 0, fmt.Errorf("无法解析端口：%s", pacURL)
	}
	return httpStatusDirect(fmt.Sprintf("http://127.0.0.1:%d/proxy.pac", p))
}

// ── 外部命令 / HTTP ───────────────────────────────────────

func runCapture(name string, args ...string) string {
	out, err := exec.Command(name, args...).Output()
	if err != nil {
		return ""
	}
	return string(out)
}

func launchdState(label string) string {
	out := runCapture("launchctl", "print", fmt.Sprintf("gui/%d/%s", selfcheckUID(), label))
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "state =") {
			return strings.TrimSpace(strings.TrimPrefix(line, "state ="))
		}
	}
	return "未加载"
}

func launchctlLoaded(label string) bool {
	return strings.Contains(runCapture("launchctl", "print", fmt.Sprintf("gui/%d/%s", selfcheckUID(), label)), "state =")
}

func networkServicePAC(service string) string {
	out := runCapture("networksetup", "-getautoproxyurl", service)
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "URL:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "URL:"))
		}
	}
	return ""
}

// networkServices 列本机真实存在的网络服务，避免拿 V5 时代写死的名字误报。
func networkServices() []string {
	out := runCapture("networksetup", "-listallnetworkservices")
	var svcs []string
	for i, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if i == 0 || line == "" {
			continue // 首行是 "An asterisk (*) denotes that a network service is disabled."
		}
		line = strings.TrimPrefix(line, "*")
		if line != "" {
			svcs = append(svcs, line)
		}
	}
	return svcs
}

func systemPACURL() string {
	for _, line := range strings.Split(runCapture("scutil", "--proxy"), "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "ProxyAutoConfigURLString") {
			if i := strings.Index(line, ":"); i >= 0 {
				return strings.TrimSpace(line[i+1:])
			}
		}
	}
	return ""
}

func httpStatusDirect(target string) (int, error) {
	return httpStatus(target, nil)
}

func httpStatusViaSocks(socksPort int, target string) (int, error) {
	u, err := url.Parse(fmt.Sprintf("socks5://127.0.0.1:%d", socksPort))
	if err != nil {
		return 0, err
	}
	return httpStatus(target, u)
}

func httpStatus(target string, proxy *url.URL) (int, error) {
	tr := &http.Transport{}
	if proxy != nil {
		tr.Proxy = http.ProxyURL(proxy)
	}
	client := &http.Client{Transport: tr, Timeout: 10 * time.Second}
	resp, err := client.Get(target)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode, nil
}

func httpBody(target string) (string, error) {
	client := &http.Client{Transport: &http.Transport{}, Timeout: 5 * time.Second}
	resp, err := client.Get(target)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return string(b), err
}

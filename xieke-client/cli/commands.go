package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func cmdList() error {
	lines, err := loadLines()
	if err != nil {
		return err
	}
	act := ActiveLine(lines)
	for _, l := range lines {
		mark := "  "
		if act != nil && act.Name == l.Name {
			mark = "★ "
		}
		fmt.Printf("%s%-12s %s:%d  %s\n", mark, l.Name, l.Address, l.Port, l.Remark)
	}
	return nil
}

// waitReady 给新配置一点时间，再按"国外换 IP + 国内不污染"判定这条线是不是真通。
// 只看端口在听不够——端口在听但握手失败，是这台机器上最常见的假成功。
func waitReady(line *Line, timeout time.Duration) (string, bool) {
	deadline := time.Now().Add(timeout)
	var msg string
	var ok bool
	for {
		ports := CurrentPorts()
		if portOpen(ports.HTTP) || portOpen(ports.Socks) {
			msg, ok = splitVerdict(ports, line)
		} else {
			msg, ok = fmt.Sprintf("端口未监听（SOCKS %d / HTTP %d）", ports.Socks, ports.HTTP), false
		}
		if ok || time.Now().After(deadline) {
			return msg, ok
		}
		time.Sleep(1500 * time.Millisecond)
	}
}

func renderAndGate(l Line) ([]byte, error) {
	if err := l.Require(); err != nil {
		return nil, err
	}
	b, err := RenderConfig(l, CurrentPorts())
	if err != nil {
		return nil, err
	}
	// 候选文件名必须以 .json 结尾：xray 按扩展名判格式，config.json.candidate 这种
	// 名字它只会回 "Failed to get format of …"（exit 23），看不出来是配置的问题。
	cand := pathOf("candidate-config.json")
	if err := writeFileAtomic(cand, b, 0o600); err != nil {
		return nil, err
	}
	if err := XrayTest(cand); err != nil {
		_ = os.Remove(cand)
		return nil, fmt.Errorf("线路 %s 的配置没过闸门：%w", l.Name, err)
	}
	_ = os.Remove(cand)
	return b, nil
}

// SwitchTo 切线路：闸门 → 备份 → 落配置 → 重启自己那份 → 验出口 → 不通自动回退。
// 断流实测 4–7 秒，与路由器 passwall2 换线路同量级，但只影响本机。
func SwitchTo(name string, verifyTimeout time.Duration) error {
	lines, err := loadLines()
	if err != nil {
		return err
	}
	var target *Line
	if name == "" || name == "状态" {
		if a := ActiveLine(lines); a != nil {
			fmt.Printf("当前线路：%s（%s:%d）\n", a.Name, a.Address, a.Port)
			return nil
		}
		return fmt.Errorf("读不出当前线路（config.json 缺或不在线路库里）")
	}
	if name == "auto" {
		t, alreadyOK := pickLiveLine(lines)
		if alreadyOK {
			return nil
		}
		if t == nil {
			return fmt.Errorf("逐条探测后没有一条线能通")
		}
		// pickLiveLine 已经把配置写好、旧实例停掉、新实例起来并验过出口了 ——
		// 这里再走一遍 SwitchTo 的正文就是对同一个实例二次 stop/start（实测会把 lock 里的新 PID 当"停不掉的旧实例"）。
		fmt.Printf("auto 选中活线并切到：%s\n", t.Name)
		return nil
	} else if target, err = findLine(lines, name); err != nil {
		return err
	}

	b, err := renderAndGate(*target)
	if err != nil {
		return err
	}
	bak, err := backupConfig()
	if err != nil {
		return err
	}
	wasRunning := running() != nil
	if wasRunning {
		if err := Stop(false); err != nil {
			return fmt.Errorf("停旧实例失败，未改动配置：%w", err)
		}
	}
	if err := writeConfigAtomic(b); err != nil {
		return err
	}
	if err := Start(target.Name); err != nil {
		if bak != "" {
			_ = restore(bak)
		}
		return err
	}
	msg, ok := waitReady(target, verifyTimeout)
	if ok {
		fmt.Printf("已切到 %s：%s\n", target.Name, msg)
		return nil
	}
	fmt.Printf("切到 %s 后验出口失败：%s\n", target.Name, msg)
	if bak == "" {
		return fmt.Errorf("没有可回退的旧配置（首次使用），线路 %s 保持现状", target.Name)
	}
	if err := Stop(false); err != nil {
		fmt.Printf("回退前先停实例遇到问题：%v\n", err)
	}
	if err := restore(bak); err != nil {
		return fmt.Errorf("回退失败：%w —— 旧配置在 %s", err, bak)
	}
	old := ActiveLine(loadLinesOrEmpty())
	if err := Start(nameOf(old)); err != nil {
		return fmt.Errorf("回退后启动失败：%w（旧配置已还原到 %s）", err, pathOf("config.json"))
	}
	msg2, ok2 := waitReady(old, verifyTimeout)
	if ok2 {
		fmt.Printf("已回退到 %s：%s\n", nameOf(old), msg2)
		return fmt.Errorf("线路 %s 不通，已回退", target.Name)
	}
	return fmt.Errorf("线路 %s 不通，且回退后仍验不过：%s（备份在 %s）", target.Name, msg2, bak)
}

func loadLinesOrEmpty() []Line {
	l, err := loadLines()
	if err != nil {
		return nil
	}
	return l
}

func nameOf(l *Line) string {
	if l == nil {
		return ""
	}
	return l.Name
}

func restore(bak string) error {
	b, err := os.ReadFile(bak)
	if err != nil {
		return err
	}
	return writeConfigAtomic(b)
}

// pickLiveLine 逐条试，选第一条真能通的（故障切换用；只切过去不自动切回，防两条线来回抖）。
// 第二个返回值 = 当前线本来就通（那是"零动作"，不是"没有活线"，调用方不能混报）。
func pickLiveLine(lines []Line) (*Line, bool) {
	// 先判当前线：活着就零动作返回。不先判它的话，线路库里排在前面的那条一通，
	// auto 就会把好好在跑的当前线切走（实测 switch auto 在 guizixia3 正常时切去了 tokyo）。
	act := ActiveLine(lines)
	if act != nil {
		for i := range lines {
			if lines[i].Name != act.Name {
				continue
			}
			if msg, ok := waitReady(&lines[i], 12*time.Second); ok {
				fmt.Printf("当前线 %s 仍通：%s（零动作零断流）\n", lines[i].Name, msg)
				return nil, true
			}
			break
		}
	}
	for i := range lines {
		l := lines[i]
		if _, err := renderAndGate(l); err != nil {
			continue
		}
		b, _ := RenderConfig(l, CurrentPorts())
		if l.UUID == "" {
			continue
		}
		bak, _ := backupConfig()
		if writeConfigAtomic(b) != nil {
			continue
		}
		if running() != nil {
			_ = Stop(false)
		}
		if Start(l.Name) != nil {
			if bak != "" {
				_ = restore(bak)
			}
			continue
		}
		if _, ok := waitReady(&l, 15*time.Second); ok {
			return &l, false
		}
		if bak != "" {
			_ = restore(bak)
			_ = Stop(false)
			_ = Start(nameOf(ActiveLine(lines)))
		}
	}
	return nil, false
}

func cmdStatus() error {
	fmt.Printf("虾壳 CLI %s\n", Version)
	fmt.Printf("数据目录  %s\n", dataDir())
	fmt.Printf("xray      %s（%s）\n", xrayBin(), xrayVersion())
	l0, _ := readLock()
	switch l0.status() {
	case stateRunning:
		st, _ := os.Stat(l0.Config)
		fmt.Printf("实例      运行中 PID=%d 线路=%s SOCKS=127.0.0.1:%d HTTP=127.0.0.1:%d 起始=%s\n",
			l0.PID, orUnknown(l0.Line), l0.Socks, l0.HTTP, l0.StartedAt)
		if st != nil {
			fmt.Printf("            日志 %s\n", logPath("log"))
		}
	case stateUnknown:
		// 三态里的 unknown 单独说清楚：不是"没在跑"，是"说不清"，重启前先看 ps。
		fmt.Printf("实例      状态未知（运行锁被占用但记录缺失/镜像不符，或锁属其他用户）——先查 ps 再决定，别直接 start\n")
	default:
		fmt.Printf("实例      未运行\n")
	}
	lines, err := loadLines()
	if err == nil {
		if a := ActiveLine(lines); a != nil {
			fmt.Printf("当前线路  %s → %s:%d\n", a.Name, a.Address, a.Port)
		}
	}
	cp := loadControlPlane()
	if err := cp.Resolve(); err != nil {
		fmt.Printf("控制面    解析失败：%v\n", err)
	} else {
		res, err := cp.Get("ping")
		if err != nil {
			fmt.Printf("控制面    %s 但不通：%v\n", cp.Describe(), err)
		} else {
			fmt.Printf("控制面    %s /ping=%s\n", cp.Describe(), strings.TrimSpace(fmt.Sprint(res["ok"])))
		}
	}
	if k := readKeyCache(); k != nil {
		fmt.Printf("本机登记  有（key=%s…）\n", trunc(k.Key, 6))
	} else {
		fmt.Printf("本机登记  无（需要时跑 xieke enroll <key>）\n")
	}
	return nil
}

func cmdProbe() error {
	ports := CurrentPorts()
	if !portOpen(ports.HTTP) && !portOpen(ports.Socks) {
		return fmt.Errorf("虾壳没在跑（SOCKS %d / HTTP %d 都没监听），先 xieke start", ports.Socks, ports.HTTP)
	}
	msg, ok := waitReady(ActiveLine(mustLines()), 20*time.Second)
	fmt.Println(msg)
	if !ok {
		os.Exit(1)
	}
	return nil
}

func mustLines() []Line {
	l, _ := loadLines()
	return l
}

type check struct {
	sect  string
	name  string
	level int // 0 通过 1 提醒 2 失败
	msg   string
}

func cmdPreflight() error {
	var cs []check
	add := func(sect, name string, level int, msg string) {
		cs = append(cs, check{sect, name, level, msg})
	}

	xr := xrayBin()
	if _, err := os.Stat(xr); err == nil {
		add("配置完整性", "xray 二进制就位", 0, xr)
	} else {
		add("配置完整性", "xray 二进制", 2, "缺 "+xr)
	}
	for _, a := range []string{"geoip.dat", "geosite.dat"} {
		p := pathOf(a)
		if _, err := os.Stat(p); err == nil {
			add("配置完整性", a+" 就位", 0, "")
		} else {
			add("配置完整性", a, 2, "缺 "+p+" —— geo 规则整条静默失效，国内站会跟着翻出去")
		}
	}

	cfgB, err := readConfig()
	if err != nil {
		add("配置完整性", "config.json", 2, "缺 "+pathOf("config.json")+"，先跑 xieke use <线路>")
	} else {
		var doc struct {
			Routing struct {
				Rules []any `json:"rules"`
			} `json:"routing"`
			Dns struct {
				Servers []any `json:"servers"`
			} `json:"dns"`
			Log struct {
				Loglevel string `json:"loglevel"`
			} `json:"log"`
			Outbounds []struct {
				Settings struct {
					VNext []struct {
						Address string `json:"address"`
						Port    int    `json:"port"`
					} `json:"vnext"`
				} `json:"settings"`
				Stream struct {
					Reality struct {
						ServerName string `json:"serverName"`
					} `json:"realitySettings"`
				} `json:"streamSettings"`
			} `json:"outbounds"`
		}
		if json.Unmarshal(cfgB, &doc) != nil {
			add("配置完整性", "config.json 解析", 2, "不是合法 JSON")
		} else {
			if n := len(doc.Routing.Rules); n >= 5 {
				add("配置完整性", "分流规则", 0, fmt.Sprintf("%d 条", n))
			} else {
				add("配置完整性", "分流规则", 2, fmt.Sprintf("只有 %d 条（<5 等于没分流）", n))
			}
			if n := len(doc.Dns.Servers); n >= 2 {
				add("配置完整性", "DNS 分流", 0, fmt.Sprintf("%d 个服务器", n))
			} else {
				add("配置完整性", "DNS 分流", 1, fmt.Sprintf("只配了 %d 个", n))
			}
			sni := ""
			if len(doc.Outbounds) > 0 {
				sni = doc.Outbounds[0].Stream.Reality.ServerName
			}
			if sni == "www.cloudflare.com" {
				add("配置完整性", "Reality serverName", 0, sni)
			} else {
				add("配置完整性", "Reality serverName", 1, fmt.Sprintf("=%s，必须命中服务端 serverNames，否则握手必败", orUnknown(sni)))
			}
		}
	}

	cp := loadControlPlane()
	if err := cp.Resolve(); err != nil {
		add("控制面", "三层解析", 2, err.Error())
	} else {
		add("控制面", "链路", 0, cp.Describe())
		res, err := cp.Get("ping")
		if err != nil {
			add("控制面", "/ping", 2, err.Error())
		} else if res["ok"] == true {
			add("控制面", "/ping", 0, "通")
		} else {
			add("控制面", "/ping", 2, fmt.Sprint(res))
		}
	}

	r := running()
	if r == nil {
		add("数据面", "实例", 1, "未运行（xieke start）")
	} else {
		add("数据面", "实例", 0, fmt.Sprintf("PID=%d 线路=%s", r.PID, r.Line))
		if portOpen(r.Socks) {
			add("数据面", "SOCKS", 0, fmt.Sprintf("127.0.0.1:%d 在听", r.Socks))
		} else {
			add("数据面", "SOCKS", 2, fmt.Sprintf(":%d 没在听（端口被占或实例已死）", r.Socks))
		}
		if portOpen(r.HTTP) {
			add("数据面", "HTTP", 0, fmt.Sprintf("127.0.0.1:%d 在听", r.HTTP))
		} else {
			add("数据面", "HTTP", 1, fmt.Sprintf(":%d 没在听（只用 SOCKS 可忽略）", r.HTTP))
		}
		s, cerr := CheckSplit(CurrentPorts(), ActiveLine(mustLines()))
		msg, ok := "", false
		if cerr != nil {
			msg = cerr.Error()
		} else {
			msg, ok = s.Verdict()
		}
		if ok {
			add("分流正确性", "国内外分流", 0, msg)
		} else {
			add("分流正确性", "国内外分流", 2, msg)
		}
	}

	mark := []string{"✓", "!", "✗"}
	var pass, warn, fail int
	last := ""
	for _, c := range cs {
		if c.sect != last {
			fmt.Printf("\n【%s】\n", c.sect)
			last = c.sect
		}
		fmt.Printf("  %s %s%s\n", mark[c.level], c.name, tail(c.msg))
		switch c.level {
		case 0:
			pass++
		case 1:
			warn++
		default:
			fail++
		}
	}
	fmt.Printf("\n虾壳体检：%d 通过 / %d 提醒 / %d 失败\n", pass, warn, fail)
	if fail > 0 {
		os.Exit(1)
	}
	return nil
}

func tail(msg string) string {
	if msg == "" {
		return ""
	}
	return "：" + msg
}

// cmdRebind 做的是"域名固定 + IP 可变"这条链路的客户端侧验证：
// 解析到哪个 IP、Host/SNI 是否仍是域名、TLS 是否照常验证书、换到的新 IP 上节点是否真通。
// 写 A 记录那一步不在客户端（凭据与权限都在 Cloudflare 侧），本命令只把结论摆出来。
func cmdRebind(to string) error {
	cp := loadControlPlane()
	if err := cp.Resolve(); err != nil {
		return err
	}
	fmt.Printf("控制面当前指向：%s\n", cp.Describe())
	res, err := cp.Get("ping")
	if err != nil {
		return fmt.Errorf("/ping 不通：%w", err)
	}
	fmt.Printf("/ping 应答：%v\n", res)
	if to == "" {
		fmt.Printf("未指定新 IP；要试换绑效果跑：xieke rebind --to <新IP>\n")
		return nil
	}
	if parseIPv4(to) == "" {
		return fmt.Errorf("%s 不是合法 IPv4 地址", to)
	}
	fmt.Printf("探测节点在新 IP %s 上是否可达（不改 A 记录）...\n", to)
	lines := mustLines()
	for i := range lines {
		l := lines[i]
		if l.Address != cp.Host && l.Address != cp.FallbackIP {
			continue
		}
		probe := l
		probe.Address = to
		if _, err := renderAndGate(probe); err != nil {
			fmt.Printf("  线路 %s 配置没过闸门：%v\n", l.Name, err)
			continue
		}
		bak, _ := backupConfig()
		b, _ := RenderConfig(probe, CurrentPorts())
		if writeConfigAtomic(b) != nil {
			continue
		}
		if running() != nil {
			_ = Stop(false)
		}
		_ = Start(probe.Name)
		msg, ok := waitReady(&probe, 20*time.Second)
		if ok {
			fmt.Printf("  ✅ %s 在 IP %s 上通：%s\n", l.Name, to, msg)
		} else {
			fmt.Printf("  ❌ %s 在 IP %s 上不通：%s\n", l.Name, to, msg)
		}
		if bak != "" {
			_ = Stop(false)
			_ = restore(bak)
			_ = Start(nameOf(ActiveLine(mustLines())))
		}
	}
	return nil
}

func parseIPv4(s string) string {
	var n int
	for _, part := range strings.Split(s, ".") {
		if len(part) == 0 || len(part) > 3 {
			return ""
		}
		v := 0
		for i := 0; i < len(part); i++ {
			if part[i] < '0' || part[i] > '9' {
				return ""
			}
			v = v*10 + int(part[i]-'0')
		}
		if v > 255 {
			return ""
		}
		n++
	}
	if n != 4 {
		return ""
	}
	return s
}

func capLog(p string, maxBytes int64) (int64, bool) {
	st, err := os.Stat(p)
	if err != nil || st.Size() <= maxBytes {
		return 0, false
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return st.Size(), false
	}
	half := maxBytes / 2
	if half < 1 {
		half = 1
	}
	keepFrom := int64(len(b)) - half
	if keepFrom < 0 {
		keepFrom = 0
	}
	keep := b[keepFrom:]
	if i := strings.IndexByte(string(keep), '\n'); i >= 0 && i+1 < len(keep) {
		keep = keep[i+1:]
	}
	if err := writeFileAtomic(p, keep, 0o600); err != nil {
		return st.Size(), false
	}
	return st.Size(), true
}

func absShort(p string) string { return filepath.Base(p) }

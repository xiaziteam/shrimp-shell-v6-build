package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

type lock struct {
	PID       int    `json:"pid"`
	Exe       string `json:"exe"`
	Config    string `json:"config"`
	StartedAt string `json:"started_at"`
	Socks     int    `json:"socks"`
	HTTP      int    `json:"http"`
	Line      string `json:"line"`
}

func readLock() (*lock, error) {
	b, err := os.ReadFile(pathOf("xieke.lock.json"))
	if err != nil {
		return nil, err
	}
	var l lock
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	return &l, nil
}

func writeLock(l *lock) error {
	b, _ := json.MarshalIndent(l, "", "  ")
	return writeFileAtomic(pathOf("xieke.lock.json"), b, 0o600)
}

func removeLock() { _ = os.Remove(pathOf("xieke.lock.json")) }

// status 是三态判活：running / stopped / unknown。
// unknown 绝不折叠成 stopped —— "查不了"被当成"没在跑"就是双启；被当成"在跑"又会误杀。
// 判据顺序：运行锁（权威）→ pid 镜像（只用于排除 pid 复用）。
func (l *lock) status() instanceState {
	switch instanceLockProbe() {
	case stateStopped:
		return stateStopped
	case stateUnknown:
		return stateUnknown
	}
	if l == nil || l.PID <= 0 {
		// 锁在、记录没了：实例可能活着但我们说不清是谁。
		return stateUnknown
	}
	if match, known := imageMatch(l.PID, filepath.Base(l.Exe)); known && !match {
		// 锁被持有，但记录里的 pid 已经换了人家 → 不能认领，也不能杀。
		return stateUnknown
	}
	return stateRunning
}

// alive 只回答"确定活着吗"：unknown 一律为 false，供"要不要再起一个"之外的展示路径用。
func (l *lock) alive() bool { return l != nil && l.status() == stateRunning }

func running() *lock {
	l, err := readLock()
	if err != nil {
		return nil
	}
	if !l.alive() {
		return nil
	}
	return l
}

func xrayBin() string {
	if e := os.Getenv("XIEKE_XRAY"); e != "" {
		return e
	}
	return pathOf(xrayExeName())
}

func logPath(kind string) string { return pathOf("xray." + kind) }

// Start 拉起虾壳自己那一份实例，并把 pid 记进 lock。
// 端口被别的同名 xray 占用是这台机器上最难查的故障（改配置只命中其中一个），
// 所以起之前先确认没有我们自己的 lock；别人的实例由 preflight 报出来，不代杀。
func Start(lineName string) error { return startInstance(lineName, false) }

func startInstance(lineName string, force bool) error {
	l0, _ := readLock()
	switch l0.status() {
	case stateRunning:
		fmt.Printf("虾壳已在运行：PID=%d 线路=%s SOCKS=%d HTTP=%d（起始 %s）\n", l0.PID, l0.Line, l0.Socks, l0.HTTP, l0.StartedAt)
		return nil
	case stateUnknown:
		if !force {
			return fmt.Errorf("无法确认实例状态（运行锁被其他用户/非虾壳进程持有，或 pid 已被复用）：再起一个可能双启。确认后 xieke start --force")
		}
		fmt.Fprintf(os.Stderr, "[虾壳] 警告：按 --force 忽略无法确认的运行锁状态（%s），可能双启\n", runLockPath())
	}
	exe := xrayBin()
	if _, err := os.Stat(exe); err != nil {
		return fmt.Errorf("找不到 xray：%s", exe)
	}
	cfg := pathOf("config.json")
	if _, err := os.Stat(cfg); err != nil {
		return fmt.Errorf("找不到 %s，先跑 xieke use <线路> 生成配置", cfg)
	}
	_ = os.Remove(pathOf("xieke.lock.json"))

	logFile, err := os.OpenFile(logPath("log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	errFile, err := os.OpenFile(logPath("err"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		logFile.Close()
		return err
	}
	cmd := exec.Command(exe, "run", "-c", cfg)
	cmd.Stdout, cmd.Stderr = logFile, errFile
	cmd.Env = append(os.Environ(), "XRAY_LOCATION_ASSET="+dataDir())
	cmd.Dir = dataDir()
	detach(cmd)
	// 探测锁（status/selfcheck）只拿共享锁，仍可能与真启动者擦肩；
	// 启动侧先重试 3 次 ×100ms 再判"被占"，避免把瞬时探测当成有人跑。
	var il *instanceLock
	for attempt := 0; ; attempt++ {
		il, err = prepareInstanceLock(cmd)
		if err == nil {
			break
		}
		if errors.Is(err, errInstanceLocked) && attempt < 2 {
			time.Sleep(100 * time.Millisecond)
			continue
		}
		_ = logFile.Close()
		_ = errFile.Close()
		if errors.Is(err, errInstanceLocked) {
			return fmt.Errorf("运行锁 %s 已被占用：已有实例在跑（运行记录可能缺失），确认后先 xieke stop", runLockPath())
		}
		return err
	}
	if err := cmd.Start(); err != nil {
		il.abort()
		return fmt.Errorf("启动失败：%w", err)
	}
	_ = il.recordPID(cmd.Process.Pid)
	il.handedOff()
	ports := CurrentPorts()
	l := &lock{PID: cmd.Process.Pid, Exe: exe, Config: cfg, StartedAt: time.Now().Format(time.RFC3339),
		Socks: ports.Socks, HTTP: ports.HTTP, Line: lineName}
	if err := writeLock(l); err != nil {
		return err
	}
	if err := postSpawnInstanceLock(cmd.Process.Pid); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	_ = logFile.Close()
	_ = errFile.Close()
	fmt.Printf("已启动虾壳：PID=%d SOCKS=127.0.0.1:%d HTTP=127.0.0.1:%d\n", l.PID, l.Socks, l.HTTP)
	return nil
}

// stopTimeout 是"等锁释放"的上限：xray 若自己拉起子进程，fd 会被孙进程继承，
// xray 死后锁仍被持有 —— 无限等会让 stop 永远挂着，所以到点就报清楚，不盲杀。
const stopTimeout = 10 * time.Second

// Stop 只杀 lock 里那个我们自己起的 pid，且镜像名必须是 xray，防 pid 复用误杀他人进程。
// force 是显式覆盖开关：只有在三态为 unknown（查不到镜像/锁被别人持）时才需要它，
// 用了会先打警告，绝不静默杀。
func Stop(force bool) error {
	l, err := readLock()
	if err != nil {
		switch instanceLockProbe() {
		case stateStopped:
			fmt.Printf("没有运行记录（%s），本来就是停的\n", pathOf("xieke.lock.json"))
			return nil
		case stateUnknown:
			return fmt.Errorf("无法确认实例状态：运行锁 %s 读不到（可能属于其他用户或不支持锁的文件系统），拒绝盲目停；确认后 xieke stop --force", runLockPath())
		}
		pid := runLockPID()
		if pid <= 0 {
			return fmt.Errorf("运行记录丢失，运行锁仍被持有但锁里没有 pid（%s）；查 ps 确认后手工处理", runLockPath())
		}
		fmt.Printf("运行记录缺失，但运行锁仍被 PID=%d 持有，按锁内 pid 精确停\n", pid)
		target := &lock{PID: pid, Exe: xrayExeName()}
		if err := terminate(target, force); err != nil {
			return err
		}
		if waitReleased(stopTimeout) {
			fmt.Printf("已停止虾壳（PID=%d，按运行锁恢复）\n", pid)
			return nil
		}
		return fmt.Errorf("PID=%d 未在 %s 内退出：运行锁仍被持有，可能被非 xray 的进程（如 xray 拉起的孙进程）继承；请查 ps 后手工处理，不要盲杀", pid, stopTimeout)
	}
	switch l.status() {
	case stateStopped:
		fmt.Printf("PID=%d 已不在（运行锁已释放），清掉陈旧运行记录\n", l.PID)
		removeLock()
		return nil
	case stateUnknown:
		if !force {
			return fmt.Errorf("无法确认实例状态（锁被其他用户/非虾壳进程持有，或 pid=%d 已被复用）：拒绝停，避免误杀；确认后 xieke stop --force", l.PID)
		}
		fmt.Fprintf(os.Stderr, "[虾壳] 警告：按 --force 停一个无法确认身份的实例（PID=%d，镜像未确认）\n", l.PID)
	}
	if err := terminate(l, force); err != nil {
		return err
	}
	if waitReleased(stopTimeout) {
		removeLock()
		fmt.Printf("已停止虾壳（原 PID=%d）\n", l.PID)
		return nil
	}
	return fmt.Errorf("PID=%d 未在 %s 内退出：运行锁仍被持有，可能被非 xray 的进程（如 xray 拉起的孙进程）继承；确认镜像 %s 后手工处理", l.PID, stopTimeout, filepath.Base(l.Exe))
}

// waitReleased 轮询"锁是否已释放"，到点返回 false（由调用方报错，不在这里杀）。
func waitReleased(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if instanceLockProbe() != stateRunning {
			return true
		}
		time.Sleep(250 * time.Millisecond)
	}
	return false
}

func portOpen(port int) bool {
	c, err := dialLocal(port, 600*time.Millisecond)
	if err != nil {
		return false
	}
	_ = c.Close()
	return true
}

// XrayTest 是切换前的闸门：配置不合法就别拿它去换正在通的线。
// 必须带上 XRAY_LOCATION_ASSET 与工作目录——geoip/geosite 找不到的时候 xray test
// 只回一个 exit 1、半个字都没有，会被误判成"线路坏了"。
func XrayTest(cfgPath string) error {
	cmd := exec.Command(xrayBin(), "-test", "-config", cfgPath)
	cmd.Env = append(os.Environ(), "XRAY_LOCATION_ASSET="+dataDir())
	cmd.Dir = dataDir()
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("xray test 未通过：%v\n%s", err, strings.TrimSpace(string(out)))
	}
	if !strings.Contains(string(out), "Configuration OK") {
		return fmt.Errorf("xray test 输出里没有 Configuration OK：%s", strings.TrimSpace(string(out)))
	}
	return nil
}

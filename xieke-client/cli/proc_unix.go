//go:build !windows

package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func xrayExeName() string { return "xray" }

func detach(cmd *exec.Cmd) {
	// Setsid 让实例脱离启动它的终端会话：关掉终端窗口不该把代理一起带走。
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
}

func processAlive(pid int, image string) bool {
	if procZombie(pid) {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if err := p.Signal(syscall.Signal(0)); err != nil {
		return false
	}
	if match, known := imageMatch(pid, image); known && !match {
		return false
	}
	// 镜像名查不到（沙箱里 ps 被禁）时不臆断死亡：实例存活由运行锁兜底。
	return true
}

// procZombie 认僵尸。父进程没收尸时（容器里 PID 1 是个不懂 reap 的 shell 最常见），
// signal(pid,0) 对僵尸依然成功，"已经被打死"会被读成"还在跑"，于是 stop 卡死、回退通道全废。
func procZombie(pid int) bool {
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil {
		// comm 字段可以带空格和括号，状态一定在最后一个 ')' 之后第一个字段
		if i := bytes.LastIndexByte(b, ')'); i > 0 {
			f := strings.Fields(string(b[i+1:]))
			return len(f) > 0 && f[0] == "Z"
		}
	}
	out, err := exec.Command("ps", "-o", "state=", "-p", fmt.Sprint(pid)).Output()
	if err != nil {
		return false
	}
	st := strings.TrimSpace(string(out))
	return strings.HasPrefix(st, "Z")
}

// imageMatch 挡的是 pid 复用：lock 里的号被别的进程领走时，我们不能把人家杀了。
// 返回 (是否匹配, 是否查得到)。known=false 表示 ps 不可用，调用方应按"未知"处理，
// 不能像旧版那样直接当成"不是它"，否则非 GUI 沙箱里 status 会把活实例误报成死。
func imageMatch(pid int, image string) (bool, bool) {
	if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid)); err == nil {
		return strings.TrimSpace(string(b)) == image, true
	}
	out, err := exec.Command("ps", "-p", fmt.Sprint(pid), "-o", "comm=").Output()
	if err != nil {
		return false, false
	}
	s := strings.TrimSpace(string(out))
	if s == "" {
		return false, false
	}
	return filepath.Base(s) == image, true
}

// terminate 杀进程前必须能证明"这个 pid 就是我们那份 xray"：
// known=false（ps 被禁）时只报告不杀 —— 误杀的代价远高于误拒。
func terminate(l *lock, force bool) error {
	image := filepath.Base(l.Exe)
	match, known := imageMatch(l.PID, image)
	if !force {
		if known && !match {
			removeLock()
			return fmt.Errorf("PID=%d 的镜像不是 %s（pid 已被复用），运行记录已清除，未动那个进程", l.PID, image)
		}
		if !known {
			return fmt.Errorf("查不到 PID=%d 的镜像（ps 不可用或被沙箱禁用），无法排除 pid 复用，拒绝杀；确认后 xieke stop --force", l.PID)
		}
	}
	p, err := os.FindProcess(l.PID)
	if err != nil {
		return err
	}
	return p.Signal(syscall.SIGTERM)
}

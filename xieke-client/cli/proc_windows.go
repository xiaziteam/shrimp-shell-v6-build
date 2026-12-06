//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

const detachedProcess = 0x00000008

func xrayExeName() string { return "xray.exe" }

func detach(cmd *exec.Cmd) {
	// DETACHED_PROCESS：不继承控制台，关掉 .bat 窗口不会带走实例；
	// CREATE_NEW_PROCESS_GROUP：不被父进程的 Ctrl+C 组一起打死。
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: detachedProcess | syscall.CREATE_NEW_PROCESS_GROUP}
}

func processAlive(pid int, image string) bool {
	match, known := imageMatch(pid, image)
	return known && match
}

// imageMatch 返回 (是否匹配, 是否查得到)。tasklist 被策略禁用时 known=false，
// 交给运行锁兜底，不再把活实例误报成死。
func imageMatch(pid int, image string) (bool, bool) {
	out, err := exec.Command("tasklist", "/NH", "/FO", "CSV", "/FI", fmt.Sprintf("PID eq %d", pid)).Output()
	if err != nil {
		return false, false
	}
	return strings.Contains(strings.ToLower(string(out)), strings.ToLower(image)), true
}

// terminate 同 Unix：证明不了镜像就不杀（known=false 只报告），force 才覆盖。
func terminate(l *lock, force bool) error {
	image := filepath.Base(l.Exe)
	match, known := imageMatch(l.PID, image)
	if !force {
		if known && !match {
			removeLock()
			return fmt.Errorf("PID=%d 不是 %s（pid 已被复用），运行记录已清除，未动那个进程", l.PID, image)
		}
		if !known {
			return fmt.Errorf("查不到 PID=%d 的镜像（tasklist 被策略禁用），无法排除 pid 复用，拒绝杀；确认后 xieke stop --force", l.PID)
		}
	}
	if out, err := exec.Command("taskkill", "/PID", fmt.Sprint(l.PID), "/T").CombinedOutput(); err != nil {
		return fmt.Errorf("taskkill 失败：%v %s", err, strings.TrimSpace(string(out)))
	}
	time.Sleep(500 * time.Millisecond)
	return nil
}

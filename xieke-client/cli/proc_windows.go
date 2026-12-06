//go:build windows

package main

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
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

// procZombie 认僵尸（Windows 版）。
//
// Unix 侧靠 /proc/<pid>/stat 的状态字段；Windows 没有 /proc，
// 这里的判据是：tasklist 查得到这个 pid（进程条目还在），
// 但 OpenProcess 拿不到句柄 / GetExitCodeProcess 取不到有效退出码 ——
// 说明它已经结束、只剩内核里的进程条目没被回收。
//
// 真实用途：cli_test.go 是跨端共用的测试文件，Unix 侧 procZombie 定义在
// proc_unix.go，导致 Windows 侧 go test 直接编译不过（undefined: procZombie），
// 于是 Windows 端长期没有任何自动化测试覆盖。补上这个函数即可让整套测试在 Windows 侧可编译可运行。
func procZombie(pid int) bool {
	if _, known := imageMatch(pid, ""); !known {
		// tasklist 都查不到这个 pid：进程已彻底消失，不是僵尸
		return false
	}
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		// 条目还在但打不开进程：已退出未回收，视为僵尸
		return true
	}
	defer procCloseHandle.Call(h)
	var code uint32
	ok, _, _ := procGetExitCodeProcess.Call(h, uintptr(unsafe.Pointer(&code)))
	if ok == 0 {
		return true
	}
	// STILL_ACTIVE(259) = 还在跑；其它退出码 = 已退出
	return code != stillActive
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

// taskkillArgs 构造 taskkill 参数。
// 先温和（不带 /F，发 WM_CLOSE），失败再强杀（带 /F，TerminateProcess）。
//
// 为什么必须能升级到 /F：xray 是 Go 编译的**控制台**后台进程，没有窗口，
// 不处理 WM_CLOSE，所以温和终止必然失败（taskkill 报 exit 255 +
// "This process can only be terminated forcefully (with /F option)"）。
// 结果就是 V6 在 Windows 上 stop 永远杀不掉实例，僵尸进程继续占着 1190/1191。
//
// 注意：/F 只改变"怎么杀"，不改变"杀谁"——PID 始终来自运行锁记录，
// 且（未加 --force 时）已通过 imageMatch 校验镜像名，防 pid 复用误杀。
// 这与 Unix 侧 SIGTERM→SIGKILL 的升级语义一致。
func taskkillArgs(pid int, force bool) []string {
	args := []string{"/PID", strconv.Itoa(pid), "/T"}
	if force {
		args = append(args, "/F")
	}
	return args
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
	// 温和终止优先；控制台进程不吃 WM_CLOSE 时升级到 /F。
	if out, err := exec.Command("taskkill", taskkillArgs(l.PID, false)...).CombinedOutput(); err == nil {
		time.Sleep(500 * time.Millisecond)
		return nil
	} else {
		soft := strings.TrimSpace(string(out))
		if out, err2 := exec.Command("taskkill", taskkillArgs(l.PID, true)...).CombinedOutput(); err2 == nil {
			time.Sleep(500 * time.Millisecond)
			return nil
		} else {
			return fmt.Errorf("taskkill 失败（温和+强杀都不行）：温和=%v %s；强杀=%v %s", err, soft, err2, strings.TrimSpace(string(out)))
		}
	}
}

//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

const (
	lockfileFailImmediately = 0x00000001
	lockfileExclusiveLock   = 0x00000002
	errorLockViolation      = 33
	errorAccessDenied       = 5
	synchronize             = 0x00100000
	infinite                = 0xFFFFFFFF

	processSetQuota  = 0x0100
	processTerminate = 0x0001
	// PROCESS_QUERY_LIMITED_INFORMATION：查询退出码所需的最小权限
	processQueryLimitedInformation = 0x1000
	// STILL_ACTIVE：GetExitCodeProcess 在进程仍存活时返回这个退出码
	stillActive       = 259
	jobObjectExtended = 9
	// JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE：keeper 一死，xray 跟着死，
	// 杜绝"锁已释放但 xray 还活着"的半死状态。
	limitKillOnJobClose = 0x2000
)

type overlapped struct {
	Internal     uintptr
	InternalHigh uintptr
	Offset       uint32
	OffsetHigh   uint32
	HEvent       syscall.Handle
}

type ioCounters struct {
	ReadOperationCount  uint64
	WriteOperationCount uint64
	OtherOperationCount uint64
	ReadTransferCount   uint64
	WriteTransferCount  uint64
	OtherTransferCount  uint64
}

type jobBasicLimit struct {
	PerProcessUserTimeLimit int64
	PerJobUserTimeLimit     int64
	LimitFlags              uint32
	MinimumWorkingSetSize   uintptr
	MaximumWorkingSetSize   uintptr
	ActiveProcessLimit      uint32
	Affinity                uintptr
	PriorityClass           uint32
	SchedulingClass         uint32
}

type jobExtendedLimit struct {
	BasicLimitInformation jobBasicLimit
	IoInfo                ioCounters
	ProcessMemoryLimit    uintptr
	JobMemoryLimit        uintptr
	PeakProcessMemoryUsed uintptr
	PeakJobMemoryUsed     uintptr
}

var (
	kernel32                = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx          = kernel32.NewProc("LockFileEx")
	procOpenProcess         = kernel32.NewProc("OpenProcess")
	procWaitForSingleObject = kernel32.NewProc("WaitForSingleObject")
	procCloseHandle         = kernel32.NewProc("CloseHandle")
	procGetExitCodeProcess  = kernel32.NewProc("GetExitCodeProcess")
	procCreateJobObjectW    = kernel32.NewProc("CreateJobObjectW")
	procSetInformationJob   = kernel32.NewProc("SetInformationJobObject")
	procAssignProcessToJob  = kernel32.NewProc("AssignProcessToJobObject")
)

func lockFileEx(h syscall.Handle, flags uint32, ol *overlapped) error {
	r, _, e := procLockFileEx.Call(uintptr(h), uintptr(flags), 0, 1, 0, uintptr(unsafe.Pointer(ol)))
	if r == 0 {
		return e
	}
	return nil
}

// lockFSProblem：Windows 侧不做 fs 类型拒绝（SMB 上 LockFileEx 可用），
// 真正的能力自检交给 lockFileEx 自身返回值。
func lockFSProblem(dir string) string { return "" }

// Windows 的文件锁归加锁进程所有：CLI 退出锁就没了，没法像 Unix 那样随 xray 继承。
// 所以 Start 之后拉一个 __runlock keeper 常驻持有 LockFileEx，并等 xray 进程句柄结束；
// 存活判据仍是"能不能拿到锁"，与 Unix 语义一致。
type instanceLock struct{}

func prepareInstanceLock(cmd *exec.Cmd) (*instanceLock, error) {
	switch instanceLockProbe() {
	case stateRunning:
		return nil, errInstanceLocked
	case stateUnknown:
		return nil, fmt.Errorf("无法确认实例状态（运行锁被其他用户或非虾壳进程持有）；确认后用 --force 覆盖")
	}
	return &instanceLock{}, nil
}

func (l *instanceLock) handedOff()          {}
func (l *instanceLock) abort()              {}
func (l *instanceLock) recordPID(int) error { return nil }

func postSpawnInstanceLock(pid int) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.Command(exe, "__runlock", strconv.Itoa(pid))
	detach(cmd)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("拉起运行锁 keeper 失败：%w", err)
	}
	_ = cmd.Process.Release()
	// keeper 要一点时间才能拿到锁；给 2s 窗口，避免刚 start 完 status 误报。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if instanceLockHeld() {
			return nil
		}
		time.Sleep(20 * time.Millisecond)
	}
	return errors.New("运行锁 keeper 未就绪（2s 内没拿到锁）")
}

// instanceLockProbe 只读探测：句柄只读、锁不排他等待、绝不带 CREATE。
// 读不到（ACCESS_DENIED）= 别人的锁 → unknown，不当成"没在跑"。
func instanceLockProbe() instanceState {
	f, err := os.OpenFile(runLockPath(), os.O_RDONLY, 0)
	if err != nil {
		if os.IsNotExist(err) {
			return stateStopped
		}
		return stateUnknown
	}
	defer f.Close()
	err = lockFileEx(syscall.Handle(f.Fd()), lockfileFailImmediately|lockfileExclusiveLock, new(overlapped))
	if err == nil {
		// 能拿到 = 没人持有；关柄即释放。
		return stateStopped
	}
	if errors.Is(err, syscall.Errno(errorLockViolation)) {
		return stateRunning
	}
	return stateUnknown
}

func instanceLockHeld() bool { return instanceLockProbe() == stateRunning }

func runLockKeeper(args []string) error {
	if len(args) < 1 {
		return errors.New("用法：xieke __runlock <xray-pid>")
	}
	pid, err := strconv.Atoi(args[0])
	if err != nil || pid <= 0 {
		return fmt.Errorf("非法 pid：%v", args)
	}
	f, err := os.OpenFile(runLockPath(), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := lockFileEx(syscall.Handle(f.Fd()), lockfileFailImmediately|lockfileExclusiveLock, new(overlapped)); err != nil {
		// 已有 keeper 在守，正常退出。
		return nil
	}
	// 锁里留 pid：运行记录丢失时 Stop 还能精确停。
	_, _ = f.Seek(0, 0)
	_ = f.Truncate(0)
	_, _ = f.WriteString(strconv.Itoa(pid))

	h, _, _ := procOpenProcess.Call(uintptr(synchronize|processSetQuota|processTerminate), 0, uintptr(pid))
	if h == 0 {
		return nil // xray 已经退出，keeper 退出即放锁
	}
	defer procCloseHandle.Call(h)

	// 把 xray 放进本 keeper 专属的 Job Object（KILL_ON_JOB_CLOSE）：
	// keeper 被单独结束时 xray 一起结束，不会再出现"锁没了但 xray 还活着"。
	if job, _, _ := procCreateJobObjectW.Call(0, 0); job != 0 {
		info := jobExtendedLimit{BasicLimitInformation: jobBasicLimit{LimitFlags: limitKillOnJobClose}}
		procSetInformationJob.Call(job, uintptr(jobObjectExtended), uintptr(unsafe.Pointer(&info)), unsafe.Sizeof(info))
		procAssignProcessToJob.Call(job, h)
		defer procCloseHandle.Call(job)
	}

	procWaitForSingleObject.Call(h, uintptr(infinite))
	return nil
}

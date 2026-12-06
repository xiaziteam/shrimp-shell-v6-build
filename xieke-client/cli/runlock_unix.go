//go:build !windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
)

// 运行锁是"实例是否活着"的唯一权威判据：
// xray 启动时继承这把 flock，进程一死（含僵尸）内核就自动放锁，
// 所以 status 只要问"能不能拿到锁"，不再依赖 ps —— 沙箱里 ps 被禁也不会误报。
//
// 注意：flock 属于"打开文件描述"，父子进程 dup 出来的是同一份。
// 父进程交棒后只能 close，绝不能 LOCK_UN，否则会把子进程那份一起放掉。
type instanceLock struct{ f *os.File }

// openRunLockForWrite 建/开锁文件时防两类坑：
// 符号链接（O_NOFOLLOW）与"别人家的锁文件"（属主不是当前用户）。
func openRunLockForWrite() (*os.File, error) {
	f, err := os.OpenFile(runLockPath(), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, err
	}
	if st, err := f.Stat(); err == nil {
		if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
			_ = f.Close()
			return nil, fmt.Errorf("运行锁 %s 属主是 uid=%d（当前用户 %d），拒绝复用；确认后手工删除，或用 XIEKE_LOCK_DIR 指到自己的目录", runLockPath(), sys.Uid, os.Getuid())
		}
	}
	return f, nil
}

// lockIsTrustworthy 做一次"两 fd 自检"：同一文件开第二个 fd 再抢排他锁，
// 必须被挡住（EWOULDBLOCK）。能拿到说明这块盘上的 flock 是假成功，
// 判活会永远读成"没人跑"，结果就是双启。
func lockIsTrustworthy() error {
	f2, err := openRunLockForWrite()
	if err != nil {
		return err
	}
	defer f2.Close()
	if err := syscall.Flock(int(f2.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		_ = syscall.Flock(int(f2.Fd()), syscall.LOCK_UN)
		return errLockUntrustworthy
	}
	return nil
}

func prepareInstanceLock(cmd *exec.Cmd) (*instanceLock, error) {
	if reason := lockFSProblem(filepath.Dir(runLockPath())); reason != "" {
		return nil, fmt.Errorf("运行锁所在目录在 %s 上，flock 会假成功或 ENOLCK，拒绝在其上判活；把 XIEKE_LOCK_DIR 指到本地盘再试", reason)
	}
	f, err := openRunLockForWrite()
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, errInstanceLocked
		}
		return nil, err
	}
	if err := lockIsTrustworthy(); err != nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		_ = f.Close()
		return nil, err
	}
	// ExtraFiles 从 fd 3 起交给子进程；Go 会清掉 CLOEXEC，xray 不清它就一直持有。
	cmd.ExtraFiles = append(cmd.ExtraFiles, f)
	return &instanceLock{f: f}, nil
}

// recordPID 把子进程 pid 写进锁文件（运行记录丢失时 Stop 靠它）。
func (l *instanceLock) recordPID(pid int) error {
	if _, err := l.f.Seek(0, 0); err != nil {
		return err
	}
	if err := l.f.Truncate(0); err != nil {
		return err
	}
	_, err := l.f.WriteString(strconv.Itoa(pid))
	return err
}

// handedOff 在 cmd.Start 成功后调用：只关父进程句柄，锁由子进程继承的那份继续持有。
func (l *instanceLock) handedOff() { _ = l.f.Close() }

// abort 在 cmd.Start 失败后调用：显式解锁并关闭。
func (l *instanceLock) abort() {
	_ = syscall.Flock(int(l.f.Fd()), syscall.LOCK_UN)
	_ = l.f.Close()
}

// postSpawnInstanceLock：Unix 子进程已经继承锁，无需额外动作。
func postSpawnInstanceLock(pid int) error { return nil }

// instanceLockProbe 只读探测：O_RDONLY 不带 O_CREATE、共享锁不带排他。
// 三条纪律都来自实际踩坑：
//   - 不带 O_CREATE：status/selfcheck 不能凭空造出锁文件；
//   - 不用排他锁：探测本身会撞真启动者，让它误以为有人占；
//   - 读不到（EACCES/EPERM）= 别的用户的锁文件 → unknown，绝不折叠成 stopped。
func instanceLockProbe() instanceState {
	f, err := os.OpenFile(runLockPath(), os.O_RDONLY, 0)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return stateStopped
		}
		return stateUnknown
	}
	defer f.Close()
	err = syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if err == nil {
		// 能拿到共享锁 = 没人持排他锁 = 实例已退出；立刻放掉，别把探测变成持锁。
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return stateStopped
	}
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return stateRunning
	}
	// ENOLCK/ENOTSUP/EOPNOTSUPP：这块盘不报锁状态，结论只能是"不知道"。
	return stateUnknown
}

// instanceLockHeld 保留布尔视图给内部热路径用；对外展示一律走三态。
func instanceLockHeld() bool { return instanceLockProbe() == stateRunning }

// runLockKeeper 只在 Windows 需要（文件锁属于加锁进程，CLI 退出锁就没了）。
func runLockKeeper(args []string) error {
	return errors.New("__runlock 仅 Windows 需要")
}

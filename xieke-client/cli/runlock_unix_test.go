//go:build !windows

package main

import (
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// TestInstanceLockLifecycle：运行锁必须随子进程存活/退出自动生效。
// 判据：子进程继承锁 → 活；进程退出（不 Wait，造僵尸）→ 锁立即释放。
func TestInstanceLockLifecycle(t *testing.T) {
	t.Setenv("XIEKE_DIR", t.TempDir())
	if instanceLockHeld() {
		t.Fatal("空目录里不该有实例锁")
	}

	cmd := exec.Command("sleep", "30")
	il, err := prepareInstanceLock(cmd)
	if err != nil {
		t.Fatalf("拿运行锁失败：%v", err)
	}
	if err := cmd.Start(); err != nil {
		il.abort()
		t.Fatalf("起子进程失败：%v", err)
	}
	il.handedOff()

	if !instanceLockHeld() {
		t.Fatal("子进程继承了锁，status 应判为存活")
	}
	if _, err := prepareInstanceLock(exec.Command("true")); err != errInstanceLocked {
		t.Fatalf("第二个实例必须被锁挡住，实际 err=%v", err)
	}

	// 只 Kill 不 Wait：子进程退出后成为僵尸，fd 已由内核关闭，锁必须立刻可拿。
	_ = cmd.Process.Kill()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) && instanceLockHeld() {
		time.Sleep(20 * time.Millisecond)
	}
	if instanceLockHeld() {
		t.Fatal("进程退出（含僵尸）后运行锁必须自动释放，否则 status/stop 全废")
	}
	_ = cmd.Wait()
}

// TestAliveUsesInstanceLock：alive 以锁为准，不依赖 ps。
func TestAliveUsesInstanceLock(t *testing.T) {
	t.Setenv("XIEKE_DIR", t.TempDir())

	if (&lock{PID: 999999, Exe: "xray"}).alive() {
		t.Fatal("没有运行锁时不能判活")
	}

	cmd := exec.Command("sleep", "30")
	il, err := prepareInstanceLock(cmd)
	if err != nil {
		t.Fatalf("拿运行锁失败：%v", err)
	}
	if err := cmd.Start(); err != nil {
		il.abort()
		t.Fatalf("起子进程失败：%v", err)
	}
	il.handedOff()
	if !(&lock{PID: cmd.Process.Pid, Exe: "sleep"}).alive() {
		t.Error("持锁且镜像匹配时必须判活（ps 不可用也应如此）")
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

// TestProbeIsReadOnly：探测不能凭空造出锁文件——status/selfcheck 是只读操作，
// 在空目录里跑一次就得留下 xieke.run.lock，那是副作用。
func TestProbeIsReadOnly(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XIEKE_DIR", dir)
	if got := instanceLockProbe(); got != stateStopped {
		t.Fatalf("空目录应判 stopped，实际 %v", got)
	}
	if _, err := os.Stat(runLockPath()); !os.IsNotExist(err) {
		t.Fatalf("探测不得创建锁文件，实际 err=%v", err)
	}
}

// TestProbeSharesLock：别人持排他锁时探测必须判 running，且探测自己退出后
// 不能把对方的锁带走（用共享锁 + 立即释放）。
func TestProbeSharesLock(t *testing.T) {
	t.Setenv("XIEKE_DIR", t.TempDir())
	cmd := exec.Command("sleep", "30")
	il, err := prepareInstanceLock(cmd)
	if err != nil {
		t.Fatalf("拿运行锁失败：%v", err)
	}
	if err := cmd.Start(); err != nil {
		il.abort()
		t.Fatalf("起子进程失败：%v", err)
	}
	il.handedOff()
	if got := instanceLockProbe(); got != stateRunning {
		t.Errorf("持锁期间应判 running，实际 %v", got)
	}
	if got := instanceLockProbe(); got != stateRunning {
		t.Errorf("第二次探测不得把对方的锁放掉，实际 %v", got)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
	for i := 0; i < 200 && instanceLockProbe() == stateRunning; i++ {
		time.Sleep(10 * time.Millisecond)
	}
	if got := instanceLockProbe(); got != stateStopped {
		t.Errorf("进程退出后应判 stopped，实际 %v", got)
	}
}

// TestStatusThreeState：pid 已被复用（镜像不符）时锁虽在，结论必须是 unknown，
// 不能折叠成 running（会误杀）也不能折叠成 stopped（会双启）。
func TestStatusThreeState(t *testing.T) {
	t.Setenv("XIEKE_DIR", t.TempDir())
	cmd := exec.Command("sleep", "30")
	il, err := prepareInstanceLock(cmd)
	if err != nil {
		t.Fatalf("拿运行锁失败：%v", err)
	}
	if err := cmd.Start(); err != nil {
		il.abort()
		t.Fatalf("起子进程失败：%v", err)
	}
	il.handedOff()

	if st := (&lock{PID: cmd.Process.Pid, Exe: "sleep"}).status(); st != stateRunning {
		t.Errorf("持锁且镜像匹配应 running，实际 %v", st)
	}
	if st := (&lock{PID: cmd.Process.Pid, Exe: "definitely-not-sleep"}).status(); st != stateUnknown {
		t.Errorf("镜像不符（pid 复用）应 unknown，实际 %v", st)
	}
	if st := (*lock)(nil).status(); st != stateUnknown {
		t.Errorf("锁在但记录缺失应 unknown，实际 %v", st)
	}
	_ = cmd.Process.Kill()
	_ = cmd.Wait()
}

// TestTerminateRefusesMismatch：镜像不符时不仅不杀，还要清掉陈旧记录并报错。
func TestTerminateRefusesMismatch(t *testing.T) {
	t.Setenv("XIEKE_DIR", t.TempDir())
	l := &lock{PID: os.Getpid(), Exe: "definitely-not-me"}
	if err := terminate(l, false); err == nil {
		t.Fatal("镜像不符时必须拒绝杀，实际没报错")
	}
	// 拒绝杀之后本进程当然还活着——活着本身就说明它没被 SIGTERM 掉。
	if err := syscall.Kill(os.Getpid(), 0); err != nil {
		t.Fatalf("自己不该收到信号：%v", err)
	}
}

// TestLockFSCheckOnLocalDisk：本机临时目录必须是可用锁盘（不做网络盘误伤）。
func TestLockFSCheckOnLocalDisk(t *testing.T) {
	if reason := lockFSProblem(t.TempDir()); reason != "" {
		t.Errorf("本地临时目录不应被判为网络盘，实际 %q", reason)
	}
}

// TestTrustworthyOnLocalDisk：tmp 上两 fd 自检必须通过（假成功才该报错）。
func TestTrustworthyOnLocalDisk(t *testing.T) {
	t.Setenv("XIEKE_DIR", t.TempDir())
	cmd := exec.Command("sleep", "5")
	il, err := prepareInstanceLock(cmd)
	if err != nil {
		t.Fatalf("本机 tmp 上应能拿到运行锁：%v", err)
	}
	if err := lockIsTrustworthy(); err != nil {
		t.Errorf("本机 tmp 上 flock 应可信：%v", err)
	}
	il.abort()
}

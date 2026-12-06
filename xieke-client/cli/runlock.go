package main

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// errInstanceLocked：实例运行锁已被占用，说明已有一个虾壳实例活着。
var errInstanceLocked = errors.New("实例运行锁已被占用")

// errLockUntrustworthy：文件系统"假成功"——同一文件两个 fd 都能拿到排他锁。
// 这种盘上判活必然失真（双启/误杀），只能拒启。
var errLockUntrustworthy = errors.New("该目录的 flock 不可信（同一文件两个 fd 都能拿到锁）")

// instanceState 是三态判活：unknown 绝不折叠成 stopped——
// 把"查不了"当成"没在跑"，就是双启和误杀的起点。
type instanceState int

const (
	stateStopped instanceState = iota
	stateRunning
	stateUnknown
)

func (s instanceState) String() string {
	switch s {
	case stateRunning:
		return "running"
	case stateStopped:
		return "stopped"
	default:
		return "unknown"
	}
}

// runLockPath 与 xieke.lock.json（pidfile）分开：
// pidfile 记元数据，运行锁才是"活着"的权威判据。
// XIEKE_LOCK_DIR 可把锁挪到本地盘：数据目录落在网络盘/共享挂载上时 flock 不可信。
func runLockPath() string {
	if d := os.Getenv("XIEKE_LOCK_DIR"); d != "" {
		return filepath.Join(d, "xieke.run.lock")
	}
	return pathOf("xieke.run.lock")
}

// runLockPID 读运行锁里写的 pid：xieke.lock.json 丢失时 Stop 仍能精确停，
// 不至于"锁被占着却不知道是谁"。
func runLockPID() int {
	b, err := os.ReadFile(runLockPath())
	if err != nil {
		return 0
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0
	}
	return pid
}

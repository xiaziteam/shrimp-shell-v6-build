package main

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

// lockWatchdog 保证同时只有一个发条：两个发条并行 = 两条线来回抖，正是双实例事故的形状。
// 用 O_EXCL 建锁文件写自己 pid；pid 已死或锁超过 10 分钟没续，认陈旧并接管。
func lockWatchdog() (bool, error) {
	p := pathOf("watchdog.lock")
	for attempt := 0; attempt < 2; attempt++ {
		f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if err == nil {
			_, _ = f.WriteString(strconv.Itoa(os.Getpid()))
			_ = f.Close()
			return true, nil
		}
		if !os.IsExist(err) {
			return false, err
		}
		b, _ := os.ReadFile(p)
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		if pid > 0 && pid != os.Getpid() && processAlive(pid, "xieke") {
			if st, err := os.Stat(p); err == nil && time.Since(st.ModTime()) < 10*time.Minute {
				return false, nil
			}
		}
		_ = os.Remove(p)
	}
	return false, fmt.Errorf("发条锁 %s 建不起来", p)
}

func releaseWatchdog() { _ = os.Remove(pathOf("watchdog.lock")) }

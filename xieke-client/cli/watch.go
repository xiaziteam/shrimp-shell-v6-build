package main

import (
	"fmt"
	"os"
	"time"
)

// Watch 是发条：把 mac 上 launchd StartInterval=180 那份巡检内聚进内核，
// 四端共用同一段判死/重启/切线逻辑，不再各端各写一份。
func Watch(interval time.Duration, failover bool, maxLogMB int64) error {
	fmt.Printf("发条启动：每 %v 巡检一次，日志封顶 %dMB，故障切换=%v\n", interval, maxLogMB, failover)
	single, err := lockWatchdog()
	if err != nil {
		return err
	}
	if !single {
		fmt.Printf("已有一个发条在跑（%s），本进程让位退出\n", pathOf("watchdog.lock"))
		return nil
	}
	defer releaseWatchdog()

	for {
		tick(failover, maxLogMB)
		time.Sleep(interval)
	}
}

func tick(failover bool, maxLogMB int64) {
	ports := CurrentPorts()
	if !portOpen(ports.Socks) && !portOpen(ports.HTTP) {
		fmt.Printf("%s 实例不在监听，拉起\n", now())
		if running() != nil {
			_ = Stop(false)
		}
		if err := Start(nameOf(ActiveLine(mustLines()))); err != nil {
			fmt.Printf("%s 拉起失败：%v\n", now(), err)
			return
		}
	}
	msg, ok := splitVerdict(ports, ActiveLine(mustLines()))
	if !ok {
		fmt.Printf("%s 出口异常：%s\n", now(), msg)
		if failover {
			fmt.Printf("%s 逐条探活选线\n", now())
			if l, alreadyOK := pickLiveLine(mustLines()); alreadyOK {
				fmt.Printf("%s 当前线仍通，零动作\n", now())
			} else if l != nil {
				fmt.Printf("%s 已切到活线 %s\n", now(), l.Name)
			} else {
				fmt.Printf("%s 没有可用活线（或当前线本来就通）\n", now())
			}
		}
	} else if os.Getenv("XIEKE_WATCH_VERBOSE") == "1" {
		fmt.Printf("%s 正常：%s\n", now(), msg)
	}

	if n, capped := capLog(logPath("log"), maxLogMB*1024*1024); capped {
		fmt.Printf("%s 日志封顶：%s 原 %dMB → 截尾\n", now(), absShort(logPath("log")), n/(1024*1024))
	}
	if _, e := capLog(logPath("err"), maxLogMB*1024*1024); e {
		// err 日志同规格处理，不另开一套
	}

	if k := readKeyCache(); k != nil {
		answered, ok, msg := heartbeat()
		if answered && !ok {
			fmt.Printf("%s 心跳被拒，停代理：%s\n", now(), msg)
			_ = os.Remove(keyCachePath())
			_ = Stop(false)
			return
		}
		if !answered && os.Getenv("XIEKE_WATCH_VERBOSE") == "1" {
			fmt.Printf("%s 心跳未获应答（网络抖动），下一拍重试：%s\n", now(), msg)
		}
	}
}

func now() string { return time.Now().Format("2006-01-02 15:04:05") }

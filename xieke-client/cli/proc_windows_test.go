//go:build windows

package main

import (
	"strings"
	"testing"
)

// TestTaskkillArgsEscalation：taskkill 参数必须能升级到 /F。
//
// 真实故障（Windows 云机真机实测，2026-12-06）：xray 是 Go 控制台后台进程，
// 不处理 WM_CLOSE，所以不带 /F 的 taskkill 必然失败（exit 255 +
// "This process can only be terminated forcefully (with /F option)"），
// 后果是 stop 永远杀不掉实例、僵尸进程继续占着 1190/1191。
//
// 判据：
//  1. 温和档必须带 /T（连同子进程一起停），且**不能**带 /F
//  2. 强杀档必须带 /F（否则控制台进程杀不掉）
//  3. 两档的 PID 必须一致，且必须是记录下来的那个 PID（/F 只改"怎么杀"不改"杀谁"）
func TestTaskkillArgsEscalation(t *testing.T) {
	const pid = 1696

	soft := taskkillArgs(pid, false)
	hard := taskkillArgs(pid, true)

	if !contains(soft, "/T") {
		t.Errorf("温和档必须带 /T：%v", soft)
	}
	if contains(soft, "/F") {
		t.Errorf("温和档不应带 /F：%v", soft)
	}
	if !contains(hard, "/F") {
		t.Errorf("强杀档必须带 /F，否则控制台进程杀不掉：%v", hard)
	}
	if !contains(hard, "/T") {
		t.Errorf("强杀档也应带 /T：%v", hard)
	}

	// 两档 PID 必须一致，且是锁里记录的那个 PID
	for _, args := range [][]string{soft, hard} {
		if !contains(args, "/PID") {
			t.Fatalf("缺 /PID：%v", args)
		}
		idx := indexOf(args, "/PID")
		if idx+1 >= len(args) || args[idx+1] != "1696" {
			t.Errorf("PID 必须等于记录值 1696，实际 %v", args)
		}
	}
}

// TestTaskkillNeverPatternMatches：taskkill 只能按 PID 精确停，
// 绝不能出现 /IM（按镜像名批量杀）——那是 pid 复用误杀他人的入口。
func TestTaskkillNeverPatternMatches(t *testing.T) {
	for _, force := range []bool{false, true} {
		args := taskkillArgs(1696, force)
		if contains(args, "/IM") {
			t.Errorf("禁止按镜像名批量杀（/IM）：force=%v args=%v", force, args)
		}
		for _, a := range args {
			if strings.Contains(strings.ToUpper(a), "XRAY") {
				t.Errorf("参数里不该出现镜像名：force=%v args=%v", force, args)
			}
		}
	}
}

func contains(s []string, v string) bool {
	return indexOf(s, v) >= 0
}

func indexOf(s []string, v string) int {
	for i, x := range s {
		if x == v {
			return i
		}
	}
	return -1
}

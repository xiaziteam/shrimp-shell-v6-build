//go:build darwin

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
)

// fingerprint 与 mac bash 版逐字节同构（含 echo 带的那个换行）。换内核若改了指纹，
// 服务端会把同一台机器当新设备，旧 key 直接作废。
func fingerprint() string {
	uuid := fieldByKeys(execOut("ioreg", "-rd1", "-c", "IOPlatformExpertDevice"), "IOPlatformUUID")
	serial := serialField(execOut("system_profiler", "SPHardwareDataType"))
	h := sha256.Sum256([]byte(uuid + "-" + serial + "\n"))
	return hex.EncodeToString(h[:])
}

func deviceName() string {
	if n, err := os.Hostname(); err == nil {
		return n
	}
	return "Mac"
}

func fieldByKeys(out, key string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, key) {
			f := strings.Fields(line)
			if len(f) >= 3 {
				return strings.Trim(f[2], `"`)
			}
		}
	}
	return ""
}

// serialField 对应 bash 的 awk '/Serial.*System/{print $NF}'。
func serialField(out string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "Serial") && strings.Contains(line, "System") {
			f := strings.Fields(line)
			return f[len(f)-1]
		}
	}
	return ""
}

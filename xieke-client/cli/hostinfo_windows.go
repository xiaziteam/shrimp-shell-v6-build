//go:build windows

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
)

func fingerprint() string {
	out := execOut("reg", "query", `HKLM\SOFTWARE\Microsoft\Cryptography`, "/v", "MachineGuid")
	h := sha256.Sum256([]byte(lastField(matchLine(out, "MachineGuid")) + "\n"))
	return hex.EncodeToString(h[:])
}

func deviceName() string {
	if n := os.Getenv("COMPUTERNAME"); n != "" {
		return n
	}
	if n, err := os.Hostname(); err == nil {
		return n
	}
	return "windows"
}

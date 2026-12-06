//go:build linux

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"strings"
)

func fingerprint() string {
	id := ""
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(p); err == nil {
			id = strings.TrimSpace(string(b))
			if id != "" {
				break
			}
		}
	}
	h := sha256.Sum256([]byte(id + "\n"))
	return hex.EncodeToString(h[:])
}

func deviceName() string {
	if n, err := os.Hostname(); err == nil {
		return n
	}
	return "linux"
}

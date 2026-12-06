package main

import (
	"os/exec"
	"strings"
)

func execOut(name string, args ...string) string {
	out, _ := exec.Command(name, args...).Output()
	return string(out)
}

func matchLine(out, substr string) string {
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, substr) {
			return line
		}
	}
	return ""
}

func lastField(line string) string {
	f := strings.Fields(line)
	if len(f) == 0 {
		return ""
	}
	return strings.Trim(f[len(f)-1], `"`)
}

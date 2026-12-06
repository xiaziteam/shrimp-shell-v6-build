//go:build windows

package main

// Windows 没有 launchd，selfcheck 不会走 launchctl 分支；返回 -1 只为保持编译一致。
func selfcheckUID() int { return -1 }

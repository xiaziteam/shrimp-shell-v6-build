//go:build !windows

package main

import "os"

func selfcheckUID() int { return os.Getuid() }

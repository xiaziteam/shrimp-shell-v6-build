package main

import (
	"bytes"
	"crypto/x509"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

func stamp() string { return time.Now().Format("20060102-150405") }

func execLine(name string, args ...string) (string, error) {
	out, err := exec.Command(name, args...).CombinedOutput()
	return string(out), err
}

func trunc(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// trustDirCandidates 是安卓/HarmonyOS 上根证书的落点。Go 的 linux 加载器只认
// /etc/ssl/certs 那一套，安卓没有这个目录，于是一律 unknown authority（坑 105）。
// 用 var 不用 const：测试要能换成临时目录。
var trustDirCandidates = []string{
	"/system/etc/security/cacerts",
	"/etc/ssl/certs",
	"/etc/pki/ca-trust/extracted/pem",
}

// rootPool 自己把目录里的 PEM 装成一信任库。返回 nil 表示"这里没有可自装的池"，
// 交回 Go 的默认加载（macOS/桌面 Linux 走这条路，行为不变）。
// 不碰 InsecureSkipVerify：宁可验不过，也不假装通。
func rootPool() *x509.CertPool {
	var pems [][]byte
	for _, dir := range trustDirCandidates {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil || !bytes.Contains(b, []byte("BEGIN CERTIFICATE")) {
				continue
			}
			pems = append(pems, b)
		}
	}
	if len(pems) == 0 {
		return nil
	}
	pool := x509.NewCertPool()
	for _, b := range pems {
		pool.AppendCertsFromPEM(b)
	}
	return pool
}

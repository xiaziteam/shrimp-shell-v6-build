package main

import (
	"testing"
	"time"
)

// FIX-C：旧文档写 --interval 180，裸整数不能直接报 "missing unit"。
func TestDurationFlagAcceptsBareSeconds(t *testing.T) {
	f := &durationFlag{d: 180 * time.Second}
	cases := []struct {
		in   string
		want time.Duration
	}{
		{"120", 120 * time.Second},
		{"90s", 90 * time.Second},
		{"3m", 3 * time.Minute},
	}
	for _, c := range cases {
		if err := f.Set(c.in); err != nil {
			t.Fatalf("%q 应可解析，实际报错：%v", c.in, err)
		}
		if f.d != c.want {
			t.Errorf("%q 解析成 %v，想要 %v", c.in, f.d, c.want)
		}
	}
	for _, bad := range []string{"abc", "0", "-5", ""} {
		if err := f.Set(bad); err == nil {
			t.Errorf("%q 是非法间隔，必须报错", bad)
		}
	}
}

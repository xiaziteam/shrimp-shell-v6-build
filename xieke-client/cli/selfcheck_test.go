package main

import (
	"strings"
	"testing"
)

func TestParsePACPort(t *testing.T) {
	cases := map[string]int{
		"http://127.0.0.1:18105/proxy.pac": 18105,
		"http://127.0.0.1:18095/proxy.pac": 18095,
		"":                                 0,
		"http://127.0.0.1/proxy.pac":       0,
	}
	for in, want := range cases {
		if got := parsePACPort(in); got != want {
			t.Errorf("parsePACPort(%q)=%d，想要 %d", in, got, want)
		}
	}
}

func TestIsFiverrPAC(t *testing.T) {
	if !isFiverrPAC("http://127.0.0.1:18095/fiverr.pac") {
		t.Error("Fiverr 专用 PAC 没认出来")
	}
	if isFiverrPAC("http://127.0.0.1:18095/proxy.pac") {
		t.Error("通用 PAC 被误判成 Fiverr 专用")
	}
}

// 端口漂移：PAC URL 指向的本机端口没人听，必须报错而不是静默通过。
func TestPACEndpointDriftDetected(t *testing.T) {
	code, err := pacEndpointStatus("http://127.0.0.1:65533/proxy.pac")
	if err == nil {
		t.Fatalf("127.0.0.1:65533 不可能有 PAC 服务，却返回 HTTP=%d", code)
	}
	if !strings.Contains(err.Error(), "refused") && !strings.Contains(err.Error(), "connect") {
		t.Errorf("错误应带底层原因，实际：%v", err)
	}
}

func TestNetworkServicesParsing(t *testing.T) {
	// 只验证解析规则本身：首行说明跳过、星号剥掉、空行忽略。
	raw := "An asterisk (*) denotes that a network service is disabled.\n*Wi-Fi\nThunderbolt Bridge\n\n"
	var got []string
	for i, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if i == 0 || line == "" {
			continue
		}
		line = strings.TrimPrefix(line, "*")
		if line != "" {
			got = append(got, line)
		}
	}
	want := []string{"Wi-Fi", "Thunderbolt Bridge"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("列表解析=%v，想要 %v", got, want)
	}
}

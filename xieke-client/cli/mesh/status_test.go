package mesh

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
)

type runnerCall struct {
	name string
	args []string
}

type stubRunner struct {
	status    []byte
	ipv4      []byte
	statusErr error
	ipv4Err   error
	calls     []runnerCall
}

func (r *stubRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, runnerCall{name: name, args: append([]string(nil), args...)})
	switch {
	case name == "tailscale" && reflect.DeepEqual(args, []string{"status", "--json"}):
		return r.status, r.statusErr
	case name == "tailscale" && reflect.DeepEqual(args, []string{"ip", "-4"}):
		return r.ipv4, r.ipv4Err
	default:
		return nil, errors.New("unexpected command")
	}
}

func validStatusJSON() []byte {
	return []byte(`{
		"Version":"1.82.0",
		"BackendState":"Running",
		"TailscaleIPs":["100.64.0.1","fd7a:115c:a1e0::1"],
		"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["100.64.0.1","fd7a:115c:a1e0::1"],"Online":true},
		"Peer":{"node-api":{"ID":"node-api","DNSName":"api.example.ts.net.","TailscaleIPs":["100.64.0.2"],"Online":true,"Tags":["tag:api"],"ExitNode":true}}
	}`)
}

func replaceStatusJSON(old, replacement string) []byte {
	return []byte(strings.Replace(string(validStatusJSON()), old, replacement, 1))
}

func validStatus() *Status {
	return &Status{
		Version:      "1.82.0",
		BackendState: "Running",
		Self: Self{
			DNSName:      "mac.example.ts.net.",
			TailscaleIPs: []string{"100.64.0.1", "fd7a:115c:a1e0::1"},
			Online:       true,
		},
		TailscaleIPs: []string{"100.64.0.1", "fd7a:115c:a1e0::1"},
		IPv4:         []string{"100.64.0.1"},
		Peer: map[string]Peer{
			"node-api": {
				ID:           "node-api",
				DNSName:      "api.example.ts.net.",
				TailscaleIPs: []string{"100.64.0.2"},
				Online:       true,
				Tags:         []string{"tag:api"},
				ExitNode:     true,
			},
		},
	}
}

func TestStatusProbesAndParsesRunningTailscale(t *testing.T) {
	runner := &stubRunner{status: validStatusJSON(), ipv4: []byte("100.64.0.1\n")}
	status, err := New(runner).Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if status.Version != "1.82.0" || status.BackendState != "Running" {
		t.Fatalf("version/backend not parsed: %+v", status)
	}
	if status.Self.DNSName != "mac.example.ts.net." || !status.Self.Online {
		t.Fatalf("self not parsed: %+v", status.Self)
	}
	if !reflect.DeepEqual(status.TailscaleIPs, []string{"100.64.0.1", "fd7a:115c:a1e0::1"}) {
		t.Fatalf("TailscaleIPs not parsed: %v", status.TailscaleIPs)
	}
	if !reflect.DeepEqual(status.IPv4, []string{"100.64.0.1"}) {
		t.Fatalf("IPv4 not parsed: %v", status.IPv4)
	}
	wantCalls := []runnerCall{
		{name: "tailscale", args: []string{"status", "--json"}},
		{name: "tailscale", args: []string{"ip", "-4"}},
	}
	if !reflect.DeepEqual(runner.calls, wantCalls) {
		t.Fatalf("unexpected commands: %+v", runner.calls)
	}
}

func TestStatusNormalizesJSONBeforeComparingIPSets(t *testing.T) {
	statusJSON := replaceStatusJSON(
		`"TailscaleIPs":["100.64.0.1","fd7a:115c:a1e0::1"]`,
		`"TailscaleIPs":["FD7A:115C:A1E0:0:0:0:0:1","100.64.0.1","fd7a:115c:a1e0::1"]`,
	)
	runner := &stubRunner{status: statusJSON, ipv4: []byte("100.64.0.1\n")}
	status, err := New(runner).Status(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"fd7a:115c:a1e0::1", "100.64.0.1"}
	if !reflect.DeepEqual(status.TailscaleIPs, want) {
		t.Fatalf("normalized TailscaleIPs = %v, want %v", status.TailscaleIPs, want)
	}
}

func TestStatusRejectsInvalidOrUnavailableState(t *testing.T) {
	tests := []struct {
		name      string
		status    []byte
		ipv4      []byte
		statusErr error
		ipv4Err   error
		want      string
	}{
		{name: "error JSON", status: []byte(`{"Version":`), want: "decode tailscale status JSON"},
		{name: "stopped", status: []byte(strings.Replace(string(validStatusJSON()), `"BackendState":"Running"`, `"BackendState":"Stopped"`, 1)), want: "Stopped"},
		{name: "offline", status: []byte(strings.Replace(string(validStatusJSON()), `"Online":true`, `"Online":false`, 1)), want: "offline"},
		{name: "non-tailscale status IPv4", status: []byte(strings.Replace(string(validStatusJSON()), "100.64.0.1", "192.168.1.10", 1)), want: TailscaleIPv4CIDR},
		{name: "non-tailscale self IPv4", status: []byte(strings.Replace(string(validStatusJSON()), `"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["100.64.0.1"`, `"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["10.0.0.1"`, 1)), want: TailscaleIPv4CIDR},
		{name: "non-tailscale peer IPv4", status: []byte(strings.Replace(string(validStatusJSON()), "100.64.0.2", "172.16.0.2", 1)), want: TailscaleIPv4CIDR},
		{name: "empty self IPs", status: replaceStatusJSON(`"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["100.64.0.1","fd7a:115c:a1e0::1"]`, `"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":[]`), want: "Self.TailscaleIPs is empty"},
		{name: "self and top-level IP sets differ", status: replaceStatusJSON(`"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["100.64.0.1","fd7a:115c:a1e0::1"]`, `"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["100.64.0.3","fd7a:115c:a1e0::1"]`), want: "does not match"},
		{name: "ip -4 is not a self IP", status: validStatusJSON(), ipv4: []byte("100.64.0.99\n"), want: "not present in status Self.TailscaleIPs or status TailscaleIPs"},
		{name: "non-tailscale status IPv6", status: replaceStatusJSON("fd7a:115c:a1e0::1", "fd00::1"), want: TailscaleIPv6CIDR},
		{name: "global status IPv6", status: replaceStatusJSON("fd7a:115c:a1e0::1", "2001:db8::1"), want: TailscaleIPv6CIDR},
		{name: "loopback status IPv6", status: replaceStatusJSON("fd7a:115c:a1e0::1", "::1"), want: "loopback"},
		{name: "unspecified status IPv6", status: replaceStatusJSON("fd7a:115c:a1e0::1", "::"), want: "unspecified"},
		{name: "multicast status IPv6", status: replaceStatusJSON("fd7a:115c:a1e0::1", "ff02::1"), want: "multicast"},
		{name: "non-tailscale self IPv6", status: replaceStatusJSON(`"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["100.64.0.1","fd7a:115c:a1e0::1"]`, `"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["100.64.0.1","fd00::1"]`), want: TailscaleIPv6CIDR},
		{name: "non-tailscale peer IPv6", status: replaceStatusJSON(`"TailscaleIPs":["100.64.0.2"]`, `"TailscaleIPs":["100.64.0.2","fd00::2"]`), want: TailscaleIPv6CIDR},
		{name: "non-tailscale ip IPv4", status: validStatusJSON(), ipv4: []byte("203.0.113.9\n"), want: TailscaleIPv4CIDR},
		{name: "IPv6 from ip -4", status: validStatusJSON(), ipv4: []byte("fd7a:115c:a1e0::1\n"), want: "invalid IPv4"},
		{name: "empty ip output", status: validStatusJSON(), want: "no IPv4 address"},
		{name: "extra ip output", status: validStatusJSON(), ipv4: []byte("100.64.0.1 unexpected\n"), want: "invalid line"},
		{name: "missing version", status: []byte(strings.Replace(string(validStatusJSON()), `"Version":"1.82.0"`, `"Version":""`, 1)), ipv4: []byte("100.64.0.1\n"), want: "version is empty"},
		{name: "status command error", statusErr: errors.New("not logged in"), want: "not logged in"},
		{name: "ip command error", status: validStatusJSON(), ipv4Err: errors.New("no address"), want: "no address"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runner := &stubRunner{status: tt.status, ipv4: tt.ipv4, statusErr: tt.statusErr, ipv4Err: tt.ipv4Err}
			_, err := New(runner).Status(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestStatusIPv6PrefixBoundaries(t *testing.T) {
	for _, ip := range []string{"fd7a:115c:a1e0::", "fd7a:115c:a1e0::1", "fd7a:115c:a1e0:ffff:ffff:ffff:ffff:ffff"} {
		status := validStatus()
		status.TailscaleIPs = []string{"100.64.0.1", ip}
		status.Self.TailscaleIPs = []string{ip, "100.64.0.1"}
		if err := status.Validate(); err != nil {
			t.Errorf("%s should be inside %s: %v", ip, TailscaleIPv6CIDR, err)
		}
	}
	for _, ip := range []string{"fd7a:115c:a1df:ffff:ffff:ffff:ffff:ffff", "fd7a:115c:a1e1::", "fd00::1", "2001:db8::1", "::1", "::", "ff02::1"} {
		status := validStatus()
		status.TailscaleIPs = []string{"100.64.0.1", ip}
		status.Self.TailscaleIPs = []string{"100.64.0.1", ip}
		if err := status.Validate(); err == nil {
			t.Errorf("%s should be rejected", ip)
		}
	}
}

func TestStatusComparesNormalizedIPSets(t *testing.T) {
	status := validStatus()
	status.TailscaleIPs = []string{"FD7A:115C:A1E0:0:0:0:0:1", "100.64.0.1", "fd7a:115c:a1e0::1"}
	status.Self.TailscaleIPs = []string{"100.64.0.1", "fd7a:115c:a1e0::1", "100.64.0.1"}
	status.IPv4 = []string{"100.64.0.1", "100.64.0.1"}
	if err := status.Validate(); err != nil {
		t.Fatalf("equivalent normalized IP sets should pass: %v", err)
	}
}

func TestStatusIPv4PrefixBoundaries(t *testing.T) {
	for _, ip := range []string{"100.64.0.0", "100.64.0.1", "100.127.255.254", "100.127.255.255"} {
		status := validStatus()
		status.TailscaleIPs = []string{ip}
		status.Self.TailscaleIPs = []string{ip}
		status.IPv4 = []string{ip}
		if err := status.Validate(); err != nil {
			t.Errorf("%s should be inside %s: %v", ip, TailscaleIPv4CIDR, err)
		}
	}
	for _, ip := range []string{"100.63.255.255", "100.128.0.0", "192.168.1.1"} {
		status := validStatus()
		status.TailscaleIPs = []string{ip}
		if err := status.Validate(); err == nil || !strings.Contains(err.Error(), TailscaleIPv4CIDR) {
			t.Errorf("%s should be rejected: %v", ip, err)
		}
	}
}

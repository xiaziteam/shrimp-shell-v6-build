package mesh

import (
	"context"
	"reflect"
	"strings"
	"testing"
)

func TestBuildPlanEmitsOnlySuggestions(t *testing.T) {
	plan, err := BuildPlan(validStatus(), Policy{
		AllowedNodeTags: []string{"tag:api"},
		AllowedRoutes: []Route{
			{Destination: "API.Example.com.", Port: 443},
			{Destination: "100.64.0.2", Port: 8443},
			{Destination: "fd7a:115c:a1e0::2", Port: 443},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []PlannedRoute{
		{Kind: "node_ip", Destination: "100.64.0.2/32", Node: "api.example.ts.net"},
		{Kind: "api_host", Destination: "api.example.com", Port: 443},
		{Kind: "exact_ip", Destination: "100.64.0.2/32", Port: 8443},
		{Kind: "exact_ip", Destination: "fd7a:115c:a1e0::2/128", Port: 443},
	}
	if !reflect.DeepEqual(plan.Routes, want) {
		t.Fatalf("routes = %+v, want %+v", plan.Routes, want)
	}
	if plan.Applied || plan.XrayTUN {
		t.Fatalf("plan must never claim to apply routes or Xray TUN: %+v", plan)
	}
	if !strings.Contains(plan.Notice, TailscaleIPv4CIDR) {
		t.Fatalf("coexistence notice missing %s: %q", TailscaleIPv4CIDR, plan.Notice)
	}
	if plan.Policy.AllowExitNode || plan.Policy.AllowDefaultRoute {
		t.Fatalf("zero-value policy must deny exit and default routes: %+v", plan.Policy)
	}
}

func TestBuildPlanRejectsPolicyViolations(t *testing.T) {
	tests := []struct {
		name   string
		status *Status
		policy Policy
		want   string
	}{
		{name: "unknown tag", status: validStatus(), policy: Policy{AllowedNodeTags: []string{"tag:other"}}, want: "no online peer"},
		{name: "tag is exact", status: validStatus(), policy: Policy{AllowedNodeTags: []string{"api"}}, want: "no online peer"},
		{name: "offline peer", status: offlinePeerStatus(), policy: Policy{AllowedNodeTags: []string{"tag:api"}}, want: "no online peer"},
		{name: "external route without exit node", status: validStatus(), policy: Policy{AllowedRoutes: []Route{{Destination: "203.0.113.9", Port: 443}}}, want: "exit nodes are not allowed"},
		{name: "default route without exit permission", status: validStatus(), policy: Policy{AllowDefaultRoute: true}, want: "requires exit node permission"},
		{name: "default route without exit peer", status: nonExitPeerStatus(), policy: Policy{AllowedNodeTags: []string{"tag:api"}, AllowExitNode: true, AllowDefaultRoute: true}, want: "requires an online exit-node peer"},
		{name: "CIDR is not exact", status: validStatus(), policy: Policy{AllowedRoutes: []Route{{Destination: "100.64.0.0/10", Port: 443}}}, want: "not a URL, CIDR, or pattern"},
		{name: "wildcard is not exact", status: validStatus(), policy: Policy{AllowedRoutes: []Route{{Destination: "*.example.com", Port: 443}}}, want: "not a URL, CIDR, or pattern"},
		{name: "URL is not a route", status: validStatus(), policy: Policy{AllowedRoutes: []Route{{Destination: "https://api.example.com", Port: 443}}}, want: "not a URL, CIDR, or pattern"},
		{name: "zero port", status: validStatus(), policy: Policy{AllowedRoutes: []Route{{Destination: "api.example.com", Port: 0}}}, want: "outside 1-65535"},
		{name: "wildcard tag", status: validStatus(), policy: Policy{AllowedNodeTags: []string{"tag:*"}}, want: "must be exact"},
		{name: "non-tailscale peer IPv4", status: invalidPeerStatus(), policy: Policy{AllowedNodeTags: []string{"tag:api"}}, want: TailscaleIPv4CIDR},
		{name: "non-tailscale peer IPv6", status: invalidPeerIPv6Status(), policy: Policy{AllowedNodeTags: []string{"tag:api"}}, want: TailscaleIPv6CIDR},
		{name: "empty self IPs", status: emptySelfStatus(), policy: Policy{}, want: "Self.TailscaleIPs is empty"},
		{name: "self and top-level IP sets differ", status: mismatchedSelfStatus(), policy: Policy{}, want: "does not match"},
		{name: "non-tailscale exact IPv6 without exit node", status: validStatus(), policy: Policy{AllowedRoutes: []Route{{Destination: "fd00::1", Port: 443}}}, want: "exit nodes are not allowed"},
		{name: "global exact IPv6 without exit node", status: validStatus(), policy: Policy{AllowedRoutes: []Route{{Destination: "2001:db8::1", Port: 443}}}, want: "exit nodes are not allowed"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := BuildPlan(tt.status, tt.policy)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("error = %v, want substring %q", err, tt.want)
			}
		})
	}
}

func TestBuildPlanAllowsExplicitExitAndDefaultRoutes(t *testing.T) {
	plan, err := BuildPlan(validStatus(), Policy{
		AllowedNodeTags:   []string{"tag:api"},
		AllowedRoutes:     []Route{{Destination: "203.0.113.9", Port: 443}},
		AllowExitNode:     true,
		AllowDefaultRoute: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []PlannedRoute{
		{Kind: "node_ip", Destination: "100.64.0.2/32", Node: "api.example.ts.net"},
		{Kind: "exact_ip", Destination: "203.0.113.9/32", Port: 443, Node: "api.example.ts.net", ExitNode: true},
		{Kind: "default", Destination: "0.0.0.0/0", Node: "api.example.ts.net", ExitNode: true},
	}
	if !reflect.DeepEqual(plan.Routes, want) {
		t.Fatalf("routes = %+v, want %+v", plan.Routes, want)
	}
	if plan.Applied || plan.XrayTUN {
		t.Fatalf("explicit permissions still must not apply anything: %+v", plan)
	}
}

func TestBuildPlanEmptyPolicyAllowsNothing(t *testing.T) {
	plan, err := BuildPlan(validStatus(), Policy{})
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Routes) != 0 {
		t.Fatalf("empty policy produced routes: %+v", plan.Routes)
	}
}

func TestClientPlanRejectsPolicyBeforeProbing(t *testing.T) {
	runner := &stubRunner{}
	_, err := New(runner).Plan(context.Background(), Policy{AllowDefaultRoute: true})
	if err == nil || !strings.Contains(err.Error(), "exit node permission") {
		t.Fatalf("error = %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("invalid policy should not invoke tailscale: %+v", runner.calls)
	}
}

func TestClientPlanUsesReadOnlyProbe(t *testing.T) {
	runner := &stubRunner{status: validStatusJSON(), ipv4: []byte("100.64.0.1\n")}
	if _, err := New(runner).Plan(context.Background(), Policy{AllowedNodeTags: []string{"tag:api"}}); err != nil {
		t.Fatal(err)
	}
	want := []runnerCall{
		{name: "tailscale", args: []string{"status", "--json"}},
		{name: "tailscale", args: []string{"ip", "-4"}},
	}
	if !reflect.DeepEqual(runner.calls, want) {
		t.Fatalf("unexpected commands: %+v", runner.calls)
	}
}

func offlinePeerStatus() *Status {
	status := validStatus()
	peer := status.Peer["node-api"]
	peer.Online = false
	status.Peer["node-api"] = peer
	return status
}

func nonExitPeerStatus() *Status {
	status := validStatus()
	peer := status.Peer["node-api"]
	peer.ExitNode = false
	status.Peer["node-api"] = peer
	return status
}

func invalidPeerStatus() *Status {
	status := validStatus()
	peer := status.Peer["node-api"]
	peer.TailscaleIPs = []string{"192.168.1.2"}
	status.Peer["node-api"] = peer
	return status
}

func invalidPeerIPv6Status() *Status {
	status := validStatus()
	peer := status.Peer["node-api"]
	peer.TailscaleIPs = []string{"100.64.0.2", "fd00::2"}
	status.Peer["node-api"] = peer
	return status
}

func emptySelfStatus() *Status {
	status := validStatus()
	status.Self.TailscaleIPs = nil
	return status
}

func mismatchedSelfStatus() *Status {
	status := validStatus()
	status.Self.TailscaleIPs = []string{"100.64.0.1"}
	return status
}

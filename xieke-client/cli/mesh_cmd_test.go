package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"xieke/mesh"
)

type meshStubRunner struct {
	status []byte
	ipv4   []byte
	calls  [][]string
}

func (r *meshStubRunner) Run(_ context.Context, name string, args ...string) ([]byte, error) {
	r.calls = append(r.calls, append([]string{name}, args...))
	switch {
	case name == "tailscale" && reflect.DeepEqual(args, []string{"status", "--json"}):
		return r.status, nil
	case name == "tailscale" && reflect.DeepEqual(args, []string{"ip", "-4"}):
		return r.ipv4, nil
	default:
		return nil, errors.New("unexpected command")
	}
}

func meshStatusFixture() []byte {
	return []byte(`{
		"Version":"1.82.0",
		"BackendState":"Running",
		"TailscaleIPs":["100.64.0.1"],
		"Self":{"DNSName":"mac.example.ts.net.","TailscaleIPs":["100.64.0.1"],"Online":true},
		"Peer":{"node-api":{"DNSName":"api.example.ts.net.","TailscaleIPs":["100.64.0.2"],"Online":true,"Tags":["tag:api"],"ExitNode":true}}
	}`)
}

func TestMeshStatusIsReadOnlyJSON(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "must-not-exist")
	t.Setenv("XIEKE_DIR", dir)
	runner := &meshStubRunner{status: meshStatusFixture(), ipv4: []byte("100.64.0.1\n")}
	var out bytes.Buffer
	if err := cmdMesh([]string{"status"}, runner, &out); err != nil {
		t.Fatal(err)
	}
	var status mesh.Status
	if err := json.Unmarshal(out.Bytes(), &status); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out.String())
	}
	if status.Version != "1.82.0" || status.Self.DNSName != "mac.example.ts.net." {
		t.Fatalf("unexpected status: %+v", status)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("mesh status created the data directory: %v", err)
	}
}

func TestMeshPlanFlagsProduceSuggestionJSON(t *testing.T) {
	runner := &meshStubRunner{status: meshStatusFixture(), ipv4: []byte("100.64.0.1\n")}
	var out bytes.Buffer
	err := cmdMesh([]string{
		"plan",
		"--tag", "tag:api",
		"--route", "api.example.com:443",
		"--route", "100.64.0.2:8443",
		"--route", "[fd7a:115c:a1e0::2]:443",
	}, runner, &out)
	if err != nil {
		t.Fatal(err)
	}
	var plan mesh.Plan
	if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
		t.Fatalf("output is not JSON: %v\n%s", err, out.String())
	}
	if len(plan.Routes) != 4 || plan.Applied || plan.XrayTUN {
		t.Fatalf("unexpected plan: %+v", plan)
	}
	if got := plan.Routes[3].Destination; got != "fd7a:115c:a1e0::2/128" {
		t.Fatalf("IPv6 route = %q", got)
	}
	if plan.Policy.AllowExitNode || plan.Policy.AllowDefaultRoute {
		t.Fatalf("permissions must default to false: %+v", plan.Policy)
	}
}

func TestMeshPlanPolicyRejectionIsAnError(t *testing.T) {
	runner := &meshStubRunner{}
	var out bytes.Buffer
	err := cmdMesh([]string{"plan", "--allow-default-route"}, runner, &out)
	if err == nil || !strings.Contains(err.Error(), "exit node permission") {
		t.Fatalf("error = %v", err)
	}
	if len(runner.calls) != 0 {
		t.Fatalf("rejected policy invoked tailscale: %v", runner.calls)
	}
}

func TestMeshCommandRejectsUnexpectedArguments(t *testing.T) {
	for _, args := range [][]string{{}, {"unknown"}, {"status", "extra"}, {"plan", "extra"}} {
		var out bytes.Buffer
		if err := cmdMesh(args, &meshStubRunner{}, &out); err == nil {
			t.Errorf("mesh %v should fail", args)
		}
	}
}

func TestRunDispatchesMeshBeforeCreatingDataDirectory(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "must-not-exist")
	t.Setenv("XIEKE_DIR", dir)
	err := run([]string{"mesh", "unknown"})
	if err == nil || !strings.Contains(err.Error(), "未知 mesh 子命令") {
		t.Fatalf("mesh dispatch error = %v", err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatalf("mesh dispatch created the data directory: %v", err)
	}
}

func TestBaseConfigDoesNotRouteTailscaleCIDRThroughXray(t *testing.T) {
	if bytes.Contains(baseConfigJSON, []byte(mesh.TailscaleIPv4CIDR)) {
		t.Fatalf("Xray base config must not contain %s", mesh.TailscaleIPv4CIDR)
	}
}

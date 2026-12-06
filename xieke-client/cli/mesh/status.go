package mesh

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"os/exec"
	"strings"
	"time"
)

const (
	TailscaleIPv4CIDR = "100.64.0.0/10"
	TailscaleIPv6CIDR = "fd7a:115c:a1e0::/48"
)

var (
	tailscaleIPv4Prefix = netip.MustParsePrefix(TailscaleIPv4CIDR)
	tailscaleIPv6Prefix = netip.MustParsePrefix(TailscaleIPv6CIDR)
)

type Runner interface {
	Run(ctx context.Context, name string, args ...string) ([]byte, error)
}

type ExecRunner struct {
	Timeout time.Duration
}

func (r ExecRunner) Run(parent context.Context, name string, args ...string) ([]byte, error) {
	ctx := parent
	cancel := func() {}
	if r.Timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, r.Timeout)
	}
	defer cancel()
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

type Self struct {
	DNSName      string   `json:"DNSName"`
	TailscaleIPs []string `json:"TailscaleIPs"`
	Online       bool     `json:"Online"`
}

type Peer struct {
	ID           string   `json:"ID,omitempty"`
	HostName     string   `json:"HostName,omitempty"`
	DNSName      string   `json:"DNSName,omitempty"`
	TailscaleIPs []string `json:"TailscaleIPs,omitempty"`
	Online       bool     `json:"Online"`
	Tags         []string `json:"Tags,omitempty"`
	ExitNode     bool     `json:"ExitNode,omitempty"`
}

type Status struct {
	Version      string          `json:"Version"`
	BackendState string          `json:"BackendState"`
	Self         Self            `json:"Self"`
	TailscaleIPs []string        `json:"TailscaleIPs"`
	IPv4         []string        `json:"IPv4"`
	Peer         map[string]Peer `json:"Peer,omitempty"`
}

type Client struct {
	runner Runner
}

func New(runner Runner) *Client {
	if runner == nil {
		runner = ExecRunner{}
	}
	return &Client{runner: runner}
}

func (c *Client) Status(ctx context.Context) (*Status, error) {
	out, err := c.runner.Run(ctx, "tailscale", "status", "--json")
	if err != nil {
		return nil, fmt.Errorf("tailscale status --json: %w", err)
	}
	var status Status
	if err := json.Unmarshal(out, &status); err != nil {
		return nil, fmt.Errorf("decode tailscale status JSON: %w", err)
	}
	if err := status.normalize(); err != nil {
		return nil, err
	}
	if status.BackendState != "Running" {
		return nil, fmt.Errorf("tailscale backend state is %q, want Running", status.BackendState)
	}
	if !status.Self.Online {
		return nil, fmt.Errorf("tailscale self is offline")
	}
	out, err = c.runner.Run(ctx, "tailscale", "ip", "-4")
	if err != nil {
		return nil, fmt.Errorf("tailscale ip -4: %w", err)
	}
	status.IPv4, err = parseIPv4Lines(out)
	if err != nil {
		return nil, err
	}
	if err := status.Validate(); err != nil {
		return nil, err
	}
	return &status, nil
}

func (s *Status) Validate() error {
	if s == nil {
		return fmt.Errorf("tailscale status is nil")
	}
	if s.BackendState != "Running" {
		return fmt.Errorf("tailscale backend state is %q, want Running", s.BackendState)
	}
	if !s.Self.Online {
		return fmt.Errorf("tailscale self is offline")
	}
	if strings.TrimSpace(s.Version) == "" {
		return fmt.Errorf("tailscale status version is empty")
	}
	topLevelIPs, err := normalizedIPSet(s.TailscaleIPs, "status TailscaleIPs")
	if err != nil {
		return err
	}
	if len(topLevelIPs) == 0 {
		return fmt.Errorf("tailscale status TailscaleIPs is empty")
	}
	if len(s.Self.TailscaleIPs) == 0 {
		return fmt.Errorf("tailscale status Self.TailscaleIPs is empty")
	}
	selfIPs, err := normalizedIPSet(s.Self.TailscaleIPs, "status Self.TailscaleIPs")
	if err != nil {
		return err
	}
	if !sameIPSet(topLevelIPs, selfIPs) {
		return fmt.Errorf("tailscale status Self.TailscaleIPs does not match status TailscaleIPs")
	}
	if len(s.IPv4) == 0 {
		return fmt.Errorf("tailscale ip -4 returned no IPv4 address")
	}
	ipv4s, err := normalizedIPSet(s.IPv4, "tailscale ip -4")
	if err != nil {
		return err
	}
	for value := range ipv4s {
		addr, err := netip.ParseAddr(value)
		if err != nil || !addr.Is4() {
			return fmt.Errorf("tailscale ip -4 returned invalid IPv4 address %q", value)
		}
		if !selfIPs[value] {
			return fmt.Errorf("tailscale ip -4 IPv4 address %s is not present in status Self.TailscaleIPs or status TailscaleIPs", addr)
		}
	}
	for id, peer := range s.Peer {
		if err := validateIPs(peer.TailscaleIPs, "peer "+id+" TailscaleIPs"); err != nil {
			return err
		}
	}
	return nil
}

func (s *Status) normalize() error {
	var err error
	if s.TailscaleIPs, err = normalizeIPs(s.TailscaleIPs, "status TailscaleIPs"); err != nil {
		return err
	}
	if s.Self.TailscaleIPs, err = normalizeIPs(s.Self.TailscaleIPs, "status Self.TailscaleIPs"); err != nil {
		return err
	}
	for id, peer := range s.Peer {
		peer.TailscaleIPs, err = normalizeIPs(peer.TailscaleIPs, "peer "+id+" TailscaleIPs")
		if err != nil {
			return err
		}
		s.Peer[id] = peer
	}
	return nil
}

func normalizeIPs(raw []string, source string) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(raw))
	out := make([]string, 0, len(raw))
	for _, value := range raw {
		normalized, err := normalizeIP(value, source)
		if err != nil {
			return nil, err
		}
		if !seen[normalized] {
			seen[normalized] = true
			out = append(out, normalized)
		}
	}
	return out, nil
}

func validateIPs(raw []string, source string) error {
	for _, value := range raw {
		if _, err := normalizeIP(value, source); err != nil {
			return err
		}
	}
	return nil
}

func normalizeIP(value, source string) (string, error) {
	addr, err := netip.ParseAddr(value)
	if err != nil {
		return "", fmt.Errorf("%s contains invalid IP address %q", source, value)
	}
	if addr.Zone() != "" {
		return "", fmt.Errorf("%s contains scoped IP address %q", source, value)
	}
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if err := validateTailscaleAddr(addr, source); err != nil {
		return "", err
	}
	return addr.String(), nil
}

func validateTailscaleAddr(addr netip.Addr, source string) error {
	if addr.IsLoopback() {
		return fmt.Errorf("%s contains loopback address %s", source, addr)
	}
	if addr.IsUnspecified() {
		return fmt.Errorf("%s contains unspecified address %s", source, addr)
	}
	if addr.IsMulticast() {
		return fmt.Errorf("%s contains multicast address %s", source, addr)
	}
	if addr.Is4() && !tailscaleIPv4Prefix.Contains(addr) {
		return fmt.Errorf("%s IPv4 address %s is outside %s", source, addr, TailscaleIPv4CIDR)
	}
	if addr.Is6() && !tailscaleIPv6Prefix.Contains(addr) {
		return fmt.Errorf("%s IPv6 address %s is outside %s", source, addr, TailscaleIPv6CIDR)
	}
	return nil
}

func normalizedIPSet(raw []string, source string) (map[string]bool, error) {
	normalized, err := normalizeIPs(raw, source)
	if err != nil {
		return nil, err
	}
	set := make(map[string]bool, len(normalized))
	for _, value := range normalized {
		if !set[value] {
			set[value] = true
		}
	}
	return set, nil
}

func sameIPSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for value := range a {
		if !b[value] {
			return false
		}
	}
	return true
}

func parseIPv4Lines(out []byte) ([]string, error) {
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	seen := make(map[string]bool, len(lines))
	var ips []string
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) != 1 {
			return nil, fmt.Errorf("tailscale ip -4 returned invalid line %q", line)
		}
		addr, err := netip.ParseAddr(fields[0])
		if err != nil || !addr.Is4() {
			return nil, fmt.Errorf("tailscale ip -4 returned invalid IPv4 address %q", fields[0])
		}
		if !tailscaleIPv4Prefix.Contains(addr) {
			return nil, fmt.Errorf("tailscale ip -4 IPv4 address %s is outside %s", addr, TailscaleIPv4CIDR)
		}
		value := addr.String()
		if !seen[value] {
			seen[value] = true
			ips = append(ips, value)
		}
	}
	return ips, nil
}

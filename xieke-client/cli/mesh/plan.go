package mesh

import (
	"context"
	"fmt"
	"net/netip"
	"sort"
	"strings"
)

const CoexistenceNotice = "suggestion only: no routes, tailscaled, or Xray config changed; keep 100.64.0.0/10 out of Xray TUN and routing"

type Route struct {
	Destination string `json:"destination"`
	Port        int    `json:"port"`
}

type Policy struct {
	AllowedNodeTags   []string `json:"allowed_node_tags"`
	AllowedRoutes     []Route  `json:"allowed_routes"`
	AllowExitNode     bool     `json:"allow_exit_node"`
	AllowDefaultRoute bool     `json:"allow_default_route"`
}

type PlannedRoute struct {
	Kind        string `json:"kind"`
	Destination string `json:"destination"`
	Port        int    `json:"port,omitempty"`
	Node        string `json:"node,omitempty"`
	ExitNode    bool   `json:"exit_node"`
}

type Plan struct {
	Policy  Policy         `json:"policy"`
	Routes  []PlannedRoute `json:"routes"`
	Applied bool           `json:"applied"`
	XrayTUN bool           `json:"xray_tun"`
	Notice  string         `json:"notice"`
}

func (p Policy) Validate() error {
	if p.AllowDefaultRoute && !p.AllowExitNode {
		return fmt.Errorf("default route requires exit node permission")
	}
	for _, tag := range p.AllowedNodeTags {
		if strings.TrimSpace(tag) == "" || tag != strings.TrimSpace(tag) {
			return fmt.Errorf("allowed node tag %q is empty or has surrounding whitespace", tag)
		}
		if strings.ContainsAny(tag, "*?[]/\\") {
			return fmt.Errorf("allowed node tag %q must be exact, not a pattern", tag)
		}
	}
	for _, route := range p.AllowedRoutes {
		if _, _, err := normalizeRoute(route); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) Plan(ctx context.Context, policy Policy) (*Plan, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	status, err := c.Status(ctx)
	if err != nil {
		return nil, err
	}
	return BuildPlan(status, policy)
}

func BuildPlan(status *Status, policy Policy) (*Plan, error) {
	if err := policy.Validate(); err != nil {
		return nil, err
	}
	if err := status.Validate(); err != nil {
		return nil, err
	}
	policy, err := normalizePolicy(policy)
	if err != nil {
		return nil, err
	}
	selected, err := selectPeers(status, policy.AllowedNodeTags)
	if err != nil {
		return nil, err
	}
	plan := &Plan{
		Policy:  policy,
		Routes:  make([]PlannedRoute, 0),
		Applied: false,
		XrayTUN: false,
		Notice:  CoexistenceNotice,
	}
	seen := make(map[string]bool)
	add := func(route PlannedRoute) {
		key := fmt.Sprintf("%s|%s|%d|%t", route.Kind, route.Destination, route.Port, route.ExitNode)
		if !seen[key] {
			seen[key] = true
			plan.Routes = append(plan.Routes, route)
		}
	}
	for _, peer := range selected {
		node := peerName(peer)
		ipv4 := 0
		for _, raw := range peer.TailscaleIPs {
			addr, _ := netip.ParseAddr(raw)
			if addr.Is4In6() {
				addr = addr.Unmap()
			}
			if !addr.Is4() {
				continue
			}
			ipv4++
			add(PlannedRoute{Kind: "node_ip", Destination: addr.String() + "/32", Node: node})
		}
		if ipv4 == 0 {
			return nil, fmt.Errorf("allowed peer %s has no Tailscale IPv4 address", node)
		}
	}
	exitNode := selectExitNode(selected)
	for _, route := range policy.AllowedRoutes {
		destination, addr, err := normalizeRoute(route)
		if err != nil {
			return nil, err
		}
		if !addr.IsValid() {
			node := ""
			for _, peer := range selected {
				if hostnameMatches(peer, destination) {
					node = peerName(peer)
					break
				}
			}
			add(PlannedRoute{Kind: "api_host", Destination: destination, Port: route.Port, Node: node})
			continue
		}
		if isMeshAddress(addr) {
			bits := 128
			if addr.Is4() {
				bits = 32
			}
			add(PlannedRoute{Kind: "exact_ip", Destination: addr.String() + fmt.Sprintf("/%d", bits), Port: route.Port})
			continue
		}
		if !policy.AllowExitNode {
			return nil, fmt.Errorf("exact route %s:%d is outside the tailnet and exit nodes are not allowed", destination, route.Port)
		}
		if exitNode == nil {
			return nil, fmt.Errorf("exact route %s:%d requires an online exit-node peer matching an allowed node tag", destination, route.Port)
		}
		bits := 128
		if addr.Is4() {
			bits = 32
		}
		add(PlannedRoute{Kind: "exact_ip", Destination: addr.String() + fmt.Sprintf("/%d", bits), Port: route.Port, Node: peerName(*exitNode), ExitNode: true})
	}
	if policy.AllowDefaultRoute {
		if exitNode == nil {
			return nil, fmt.Errorf("default route requires an online exit-node peer matching an allowed node tag")
		}
		add(PlannedRoute{Kind: "default", Destination: "0.0.0.0/0", Node: peerName(*exitNode), ExitNode: true})
	}
	return plan, nil
}

func normalizePolicy(policy Policy) (Policy, error) {
	policy.AllowedNodeTags = uniqueStrings(policy.AllowedNodeTags)
	routes := make([]Route, 0, len(policy.AllowedRoutes))
	seen := make(map[string]bool)
	for _, route := range policy.AllowedRoutes {
		destination, _, err := normalizeRoute(route)
		if err != nil {
			return Policy{}, err
		}
		route.Destination = destination
		key := fmt.Sprintf("%s|%d", destination, route.Port)
		if !seen[key] {
			seen[key] = true
			routes = append(routes, route)
		}
	}
	policy.AllowedRoutes = routes
	return policy, nil
}

func normalizeRoute(route Route) (string, netip.Addr, error) {
	if route.Port < 1 || route.Port > 65535 {
		return "", netip.Addr{}, fmt.Errorf("route port %d is outside 1-65535", route.Port)
	}
	destination := strings.TrimSpace(route.Destination)
	if destination == "" || destination != route.Destination {
		return "", netip.Addr{}, fmt.Errorf("route destination is empty or has surrounding whitespace")
	}
	if addr, err := netip.ParseAddr(destination); err == nil {
		if addr.Zone() != "" {
			return "", netip.Addr{}, fmt.Errorf("route destination %q must not have an address zone", destination)
		}
		if addr.Is4In6() {
			addr = addr.Unmap()
		}
		return addr.String(), addr, nil
	}
	if strings.ContainsAny(destination, ":/\\*?[]#%@") {
		return "", netip.Addr{}, fmt.Errorf("route destination %q must be one exact IP or hostname, not a URL, CIDR, or pattern", destination)
	}
	destination = strings.ToLower(strings.TrimSuffix(destination, "."))
	if len(destination) == 0 || len(destination) > 253 {
		return "", netip.Addr{}, fmt.Errorf("route hostname %q has invalid length", route.Destination)
	}
	for _, label := range strings.Split(destination, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return "", netip.Addr{}, fmt.Errorf("route hostname %q is invalid", route.Destination)
		}
		for _, r := range label {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
				return "", netip.Addr{}, fmt.Errorf("route hostname %q is invalid", route.Destination)
			}
		}
	}
	return destination, netip.Addr{}, nil
}

func selectPeers(status *Status, tags []string) ([]Peer, error) {
	selected := make(map[string]Peer)
	for _, tag := range tags {
		matched := false
		for id, peer := range status.Peer {
			if !peer.Online || !hasTag(peer.Tags, tag) {
				continue
			}
			matched = true
			if peer.ID == "" {
				peer.ID = id
			}
			selected[id] = peer
		}
		if !matched {
			return nil, fmt.Errorf("no online peer matches allowed node tag %q", tag)
		}
	}
	out := make([]Peer, 0, len(selected))
	for _, peer := range selected {
		out = append(out, peer)
	}
	sort.Slice(out, func(i, j int) bool {
		if peerName(out[i]) == peerName(out[j]) {
			return out[i].ID < out[j].ID
		}
		return peerName(out[i]) < peerName(out[j])
	})
	return out, nil
}

func selectExitNode(peers []Peer) *Peer {
	for i := range peers {
		if peers[i].ExitNode {
			return &peers[i]
		}
	}
	return nil
}

func peerName(peer Peer) string {
	for _, name := range []string{peer.DNSName, peer.HostName, peer.ID} {
		if name = strings.TrimSuffix(strings.TrimSpace(name), "."); name != "" {
			return name
		}
	}
	return "unknown-peer"
}

func hostnameMatches(peer Peer, destination string) bool {
	for _, name := range []string{peer.DNSName, peer.HostName} {
		if strings.TrimSuffix(strings.ToLower(strings.TrimSpace(name)), ".") == destination {
			return true
		}
	}
	return false
}

func hasTag(tags []string, want string) bool {
	for _, tag := range tags {
		if tag == want {
			return true
		}
	}
	return false
}

func isMeshAddress(addr netip.Addr) bool {
	if addr.Is4In6() {
		addr = addr.Unmap()
	}
	if addr.Is4() {
		return tailscaleIPv4Prefix.Contains(addr)
	}
	return addr.Is6() && tailscaleIPv6Prefix.Contains(addr)
}

func uniqueStrings(values []string) []string {
	seen := make(map[string]bool, len(values))
	out := make([]string, 0, len(values))
	for _, value := range values {
		if !seen[value] {
			seen[value] = true
			out = append(out, value)
		}
	}
	return out
}

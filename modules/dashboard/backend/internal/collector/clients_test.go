package collector

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/sources/conntrack"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/sources/ipneigh"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/state"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/topology"
)

func TestClientsCollectorMergesSources(t *testing.T) {
	// Write a dnsmasq leases fixture with two dynamic leases.
	dir := t.TempDir()
	leasesPath := filepath.Join(dir, "dnsmasq.leases")
	leasesData := "1712800000 aa:bb:cc:dd:ee:01 192.168.1.50 phone 01:aa:bb:cc:dd:ee:01\n" +
		"1712800000 aa:bb:cc:dd:ee:02 192.168.1.51 laptop *\n"
	if err := os.WriteFile(leasesPath, []byte(leasesData), 0644); err != nil {
		t.Fatal(err)
	}

	topo := &topology.Topology{
		Tunnels: []topology.Tunnel{
			{Name: "wg_sw", Interface: "wg_sw", Fwmark: "0x20000", RoutingTable: 200},
			{Name: "wg_us", Interface: "wg_us", Fwmark: "0x30000", RoutingTable: 300},
		},
		Pools: []topology.Pool{
			{Name: "vpn_pool", Members: []string{"wg_sw", "wg_us"}},
		},
		PooledRules: []topology.PooledRule{
			{Sources: []string{"192.168.1.10"}, Pool: "vpn_pool"},
		},
		StaticLeases: []topology.StaticLease{
			{MAC: "AA:BB:CC:00:00:01", IP: "192.168.1.10", Name: "desktop"},
		},
		AllowlistEnabled: true,
		AllowedMACs:      []string{"AA:BB:CC:DD:EE:01"},
		LANInterface:     "eth0",
	}

	st := state.New()

	// Seed client connection info: desktop has connections through wg_sw.
	st.SetConnectionCounts(conntrack.Counts{Clients: map[string]conntrack.ClientConnInfo{
		"192.168.1.10": {TotalConns: 5, TunnelConns: map[string]int{"0x20000": 3}},
	}})

	// Fake neighbour table: 3 IPs, one overlaps with static (should be skipped).
	fakeNeigh := func(_ context.Context) (map[string]ipneigh.Entry, error) {
		return map[string]ipneigh.Entry{
			"192.168.1.10": {IP: "192.168.1.10", MAC: "aa:bb:cc:00:00:01", Dev: "eth0"}, // overlap with static
			"192.168.1.50": {IP: "192.168.1.50", MAC: "aa:bb:cc:dd:ee:01", Dev: "eth0"}, // overlap with dynamic
			"192.168.1.99": {IP: "192.168.1.99", MAC: "ff:ff:ff:00:00:01", Dev: "eth0"}, // new neighbor
		}, nil
	}

	c := NewClients(ClientsOpts{
		Topology:   topo,
		LeasesPath: leasesPath,
		State:      st,
		Neigh:      fakeNeigh,
	})

	if c.Name() != "clients" {
		t.Errorf("Name() = %q, want %q", c.Name(), "clients")
	}
	if c.Tier() != Medium {
		t.Errorf("Tier() = %v, want Medium", c.Tier())
	}

	if err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	clients, updated := st.SnapshotClients()
	if updated.IsZero() {
		t.Fatal("expected non-zero updated time")
	}

	// Should have 4 clients: 1 static + 2 dynamic + 1 neighbor.
	if len(clients) != 4 {
		t.Fatalf("expected 4 clients, got %d", len(clients))
	}

	// Clients should be sorted by IP.
	for i := 1; i < len(clients); i++ {
		if compareIPs(clients[i-1].IP, clients[i].IP) > 0 {
			t.Errorf("clients not sorted: %s > %s", clients[i-1].IP, clients[i].IP)
		}
	}

	// Find and verify each client by IP.
	byIP := make(map[string]int, len(clients))
	for i, cl := range clients {
		byIP[cl.IP] = i
	}

	// Static lease: desktop.
	idx, ok := byIP["192.168.1.10"]
	if !ok {
		t.Fatal("missing static lease 192.168.1.10")
	}
	cl := clients[idx]
	if cl.LeaseType != "static" {
		t.Errorf("static lease: LeaseType = %q, want static", cl.LeaseType)
	}
	if cl.Hostname != "desktop" {
		t.Errorf("static lease: Hostname = %q, want desktop", cl.Hostname)
	}
	if cl.MAC != "aa:bb:cc:00:00:01" {
		t.Errorf("static lease: MAC = %q, want aa:bb:cc:00:00:01", cl.MAC)
	}
	// Static lease MAC is implicitly in allowed set.
	if cl.AccessStatus != "allowed" {
		t.Errorf("static lease: AccessStatus = %q, want allowed", cl.AccessStatus)
	}
	if cl.Route != "pool:vpn_pool" {
		t.Errorf("static lease: Route = %q, want pool:vpn_pool", cl.Route)
	}
	if cl.ConnCount != 5 {
		t.Errorf("static lease: ConnCount = %d, want 5", cl.ConnCount)
	}

	// Dynamic lease: phone (explicitly in AllowedMACs).
	idx, ok = byIP["192.168.1.50"]
	if !ok {
		t.Fatal("missing dynamic lease 192.168.1.50")
	}
	cl = clients[idx]
	if cl.LeaseType != "dynamic" {
		t.Errorf("phone: LeaseType = %q, want dynamic", cl.LeaseType)
	}
	if cl.Hostname != "phone" {
		t.Errorf("phone: Hostname = %q, want phone", cl.Hostname)
	}
	if cl.AccessStatus != "allowed" {
		t.Errorf("phone: AccessStatus = %q, want allowed", cl.AccessStatus)
	}
	if cl.Route != "wan" {
		t.Errorf("phone: Route = %q, want wan", cl.Route)
	}

	// Dynamic lease: laptop (NOT in AllowedMACs).
	idx, ok = byIP["192.168.1.51"]
	if !ok {
		t.Fatal("missing dynamic lease 192.168.1.51")
	}
	cl = clients[idx]
	if cl.LeaseType != "dynamic" {
		t.Errorf("laptop: LeaseType = %q, want dynamic", cl.LeaseType)
	}
	if cl.AccessStatus != "blocked" {
		t.Errorf("laptop: AccessStatus = %q, want blocked", cl.AccessStatus)
	}

	// Neighbor-only device.
	idx, ok = byIP["192.168.1.99"]
	if !ok {
		t.Fatal("missing neighbor 192.168.1.99")
	}
	cl = clients[idx]
	if cl.LeaseType != "neighbor" {
		t.Errorf("neighbor: LeaseType = %q, want neighbor", cl.LeaseType)
	}
	if cl.AccessStatus != "blocked" {
		t.Errorf("neighbor: AccessStatus = %q, want blocked", cl.AccessStatus)
	}
	if cl.Route != "wan" {
		t.Errorf("neighbor: Route = %q, want wan", cl.Route)
	}
}

func TestClientsCollectorAllowlistDisabled(t *testing.T) {
	dir := t.TempDir()
	leasesPath := filepath.Join(dir, "dnsmasq.leases")
	leasesData := "1712800000 aa:bb:cc:dd:ee:01 192.168.1.50 phone *\n"
	if err := os.WriteFile(leasesPath, []byte(leasesData), 0644); err != nil {
		t.Fatal(err)
	}

	topo := &topology.Topology{
		StaticLeases: []topology.StaticLease{
			{MAC: "AA:BB:CC:00:00:01", IP: "192.168.1.10", Name: "desktop"},
		},
		AllowlistEnabled: false,
		LANInterface:     "eth0",
	}

	st := state.New()

	fakeNeigh := func(_ context.Context) (map[string]ipneigh.Entry, error) {
		return map[string]ipneigh.Entry{
			"192.168.1.99": {IP: "192.168.1.99", MAC: "ff:ff:ff:00:00:01", Dev: "eth0"},
		}, nil
	}

	c := NewClients(ClientsOpts{
		Topology:   topo,
		LeasesPath: leasesPath,
		State:      st,
		Neigh:      fakeNeigh,
	})

	if err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	clients, _ := st.SnapshotClients()
	if len(clients) != 3 {
		t.Fatalf("expected 3 clients, got %d", len(clients))
	}

	for _, cl := range clients {
		if cl.AccessStatus != "n/a" {
			t.Errorf("client %s: AccessStatus = %q, want n/a", cl.IP, cl.AccessStatus)
		}
	}
}

func TestClientsCollectorWANBeatsLeftoverTunnelFlow(t *testing.T) {
	// Non-pooled client with 20 WAN (mark=0) flows and 1 leftover
	// tunnel flow. Route must be "wan" — a single stray tunnel
	// connection must not flip the displayed route to tunnel:*.
	dir := t.TempDir()
	leasesPath := filepath.Join(dir, "dnsmasq.leases")
	if err := os.WriteFile(leasesPath, []byte("1712800000 aa:bb:cc:dd:ee:01 192.168.1.50 phone *\n"), 0644); err != nil {
		t.Fatal(err)
	}

	topo := &topology.Topology{
		Tunnels: []topology.Tunnel{
			{Name: "wg_sw", Interface: "wg_sw", Fwmark: "0x20000", RoutingTable: 200},
		},
		LANInterface:     "eth0",
		AllowlistEnabled: false,
	}

	st := state.New()
	st.SetConnectionCounts(conntrack.Counts{Clients: map[string]conntrack.ClientConnInfo{
		"192.168.1.50": {
			TotalConns:  21,
			TunnelConns: map[string]int{"0x20000": 1},
		},
	}})

	c := NewClients(ClientsOpts{
		Topology:   topo,
		LeasesPath: leasesPath,
		State:      st,
	})
	if err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	clients, _ := st.SnapshotClients()
	var found bool
	for _, cl := range clients {
		if cl.IP == "192.168.1.50" {
			found = true
			if cl.Route != "wan" {
				t.Errorf("Route = %q, want wan (WAN flows dominate)", cl.Route)
			}
		}
	}
	if !found {
		t.Fatal("client 192.168.1.50 missing")
	}
}

func TestClientsCollectorTunnelBeatsWAN(t *testing.T) {
	// Inverse check: tunnel count > WAN leftover → route = tunnel:*.
	dir := t.TempDir()
	leasesPath := filepath.Join(dir, "dnsmasq.leases")
	if err := os.WriteFile(leasesPath, []byte("1712800000 aa:bb:cc:dd:ee:01 192.168.1.50 phone *\n"), 0644); err != nil {
		t.Fatal(err)
	}

	topo := &topology.Topology{
		Tunnels: []topology.Tunnel{
			{Name: "wg_sw", Interface: "wg_sw", Fwmark: "0x20000", RoutingTable: 200},
		},
		LANInterface:     "eth0",
		AllowlistEnabled: false,
	}

	st := state.New()
	st.SetConnectionCounts(conntrack.Counts{Clients: map[string]conntrack.ClientConnInfo{
		"192.168.1.50": {
			TotalConns:  10,
			TunnelConns: map[string]int{"0x20000": 8}, // WAN leftover = 2
		},
	}})

	c := NewClients(ClientsOpts{
		Topology:   topo,
		LeasesPath: leasesPath,
		State:      st,
	})
	if err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	clients, _ := st.SnapshotClients()
	var got string
	for _, cl := range clients {
		if cl.IP == "192.168.1.50" {
			got = cl.Route
		}
	}
	if got != "tunnel:wg_sw" {
		t.Errorf("Route = %q, want tunnel:wg_sw (tunnel dominates)", got)
	}
}

func TestClientsCollectorFiltersNeighborsToLAN(t *testing.T) {
	dir := t.TempDir()
	leasesPath := filepath.Join(dir, "dnsmasq.leases")
	if err := os.WriteFile(leasesPath, nil, 0644); err != nil {
		t.Fatal(err)
	}

	topo := &topology.Topology{
		LANInterface:     "eth0",
		AllowlistEnabled: false,
	}

	st := state.New()

	fakeNeigh := func(_ context.Context) (map[string]ipneigh.Entry, error) {
		return map[string]ipneigh.Entry{
			// LAN neighbour — should be kept.
			"192.168.1.99": {IP: "192.168.1.99", MAC: "ff:ff:ff:00:00:01", Dev: "eth0"},
			// WAN neighbour (upstream gateway) — must be dropped.
			"10.0.0.1": {IP: "10.0.0.1", MAC: "00:00:00:ff:ff:01", Dev: "eth1"},
			// Neighbour learned on a tunnel — must be dropped too.
			"10.0.1.1": {IP: "10.0.1.1", MAC: "00:00:00:ff:ff:02", Dev: "wg_sw"},
		}, nil
	}

	c := NewClients(ClientsOpts{
		Topology:   topo,
		LeasesPath: leasesPath,
		State:      st,
		Neigh:      fakeNeigh,
	})

	if err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	clients, _ := st.SnapshotClients()
	if len(clients) != 1 {
		t.Fatalf("expected 1 LAN neighbour, got %d: %+v", len(clients), clients)
	}
	if clients[0].IP != "192.168.1.99" {
		t.Errorf("expected 192.168.1.99, got %q", clients[0].IP)
	}
}

func TestClientsCollectorNoNeighFunc(t *testing.T) {
	dir := t.TempDir()
	leasesPath := filepath.Join(dir, "dnsmasq.leases")
	if err := os.WriteFile(leasesPath, nil, 0644); err != nil {
		t.Fatal(err)
	}

	topo := &topology.Topology{
		StaticLeases: []topology.StaticLease{
			{MAC: "AA:BB:CC:00:00:01", IP: "192.168.1.10", Name: "desktop"},
		},
		AllowlistEnabled: false,
	}

	st := state.New()

	// Neigh is nil -- should not panic.
	c := NewClients(ClientsOpts{
		Topology:   topo,
		LeasesPath: leasesPath,
		State:      st,
		Neigh:      nil,
	})

	if err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	clients, _ := st.SnapshotClients()
	if len(clients) != 1 {
		t.Fatalf("expected 1 client, got %d", len(clients))
	}
	if clients[0].IP != "192.168.1.10" {
		t.Errorf("IP = %q, want 192.168.1.10", clients[0].IP)
	}
}

func TestClientsCollectorBlocklistOnly(t *testing.T) {
	// Default-allow with a targeted blacklist: blocked MAC -> "blocked",
	// every other known MAC -> "allowed", MAC-less conntrack-synthesized
	// client -> "n/a".
	dir := t.TempDir()
	leasesPath := filepath.Join(dir, "dnsmasq.leases")
	leasesData := "1712800000 aa:bb:cc:dd:ee:01 192.168.1.50 phone *\n" +
		"1712800000 aa:bb:cc:dd:ee:02 192.168.1.51 airmon *\n"
	if err := os.WriteFile(leasesPath, []byte(leasesData), 0644); err != nil {
		t.Fatal(err)
	}

	topo := &topology.Topology{
		StaticLeases: []topology.StaticLease{
			{MAC: "AA:BB:CC:00:00:01", IP: "192.168.1.10", Name: "desktop"},
		},
		AllowlistEnabled: false,
		BlockedMACs:      []string{"AA:BB:CC:DD:EE:02"}, // uppercase on purpose: must match lowercased client MAC
		LANInterface:     "eth0",
	}

	st := state.New()
	// Conntrack-only client with no MAC anywhere -> synthesized, "n/a".
	st.SetConnectionCounts(conntrack.Counts{Clients: map[string]conntrack.ClientConnInfo{
		"192.168.1.77": {TotalConns: 2},
	}})

	c := NewClients(ClientsOpts{
		Topology:   topo,
		LeasesPath: leasesPath,
		State:      st,
	})
	if err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	clients, _ := st.SnapshotClients()
	want := map[string]string{
		"192.168.1.10": "allowed", // static lease, not blocked
		"192.168.1.50": "allowed", // dynamic, not blocked
		"192.168.1.51": "blocked", // on the blocklist
		"192.168.1.77": "n/a",     // no MAC known
	}
	if len(clients) != len(want) {
		t.Fatalf("expected %d clients, got %d: %+v", len(want), len(clients), clients)
	}
	for _, cl := range clients {
		if cl.AccessStatus != want[cl.IP] {
			t.Errorf("client %s: AccessStatus = %q, want %q", cl.IP, cl.AccessStatus, want[cl.IP])
		}
	}
}

func TestClientsCollectorBlocklistWinsOverAllowlist(t *testing.T) {
	// A MAC present in BOTH lists is blocked: the nftables blockedMacs
	// drop precedes the allowlist rule in the forward chain.
	dir := t.TempDir()
	leasesPath := filepath.Join(dir, "dnsmasq.leases")
	leasesData := "1712800000 aa:bb:cc:dd:ee:01 192.168.1.50 phone *\n"
	if err := os.WriteFile(leasesPath, []byte(leasesData), 0644); err != nil {
		t.Fatal(err)
	}

	topo := &topology.Topology{
		AllowlistEnabled: true,
		AllowedMACs:      []string{"aa:bb:cc:dd:ee:01"},
		BlockedMACs:      []string{"aa:bb:cc:dd:ee:01"},
		LANInterface:     "eth0",
	}

	st := state.New()
	c := NewClients(ClientsOpts{
		Topology:   topo,
		LeasesPath: leasesPath,
		State:      st,
	})
	if err := c.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}

	clients, _ := st.SnapshotClients()
	var got string
	for _, cl := range clients {
		if cl.IP == "192.168.1.50" {
			got = cl.AccessStatus
		}
	}
	if got != "blocked" {
		t.Errorf("AccessStatus = %q, want blocked (blocklist wins)", got)
	}
}

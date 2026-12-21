package main

import (
	"context"
	"io"
	"net/netip"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/collector"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/model"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/state"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/topology"
)

func TestOneConntrackReadForDetailsClientsAndPools(t *testing.T) {
	// The final session belongs to the router. It contributes to the
	// mark count but must never appear in client details or the list.
	const dump = `ipv4 2 tcp 6 60 ESTABLISHED src=192.168.1.42 dst=203.0.113.1 sport=1000 dport=443 bytes=500 src=203.0.113.1 dst=198.51.100.2 bytes=900 [OFFLOAD] mark=131072
ipv4 2 udp 17 30 src=192.168.1.42 dst=203.0.113.2 sport=1001 dport=443 mark=196608
ipv4 2 tcp 6 60 ESTABLISHED src=203.0.113.3 dst=198.51.100.2 src=192.168.1.50 dst=203.0.113.3 mark=0
ipv4 2 udp 17 30 src=198.51.100.2 dst=203.0.113.4 src=203.0.113.4 dst=198.51.100.2 mark=131072
`
	st := state.New()
	topo := &topology.Topology{Tunnels: []topology.Tunnel{
		{Name: "wg_sw", Fwmark: "0x20000"},
		{Name: "wg_us", Fwmark: "0x30000"},
	}}
	reads := 0
	rt := collector.NewClientDetailRuntime(collector.ClientDetailOpts{
		LANPrefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")},
		RouteTags:   buildRouteTags(topo),
		ConntrackReader: func() (io.ReadCloser, error) {
			reads++
			return io.NopCloser(strings.NewReader(dump)), nil
		},
		OnCounts: st.SetConnectionCounts,
	})

	// Reading a directory as a lease file fails. Keep the previous
	// lease set and still update all connection counts on this pass.
	dir := t.TempDir()
	now := time.Now()
	ip := netip.MustParseAddr("192.168.1.42")
	rt.OnLeaseScan([]netip.Addr{ip}, now)
	collectConnections(rt, dir, now)
	if rt.Lifecycle.Status(ip) != collector.LeaseStatusDynamic {
		t.Error("unreadable lease file expired a known lease")
	}

	st.SetPools([]model.Pool{{Name: "vpn", Members: []model.PoolMember{
		{Tunnel: "wg_sw", Fwmark: "0x20000"}, {Tunnel: "wg_us", Fwmark: "0x30000"},
	}}})
	pools, _ := st.SnapshotPools()
	members := pools[0].Members
	if members[0].FlowCount != 2 || members[1].FlowCount != 1 {
		t.Errorf("pool counts = %+v", members)
	}
	clients := collector.NewClients(collector.ClientsOpts{
		Topology: topo, State: st, LeasesPath: filepath.Join(dir, "no-leases"),
	})
	if err := clients.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	list, _ := st.SnapshotClients()
	if len(list) != 2 || list[0].IP != ip.String() || list[0].ConnCount != 2 ||
		list[0].TunnelConns["0x20000"] != 1 || list[0].TunnelConns["0x30000"] != 1 ||
		list[1].IP != "192.168.1.50" || list[1].ConnCount != 1 || len(list[1].TunnelConns) != 0 {
		t.Errorf("client totals = %+v", list)
	}
	flows := rt.Snapshot()
	if len(flows) != 3 || flows[0].ReplyBytes != 900 || flows[0].RouteTag != "wg_sw" || flows[2].RouteTag != "WAN" {
		t.Errorf("detail flows = %+v", flows)
	}
	if reads != 1 {
		t.Errorf("conntrack reads = %d, want 1", reads)
	}
}

package collector

import (
	"context"
	"io"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/model"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/sources/adguard"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/state"
)

type stubAdguard struct {
	rows []string // already-encoded JSON rows
}

func (s stubAdguard) FetchQueryLogPage(_ context.Context, _ time.Time, _ int) (adguard.QueryLogResponse, error) {
	body := "[" + strings.Join(s.rows, ",") + "]"
	return adguard.QueryLogResponse{Data: []byte(body)}, nil
}

func TestClientDetailRuntimeLifecycleFanout(t *testing.T) {
	rt := NewClientDetailRuntime(ClientDetailOpts{LeaseGrace: time.Minute})
	ip := netip.MustParseAddr("192.168.1.42")

	now := time.Now()
	rt.OnLeaseScan([]netip.Addr{ip}, now)
	if got := rt.Lifecycle.Status(ip); got != LeaseStatusDynamic {
		t.Fatalf("Status after birth = %q", got)
	}
	// All four per-client collectors should accept Drop without panic
	// — proves they were Tracked.
	rt.Traffic.Drop(ip)
	rt.FlowCount.Drop(ip)
	rt.DnsRate.Drop(ip)
	rt.TopDestinations.Drop(ip)
}

func TestClientDetailRuntimeReapClearsState(t *testing.T) {
	rt := NewClientDetailRuntime(ClientDetailOpts{LeaseGrace: time.Millisecond})
	ip := netip.MustParseAddr("192.168.1.42")

	t0 := time.Now()
	rt.OnLeaseScan([]netip.Addr{ip}, t0)
	rt.OnLeaseScan(nil, t0.Add(2*time.Millisecond)) // death
	reaped := rt.Reap(t0.Add(time.Second))
	if len(reaped) != 1 || reaped[0] != ip {
		t.Fatalf("Reap = %v", reaped)
	}
	if rt.Lifecycle.Status(ip) != LeaseStatusUnknown {
		t.Errorf("Status after reap = %q", rt.Lifecycle.Status(ip))
	}
}

func TestClientDetailRuntimeIngestTickFansToCollectors(t *testing.T) {
	now := time.Now()
	row := `{"time":"` + now.Format(time.RFC3339Nano) + `","client":"192.168.1.42","question":{"name":"example.com","type":"A"},"answer":[{"value":"93.184.216.34","ttl":300}],"reason":"NotFiltered"}`
	rt := NewClientDetailRuntime(ClientDetailOpts{
		AdguardIngest: stubAdguard{rows: []string{row}},
		ConntrackReader: func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader("")), nil
		},
	})
	ip := netip.MustParseAddr("192.168.1.42")
	rt.OnLeaseScan([]netip.Addr{ip}, now)

	if err := rt.IngestTick(context.Background(), now); err != nil {
		t.Fatal(err)
	}
	if err := rt.Tick(now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := rt.IngestTick(context.Background(), now.Add(10*time.Second)); err != nil {
		t.Fatal(err)
	}
	if samples, _ := rt.DnsRate.Snapshot(ip); len(samples) != 2 || samples[1].QueriesPerWindow != 1 {
		t.Errorf("DNS windows should advance only on ingestion: %+v", samples)
	}
	if d, ok := rt.Domains.Lookup(
		netip.MustParseAddr("192.168.1.42"),
		netip.MustParseAddr("93.184.216.34"),
		time.Now(),
	); !ok || d != "example.com" {
		t.Errorf("enricher missed: domain=%q ok=%v", d, ok)
	}
}

func TestClientDetailRuntimeTickWithoutReaderIsNoop(t *testing.T) {
	rt := NewClientDetailRuntime(ClientDetailOpts{})
	if err := rt.Tick(time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := rt.Snapshot(); got == nil {
		t.Errorf("Snapshot should be empty slice (not nil) after no-op Tick")
	}
}

// Verifies the runtime works end-to-end with a fixture-provided conntrack reader.
func TestClientDetailRuntimeTickPopulatesSnapshot(t *testing.T) {
	fixture := `ipv4     2 tcp      6 432000 ESTABLISHED src=192.168.1.42 dst=8.8.8.8 sport=51000 dport=443 packets=10 bytes=500 src=8.8.8.8 dst=198.51.100.1 sport=443 dport=51000 packets=12 bytes=30000 [ASSURED] mark=0 use=1
`
	rt := NewClientDetailRuntime(ClientDetailOpts{
		LANPrefixes: []netip.Prefix{netip.MustParsePrefix("192.168.1.0/24")},
		ConntrackReader: func() (io.ReadCloser, error) {
			return io.NopCloser(strings.NewReader(fixture)), nil
		},
	})
	ip := netip.MustParseAddr("192.168.1.42")
	rt.OnLeaseScan([]netip.Addr{ip}, time.Now())

	if err := rt.Tick(time.Now()); err != nil {
		t.Fatal(err)
	}
	flows := rt.Snapshot()
	if len(flows) != 1 {
		t.Fatalf("Snapshot len = %d", len(flows))
	}
	if flows[0].ClientIP != ip {
		t.Errorf("ClientIP = %v", flows[0].ClientIP)
	}
}

func TestConntrackFailurePreservesLastSnapshotAndEmptyDumpClearsIt(t *testing.T) {
	const row = "ipv4 2 udp 17 30 src=192.168.1.42 dst=203.0.113.9 mark=131072\n"
	st := state.New()
	st.SetPools([]model.Pool{{Members: []model.PoolMember{{Fwmark: "0x20000"}}}})
	dump := row
	var openErr error
	rt := NewClientDetailRuntime(ClientDetailOpts{
		ConntrackReader: func() (io.ReadCloser, error) {
			if openErr != nil {
				return nil, openErr
			}
			return io.NopCloser(strings.NewReader(dump)), nil
		},
		OnCounts: st.SetConnectionCounts,
	})
	now := time.Now()
	if err := rt.Tick(now); err != nil {
		t.Fatal(err)
	}
	_, first := st.SnapshotClientConns()
	if first.IsZero() {
		t.Fatal("successful dump missing timestamp")
	}
	checkPrevious := func() {
		t.Helper()
		clients, updated := st.SnapshotClientConns()
		pools, _ := st.SnapshotPools()
		if !updated.Equal(first) || clients["192.168.1.42"].TotalConns != 1 ||
			pools[0].Members[0].FlowCount != 1 || len(rt.Snapshot()) != 1 {
			t.Fatal("failed dump replaced or refreshed the previous snapshot")
		}
	}

	openErr = context.DeadlineExceeded
	if err := rt.Tick(now.Add(10 * time.Second)); err == nil {
		t.Fatal("expected command error")
	}
	checkPrevious()
	openErr = nil
	dump = row + "ipv4 2 udp 17 30 src=192.168.1.42 dst=bad-address mark=131072\n"
	if err := rt.Tick(now.Add(20 * time.Second)); err == nil || strings.Contains(err.Error(), "src=") || strings.Contains(err.Error(), "bad-address") {
		t.Fatalf("expected parse error without connection data, got %v", err)
	}
	checkPrevious()

	dump = ""
	if err := rt.Tick(now.Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	clients, _ := st.SnapshotClientConns()
	pools, _ := st.SnapshotPools()
	if len(clients) != 0 || pools[0].Members[0].FlowCount != 0 || len(rt.Snapshot()) != 0 {
		t.Fatal("successful empty dump did not clear the previous snapshot")
	}
}

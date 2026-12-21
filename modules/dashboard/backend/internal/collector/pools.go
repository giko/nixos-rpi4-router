package collector

import (
	"context"
	"log/slog"

	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/model"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/sources/poolhealth"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/state"
	"github.com/giko/nixos-rpi4-router/modules/dashboard/backend/internal/topology"
)

// PoolsOpts configures the Pools collector.
type PoolsOpts struct {
	Topology       *topology.Topology
	PoolHealthPath string
	State          *state.State
}

// Pools derives pool state from the topology and pool-health file.
type Pools struct {
	opts PoolsOpts
}

// NewPools creates a Pools collector.
func NewPools(opts PoolsOpts) *Pools {
	return &Pools{opts: opts}
}

func (*Pools) Name() string { return "pools" }
func (*Pools) Tier() Tier   { return Hot }

// Run performs a single collection pass.
func (c *Pools) Run(_ context.Context) error {
	// Read pool-health. On failure preserve the previous snapshot —
	// substituting an empty map would default every member to
	// healthy=true and clear FailsafeDropActive, flipping the report to
	// "healthy" precisely when the health source is broken. Skipping the
	// write leaves the old values (and their updated_at) in place so the
	// handler's staleness check surfaces the error instead of reporting
	// fresh-but-wrong data.
	ph, err := poolhealth.ReadState(c.opts.PoolHealthPath)
	if err != nil {
		slog.Warn("pools: pool-health read failed, keeping previous pool state (will go stale)", "err", err)
		return nil
	}

	// Index tunnel fwmarks from topology for quick lookup.
	fwmarks := make(map[string]string, len(c.opts.Topology.Tunnels))
	for _, tt := range c.opts.Topology.Tunnels {
		fwmarks[tt.Name] = tt.Fwmark
	}

	pools := make([]model.Pool, 0, len(c.opts.Topology.Pools))
	for _, tp := range c.opts.Topology.Pools {
		members := make([]model.PoolMember, 0, len(tp.Members))
		allUnhealthy := true

		for _, name := range tp.Members {
			healthy := true
			if hi, ok := ph.Tunnels[name]; ok {
				healthy = hi.Healthy
			}
			if healthy {
				allUnhealthy = false
			}

			// SnapshotPools fills FlowCount from the latest conntrack dump.
			members = append(members, model.PoolMember{
				Tunnel:  name,
				Fwmark:  fwmarks[name],
				Healthy: healthy,
			})
		}

		// failsafe_drop_active when ALL members are unhealthy.
		// An empty pool has no healthy member, so failsafe is active.
		failsafe := allUnhealthy

		clientIPs := c.opts.Topology.ClientIPsForPool(tp.Name)

		pools = append(pools, model.Pool{
			Name:               tp.Name,
			Members:            members,
			ClientIPs:          clientIPs,
			FailsafeDropActive: failsafe,
		})
	}

	c.opts.State.SetPools(pools)
	return nil
}

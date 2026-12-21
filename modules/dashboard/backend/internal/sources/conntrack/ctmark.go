package conntrack

import (
	"net/netip"
	"strconv"
)

// ClientConnInfo holds per-client connection data derived from conntrack.
type ClientConnInfo struct {
	// TotalConns is the total number of tracked connections for this IP
	// (including mark=0 / WAN connections).
	TotalConns int
	// TunnelConns maps tunnel fwmark (hex) → connection count. Only
	// non-zero marks are included. In a round-robin pool, a single
	// client's connections are spread across all healthy tunnels.
	TunnelConns map[string]int
}

// Counts holds both dashboard summaries for a complete conntrack dump.
// ByMark includes router and transit sessions even when they have no LAN
// endpoint and are therefore absent from the client detail view.
type Counts struct {
	Clients map[string]ClientConnInfo
	ByMark  map[uint32]int
}

func (c Counts) record(origSrc, replySrc netip.Addr, mark uint32) {
	c.ByMark[mark]++

	// Retain the client list's RFC1918 attribution rule, independent of
	// the stricter LAN prefix and DNAT checks for the detail view.
	if !origSrc.Is4() {
		return
	}
	src := origSrc
	if !src.IsPrivate() && replySrc.IsPrivate() {
		src = replySrc
	}
	ip := src.String()
	info := c.Clients[ip]
	info.TotalConns++
	if mark != 0 {
		if info.TunnelConns == nil {
			info.TunnelConns = make(map[string]int)
		}
		info.TunnelConns["0x"+strconv.FormatUint(uint64(mark), 16)]++
	}
	c.Clients[ip] = info
}

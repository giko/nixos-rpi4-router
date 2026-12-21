# nixos-rpi4-router

NixOS modules for turning a Raspberry Pi 4 into a full-featured home router.

## Features

- **WireGuard VPN with policy-based routing** — per-client or per-domain VPN steering via fwmark and ip rules
- **AdGuard Home DNS** — DNS-over-TLS upstreams with DNSSEC, ad blocking, and local rewrites
- **QoS** — CAKE on WAN egress, HTB + fq_codel on ingress (optimized for RPi4 CPU)
- **DHCP** — dnsmasq with static leases and automatic gateway/DNS injection
- **UPnP** — miniupnpd with configurable allow/deny rules
- **Performance tuning** — flow offload, RPS, zram swap, CPU governor, kernel sysctl

## Quick Start

Create a `flake.nix` for your router:

```nix
{
  inputs = {
    nixpkgs.url = "github:NixOS/nixpkgs/nixos-26.11";
    rpi4-router.url = "github:giko/nixos-rpi4-router";
  };

  outputs = { nixpkgs, rpi4-router, ... }: {
    nixosConfigurations.router = nixpkgs.lib.nixosSystem {
      system = "aarch64-linux";
      modules = [
        rpi4-router.nixosModules.default
        ./configuration.nix
      ];
    };
  };
}
```

Then write a minimal `configuration.nix`:

```nix
{ config, pkgs, ... }:
{
  router = {
    enable = true;

    lan = {
      interface = "eth0";
      addresses = [{ address = "192.168.1.1"; prefixLength = 24; }];
    };
    wan.interface = "eth1";
  };

  users.users.root.openssh.authorizedKeys.keys = [
    "ssh-ed25519 AAAA..."  # Replace with your key
  ];
  networking.hostName = "router";
  system.stateVersion = "25.11";
}
```

## Upload fairness

Set `router.qos.natAwareUpload = true;` to share WAN upload capacity among
LAN clients by their original IPv4 address, then among each client's flows.
CAKE uses `dual-srchost nat` on WAN egress. If software flow offload is
enabled, only packets arriving on the WAN use the fast path. Uploads follow
normal connection tracking so CAKE can recover each client's pre-NAT address.
This can increase CPU use during uploads. Download shaping and configured
bandwidth limits stay the same.

The option defaults to `false`, keeping `triple-isolate nonat` and both
interfaces eligible for software flow offload.

## LAN receive misses

With packet steering enabled, `router.performance.lanThreadedNapi` follows
`router.performance.threadedNapi` by default. If the LAN interface records
receive misses during bursts, try `router.performance.lanThreadedNapi = false;`.
This runs LAN polling in softirq context and leaves WAN polling and RPS
unchanged. It can increase the load on the CPU handling LAN interrupts.

Compare the change in `/sys/class/net/eth0/statistics/rx_missed_errors`
over similar transfers before and after switching. Substitute your LAN
interface name for `eth0`. Check throughput and per-core CPU use too.

## Deploy

```bash
nixos-rebuild switch —flake .#router —target-host root@192.168.1.1
```

## Examples

See [examples/minimal.nix](examples/minimal.nix) for a complete minimal configuration.

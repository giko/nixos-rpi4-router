#!/usr/bin/env bash
# Evaluate the real NixOS service, then run it against a fake sysfs tree.
# Requires nix-instantiate with <nixpkgs>, bash and jq.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
export FAKE_NET="$tmp/net"

nix-instantiate --eval --strict --json - > "$tmp/scripts.json" <<'NIX'
let
  lib = import <nixpkgs/lib>;
  services = settings: (import <nixpkgs/nixos/lib/eval-config.nix> {
    system = "aarch64-linux";
    modules = [
      ./modules/interfaces.nix
      ./modules/performance.nix
      { options.router.enable = lib.mkEnableOption "router"; }
      {
        system.stateVersion = "26.11";
        router = {
          enable = true;
          lan.interface = "br-lan";
          wan.interface = "usb0";
          performance = settings;
        };
      }
    ];
  }).config.systemd.services;
  script = settings: builtins.replaceStrings [ "/sys/class/net" ] [ "$FAKE_NET" ]
    (services settings).packet-steering.script;
in
assert !((services { rps = false; }) ? packet-steering);
{
  defaults = script {};
  lanSoftirq = script { lanThreadedNapi = false; };
  noThreads = script { threadedNapi = false; };
  lanOnly = script { threadedNapi = false; lanThreadedNapi = true; };
}
NIX

for iface in br-lan usb0; do
  for q in rx-0 rx-1; do
    dir="$FAKE_NET/$iface/queues/$q"
    mkdir -p "$dir"
    touch "$dir/rps_cpus" "$dir/rps_flow_cnt"
  done
  echo 0 > "$FAKE_NET/$iface/threaded"
done

check() {
  local mode=$1 lan=$2 wan=$3 q
  jq -er ".$mode" "$tmp/scripts.json" > "$tmp/run"
  grep -Fq '$FAKE_NET/' "$tmp/run"
  if grep -q '/sys/' "$tmp/run"; then exit 1; fi
  bash -eu "$tmp/run"
  [[ $(<"$FAKE_NET/br-lan/threaded") == "$lan" ]]
  [[ $(<"$FAKE_NET/usb0/threaded") == "$wan" ]]
  for q in "$FAKE_NET"/*/queues/rx-*; do
    [[ $(<"$q/rps_cpus") == e && $(<"$q/rps_flow_cnt") == 4096 ]]
  done
}

# Reuse the tree so switching to false must actively undo the previous mode.
check defaults 1 1
check lanSoftirq 0 1
check defaults 1 1
check noThreads 0 0
check lanOnly 1 0

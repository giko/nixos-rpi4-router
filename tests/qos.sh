#!/usr/bin/env bash
# Requires nix-instantiate with <nixpkgs>, Bash, jq and awk. No root or network needed.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Evaluate the real services. Replace the watchdog's absolute systemctl path
# before executing its script, and provide a mock nft below.
nix-instantiate --eval --strict --json - > "$tmp/scripts.json" <<'NIX'
let
  lib = import <nixpkgs/lib>;
  evaluate = withQos: settings: (import <nixpkgs/nixos/lib/eval-config.nix> {
    system = "aarch64-linux";
    modules = [
      ./modules/interfaces.nix
      ./modules/performance.nix
      { options.router.enable = lib.mkEnableOption "router"; }
      {
        system.stateVersion = "26.11";
        router = { enable = true; lan.interface = "lan0"; wan.interface = "wan0"; } // settings;
      }
    ] ++ lib.optional withQos ./modules/qos.nix;
  }).config.systemd;
  default = evaluate true {};
  enabled = evaluate true { qos = { natAwareUpload = true; uploadMbit = 83; downloadMbit = 724; }; };
  noOffload = evaluate true { performance.flowOffload = false; qos.natAwareUpload = true; };
  standalone = evaluate false {};
  cake = systemd: systemd.services.cake-qos.script;
  offload = systemd: systemd.services.flow-offload.script;
  watchdog = systemd: builtins.replaceStrings [ "${systemd.package}/bin/systemctl" ]
    [ "record_systemctl" ] systemd.services.flow-offload-ensure.script;
in
assert lib.hasInfix "dev wan0 root cake triple-isolate nonat" (cake default);
assert lib.hasInfix "devices = { lan0, wan0 }" (offload default);
assert offload standalone == offload default;
assert lib.hasInfix "dev wan0 root cake dual-srchost nat" (cake enabled);
assert lib.hasInfix "bandwidth 83mbit overhead 44 mpu 84 noatm" (cake enabled);
assert lib.hasInfix "dev ifb4wan0 parent 1: classid 1:1 htb rate 724mbit" (cake enabled);
assert lib.hasInfix "dev ifb4wan0 parent 1:1 fq_codel" (cake enabled);
assert lib.hasInfix "dev lan0 root mq" (cake enabled);
assert lib.hasInfix "devices = { wan0 }; counter;" (offload enabled);
assert lib.hasInfix "dev wan0 root cake dual-srchost nat" (cake noOffload);
assert !(noOffload.services ? flow-offload);
assert !(noOffload.timers ? flow-offload-ensure);
{ default = watchdog default; enabled = watchdog enabled; }
NIX

nft() {
  case $* in
    '-a list chain inet filter forward')
      echo 'ip protocol { tcp, udp } ct state established flow add @f comment "flow-offload-oneshot-owned" # handle 35'
      echo 'ct state established,related accept # handle 18' ;;
    '-j list flowtable inet filter f')
      [[ $devices != missing ]] || return 1
      printf '{"nftables":[{"metainfo":{}},{"flowtable":{"dev":%s}}]}\n' "$devices" ;;
    *) return 1 ;;
  esac
}

record_systemctl() {
  [[ $* == 'restart flow-offload.service' ]]
  restarted=yes
}

check() {
  local mode=$1 devices=$2 expected=$3 restarted=no
  jq -er ".$mode" "$tmp/scripts.json" > "$tmp/watchdog"
  grep -q 'record_systemctl restart' "$tmp/watchdog"
  # shellcheck source=/dev/null
  source "$tmp/watchdog" >/dev/null
  if [[ $restarted != "$expected" ]]; then
    echo "Unexpected watchdog result for $mode and $devices (restart=$restarted)" >&2
    exit 1
  fi
}

check default '["wan0","lan0"]' no
check default '"wan0"' yes
check enabled '"wan0"' no
check enabled '["wan0"]' no
check enabled '["lan0","wan0"]' yes
check enabled '"lan0"' yes
check enabled missing yes

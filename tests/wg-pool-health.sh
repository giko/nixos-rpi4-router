#!/usr/bin/env bash
# Run with Bash 4.4+ and jq. No Nix, network or root privileges required.
set -euo pipefail
cd "$(dirname "$0")/.."
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Render only the watchdog's three Nix constants, using two overlapping pools.
sed -n '/systemd.services.wg-pool-health =/,$p' modules/pbr.nix |
  sed -n "/^ *script = ''$/,/^ *'';$/p" |
  sed -e '1d;$d' -e "s/''[$]/$/g" \
      -e 's|${poolTunnelOrderStr}|wg_a wg_b wg_c|' \
      -e 's|${poolTunnelFwmarksStr}|[wg_a]=0x20000 [wg_b]=0x30000 [wg_c]=0x40000|' \
      -e 's@${poolEntriesStr}@"192.0.2.1|wg_c,wg_b,wg_a" "192.0.2.2|wg_b"@' \
      -e 's|STATE_DIR=/run/wg-pool-health|STATE_DIR="$PWD"|' > "$tmp/watchdog"
cd "$tmp"
grep -Fq 'STATE_DIR="$PWD"' watchdog

# Each --next must carry its own interface binding, timeout, output and label.
{
  printf '%s\n' --disable --parallel --parallel-immediate --parallel-max 4
  for iface in wg_a wg_b wg_c; do
    if [[ $iface != wg_a ]]; then printf '%s\n' --next; fi
    printf '%s\n' --interface "if!$iface" --max-time 3 --silent --output /dev/null \
      --write-out "$iface %{exitcode}\\n" https://1.1.1.1/
  done
} > expected-args

curl() {
  printf '%s\n' "$@" >> "args.$round"
  case $round in
    1) printf '%s\n' 'wg_c 0' 'wg_b 0' 'wg_a 0' ;;
    2) printf '%s\n' 'wg_b 28' 'wg_a 0' 'wg_c 0' ;; # timeout, process returns 0
    3) printf '%s\n' 'wg_c 0' 'wg_a 0'; return 7 ;; # missing wg_b, others succeed
    4|5) return 28 ;; # no results at all
    6) printf '%s\n' 'wg_b 0' 'wg_c 0' 'wg_a 0' ;;
  esac
}

nft() {
  [[ $# == 2 && $1 == -f && $2 == "$PWD/pool.nft" ]] || return 1
  echo "reload $round"
  cat "$2"
}

sleep() {
  [[ $* == 5 ]]
  diff -u expected-args "args.$round" >&2
  [[ ! -e state.json.tmp && ! -e pool.nft.tmp ]]
  jq -er '.tunnels | to_entries | map("\(.key)=\(.value.healthy)/\(.value.consecutive_failures)") | join(" ")' state.json
  if [[ $round == 6 ]]; then exit 0; fi
  ((++round))
}

round=1
(source ./watchdog) > actual

# Exactly one atomic nft batch at startup and on each membership change.
# The singleton pool must drop while the other pool still has healthy members.
rule='add rule ip mangle pool ct state new ip saddr'
mark='meta mark set numgen inc mod'
all="$rule { 192.0.2.1 } $mark 3 map { 0 : 0x40000, 1 : 0x30000, 2 : 0x20000 }"
single="$rule { 192.0.2.2 } $mark 1 map { 0 : 0x30000 }"
diff -u - actual <<EXPECTED
reload 1
flush chain ip mangle pool
$all
$single
wg_a=true/0 wg_b=true/0 wg_c=true/0
wg_a=true/0 wg_b=true/1 wg_c=true/0
reload 3
flush chain ip mangle pool
$rule { 192.0.2.1 } $mark 2 map { 0 : 0x40000, 1 : 0x20000 }
$rule { 192.0.2.2 } counter drop
wg_a=true/0 wg_b=false/2 wg_c=true/0
wg_a=true/1 wg_b=false/3 wg_c=true/1
reload 5
flush chain ip mangle pool
$rule { 192.0.2.1 } counter drop
$rule { 192.0.2.2 } counter drop
wg_a=false/2 wg_b=false/4 wg_c=false/2
reload 6
flush chain ip mangle pool
$all
$single
wg_a=true/0 wg_b=true/0 wg_c=true/0
EXPECTED

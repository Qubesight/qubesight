#!/bin/bash
# QubeSight ClickHouse start wrapper (2.0.140).
#
# Why: ClickHouse 24.3 reads its memory limit only from cgroup files it can find. On Docker 29 with cgroup v2 it does not find them
# ("Cannot find cgroups v1 or v2 current memory file"), so max_server_memory_usage_to_ram_ratio (0.80, memory.xml) is applied to the HOST
# memory and a heavy query passes the container limit: the kernel kills ClickHouse instead of the query failing with a memory error.
#
# What: this script finds the container memory limit itself and writes an explicit max_server_memory_usage = 80 % of it into
# config.d/zz-qs-memory-limit.xml (sorts after memory.xml), then starts the image's own entrypoint with the original arguments.
# ClickHouse keeps the smaller of the explicit value and ratio x RAM, so a correctly detected limit is never made worse.
#
# Limit source, smallest known value wins (the kernel kills at the smallest one):
#   1. QS_CLICKHOUSE_MEMORY_LIMIT (compose passes CLICKHOUSE_MEMORY: 4G, 4096M, 1.5G or plain bytes)
#   2. cgroup v2 memory.max ("max" = none)   3. cgroup v1 memory.limit_in_bytes (huge value = none)
# No limit known, or limit >= host memory: nothing is written and the ratio rules as before.
# Never fails the start: any problem is one log line and the server starts anyway.
#
# The ratio below is the same number as chlimit.ServerRatio and memory.xml (a Go test keeps the three equal).

QS_RATIO_PERCENT=80

CONFIG_D="${QS_CH_CONFIG_D:-/etc/clickhouse-server/config.d}"
OUT="$CONFIG_D/zz-qs-memory-limit.xml"
CG_ROOT="${QS_CGROUP_ROOT:-/sys/fs/cgroup}"
MEMINFO="${QS_MEMINFO:-/proc/meminfo}"

log() { echo "qs-clickhouse-start: $*" >&2; }

# to_bytes <text>: 4G, 4096M, 1.5G, 512m, 2GiB, 1073741824 -> bytes; empty output when it cannot be read.
to_bytes() {
  local s="${1//[[:space:]]/}" unit mult int frac pad
  if [[ ! "$s" =~ ^([0-9]+)(\.([0-9]+))?([kKmMgGtT]?)([iI]?[bB]?)$ ]]; then return 1; fi
  int="${BASH_REMATCH[1]}"; frac="${BASH_REMATCH[3]}"; unit="${BASH_REMATCH[4]}"
  if [ -n "$frac" ] && [ -z "$unit" ]; then return 1; fi
  case "$unit" in
    k|K) mult=1024 ;;
    m|M) mult=$((1024 * 1024)) ;;
    g|G) mult=$((1024 * 1024 * 1024)) ;;
    t|T) mult=$((1024 * 1024 * 1024 * 1024)) ;;
    *) mult=1 ;;
  esac
  frac="${frac:0:6}"
  [ -n "$frac" ] || frac=0
  pad=1
  local i
  [ "$frac" = 0 ] || for ((i = 0; i < ${#frac}; i++)); do pad=$((pad * 10)); done
  echo $((10#$int * mult + 10#$frac * mult / pad))
}

read_file() { [ -r "$1" ] && tr -d '[:space:]' <"$1" 2>/dev/null; }

best=0
consider() { # consider <bytes>: keep the smallest positive value
  local v="$1"
  [[ "$v" =~ ^[0-9]+$ ]] || return 0
  [ "$v" -gt 0 ] || return 0
  if [ "$best" -eq 0 ] || [ "$v" -lt "$best" ]; then best="$v"; fi
}

main() {
  local envv v2 v1 host_kb host
  envv="${QS_CLICKHOUSE_MEMORY_LIMIT:-}"
  if [ -n "$envv" ]; then
    v="$(to_bytes "$envv")" && consider "$v" || log "QS_CLICKHOUSE_MEMORY_LIMIT='$envv' is not a size, ignored"
  fi
  v2="$(read_file "$CG_ROOT/memory.max")"
  [ "$v2" = "max" ] || consider "$v2"
  v1="$(read_file "$CG_ROOT/memory/memory.limit_in_bytes")"
  # cgroup v1 "no limit" is a number near 2^63; nothing real is above 2^50 (1 PiB).
  if [[ "$v1" =~ ^[0-9]+$ ]] && [ "${#v1}" -le 15 ]; then consider "$v1"; fi

  if [ "$best" -eq 0 ]; then
    log "no memory limit found, max_server_memory_usage_to_ram_ratio of memory.xml applies"
    return 0
  fi
  host_kb=""
  while read -r k val _; do [ "$k" = "MemTotal:" ] && { host_kb="$val"; break; }; done <"$MEMINFO" 2>/dev/null
  if [[ "$host_kb" =~ ^[0-9]+$ ]] && [ "$host_kb" -gt 0 ]; then
    host=$((host_kb * 1024))
    if [ "$best" -ge "$host" ]; then
      log "memory limit $best bytes is not below host memory $host bytes, nothing to write"
      return 0
    fi
  fi
  local ceil=$((best * QS_RATIO_PERCENT / 100))
  local tmp="$OUT.tmp.$$"
  if { printf '<clickhouse>\n    <max_server_memory_usage>%s</max_server_memory_usage>\n    <!-- the limit the ceiling was derived from; the control plane reads it (system.macros) to judge the ceiling -->\n    <macros><qs_memory_limit>%s</qs_memory_limit></macros>\n</clickhouse>\n' "$ceil" "$best" >"$tmp" && chmod 644 "$tmp" && mv -f "$tmp" "$OUT"; } 2>/dev/null; then
    log "container memory limit $best bytes: max_server_memory_usage set to $ceil bytes ($QS_RATIO_PERCENT %)"
  else
    rm -f "$tmp" 2>/dev/null
    log "WARNING: cannot write $OUT, ClickHouse starts without the explicit memory ceiling"
  fi
}

# A previous start may have left a file for an older limit: remove it so the file always reflects this start.
rm -f "$OUT" 2>/dev/null
main || log "WARNING: memory limit detection failed, starting anyway"

if [ -n "${QS_SOURCE_ONLY:-}" ]; then return 0 2>/dev/null || exit 0; fi
exec "${QS_CH_ENTRYPOINT:-/entrypoint.sh}" "$@"

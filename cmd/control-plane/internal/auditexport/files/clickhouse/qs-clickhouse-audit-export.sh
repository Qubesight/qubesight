#!/usr/bin/env bash
# QubeSight ClickHouse audit export job.
#
# ClickHouse has no audit log of its own: the audit trail is system.query_log (statements) and system.session_log (logins/logouts). This job runs ON
# the ClickHouse host (cron / systemd timer, every minute), appends NEW rows as one JSON object per line (ClickHouse's own column names) to a local
# file, and Filebeat ships that file to QubeSight. QubeSight recognises the rows by their keys; nothing has to be taught.
#
#   system.query_log   : only finish/exception rows (QueryFinish, ExceptionBeforeStart, ExceptionWhileProcessing) - ONE row per statement. QueryStart
#                        rows are not exported (they duplicate the finish row and carry no result/error).
#   system.session_log : LoginSuccess, LoginFailure, Logout.
#
# Time: event_time_microseconds is exported as UTC epoch microseconds (no time-zone ambiguity).
# Cursor: per table, the last exported (event_time_microseconds, query_id | auth_id). A row is exported only when it is older than HORIZON seconds
#         (default 15 > the 7.5 s system-log flush interval), so a row that is flushed late is never skipped. The state file is written AFTER the
#         output file has been appended and synced: a crash between the two repeats at most one batch on the next run (at-least-once). Repeated rows
#         are identical JSON lines, which QubeSight stores once (event identity = hash of the line). The start cursor is written on the very first
#         run even when nothing is exported yet.
# Own queries/logins: the job runs with log_comment = 'qs-audit-export' (its query_log rows are excluded, the parser drops them too) and its own
#         account's session_log rows are excluded.
#
# Environment (all optional except the account):
#   QS_CH_CLIENT        client command, default "clickhouse-client" (e.g. "docker exec -i clickhouse clickhouse-client")
#   QS_CH_HOST/PORT     default: client defaults (localhost:9000);  QS_CH_SECURE=1 adds --secure
#   QS_CH_USER          account (default "qs_audit");  QS_CH_PASSWORD_FILE  file holding the password (mode 600)
#   QS_OUT_FILE         default /var/log/qubesight/clickhouse-audit.jsonl
#   QS_STATE_DIR        default /var/lib/qubesight-audit-export
#   QS_BATCH_ROWS       rows per query, default 20000
#   QS_HORIZON_SECONDS  default 15
#   QS_INITIAL_LOOKBACK_SECONDS  where to start when there is no state yet: 0 = from now (default); N = N seconds back
#   QS_FLUSH_LOGS=1     run SYSTEM FLUSH LOGS first (the account then needs that privilege; default off = SELECT only)
# Exit codes: 0 ok (nothing to export is ok); 1 bad configuration; 2 ClickHouse error (no cursor moved); 3 cannot write output/state; 4 another run is active.
set -u
set -o pipefail

CLIENT=${QS_CH_CLIENT:-clickhouse-client}
CH_USER=${QS_CH_USER:-qs_audit}
OUT=${QS_OUT_FILE:-/var/log/qubesight/clickhouse-audit.jsonl}
STATE=${QS_STATE_DIR:-/var/lib/qubesight-audit-export}
BATCH=${QS_BATCH_ROWS:-20000}
HORIZON=${QS_HORIZON_SECONDS:-15}
LOOKBACK=${QS_INITIAL_LOOKBACK_SECONDS:-0}

case $BATCH$HORIZON$LOOKBACK in *[!0-9]*) echo "qs-ch-export: numeric setting expected" >&2; exit 1 ;; esac
mkdir -p "$STATE" "$(dirname "$OUT")" 2>/dev/null || { echo "qs-ch-export: cannot create $STATE or $(dirname "$OUT")" >&2; exit 3; }

# single run at a time
exec 9>"$STATE/lock" || exit 3
if command -v flock >/dev/null 2>&1; then flock -n 9 || { echo "qs-ch-export: another run is active" >&2; exit 4; }; fi

rm -f "$STATE"/batch.* 2>/dev/null   # spool files left by a killed run (we hold the lock)

args=(--user "$CH_USER" --log_comment=qs-audit-export)
[ -n "${QS_CH_HOST:-}" ] && args+=(--host "$QS_CH_HOST")
[ -n "${QS_CH_PORT:-}" ] && args+=(--port "$QS_CH_PORT")
[ "${QS_CH_SECURE:-0}" = 1 ] && args+=(--secure)
if [ -n "${QS_CH_PASSWORD_FILE:-}" ]; then
  [ -r "$QS_CH_PASSWORD_FILE" ] || { echo "qs-ch-export: cannot read $QS_CH_PASSWORD_FILE" >&2; exit 1; }
  CLICKHOUSE_PASSWORD=$(cat "$QS_CH_PASSWORD_FILE"); export CLICKHOUSE_PASSWORD
fi
# shellcheck disable=SC2206
CLIENT_ARR=($CLIENT)
# a client inside docker does not see the host environment: pass the password with -e when the command starts with "docker exec"
if [ "${CLIENT_ARR[0]:-}" = docker ] && [ "${CLIENT_ARR[1]:-}" = exec ] && [ -n "${CLICKHOUSE_PASSWORD:-}" ]; then
  CLIENT_ARR=("${CLIENT_ARR[0]}" "${CLIENT_ARR[1]}" -e CLICKHOUSE_PASSWORD "${CLIENT_ARR[@]:2}")
fi
run_ch() { "${CLIENT_ARR[@]}" "${args[@]}" "$@"; }

if [ "${QS_FLUSH_LOGS:-0}" = 1 ]; then
  run_ch --query "SYSTEM FLUSH LOGS" >/dev/null 2>&1 || echo "qs-ch-export: SYSTEM FLUSH LOGS not permitted, continuing (horizon applies)" >&2
fi

now_us() { date -u +%s%6N 2>/dev/null | grep -E '^[0-9]{16}$' || echo "$(date -u +%s)000000"; }

# export_source <name> <state-file-name> <sql-with-{cur:Int64}-{cid:String}-{hz:Int64}-{lim:UInt32}>
export_source() {
  local name=$1 sf="$STATE/$1.cursor" sql=$2 cur cid tmp n last total=0
  if [ -s "$sf" ]; then
    read -r cur cid < "$sf" || true
    case ${cur:-x} in *[!0-9]*|'') echo "qs-ch-export: bad state file $sf" >&2; return 1 ;; esac
    cid=${cid:-}
  else
    cur=$(( $(now_us) - LOOKBACK * 1000000 )); cid=""
    # first run: persist the start cursor NOW, even if no row is exported (otherwise every minute starts at "now" again and a row that is
    # older than the horizon is never exported)
    printf '%s %s\n' "$cur" "$cid" > "$sf.tmp" && mv "$sf.tmp" "$sf" || return 3
  fi
  tmp=$(mktemp "$STATE/batch.XXXXXX") || return 3
  while :; do
    : > "$tmp"
    run_ch --param_cur="$cur" --param_cid="$cid" --param_self="$CH_USER" --param_hz="$HORIZON" --param_lim="$BATCH" --query "$sql" > "$tmp" || { rm -f "$tmp"; return 2; }
    n=$(wc -l < "$tmp" | tr -d ' ')
    [ "$n" -eq 0 ] && break
    # a complete last line is required (a killed client could leave a partial line)
    if [ -n "$(tail -c1 "$tmp")" ]; then sed -i '$ d' "$tmp"; n=$((n)); fi
    last=$(tail -n1 "$tmp")
    # the output file must end with a newline before we append (earlier crash)
    if [ -s "$OUT" ] && [ -n "$(tail -c1 "$OUT")" ]; then echo >> "$OUT" || { rm -f "$tmp"; return 3; }; fi
    cat "$tmp" >> "$OUT" || { rm -f "$tmp"; return 3; }
    sync "$OUT" 2>/dev/null || true
    cur=$(printf '%s' "$last" | sed -E 's/.*"event_time_microseconds":"?([0-9]+)"?.*/\1/')
    cid=$(printf '%s' "$last" | sed -nE "s/.*\"$3\":\"([A-Za-z0-9._:-]*)\".*/\1/p")
    printf '%s %s\n' "$cur" "$cid" > "$sf.tmp" && mv "$sf.tmp" "$sf" || { rm -f "$tmp"; return 3; }
    total=$((total + n))
    [ "$n" -lt "$BATCH" ] && break
  done
  rm -f "$tmp"
  echo "qs-ch-export: $name exported $total row(s)" >&2
  return 0
}

QSQL="SELECT hostname, type, qs_ts AS event_time_microseconds, query_id, initial_query_id, is_initial_query, user, initial_user, address, port,
 current_database, query, query_kind, databases, tables, exception_code, exception, read_rows, written_rows, result_rows, query_duration_ms,
 interface, client_hostname, client_name, log_comment
FROM (SELECT hostname, toString(type) AS type, toUnixTimestamp64Micro(event_time_microseconds) AS qs_ts, query_id, initial_query_id, is_initial_query,
   user, initial_user, toString(address) AS address, port, current_database, query, query_kind, databases, tables, exception_code, exception,
   read_rows, written_rows, result_rows, query_duration_ms, interface, client_hostname, client_name, log_comment
  FROM system.query_log
  WHERE event_date >= toDate(fromUnixTimestamp64Micro({cur:Int64})) - 1
    AND type != 'QueryStart' AND log_comment NOT LIKE 'qs-audit-export%')
WHERE (qs_ts, query_id) > ({cur:Int64}, {cid:String}) AND qs_ts <= toUnixTimestamp64Micro(now64(6)) - {hz:Int64} * 1000000
ORDER BY qs_ts, query_id LIMIT {lim:UInt32} FORMAT JSONEachRow"

SSQL="SELECT hostname, type, qs_ts AS event_time_microseconds, auth_id, session_id, user, auth_type, client_address, client_port, interface,
 client_hostname, client_name, failure_reason
FROM (SELECT hostname, toString(type) AS type, toUnixTimestamp64Micro(event_time_microseconds) AS qs_ts, toString(auth_id) AS auth_id, session_id, user,
   toString(auth_type) AS auth_type, toString(client_address) AS client_address, client_port, interface, client_hostname, client_name, failure_reason
  FROM system.session_log
  WHERE event_date >= toDate(fromUnixTimestamp64Micro({cur:Int64})) - 1 AND user != {self:String})
WHERE (qs_ts, auth_id) > ({cur:Int64}, {cid:String}) AND qs_ts <= toUnixTimestamp64Micro(now64(6)) - {hz:Int64} * 1000000
ORDER BY qs_ts, auth_id LIMIT {lim:UInt32} FORMAT JSONEachRow"

rc=0
export_source query_log "$QSQL" query_id || rc=$?
if [ $rc -eq 0 ] || [ $rc -eq 2 ]; then
  rc2=0
  export_source session_log "$SSQL" auth_id || rc2=$?
  [ $rc2 -ne 0 ] && rc=$rc2
fi
exit $rc

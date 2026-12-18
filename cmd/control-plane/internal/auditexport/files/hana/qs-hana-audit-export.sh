#!/usr/bin/env bash
# QubeSight SAP HANA audit export job (SQL only: no operating-system access to the database host is needed beyond running this script anywhere that
# can reach the SQL port, so it is the supported path for RISE with SAP).
#
# HANA writes its audit trail to ONE target per database (default_audit_trail_type): CSTABLE = the database table SYS.AUDIT_LOG (HANA's default),
# SYSLOGPROTOCOL or CSVTEXTFILE (files/syslog on the HANA host). This job reads the CSTABLE trail with hdbsql and appends every NEW row as ONE JSON
# object per line, with HANA's own column names, to a local file; Filebeat ships that file to QubeSight, which recognises the rows by their keys and
# produces the same events as for the syslog trail.
#
# Account: a dedicated user holding ONLY the system privilege AUDIT OPERATOR (without it SYS.AUDIT_LOG is silently empty, no error):
#   CREATE USER QS_AUDIT PASSWORD "<password>" NO FORCE_FIRST_PASSWORD_CHANGE;  GRANT AUDIT OPERATOR TO QS_AUDIT;
#
# Row identity / cursor (proved on a real HANA 2.00.088): SYS.AUDIT_LOG has no unique key. TIMESTAMP (100 ns) alone is NOT unique (a failed login is written
# twice, an UPDATE writes a DML and a SELECT record, DROP USER writes two records, all with the same TIMESTAMP). Rows with the same TIMESTAMP are numbered
# 1..n by a fixed total order over all columns (QS_ROW_ORDINAL); (TIMESTAMP, QS_ROW_ORDINAL) is unique and the cursor. A row is exported only when it is older
# than QS_HORIZON_SECONDS (default 15), so a row that becomes visible late is not skipped. The cursor is the larger of (a) the state file and (b) the last
# COMPLETE line of the output file: a run killed at any point (even between append and state write) resumes exactly after the last complete line (a partial
# trailing line is cut off first). QS_OVERLAP_SECONDS (default 0) re-exports that many seconds before the cursor; QubeSight stores every row once (its event
# identity is host + port + TIMESTAMP + QS_ROW_ORDINAL), so an overlap or a repeated line never creates a second event.
# Time: TIMESTAMP is HANA's host-LOCAL time; every row carries QS_UTC_OFFSET_SECONDS (HANA's own local-minus-UTC at query time) so QubeSight stores the true UTC time.
#
# Environment:
#   QS_HANA_HDBSQL          hdbsql command (default "hdbsql"; e.g. /usr/sap/hdbclient/hdbsql)
#   QS_HANA_HOST            host:port of the SQL port (hdbsql -n); tenant SQL port of a RISE system: see your SAP service portal
#   QS_HANA_DB              tenant database name (hdbsql -d); needed with a SYSTEMDB-style port
#   QS_HANA_USERSTORE_KEY   hdbuserstore key (hdbsql -U): preferred, nothing secret in the environment
#   QS_HANA_USER            user (default QS_AUDIT);  QS_HANA_PASSWORD_FILE  file holding the password (mode 600; passed to hdbsql on stdin, never on the command line)
#   QS_HANA_TLS=1           hdbsql -e (encrypted connection); QS_HANA_EXTRA  further hdbsql options
#   QS_HANA_EXCLUDE_USER    user whose own SELECT/CONNECT rows are not exported (default: QS_HANA_USER; set it when you use QS_HANA_USERSTORE_KEY)
#   QS_OUT_FILE             default /var/log/qubesight/hana-audit.jsonl
#   QS_STATE_DIR            default /var/lib/qubesight-audit-export
#   QS_BATCH_ROWS           rows per query (default 2000)
#   QS_HORIZON_SECONDS      default 15
#   QS_OVERLAP_SECONDS      default 0
#   QS_SPAN_SECONDS         longest time range read per query while catching up (default 3600)
#   QS_START_FROM           first run only: now (default) | oldest | "YYYY-MM-DD HH:MM:SS" (HANA local time) | -N (N seconds back)
# Rotation: rotate QS_OUT_FILE with logrotate in "create" mode (not copytruncate), e.g.
#   /var/log/qubesight/hana-audit.jsonl { daily rotate 14 compress delaycompress missingok notifempty create 0640 }   (Filebeat follows the renamed file)
# Exit codes: 0 ok (nothing to export is ok); 1 bad configuration; 2 HANA/hdbsql error (cursor not moved); 3 cannot write output/state; 4 another run is active;
#             5 malformed row received (cursor not moved).
set -u
set -o pipefail
export LC_ALL=C

HDBSQL=${QS_HANA_HDBSQL:-hdbsql}
HUSER=${QS_HANA_USER:-QS_AUDIT}
OUT=${QS_OUT_FILE:-/var/log/qubesight/hana-audit.jsonl}
STATE=${QS_STATE_DIR:-/var/lib/qubesight-audit-export}
BATCH=${QS_BATCH_ROWS:-2000}
HORIZON=${QS_HORIZON_SECONDS:-15}
OVERLAP=${QS_OVERLAP_SECONDS:-0}
SPAN=${QS_SPAN_SECONDS:-3600}
START=${QS_START_FROM:-now}
FMT='YYYY-MM-DD HH24:MI:SS.FF7'
XUSER=${QS_HANA_EXCLUDE_USER:-$HUSER}   # the job's own reads and logins are not exported (they would feed back every run)
TSRE='^[0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{7}$'

die() { echo "qs-hana-export: $2" >&2; exit "$1"; }
case $BATCH$HORIZON$OVERLAP$SPAN in *[!0-9]*|'') die 1 "numeric setting expected" ;; esac
case $XUSER in *[!A-Za-z0-9_]*) die 1 "QS_HANA_USER / QS_HANA_EXCLUDE_USER may only contain letters, digits and _" ;; esac
[ -n "${QS_HANA_HOST:-}${QS_HANA_USERSTORE_KEY:-}" ] || die 1 "set QS_HANA_HOST (host:port) or QS_HANA_USERSTORE_KEY"
mkdir -p "$STATE" "$(dirname "$OUT")" 2>/dev/null || die 3 "cannot create the state directory $STATE or the output directory $(dirname "$OUT"): create both owned by the user running this job, or set QS_STATE_DIR and QS_OUT_FILE to paths that user can write"

# one run at a time
exec 9>"$STATE/hana.lock" || die 3 "cannot open lock"
if command -v flock >/dev/null 2>&1; then flock -n 9 || die 4 "another run is active"; fi
rm -f "$STATE"/hana-batch.* 2>/dev/null   # spool files of a killed run (we hold the lock)

# hdbsql command line. Output: -a no headers, -x quiet, -j no paging, -m multi-line input, -b huge (long values are not cut), UTF-8 results.
# shellcheck disable=SC2206
HDB=($HDBSQL)
args=(-quiet -m -a -x -j -b 100000000 -resultencoding UTF8 -E 9)
[ -n "${QS_HANA_HOST:-}" ] && args+=(-n "$QS_HANA_HOST")
[ -n "${QS_HANA_DB:-}" ] && args+=(-d "$QS_HANA_DB")
[ "${QS_HANA_TLS:-0}" = 1 ] && args+=(-e)
if [ -n "${QS_HANA_USERSTORE_KEY:-}" ]; then
  args+=(-U "$QS_HANA_USERSTORE_KEY")
  PWFEED=
else
  args+=(-u "$HUSER")
  PWFEED=
  if [ -n "${QS_HANA_PASSWORD_FILE:-}" ]; then
    [ -r "$QS_HANA_PASSWORD_FILE" ] || die 1 "cannot read $QS_HANA_PASSWORD_FILE"
    args+=(-stdin)
    PWFEED=1
  fi
fi
# shellcheck disable=SC2206
[ -n "${QS_HANA_EXTRA:-}" ] && args+=($QS_HANA_EXTRA)

# hana_sql <sql-file>: runs the statements of the file; the password (when used) goes through hdbsql's -stdin, not the command line.
hana_sql() {
  if [ -n "$PWFEED" ]; then
    { printf -- '-p %s\n' "$(cat "$QS_HANA_PASSWORD_FILE")"; } | "${HDB[@]}" "${args[@]}" -I "$1"
  else
    "${HDB[@]}" "${args[@]}" -I "$1" < /dev/null
  fi
}

# one JSON line per row: hdbsql prints the value as "..." with \" and \\ escaped; undo exactly that (a JSON backslash sequence is unaffected).
unquote() { sed -e 's/^"//' -e 's/"$//' -e 's/\\\\/\x01/g' -e 's/\\"/"/g' -e 's/\x01/\\/g'; }

sqlf=$(mktemp "$STATE/hana-sql.XXXXXX") || die 3 "cannot create temp file"
cleanup() { rm -f "$sqlf" "$STATE"/hana-batch.* 2>/dev/null; }
trap cleanup EXIT

# scalar <sql>: first column of the first row, unquoted.
scalar() {
  printf '%s;\n' "$1" > "$sqlf"
  local o; o=$(hana_sql "$sqlf" 2>&1) || { echo "qs-hana-export: hdbsql failed: $(printf '%s' "$o" | head -c 300)" >&2; return 2; }
  printf '%s' "$o" | head -n1 | sed -e 's/^"//' -e 's/".*$//'
}

# --- cursor -------------------------------------------------------------------------------------------------------------------------------
sf="$STATE/hana.cursor"
cur_ts=""; cur_ord=0
if [ -s "$sf" ]; then
  IFS='|' read -r cur_ts cur_ord < "$sf" || true
  [[ $cur_ts =~ $TSRE ]] && [[ ${cur_ord:-x} =~ ^[0-9]+$ ]] || die 1 "bad state file $sf"
fi
# the output file's last complete line is the truth after a crash: cut a partial trailing line, then take the larger cursor
if [ -s "$OUT" ] && [ -n "$(tail -c1 "$OUT")" ]; then
  sz=$(wc -c < "$OUT"); last=$(tail -n1 "$OUT" | wc -c)
  truncate -s $((sz - last)) "$OUT" 2>/dev/null || die 3 "cannot repair $OUT"
fi
if [ -s "$OUT" ]; then
  tl=$(tail -n1 "$OUT")
  t_ts=$(printf '%s' "$tl" | sed -nE 's/.*"TIMESTAMP":"([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{7})".*/\1/p')
  t_ord=$(printf '%s' "$tl" | sed -nE 's/.*"QS_ROW_ORDINAL":([0-9]+).*/\1/p')
  if [[ $t_ts =~ $TSRE ]] && [[ ${t_ord:-x} =~ ^[0-9]+$ ]]; then
    if [ -z "$cur_ts" ] || [[ $t_ts > $cur_ts ]] || { [ "$t_ts" = "$cur_ts" ] && [ "$t_ord" -gt "$cur_ord" ]; }; then cur_ts=$t_ts; cur_ord=$t_ord; fi
  fi
fi
save_cursor() { printf '%s|%s\n' "$1" "$2" > "$sf.tmp" && mv "$sf.tmp" "$sf" || die 3 "cannot write $sf"; }

if [ -z "$cur_ts" ]; then
  case $START in
    now) cur_ts=$(scalar "SELECT TO_VARCHAR(CURRENT_TIMESTAMP, '$FMT') FROM DUMMY") || die 2 "cannot read HANA time" ;;
    oldest) cur_ts=$(scalar "SELECT TO_VARCHAR(MIN(TIMESTAMP), '$FMT') FROM SYS.AUDIT_LOG") || die 2 "cannot read SYS.AUDIT_LOG"
            [ -n "$cur_ts" ] || cur_ts=$(scalar "SELECT TO_VARCHAR(CURRENT_TIMESTAMP, '$FMT') FROM DUMMY") ;;
    -[0-9]*) cur_ts=$(scalar "SELECT TO_VARCHAR(ADD_SECONDS(CURRENT_TIMESTAMP, $START), '$FMT') FROM DUMMY") || die 2 "cannot read HANA time" ;;
    [0-9][0-9][0-9][0-9]-*) s=$START; [[ $s == *.* ]] || s="$s.0"; cur_ts=$(scalar "SELECT TO_VARCHAR(TO_TIMESTAMP('$s', 'YYYY-MM-DD HH24:MI:SS.FF7'), '$FMT') FROM DUMMY") || die 1 "bad QS_START_FROM" ;;
    *) die 1 "bad QS_START_FROM" ;;
  esac
  [[ $cur_ts =~ $TSRE ]] || die 2 "unexpected start timestamp '$cur_ts' (does the user hold AUDIT OPERATOR and can it connect?)"
  cur_ord=0
  save_cursor "$cur_ts" "$cur_ord"   # first run: persist the start NOW, even when nothing is exported yet
fi

[ -n "$cur_ts" ] && [ ! -s "$sf" ] && save_cursor "$cur_ts" "$cur_ord"   # state file lost: restore it from the output file

# --- export loop ----------------------------------------------------------------------------------------------------------------------------
build_sql() { # $1 from-ts (exclusive/ordinal rule), $2 from-ord, $3 read-from (overlap), $4 upper bound (exclusive), $5 horizon
  cat <<EOF
SELECT (SELECT TO_VARCHAR(q.TIMESTAMP, '$FMT') AS TIMESTAMP, q.QS_ORD AS QS_ROW_ORDINAL, q.HOST, q.PORT, q.SERVICE_NAME, q.CONNECTION_ID, q.CLIENT_HOST, q.CLIENT_IP, q.CLIENT_PID, q.CLIENT_PORT, q.USER_NAME, q.STATEMENT_USER_NAME, q.APPLICATION_NAME, q.APPLICATION_USER_NAME, q.XS_APPLICATION_USER_NAME, q.AUDIT_POLICY_NAME, q.EVENT_STATUS, q.EVENT_LEVEL, q.EVENT_ACTION, q.SCHEMA_NAME, q.OBJECT_NAME, q.PRIVILEGE_NAME, q.ROLE_SCHEMA_NAME, q.ROLE_NAME, q.GRANTEE_SCHEMA_NAME, q.GRANTEE, q.GRANTABLE, q.FILE_NAME, q.SECTION, q."KEY", q.PREV_VALUE, q."VALUE", q.STATEMENT_STRING, q."COMMENT", q.ORIGIN_DATABASE_NAME, q.ORIGIN_USER_NAME, BINTOHEX(q.PASSPORT_ROOTCONTEXT_ID) AS PASSPORT_ROOTCONTEXT_ID, q.PASSPORT_TRANSACTION_ID, BINTOHEX(q.PASSPORT_CONNECTION_ID) AS PASSPORT_CONNECTION_ID, (SELECT DATABASE_NAME FROM SYS.M_DATABASE) AS QS_DATABASE_NAME, (SELECT SYSTEM_ID FROM SYS.M_DATABASE) AS QS_SYSTEM_ID, SECONDS_BETWEEN(CURRENT_UTCTIMESTAMP, CURRENT_TIMESTAMP) AS QS_UTC_OFFSET_SECONDS FROM DUMMY FOR JSON ('arraywrap'='no')) AS J
FROM (SELECT a.*, ROW_NUMBER() OVER (PARTITION BY a.TIMESTAMP ORDER BY a.CONNECTION_ID, a.AUDIT_POLICY_NAME, a.EVENT_ACTION, a.EVENT_STATUS, a.EVENT_LEVEL, a.USER_NAME, a.SCHEMA_NAME, a.OBJECT_NAME, a.GRANTEE, a.ROLE_NAME, a.PRIVILEGE_NAME, a."KEY", a."VALUE", a.PREV_VALUE, a."COMMENT", HASH_SHA256(TO_BINARY(a.STATEMENT_STRING))) AS QS_ORD
      FROM SYS.AUDIT_LOG a WHERE a.TIMESTAMP >= TO_TIMESTAMP('$3', '$FMT') AND a.TIMESTAMP < TO_TIMESTAMP('$4', '$FMT') AND a.TIMESTAMP <= TO_TIMESTAMP('$5', '$FMT') AND (a.USER_NAME IS NULL OR a.USER_NAME <> '$XUSER' OR a.EVENT_ACTION NOT IN ('SELECT', 'CONNECT', 'VALIDATE USER'))) q
WHERE (q.TIMESTAMP > TO_TIMESTAMP('$1', '$FMT') OR (q.TIMESTAMP = TO_TIMESTAMP('$1', '$FMT') AND q.QS_ORD > $2))
ORDER BY q.TIMESTAMP, q.QS_ORD LIMIT $BATCH;
EOF
}

total=0
tmp=$(mktemp "$STATE/hana-batch.XXXXXX") || die 3 "cannot create spool file"
first_pass=1
while :; do
  bounds=$(scalar "SELECT TO_VARCHAR(ADD_SECONDS(CURRENT_TIMESTAMP, -$HORIZON), '$FMT') || '|' || TO_VARCHAR(ADD_SECONDS(TO_TIMESTAMP('$cur_ts', '$FMT'), $SPAN), '$FMT') || '|' || TO_VARCHAR(ADD_SECONDS(TO_TIMESTAMP('$cur_ts', '$FMT'), -$OVERLAP), '$FMT') FROM DUMMY") || exit 2
  IFS='|' read -r hz span_end read_from <<< "$bounds"
  [[ $hz =~ $TSRE && $span_end =~ $TSRE && $read_from =~ $TSRE ]] || die 2 "unexpected HANA time answer '$bounds'"
  upper=$span_end
  # the exclusive upper bound is at most one tick above the horizon (the horizon itself is inclusive)
  if [ "$OVERLAP" -gt 0 ]; then build_sql "$read_from" 0 "$read_from" "$upper" "$hz" > "$sqlf"; else build_sql "$cur_ts" "$cur_ord" "$read_from" "$upper" "$hz" > "$sqlf"; fi
  : > "$tmp"
  hana_sql "$sqlf" 2> "$tmp.err" | unquote > "$tmp"; rc=${PIPESTATUS[0]}
  if [ "$rc" -ne 0 ]; then echo "qs-hana-export: hdbsql failed (rc=$rc): $(head -c 400 "$tmp.err")" >&2; rm -f "$tmp" "$tmp.err"; exit 2; fi
  rm -f "$tmp.err"
  n=$(wc -l < "$tmp" | tr -d ' ')
  if [ "$n" -eq 0 ]; then
    # nothing in this span: when the span ended before the horizon, move the cursor to its end and look at the next one
    if [[ $span_end < $hz ]]; then cur_ts=$span_end; cur_ord=0; save_cursor "$cur_ts" "$cur_ord"; continue; fi
    break
  fi
  # every line must be a complete JSON object (a cut line would end elsewhere)
  if ! awk 'BEGIN{ok=1} !/^\{.*\}$/ {ok=0} END{exit ok?0:1}' "$tmp"; then echo "qs-hana-export: malformed row received, cursor not moved" >&2; exit 5; fi
  last=$(tail -n1 "$tmp")
  l_ts=$(printf '%s' "$last" | sed -nE 's/.*"TIMESTAMP":"([0-9]{4}-[0-9]{2}-[0-9]{2} [0-9]{2}:[0-9]{2}:[0-9]{2}\.[0-9]{7})".*/\1/p')
  l_ord=$(printf '%s' "$last" | sed -nE 's/.*"QS_ROW_ORDINAL":([0-9]+).*/\1/p')
  [[ $l_ts =~ $TSRE && ${l_ord:-x} =~ ^[0-9]+$ ]] || { echo "qs-hana-export: row without TIMESTAMP/QS_ROW_ORDINAL" >&2; exit 5; }
  if [ -s "$OUT" ] && [ -n "$(tail -c1 "$OUT")" ]; then echo >> "$OUT" || exit 3; fi
  cat "$tmp" >> "$OUT" || exit 3
  sync "$OUT" 2>/dev/null || true
  cur_ts=$l_ts; cur_ord=$l_ord
  save_cursor "$cur_ts" "$cur_ord"
  total=$((total + n))
  # an overlap re-reads rows already sent; do not loop on them
  [ "$OVERLAP" -gt 0 ] && break
  [ "$n" -lt "$BATCH" ] && { [[ $span_end < $hz ]] || break; }
done
echo "qs-hana-export: exported $total row(s)" >&2
exit 0

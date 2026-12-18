#!/usr/bin/env bash
# QubeSight - SQL Server audit export (Linux / any host with bash + sqlcmd).
#
# Appends new rows of sys.fn_get_audit_file(...) to a local file, one JSON object per line (keys = the audit
# function's column names + action_name). Filebeat ships the file to QubeSight. Run it from cron / a systemd timer
# every minute.
#
# Cursor: "<file_name><TAB><audit_file_offset><TAB><event_time>" of the last exported row. The next run asks SQL Server
# for the rows after that file/offset, so it survives restarts and .sqlaudit rollover. Exactly-once into the output
# file: a batch is first written to a spool file, then appended; a run that was killed in between finishes (or
# completes the partial append) at the start of the next run. If the cursor file has been deleted by audit rollover
# (MAX_ROLLOVER_FILES) the job re-reads from the oldest remaining file and skips rows older than the cursor time; rows
# of the very same instant may then be sent twice (logged as a WARNING).
#
# Supported: SQL Server 2017 or newer for this job (the T-SQL uses STRING_AGG and FOR JSON); a start-up check stops with exit 2 and a
# clear message on an older server (SQL Server 2012-2016 can write the audit; ship it another way, see the guide).
#
# Exit codes: 0 ok (rows or none), 1 SQL Server / sqlcmd error, 2 configuration error or unsupported SQL Server version, 3 another run is active.
#
# Configuration (environment or /etc/qubesight/mssql-audit-export.conf, sourced if it exists):
#   QS_MSSQL_SERVER        sqlcmd -S value                         default: localhost
#   QS_MSSQL_USER          login with VIEW SERVER SECURITY AUDIT  default: qs_audit_reader
#   QS_MSSQL_PASSWORD_FILE file holding that login's password (mode 600)      required
#   QS_MSSQL_AUDIT_GLOB    .sqlaudit path pattern                  default: /var/opt/mssql/audit/*.sqlaudit
#   QS_MSSQL_SQLCMD        sqlcmd binary                           default: sqlcmd from PATH or /opt/mssql-tools18/bin/sqlcmd
#   QS_MSSQL_SQLCMD_OPTS   extra sqlcmd options, e.g. "-C" (trust the server certificate)
#   QS_OUT                 output file                             default: /var/log/qubesight/mssql-audit.jsonl
#   QS_STATE               cursor file                             default: /var/lib/qubesight/mssql-audit.cursor
#   QS_MAX_ROWS            rows per batch (loops until caught up)  default: 20000
#   QS_LAG_SECONDS         leave rows newer than this for the next run default: 5
set -u
[ -f /etc/qubesight/mssql-audit-export.conf ] && . /etc/qubesight/mssql-audit-export.conf
SERVER=${QS_MSSQL_SERVER:-localhost}
USER_=${QS_MSSQL_USER:-qs_audit_reader}
GLOB=${QS_MSSQL_AUDIT_GLOB:-/var/opt/mssql/audit/*.sqlaudit}
OUT=${QS_OUT:-/var/log/qubesight/mssql-audit.jsonl}
STATE=${QS_STATE:-/var/lib/qubesight/mssql-audit.cursor}
MAXROWS=${QS_MAX_ROWS:-20000}
LAG=${QS_LAG_SECONDS:-5}
SQLCMD=${QS_MSSQL_SQLCMD:-$(command -v sqlcmd || echo /opt/mssql-tools18/bin/sqlcmd)}
[ -n "${QS_MSSQL_PASSWORD_FILE:-}" ] && [ -r "$QS_MSSQL_PASSWORD_FILE" ] || { echo "QS_MSSQL_PASSWORD_FILE missing or unreadable" >&2; exit 2; }
[ -x "$SQLCMD" ] || { echo "sqlcmd not found ($SQLCMD)" >&2; exit 2; }
mkdir -p "$(dirname "$OUT")" "$(dirname "$STATE")" || exit 2
if command -v flock >/dev/null 2>&1; then
  exec 9>"$STATE.lock"; flock -n 9 || { echo "another run is active" >&2; exit 3; }
else
  # no flock on this host (e.g. minimal images): mkdir lock with stale-pid detection
  if ! mkdir "$STATE.lockd" 2>/dev/null; then
    _p=$(cat "$STATE.lockd/pid" 2>/dev/null || true)
    if [ -n "$_p" ] && kill -0 "$_p" 2>/dev/null; then echo "another run is active (pid $_p)" >&2; exit 3; fi
    rm -rf "$STATE.lockd"; mkdir "$STATE.lockd" 2>/dev/null || { echo "cannot take lock $STATE.lockd" >&2; exit 4; }
  fi
  echo $$ > "$STATE.lockd/pid"; trap 'rm -rf "$STATE.lockd"' EXIT
fi
SQLCMDPASSWORD=$(cat "$QS_MSSQL_PASSWORD_FILE"); export SQLCMDPASSWORD

# --- finish an interrupted append -------------------------------------------------------------------------------
if [ -f "$STATE.next" ] && [ -f "$STATE.batch" ]; then
  IFS=$'\t' read -r _f _o _t base len < "$STATE.next"
  cur=$(stat -c %s "$OUT" 2>/dev/null || echo 0)
  if [ "$cur" -ge $((base + len)) ]; then :                                    # append had completed
  elif [ "$cur" -ge "$base" ]; then tail -c +$((cur - base + 1)) "$STATE.batch" >> "$OUT"   # partial append
  else cat "$STATE.batch" >> "$OUT"; fi                                         # output file was rotated meanwhile
  sync; mv -f "$STATE.next" "$STATE"; rm -f "$STATE.batch"
elif [ -f "$STATE.next" ]; then rm -f "$STATE.next"; fi

# --- start-up version check ----------------------------------------------------------------------------------------
ver=$("$SQLCMD" -S "$SERVER" -U "$USER_" ${QS_MSSQL_SQLCMD_OPTS:-} -b -h -1 -W -Q "SET NOCOUNT ON; SELECT CAST(SERVERPROPERTY('ProductVersion') AS varchar(50))" 2>"$STATE.err" | head -n 1 | tr -d '\r'); vrc=${PIPESTATUS[0]}
case "$ver" in
  [0-9]*.*) ;;
  *) echo "cannot read the SQL Server version (rc=$vrc): $(head -c 300 "$STATE.err") $ver" >&2; exit 1 ;;
esac
if [ "${ver%%.*}" -lt 14 ]; then
  echo "unsupported SQL Server $ver: the export job needs SQL Server 2017 (14.x) or newer (STRING_AGG, FOR JSON). SQL Server 2012-2016 can write the audit; ship it another way (see the guide)." >&2
  exit 2
fi

sqlq() { printf "%s" "$1" | sed "s/'/''/g"; }

# One JSON document per audit event. SQL Server splits a statement longer than 4000 characters into several rows
# (sequence_number 1, 2, 3 ... with the same sequence_group_id); they are merged here into one row (STRING_AGG: SQL Server
# 2017+). The cursor is the (file_name, audit_file_offset) of the last exported row, and SQL Server resumes reading at the
# audit block that FOLLOWS that offset - so every cut this query makes is made on a whole-block boundary:
#   * the lag cut: the first block that holds a row younger than QS_LAG_SECONDS (and every later block) is left for the
#     next run, never a part of it (lab E2: a cut inside a block lost the rest of that block);
#   * the batch limit: whole blocks until QS_MAX_ROWS is reached (a batch may exceed it by one block);
#   * the read window (TOP) that ends in the middle of a block: that last block is left for the next run.
# qs_row_ordinal = position of the row inside its audit block (ordered by event_time, group, session, action, statement). SQL Server
# writes identical statements of one session in the same instant with the same event_time, sequence_number and audit_file_offset;
# QubeSight builds the event identity from (server, file_name, audit_file_offset, event_time, sequence_number, qs_row_ordinal), so
# five identical statements are five events and an overlapping re-read is still one event each.
build_query() {  # $1 = fn_get_audit_file(...) call, $2 = extra WHERE condition on the base row
  cat <<SQL
SET NOCOUNT ON;
DECLARE @win int = $((MAXROWS + 2000)), @cf nvarchar(260) = NULL, @co bigint = NULL;
SELECT TOP (@win) f.* INTO #a FROM $1 AS f ORDER BY f.file_name, f.audit_file_offset;
DECLARE @total int = @@ROWCOUNT;
CREATE CLUSTERED INDEX ix_a ON #a (sequence_group_id, session_id, event_time, sequence_number);
SELECT TOP (1) @cf = file_name, @co = audit_file_offset FROM #a
  WHERE event_time >= DATEADD(SECOND, -$LAG, SYSUTCDATETIME()) ORDER BY file_name, audit_file_offset;
IF @cf IS NULL AND @total >= @win
  SELECT TOP (1) @cf = file_name, @co = audit_file_offset FROM #a ORDER BY file_name DESC, audit_file_offset DESC;
SELECT x.file_name, x.audit_file_offset, x.cnt, SUM(x.cnt) OVER (ORDER BY x.file_name, x.audit_file_offset ROWS UNBOUNDED PRECEDING) AS run
  INTO #blk FROM (SELECT file_name, audit_file_offset, COUNT(*) AS cnt FROM #a AS q
    WHERE q.sequence_number = 1 $2 AND (@cf IS NULL OR q.file_name < @cf OR (q.file_name = @cf AND q.audit_file_offset < @co))
    GROUP BY q.file_name, q.audit_file_offset) AS x;
WITH s AS (
  SELECT a.*, ROW_NUMBER() OVER (PARTITION BY a.file_name, a.audit_file_offset
                                 ORDER BY a.event_time, a.sequence_group_id, a.session_id, a.action_id, a.statement) AS qs_row_ordinal
  FROM #a AS a JOIN #blk AS k ON k.file_name = a.file_name AND k.audit_file_offset = a.audit_file_offset
  WHERE a.sequence_number = 1 AND k.run - k.cnt < $MAXROWS)
SELECT CONCAT('QS|', b.audit_file_offset, '|', b.file_name, '|', b.event_time, '|',
  CASE WHEN p.rest IS NULL THEN j.js ELSE JSON_MODIFY(j.js, '\$.statement', CAST(b.statement AS nvarchar(max)) + p.rest) END)
FROM s AS b
OUTER APPLY (SELECT STRING_AGG(CAST(c.statement AS nvarchar(max)), N'') WITHIN GROUP (ORDER BY c.sequence_number) AS rest
             FROM #a AS c WHERE c.sequence_group_id = b.sequence_group_id AND c.session_id = b.session_id
                           AND c.event_time = b.event_time AND c.sequence_number > 1) AS p
OUTER APPLY (SELECT TOP (1) name FROM sys.dm_audit_actions WHERE action_id = b.action_id) AS n
CROSS APPLY (SELECT (SELECT b.*, n.name AS action_name FOR JSON PATH, WITHOUT_ARRAY_WRAPPER) AS js) AS j
ORDER BY b.file_name, b.audit_file_offset, b.qs_row_ordinal;
SQL
}
run_query() { "$SQLCMD" -S "$SERVER" -U "$USER_" ${QS_MSSQL_SQLCMD_OPTS:-} -b -y 0 -Q "$1" 2>"$STATE.err"; }

while :; do
  cfile=""; coff=""; ctime=""
  [ -f "$STATE" ] && IFS=$'\t' read -r cfile coff ctime _b _l < "$STATE"
  if [ -n "$cfile" ]; then
    raw=$(run_query "$(build_query "sys.fn_get_audit_file(N'$(sqlq "$GLOB")', N'$(sqlq "$cfile")', $coff)" "")"); rc=$?
  else
    raw=$(run_query "$(build_query "sys.fn_get_audit_file(N'$(sqlq "$GLOB")', DEFAULT, DEFAULT)" "")"); rc=$?
  fi
  if [ $rc -ne 0 ] && [ -n "$cfile" ]; then
    # the cursor's file is gone (rollover cleanup): start from the oldest file and skip rows older than the cursor time
    echo "WARNING: cursor file not readable (rolled over?); re-reading from the oldest audit file at $ctime" >&2
    raw=$(run_query "$(build_query "sys.fn_get_audit_file(N'$(sqlq "$GLOB")', DEFAULT, DEFAULT)" "AND q.event_time >= '$(sqlq "$ctime")'")"); rc=$?
  fi
  if [ $rc -ne 0 ]; then echo "sqlcmd failed (rc=$rc): $(head -c 400 "$STATE.err") ${raw:0:300}" >&2; exit 1; fi
  printf '%s\n' "$raw" | grep '^QS|' > "$STATE.rows" || : > "$STATE.rows"
  n=$(wc -l < "$STATE.rows")
  [ "$n" -eq 0 ] && break
  # the output lines are the JSON documents; the cursor comes from the last row's prefix
  last=$(tail -n 1 "$STATE.rows")
  loff=${last#QS|}; loff=${loff%%|*}         # QS|<offset>|<file_name>|<event_time>|<json>
  lrest=${last#QS|*|}
  lfile=${lrest%%|*}
  lrest=${lrest#*|}; ltime=${lrest%%|*}
  sed 's/^QS|[^|]*|[^|]*|[^|]*|//' "$STATE.rows" > "$STATE.batch"
  base=$(stat -c %s "$OUT" 2>/dev/null || echo 0); len=$(stat -c %s "$STATE.batch")
  printf '%s\t%s\t%s\t%s\t%s\n' "$lfile" "$loff" "$ltime" "$base" "$len" > "$STATE.next"
  sync "$STATE.next" "$STATE.batch" 2>/dev/null || sync
  [ "${QS_TEST_CRASH:-}" = before_append ] && exit 99   # test hooks (crash points); unset in production
  if [ "${QS_TEST_CRASH:-}" = mid_append ]; then head -c $((len / 2)) "$STATE.batch" >> "$OUT"; exit 99; fi
  cat "$STATE.batch" >> "$OUT"; sync
  [ "${QS_TEST_CRASH:-}" = before_commit ] && exit 99
  mv -f "$STATE.next" "$STATE"; rm -f "$STATE.batch" "$STATE.rows"
  [ "$n" -lt "$MAXROWS" ] && break
done
rm -f "$STATE.err" "$STATE.rows"
exit 0

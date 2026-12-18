#!/usr/bin/env bash
# QubeSight - Oracle audit export (Linux, plain sqlplus is enough). Oracle 11g to 23ai.
#
# Appends new audit rows to a local file, one JSON object per line (keys = the audit view's column names). Filebeat ships the
# file to QubeSight. Run it from cron / a systemd timer every minute.
#
# Two modes (QS_ORA_MODE):
#   unified      (default) UNIFIED_AUDIT_TRAIL, Oracle 18c and newer (12.2 expected, not tested). Needs unified policies (see the guide);
#                on a mixed-mode database (every upgraded database, Oracle XE 18/21) also audit_trail=DB,EXTENDED + one restart.
#   traditional  DBA_AUDIT_TRAIL (AUD$), audit_trail=DB,EXTENDED: Oracle 11g to 19c databases that do not use unified auditing.
#                The account needs SELECT on SYS.DBA_AUDIT_TRAIL. Rows without EXTENDED_TIMESTAMP (audit_trail=DB without EXTENDED)
#                are NOT exported (a warning is printed): without it the SQL text and a time zone are missing.
#                Do NOT ship both modes of one database: a mixed-mode database writes the same statement to both trails.
# The job reads the columns that exist in YOUR database at run time (18c has EVENT_TIMESTAMP only, 21c and newer also
# EVENT_TIMESTAMP_UTC and DB_UNIQUE_NAME), so one script works on every version; the JSON keys stay the same.
#
# RAC: run ONE job per DATABASE (connect through the SCAN / a database service), NOT one per instance. The trail view returns the rows of
# every instance; each row carries INSTANCE_ID, and the event identity and the cursor include INSTANCE_ID and DBID. SERVER_HOST = the host
# of the instance that wrote the row (the connected instance needs nothing; rows of the other instances need
# GRANT SELECT ON SYS.GV_$INSTANCE TO <account>; without it a warning is printed and QubeSight labels them with this host). The lock below
# is per host only: if two jobs of one database do run (one per node by mistake), QubeSight stores each row once (the event identity does
# not contain the job's host), but the trail is read twice. Clock skew between instances: rows are ordered by their own time stamp and
# the cursor is global, so a row of a slower node that becomes visible later than QS_LAG_SECONDS after a newer row of another node is
# never exported: keep QS_LAG_SECONDS above (clock skew + the delay of queued audit writes). Designed for RAC, not tested on a RAC cluster.
#
# Cursor: "<time>|<DBID>|<INSTANCE_ID>|<SESSIONID>|<ENTRY_ID>" of the last exported row (a cursor of the 2.0.114 job, "<time>|<SESSIONID>|
# <ENTRY_ID>", is read once and replaced); rows are read in that order and the next run asks for everything after it.
# Exactly-once into the output file: a batch is spooled first and then appended; a run that was killed in between completes (or
# finishes the partial append) at the start of the next run. Rows younger than QS_LAG_SECONDS are left for the next run because Oracle
# writes audit records through an in-memory queue (queued write mode) and a record can become visible a few seconds after a later
# record of another session. SQL_TEXT / SQL_BINDS are cut to 16000 / 4000 characters (traditional: the view's own 2000).
#
# Exit codes: 0 ok (rows or none), 1 Oracle / sqlplus error, 2 configuration error, 3 another run is active.
#
# Configuration (environment or /etc/qubesight/oracle-audit-export.conf, sourced if it exists):
#   QS_ORA_CONNECT        service name / EZConnect, e.g. localhost:1521/FREEPDB1     required
#   QS_ORA_USER           account with CREATE SESSION + AUDIT_VIEWER (traditional: SELECT on SYS.DBA_AUDIT_TRAIL)   default: qs_audit_reader
#   QS_ORA_PASSWORD_FILE  file holding that account's password (mode 600)            required
#   QS_ORA_MODE           unified | traditional                                        default: unified
#   QS_ORA_SQLPLUS        sqlplus binary                                               default: sqlplus from PATH
#   QS_OUT                output file                                                  default: /var/log/qubesight/oracle-audit.jsonl (traditional: oracle-audit-traditional.jsonl)
#   QS_STATE              cursor file                                                  default: /var/lib/qubesight/oracle-audit.cursor (traditional: oracle-audit-traditional.cursor)
#   QS_MAX_ROWS           rows per batch (loops until caught up)                       default: 20000
#   QS_LAG_SECONDS        leave rows younger than this for the next run               default: 30
#   QS_START_FROM         first run only: export rows after this UTC time, e.g. 2026-11-26T00:00:00.000000 (default: the whole trail)
set -u
[ -f /etc/qubesight/oracle-audit-export.conf ] && . /etc/qubesight/oracle-audit-export.conf
CONNECT=${QS_ORA_CONNECT:-}
USER_=${QS_ORA_USER:-qs_audit_reader}
MODE=${QS_ORA_MODE:-unified}
case "$MODE" in
  unified) SUF="" ;;
  traditional) SUF="-traditional" ;;
  *) echo "QS_ORA_MODE must be unified or traditional" >&2; exit 2 ;;
esac
OUT=${QS_OUT:-/var/log/qubesight/oracle-audit$SUF.jsonl}
STATE=${QS_STATE:-/var/lib/qubesight/oracle-audit$SUF.cursor}
MAXROWS=${QS_MAX_ROWS:-20000}
LAG=${QS_LAG_SECONDS:-30}
SQLPLUS=${QS_ORA_SQLPLUS:-$(command -v sqlplus || true)}
[ -n "$CONNECT" ] || { echo "QS_ORA_CONNECT missing" >&2; exit 2; }
[ -n "${QS_ORA_PASSWORD_FILE:-}" ] && [ -r "$QS_ORA_PASSWORD_FILE" ] || { echo "QS_ORA_PASSWORD_FILE missing or unreadable" >&2; exit 2; }
[ -n "$SQLPLUS" ] && [ -x "$SQLPLUS" ] || { echo "sqlplus not found" >&2; exit 2; }
case "$MAXROWS$LAG" in *[!0-9]*) echo "QS_MAX_ROWS and QS_LAG_SECONDS must be numbers" >&2; exit 2 ;; esac
case "${QS_START_FROM:-0}" in *[!0-9T:.-]*) echo "QS_START_FROM is not a time" >&2; exit 2 ;; esac
export NLS_LANG=${NLS_LANG:-.AL32UTF8}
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

# --- finish an interrupted append -------------------------------------------------------------------------------
if [ -f "$STATE.next" ] && [ -f "$STATE.batch" ]; then
  IFS=$'\t' read -r _c base len < "$STATE.next"
  cur=$(stat -c %s "$OUT" 2>/dev/null || echo 0)
  if [ "$cur" -ge $((base + len)) ]; then :
  elif [ "$cur" -ge "$base" ]; then tail -c +$((cur - base + 1)) "$STATE.batch" >> "$OUT"
  else cat "$STATE.batch" >> "$OUT"; fi
  sync; mv -f "$STATE.next" "$STATE"; rm -f "$STATE.batch"
elif [ -f "$STATE.next" ]; then rm -f "$STATE.next"; fi

run_sqlplus() {  # stdin: SQL; password never on the command line
  { printf 'CONNECT %s/"%s"@%s\n' "$USER_" "$(cat "$QS_ORA_PASSWORD_FILE")" "$CONNECT"; cat; } | "$SQLPLUS" -S -L /nolog 2>"$STATE.err"
}
fail_ora() { echo "sqlplus failed (rc=$1): $(printf "%s" "$2" | tail -c 400) $(head -c 200 "$STATE.err")" >&2; exit 1; }

# --- what does this database have? (columns of the audit view, version, access to GV$INSTANCE) -----------------------
if [ "$MODE" = unified ]; then VIEW=UNIFIED_AUDIT_TRAIL; else VIEW=DBA_AUDIT_TRAIL; fi
meta=$(run_sqlplus <<SQL
WHENEVER SQLERROR EXIT FAILURE
SET HEADING OFF FEEDBACK OFF PAGESIZE 0 LINESIZE 1000 TRIMSPOOL ON VERIFY OFF ECHO OFF
SELECT DISTINCT 'QSCOL|' || column_name FROM all_tab_columns WHERE table_name = '$VIEW';
SELECT 'QSVER|' || MIN(version) FROM product_component_version WHERE product LIKE 'Oracle%';
SELECT 'QSGV|' || COUNT(*) FROM all_tab_columns WHERE owner = 'SYS' AND table_name = 'GV_\$INSTANCE' AND column_name = 'HOST_NAME';
EXIT
SQL
); rc=$?
if [ $rc -ne 0 ] || printf '%s' "$meta" | grep -q -E '^(ORA-|SP2-|ERROR)'; then fail_ora "$rc" "$meta"; fi
COLS=" $(printf '%s\n' "$meta" | sed -n 's/^QSCOL|//p' | tr '\n' ' ')"
ORAVER=$(printf '%s\n' "$meta" | sed -n 's/^QSVER|//p' | head -n 1)
GVOK=$(printf '%s\n' "$meta" | sed -n 's/^QSGV|//p' | head -n 1)
ORAMAJOR=${ORAVER%%.*}
case "$ORAMAJOR" in ''|*[!0-9]*) ORAMAJOR=0 ;; esac
has() { case "$COLS" in *" $1 "*) return 0 ;; esac; return 1; }
if ! has SESSIONID; then
  if [ "$MODE" = unified ]; then
    echo "UNIFIED_AUDIT_TRAIL is not visible to $USER_ (needs the AUDIT_VIEWER role) or this Oracle version has no unified audit trail; for an 11g-19c database without unified auditing set QS_ORA_MODE=traditional" >&2
  else
    echo "DBA_AUDIT_TRAIL is not visible to $USER_ (GRANT SELECT ON SYS.DBA_AUDIT_TRAIL TO $USER_)" >&2
  fi
  exit 2
fi

# column expressions (the same name in the JSON whatever the version)
if [ "$MODE" = unified ]; then
  if has EVENT_TIMESTAMP_UTC; then TS=event_timestamp_utc; else TS=event_timestamp; fi   # 18c: TIMESTAMP WITH LOCAL TIME ZONE, the session is set to UTC below
  E_ENTRY=entry_id; E_INST="NVL(instance_id,0)"
else
  if ! has EXTENDED_TIMESTAMP; then echo "DBA_AUDIT_TRAIL has no EXTENDED_TIMESTAMP column: unsupported version" >&2; exit 2; fi
  TS="SYS_EXTRACT_UTC(extended_timestamp)"
  E_ENTRY=entryid
  if has INSTANCE_NUMBER; then E_INST="NVL(instance_number,0)"; else E_INST="0"; fi
fi
if has DBID; then E_DBID="NVL(dbid,0)"; else E_DBID="0"; fi
# host of the instance that wrote the row: the connected instance needs no privilege, the others come from GV$INSTANCE when it may be read
if [ "$GVOK" = 1 ]; then
  SRVHOST="NVL((SELECT MAX(i.host_name) FROM gv\$instance i WHERE i.inst_id = $E_INST), CASE WHEN $E_INST = 0 THEN SYS_CONTEXT('USERENV','SERVER_HOST') END)"
else   # (DBA_AUDIT_TRAIL.INSTANCE_NUMBER is the instance_number parameter: 0 on a single instance)
  SRVHOST="CASE WHEN $E_INST IN (0, TO_NUMBER(SYS_CONTEXT('USERENV','INSTANCE'))) THEN SYS_CONTEXT('USERENV','SERVER_HOST') END"
fi
if has DB_UNIQUE_NAME; then E_DBU="db_unique_name"; else E_DBU="SYS_CONTEXT('USERENV','DB_UNIQUE_NAME')"; fi
if [ "$ORAMAJOR" -ge 12 ]; then E_CON="SYS_CONTEXT('USERENV','CON_NAME')"; else E_CON="CAST(NULL AS VARCHAR2(1))"; fi
TSFMT="'YYYY-MM-DD\"T\"HH24:MI:SS.FF6'"

# JSON text escaping for the traditional mode (JSON_OBJECT needs 12.2): backslash, quote, line breaks, tab and the NUL byte that Oracle
# leaves at the end of some statements (it would end the sqlplus line); other control characters are replaced after the query.
read -r -d '' ESC_TPL <<'EOS'
REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(REPLACE(TO_CLOB(@@),'\','\\'),'"','\"'),CHR(10),'\n'),CHR(13),'\r'),CHR(9),'\t'),CHR(0),'\u0000')
EOS
PARTS=""
addj() {  # $1 = JSON key, $2 = SQL expression: appends ,"KEY":"escaped" (omitted when NULL); one SQL*Plus line per part (a line may hold 4999 characters)
  local e=${ESC_TPL//@@/$2}
  PARTS+="${PARTS:+ ||$'\n'}CASE WHEN $2 IS NOT NULL THEN TO_CLOB(',\"$1\":\"') || $e || TO_CLOB('\"') END"
}
addcol() { if has "$1"; then addj "$1" "$2"; fi; }   # optional column

# the cursor condition: (time, DBID, instance, session, entry) > cursor
cursor_cond() {  # $1 time, $2 dbid, $3 instance, $4 session, $5 entry
  local ts="TO_TIMESTAMP('$1','YYYY-MM-DD\"T\"HH24:MI:SS.FF6')"
  if [ -n "$2" ]; then
    echo "($TS > $ts OR ($TS = $ts AND ($E_DBID > $2 OR ($E_DBID = $2 AND ($E_INST > $3 OR ($E_INST = $3 AND (sessionid > $4 OR (sessionid = $4 AND $E_ENTRY > $5)))))))) "
  else  # cursor of the 2.0.114 job: (time, session, entry)
    echo "($TS > $ts OR ($TS = $ts AND (sessionid > $4 OR (sessionid = $4 AND $E_ENTRY > $5)))) "
  fi
}

build_sql() {  # $1.. = cursor fields ("" = from the beginning)
  local cond="1=1" doc
  if [ -z "$1" ] && [ -n "${QS_START_FROM:-}" ]; then   # first run: only rows after this UTC time (default: everything the trail still holds)
    cond="$TS > TO_TIMESTAMP('$QS_START_FROM','YYYY-MM-DD\"T\"HH24:MI:SS.FF6')"
  elif [ -n "$1" ]; then
    cond=$(cursor_cond "$1" "$2" "$3" "$4" "$5")
  fi
  if [ "$MODE" = unified ]; then
    doc="JSON_OBJECT(
    'EVENT_TIMESTAMP_UTC' VALUE TO_CHAR($TS,$TSFMT),
    'AUDIT_TYPE' VALUE audit_type, 'SESSIONID' VALUE sessionid, 'ENTRY_ID' VALUE entry_id, 'STATEMENT_ID' VALUE statement_id,
    'DBID' VALUE dbid, 'INSTANCE_ID' VALUE instance_id, 'DB_UNIQUE_NAME' VALUE $E_DBU, 'SERVER_HOST' VALUE $SRVHOST,
    'DBUSERNAME' VALUE dbusername, 'CURRENT_USER' VALUE current_user, 'OS_USERNAME' VALUE os_username, 'USERHOST' VALUE userhost, 'TERMINAL' VALUE terminal,
    'CLIENT_PROGRAM_NAME' VALUE client_program_name, 'AUTHENTICATION_TYPE' VALUE authentication_type, 'EXTERNAL_USERID' VALUE external_userid,
    'ACTION_NAME' VALUE action_name, 'RETURN_CODE' VALUE return_code, 'OBJECT_SCHEMA' VALUE object_schema, 'OBJECT_NAME' VALUE object_name,
    'SQL_TEXT' VALUE SUBSTR(sql_text, 1, 16000), 'SQL_BINDS' VALUE SUBSTR(sql_binds, 1, 4000),
    'UNIFIED_AUDIT_POLICIES' VALUE unified_audit_policies, 'SYSTEM_PRIVILEGE_USED' VALUE system_privilege_used, 'ROLE' VALUE role,
    'TARGET_USER' VALUE target_user, 'OBJECT_PRIVILEGES' VALUE object_privileges, 'ADDITIONAL_INFO' VALUE additional_info,
    'CLIENT_IDENTIFIER' VALUE client_identifier, 'OS_PROCESS' VALUE os_process, 'SCN' VALUE scn,
    'CON_NAME' VALUE $E_CON
    ABSENT ON NULL RETURNING CLOB)"
    cat <<SQL
WHENEVER SQLERROR EXIT FAILURE
ALTER SESSION SET TIME_ZONE='UTC';
SET HEADING OFF FEEDBACK OFF PAGESIZE 0 LINESIZE 32767 TRIMSPOOL ON TRIMOUT ON LONG 1000000 LONGCHUNKSIZE 32767 VERIFY OFF ECHO OFF TERMOUT ON SQLBLANKLINES ON
SELECT line FROM (
  SELECT 'QS|' || TO_CHAR($TS,$TSFMT) || '|' || $E_DBID || '|' || $E_INST || '|' || sessionid || '|' || entry_id || '|' || $doc AS line
  FROM unified_audit_trail
  WHERE $cond AND $TS < SYS_EXTRACT_UTC(SYSTIMESTAMP) - NUMTODSINTERVAL($LAG, 'SECOND')
  ORDER BY $TS, $E_DBID, $E_INST, sessionid, entry_id)
WHERE ROWNUM <= $MAXROWS;
EXIT
SQL
  else
    PARTS="TO_CLOB('{\"EXTENDED_TIMESTAMP_UTC\":\"') || TO_CHAR($TS,$TSFMT) || TO_CLOB('\"')"
    addj SESSIONID sessionid; addj ENTRYID entryid; addj STATEMENTID statementid
    addj DB_UNIQUE_NAME "$E_DBU"; addj SERVER_HOST "$SRVHOST"
    addcol DBID dbid; addcol INSTANCE_NUMBER instance_number
    addj USERNAME username; addj OS_USERNAME os_username; addj USERHOST userhost; addj TERMINAL terminal
    addj ACTION_NAME action_name; addj RETURNCODE returncode; addj OWNER owner; addj OBJ_NAME obj_name
    addcol OS_PROCESS os_process; addcol SCN scn; addcol COMMENT_TEXT comment_text; addcol PRIV_USED priv_used
    addcol SYS_PRIVILEGE sys_privilege; addcol GRANTEE grantee; addcol AUDIT_OPTION audit_option; addcol CLIENT_ID client_id
    addcol SQL_BIND "SUBSTR(sql_bind,1,4000)"; addcol SQL_TEXT "SUBSTR(sql_text,1,16000)"
    addj CON_NAME "$E_CON"
    doc="$PARTS ||"$'\n'"TO_CLOB('}')"
    cat <<SQL
WHENEVER SQLERROR EXIT FAILURE
ALTER SESSION SET TIME_ZONE='UTC';
SET HEADING OFF FEEDBACK OFF PAGESIZE 0 LINESIZE 32767 TRIMSPOOL ON TRIMOUT ON LONG 1000000 LONGCHUNKSIZE 32767 VERIFY OFF ECHO OFF TERMOUT ON SQLBLANKLINES ON DEFINE OFF
SELECT line FROM (
  SELECT TO_CLOB('QS|' || TO_CHAR($TS,$TSFMT) || '|' || $E_DBID || '|' || $E_INST || '|' || sessionid || '|' || $E_ENTRY || '|') || $doc AS line
  FROM dba_audit_trail
  WHERE extended_timestamp IS NOT NULL AND $cond AND $TS < SYS_EXTRACT_UTC(SYSTIMESTAMP) - NUMTODSINTERVAL($LAG, 'SECOND')
  ORDER BY $TS, $E_DBID, $E_INST, sessionid, $E_ENTRY)
WHERE ROWNUM <= $MAXROWS;
EXIT
SQL
  fi
}

# --- first run: warnings that explain missing rows -------------------------------------------------------------------
if [ ! -f "$STATE" ]; then
  warn_sql="SELECT 1 FROM dual WHERE 1=0;"
  if [ "$MODE" = traditional ]; then
    warn_sql="SELECT 'QSWARN|rows without EXTENDED_TIMESTAMP exist in DBA_AUDIT_TRAIL (audit_trail=DB without EXTENDED): they are not exported; set audit_trail=DB,EXTENDED' FROM dual WHERE EXISTS (SELECT 1 FROM dba_audit_trail WHERE extended_timestamp IS NULL AND ROWNUM <= 1);"
  elif [ "$GVOK" != 1 ]; then
    warn_sql="SELECT 'QSWARN|rows of other RAC instances exist and $USER_ cannot read GV\$INSTANCE: their server host is the host of this job; GRANT SELECT ON SYS.GV_\$INSTANCE TO $USER_' FROM dual WHERE EXISTS (SELECT 1 FROM unified_audit_trail WHERE instance_id <> TO_NUMBER(SYS_CONTEXT('USERENV','INSTANCE')) AND ROWNUM <= 1);"
  fi
  w=$(run_sqlplus <<SQL
SET HEADING OFF FEEDBACK OFF PAGESIZE 0 LINESIZE 1000 TRIMSPOOL ON VERIFY OFF ECHO OFF DEFINE OFF
$warn_sql
EXIT
SQL
  ) || :
  printf '%s\n' "$w" | sed -n 's/^QSWARN|/WARNING: /p' >&2
fi

while :; do
  cts=""; cdb=""; cinst=""; csess=""; centry=""
  if [ -f "$STATE" ]; then
    IFS='|' read -r f1 f2 f3 f4 f5 < "$STATE"
    f5=${f5%%$'\t'*}; f3=${f3%%$'\t'*}
    if [ -n "$f5" ]; then cts=$f1; cdb=$f2; cinst=$f3; csess=$f4; centry=$f5
    else cts=$f1; csess=$f2; centry=$f3; fi            # 2.0.114 cursor
    case "$cdb$cinst$csess$centry" in *[!0-9]*) echo "cursor file $STATE is damaged" >&2; exit 2 ;; esac
    case "$cts" in *[!0-9T:.-]*) echo "cursor file $STATE is damaged" >&2; exit 2 ;; esac
  fi
  [ -n "${QS_DEBUG_SQL:-}" ] && build_sql "$cts" "$cdb" "$cinst" "$csess" "$centry" >&2   # troubleshooting: print the query
  raw=$(build_sql "$cts" "$cdb" "$cinst" "$csess" "$centry" | run_sqlplus); rc=$?
  if [ $rc -ne 0 ] || printf '%s' "$raw" | grep -q -E '^(ORA-|SP2-|ERROR)'; then fail_ora "$rc" "$raw"; fi
  printf '%s\n' "$raw" | grep '^QS|' > "$STATE.rows" || : > "$STATE.rows"
  n=$(wc -l < "$STATE.rows")
  [ "$n" -eq 0 ] && break
  last=$(tail -n 1 "$STATE.rows"); lrest=${last#QS|}
  lts=${lrest%%|*}; lrest=${lrest#*|}; ldb=${lrest%%|*}; lrest=${lrest#*|}; linst=${lrest%%|*}; lrest=${lrest#*|}
  lsess=${lrest%%|*}; lrest=${lrest#*|}; lentry=${lrest%%|*}
  # JSON_OBJECT escapes newlines but leaves TAB / CR / other control characters in text values as they are: make every line valid JSON.
  sed -e 's/^QS|[^|]*|[^|]*|[^|]*|[^|]*|[^|]*|//' -e 's/\t/\\t/g' -e 's/\r/\\r/g' "$STATE.rows" | tr '\001-\010\013\014\016-\037' ' ' > "$STATE.batch"
  base=$(stat -c %s "$OUT" 2>/dev/null || echo 0); len=$(stat -c %s "$STATE.batch")
  printf '%s|%s|%s|%s|%s\t%s\t%s\n' "$lts" "$ldb" "$linst" "$lsess" "$lentry" "$base" "$len" > "$STATE.next"
  sync
  [ "${QS_TEST_CRASH:-}" = before_append ] && exit 99   # test hooks (crash points); unset in production
  if [ "${QS_TEST_CRASH:-}" = mid_append ]; then head -c $((len / 2)) "$STATE.batch" >> "$OUT"; exit 99; fi
  cat "$STATE.batch" >> "$OUT"; sync
  [ "${QS_TEST_CRASH:-}" = before_commit ] && exit 99
  mv -f "$STATE.next" "$STATE"; rm -f "$STATE.batch" "$STATE.rows"
  [ "$n" -lt "$MAXROWS" ] && break
done
rm -f "$STATE.err" "$STATE.rows"
exit 0

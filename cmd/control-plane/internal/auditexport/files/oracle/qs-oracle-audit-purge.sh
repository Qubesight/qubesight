#!/usr/bin/env bash
# QubeSight - OPTIONAL purge of the Oracle unified audit trail up to what the export job has already shipped.
#
# Sets the "last archive timestamp" to (export cursor time - QS_PURGE_MARGIN_SECONDS) and runs DBMS_AUDIT_MGMT.CLEAN_AUDIT_TRAIL
# for the unified trail, so the trail does not grow for ever. It needs an account that may run DBMS_AUDIT_MGMT (role AUDIT_ADMIN);
# do NOT give that to the export account. Skip this script if your DBA already purges the trail.
#
# Configuration: same QS_ORA_CONNECT / QS_ORA_SQLPLUS / QS_STATE as the export job, plus
#   QS_ORA_PURGE_USER           account with AUDIT_ADMIN                          required
#   QS_ORA_PURGE_PASSWORD_FILE  file holding its password (mode 600)               required
#   QS_PURGE_MARGIN_SECONDS     keep this much shipped history in the trail        default: 3600
# Exit codes: 0 ok / nothing to purge, 1 Oracle error, 2 configuration error.
set -u
[ -f /etc/qubesight/oracle-audit-export.conf ] && . /etc/qubesight/oracle-audit-export.conf
STATE=${QS_STATE:-/var/lib/qubesight/oracle-audit.cursor}
MARGIN=${QS_PURGE_MARGIN_SECONDS:-3600}
SQLPLUS=${QS_ORA_SQLPLUS:-$(command -v sqlplus || true)}
[ -n "${QS_ORA_CONNECT:-}" ] && [ -n "${QS_ORA_PURGE_USER:-}" ] && [ -r "${QS_ORA_PURGE_PASSWORD_FILE:-/nonexistent}" ] && [ -x "$SQLPLUS" ] || { echo "configuration missing" >&2; exit 2; }
[ -f "$STATE" ] || { echo "no export cursor yet: nothing shipped, nothing purged"; exit 0; }
IFS='|' read -r cts _ < "$STATE"
[ -n "$cts" ] || { echo "empty cursor" >&2; exit 2; }
export NLS_LANG=${NLS_LANG:-.AL32UTF8}
out=$({ printf 'CONNECT %s/"%s"@%s\n' "$QS_ORA_PURGE_USER" "$(cat "$QS_ORA_PURGE_PASSWORD_FILE")" "$QS_ORA_CONNECT"; cat <<SQL
WHENEVER SQLERROR EXIT FAILURE
SET SERVEROUTPUT ON FEEDBACK OFF
DECLARE
  l_ts TIMESTAMP := TO_TIMESTAMP('$cts','YYYY-MM-DD"T"HH24:MI:SS.FF6') - NUMTODSINTERVAL($MARGIN,'SECOND');
BEGIN
  DBMS_AUDIT_MGMT.SET_LAST_ARCHIVE_TIMESTAMP(
    audit_trail_type  => DBMS_AUDIT_MGMT.AUDIT_TRAIL_UNIFIED,
    last_archive_time => FROM_TZ(l_ts, 'UTC'));
  DBMS_AUDIT_MGMT.CLEAN_AUDIT_TRAIL(
    audit_trail_type        => DBMS_AUDIT_MGMT.AUDIT_TRAIL_UNIFIED,
    use_last_arch_timestamp => TRUE);
  DBMS_OUTPUT.PUT_LINE('purged unified audit records older than ' || TO_CHAR(l_ts,'YYYY-MM-DD HH24:MI:SS') || ' UTC');
END;
/
EXIT
SQL
} | "$SQLPLUS" -S -L /nolog 2>&1); rc=$?
echo "$out"
{ [ $rc -eq 0 ] && ! echo "$out" | grep -q -E '^(ORA-|SP2-|ERROR)'; } || exit 1
exit 0

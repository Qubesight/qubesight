#!/usr/bin/env bash
# Light, continuous test workload against the appdb demo schema (schema.sql/seed.sql/roles.sql) on one or more PostgreSQL endpoints
# (AWS RDS + Aurora). Meant for cron on the QubeSight host, every minute:
#   * * * * * QS_WL_HOSTS="db1.xxxx.eu-central-1.rds.amazonaws.com aurora1.cluster-xxxx.eu-central-1.rds.amazonaws.com" \
#             QS_WL_SSLROOTCERT=/etc/qubesight/rds-global-bundle.pem /opt/qs-demo/workload.sh >>/var/log/qs-workload.log 2>&1
#
# One run per endpoint: 2-4 sessions of the reporting account (SELECTs, incl. card numbers, e-mails, national ids, phone numbers),
# one session of the application account (DML: insert/update/delete orders, update a customer, insert a payment), now and then a failed
# login (wrong password), and about every 10th run DDL + GRANT/REVOKE on a scratch table. QS_WL_BURST=1 adds 1200 card reads in one
# session (enough for the built-in "sensitive-mass-read" rule: 1000 reads / 10 min); leave it off for the steady workload.
#
# Environment (defaults in brackets):
#   QS_WL_HOSTS            endpoints, space or comma separated (required)
#   QS_WL_PORT [5432]  QS_WL_DB [appdb]
#   QS_WL_APP_USER [qs_app]        QS_WL_APP_PWFILE [~/.qs/app.pw]        (file holds only the password)
#   QS_WL_REPORT_USER [qs_report]  QS_WL_REPORT_PWFILE [~/.qs/report.pw]
#   QS_WL_SSLMODE [verify-full]    QS_WL_SSLROOTCERT [~/.qs/rds-global-bundle.pem]  (https://truststore.pki.rds.amazonaws.com/global/global-bundle.pem)
#   QS_WL_LOCK [/tmp/qs-workload.lock]  QS_WL_BURST [0]  QS_WL_FAILED_LOGIN_EVERY [5] (1 in N runs per host)  QS_WL_DDL_EVERY [10]
#   QS_WL_PSQL [psql]
# Passwords are written only to a private (0600) temporary pgpass file that is removed on exit; they are never echoed or put on a
# command line. Safe to run every minute: a run that finds the lock held exits at once; every statement has a 15 s timeout.
set -u

HOSTS=${QS_WL_HOSTS:-}
PORT=${QS_WL_PORT:-5432}
DB=${QS_WL_DB:-appdb}
APP_USER=${QS_WL_APP_USER:-qs_app}
APP_PWFILE=${QS_WL_APP_PWFILE:-$HOME/.qs/app.pw}
REP_USER=${QS_WL_REPORT_USER:-qs_report}
REP_PWFILE=${QS_WL_REPORT_PWFILE:-$HOME/.qs/report.pw}
SSLMODE=${QS_WL_SSLMODE:-verify-full}
SSLROOT=${QS_WL_SSLROOTCERT:-$HOME/.qs/rds-global-bundle.pem}
LOCK=${QS_WL_LOCK:-/tmp/qs-workload.lock}
BURST=${QS_WL_BURST:-0}
FAIL_EVERY=${QS_WL_FAILED_LOGIN_EVERY:-5}
DDL_EVERY=${QS_WL_DDL_EVERY:-10}
PSQL=${QS_WL_PSQL:-psql}

log() { printf '%s %s\n' "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$*"; }
die() { log "error: $*"; exit 1; }

[ -n "$HOSTS" ] || die "QS_WL_HOSTS is empty"
[ -r "$APP_PWFILE" ] || die "cannot read $APP_PWFILE"
[ -r "$REP_PWFILE" ] || die "cannot read $REP_PWFILE"
case "$SSLMODE" in verify-ca | verify-full) [ -r "$SSLROOT" ] || die "cannot read CA bundle $SSLROOT" ;; esac

# ---- single instance (flock on Linux; mkdir fallback elsewhere)
if command -v flock >/dev/null 2>&1; then
	exec 9>"$LOCK" || die "cannot open $LOCK"
	flock -n 9 || { log "previous run still active, skipping"; exit 0; }
else
	mkdir "$LOCK.d" 2>/dev/null || { log "previous run still active, skipping"; exit 0; }
	LOCKDIR="$LOCK.d"
fi

WORK=$(mktemp -d "${TMPDIR:-/tmp}/qs-wl.XXXXXX") || die "mktemp failed"
cleanup() { rm -rf "$WORK"; [ -n "${LOCKDIR:-}" ] && rmdir "$LOCKDIR" 2>/dev/null; return 0; }
trap cleanup EXIT INT TERM
umask 077

# pgpass: host:port:db:user:password (':' and '\' escaped as libpq requires)
esc() { sed -e 's/\\/\\\\/g' -e 's/:/\\:/g'; }
APP_PW=$(head -n 1 "$APP_PWFILE" | tr -d '\r\n' | esc)
REP_PW=$(head -n 1 "$REP_PWFILE" | tr -d '\r\n' | esc)
: >"$WORK/pgpass"
for h in $(echo "$HOSTS" | tr ',' ' '); do
	printf '%s:%s:%s:%s:%s\n' "$h" "$PORT" "$DB" "$APP_USER" "$APP_PW" >>"$WORK/pgpass"
	printf '%s:%s:%s:%s:%s\n' "$h" "$PORT" "$DB" "$REP_USER" "$REP_PW" >>"$WORK/pgpass"
done
unset APP_PW REP_PW
export PGPASSFILE="$WORK/pgpass" PGCONNECT_TIMEOUT=10 PGAPPNAME=qs-demo-workload PGSSLMODE="$SSLMODE" PGSSLROOTCERT="$SSLROOT"
export PGOPTIONS="-c statement_timeout=15000"
unset PGPASSWORD

rnd() { echo $((RANDOM % $1 + 1)); } # 1..N

# run_sql HOST USER  (SQL on stdin); prints only errors
run_sql() {
	"$PSQL" -X -q -v ON_ERROR_STOP=0 -h "$1" -p "$PORT" -d "$DB" -U "$2" -o /dev/null 2>&1 | grep -v '^$' | sed "s/^/  [$1 $2] /"
	return 0
}

report_session() { # SELECTs: sensitive and ordinary reads
	local c1 c2 p1
	c1=$(rnd 400)
	c2=$(rnd 400)
	p1=$(rnd 300)
	run_sql "$1" "$REP_USER" <<SQL
SELECT customer_id, full_name, email, phone FROM customers WHERE customer_id = $c1;
SELECT card_number, card_expiry, cardholder_name FROM billing.cards WHERE customer_id = $c2;
SELECT ssn, date_of_birth FROM public.customers WHERE customer_id BETWEEN $c1 AND $c1 + 5;
SELECT first_name, last_name, national_id, phone FROM employees ORDER BY employee_id LIMIT 5 OFFSET $((c1 % 190));
SELECT p.mrn, m.diagnosis_code, m.visit_date FROM patients p JOIN medical_records m USING (patient_id) WHERE p.patient_id = $p1;
SELECT drug_name, dosage FROM prescriptions WHERE patient_id = $p1;
SELECT sku, product_name, unit_price FROM products WHERE category = 'charging' ORDER BY unit_price LIMIT 10;
SELECT order_status, count(*), sum(total_amount) FROM orders GROUP BY order_status;
SELECT invoice_no, amount_due, status FROM billing.invoices WHERE status = 'overdue' LIMIT 20;
SELECT account_code, sum(amount) FROM billing.journal_entries WHERE entry_date >= current_date - 30 GROUP BY 1;
SELECT region, sum(card_count) FROM loyalty_programs GROUP BY region;
SQL
}

app_session() { # DML on business tables (bounded: workload rows are removed after a day)
	local c o
	c=$(rnd 400)
	o=$(rnd 6)
	run_sql "$1" "$APP_USER" <<SQL
INSERT INTO orders (customer_id, order_status, total_amount, currency_code, country_code, shipping_method)
  VALUES ($c, 'pending', $((RANDOM % 500 + 10)).99, 'USD', 'US', 'wl');
UPDATE orders SET order_status = (ARRAY['paid','shipped','delivered'])[$((o % 3 + 1))], updated_at = now()
  WHERE order_id = (SELECT max(order_id) FROM orders WHERE shipping_method = 'wl');
UPDATE customers SET email_verified = NOT email_verified WHERE customer_id = $c;
INSERT INTO billing.payments (invoice_id, amount, currency, status, auth_code)
  VALUES ($(rnd 500), $((RANDOM % 900 + 10)).00, 'EUR', 'captured', upper(substr(md5(random()::text), 1, 6)));
DELETE FROM billing.payments WHERE auth_code IS NOT NULL AND paid_at < now() - interval '1 day' AND payment_id > 500;
DELETE FROM orders WHERE shipping_method = 'wl' AND created_at < now() - interval '1 day';
SQL
}

failed_login() { # wrong password on purpose (a random throwaway string; PGPASSWORD wins over the pgpass file)
	PGPASSWORD="wrong-$RANDOM$RANDOM" "$PSQL" -X -q -h "$1" -p "$PORT" -d "$DB" -U "$REP_USER" -c 'SELECT 1' >/dev/null 2>&1 &&
		log "  [$1] unexpected: login with a wrong password succeeded"
	return 0
}

ddl_grant() { # DDL + GRANT/REVOKE on a scratch table the application account owns
	local t
	t="wl_tmp_$(date -u +%Y%m%d%H%M)_$RANDOM"
	run_sql "$1" "$APP_USER" <<SQL
CREATE TABLE scratch.$t (id int PRIMARY KEY, note text);
INSERT INTO scratch.$t VALUES (1, 'workload');
GRANT SELECT ON scratch.$t TO $REP_USER;
REVOKE SELECT ON scratch.$t FROM $REP_USER;
ALTER TABLE scratch.$t ADD COLUMN created_at timestamptz DEFAULT now();
DROP TABLE scratch.$t;
SQL
}

burst() { # 1200 single-row card reads in one session (mass read)
	local i
	{
		i=0
		while [ $i -lt 1200 ]; do
			echo "SELECT card_number FROM billing.cards WHERE card_id = $((i % 400 + 1));"
			i=$((i + 1))
		done
	} | run_sql "$1" "$REP_USER"
}

for h in $(echo "$HOSTS" | tr ',' ' '); do
	start=$(date +%s)
	n=$((RANDOM % 3 + 2))
	i=0
	while [ $i -lt "$n" ]; do
		report_session "$h"
		i=$((i + 1))
	done
	app_session "$h"
	extra=""
	if [ "$(rnd "$FAIL_EVERY")" = 1 ]; then failed_login "$h"; extra="$extra failed-login"; fi
	if [ "$(rnd "$DDL_EVERY")" = 1 ]; then ddl_grant "$h"; extra="$extra ddl+grant"; fi
	if [ "$BURST" = 1 ]; then burst "$h"; extra="$extra burst"; fi
	log "$h: $n report sessions, 1 app session$extra ($(($(date +%s) - start)) s)"
done

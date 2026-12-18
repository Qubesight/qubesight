# Slow-operation logs and statement durations

*2.0.101 · Stream sources → Slow-operation logs · Dashboards → Slow queries · API: `/api/v1/ingest/slowlogs`, `/api/v1/analytics/slow-queries`*

Audit logs do not carry statement duration, returned and affected rows on every database (PostgreSQL and MySQL audit do not; SQL Server, Azure SQL,
Cosmos and Aurora MySQL DAS do). If you turn on the **slow-operation log** in your database and send it to QubeSight, each measurement is linked to
the SQL event of the same session: empty **response time**, **returned rows** and **affected rows** in reports and the row inspector are filled and
marked with a "derived" badge. Measurements are not written to the event table (separate table `statement_metrics_v1`); event rows, the integrity
proof and dashboard counts do not change.

Session open/close events (PostgreSQL `connection authorized` / `disconnection`, Azure SQL LGIS/LGO, MySQL CONNECT/DISCONNECT, DAS, MongoDB) are copied
to a separate table (`db_session_events_v1`) and fill empty **session start / end** on event rows. A session without a close event that has been idle
for 8 hours is shown with its last activity as an "estimated close".

**All are off by default** (Stream sources → Slow-operation logs; admin only, written to the audit log). While off, incoming lines are not written
and are counted in Pipeline → Flow with kind `slowlog`. Rate limit: 500 per second, per kind, per worker (configurable).

## Turning it on in the database

| Database | Environment | What to do | How it reaches us |
|---|---|---|---|
| **MySQL / MariaDB** | Azure MySQL flexible | Server parameters: `slow_query_log = ON`, `long_query_time = 1`. Diagnostic settings: add the **MySqlSlowLogs** category to the Event Hub you use for audit. | Event Hub |
| | AWS RDS / Aurora | Parameter group: `slow_query_log = 1`, `long_query_time = 1`, `log_output = FILE`. Instance → Modify → Log exports: **Slow query log** (`/aws/rds/instance/<name>/slowquery`). Add this group to the QubeSight CloudWatch source. | CloudWatch Logs |
| | Your own server | `my.cnf`: `slow_query_log = 1`, `long_query_time = 1`, `slow_query_log_file = /var/log/mysql/slow.log`. Add the file to Filebeat (multi-line joining starts with `# Time:` or `# User@Host:`). | Filebeat → Kafka |
| **MongoDB** | Your own server / Enterprise | At run time `db.setProfilingLevel(0, { slowms: 100 })` (the profile collection does not fill; operations over 100 ms are written to `mongod.log` as "Slow query"). Persistent: `mongod.conf` → `operationProfiling: { mode: off, slowOpThresholdMs: 100 }`. Add `mongod.log` (separate from the audit file) to Filebeat. | Filebeat → Kafka |
| | Azure Cosmos DB for MongoDB | Not needed: the duration comes in the audit record. | - |
| | Atlas / DocumentDB | Not sent as a stream (out of scope). | - |
| **PostgreSQL** | Azure PostgreSQL flexible | Server parameters: `log_min_duration_statement = 1000` (ms). The PostgreSQLLogs category already goes to the Event Hub. Optional: `log_line_prefix = '%m [%p] %c %q%u@%d %h app=%a '` (for the program and client host name) and put the same in the QubeSight setting. | Event Hub |
| | AWS RDS / Aurora | Parameter group: `log_min_duration_statement = 1000`. Log exports: **PostgreSQL log**. (On RDS `log_line_prefix` is fixed.) | CloudWatch / Kinesis |
| | Your own server | `postgresql.conf`: `log_min_duration_statement = 1000`; put `log_line_prefix` in the QubeSight setting. PG 13+: for volume use `log_min_duration_sample` + `log_statement_sample_rate`. | syslog |
| **SQL Server / Azure SQL / MI** | - | No extra setting needed: duration and row counts come with the audit. For session close add `DATABASE_LOGOUT_GROUP` to the audit policy (for open: `SUCCESSFUL_DATABASE_AUTHENTICATION_GROUP` / `FAILED_DATABASE_AUTHENTICATION_GROUP`). | Event Hub |

Suggested thresholds: MySQL 1 s, MongoDB 100 ms, PostgreSQL 1000 ms. Lower thresholds only while troubleshooting and for a short time.

**Security:** Dashboards → Slow queries shows SQL as a pattern with literals replaced by `?`; values are never shown. A customer-defined PostgreSQL
prefix is parsed only in exactly that format; `%a` (client-controlled application name) must be its last escape followed by a separator; lines whose
split point is ambiguous are treated as untrusted and go to the quarantine queue.

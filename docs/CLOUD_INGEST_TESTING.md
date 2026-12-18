# Azure Event Hubs and AWS Kinesis ingest: end-to-end verification without an account

Two emulators are used to prove, **without opening an Azure/AWS account**, that the Event Hub and Kinesis integrations really read logs, parse them correctly and apply policies.
The emulators imitate only the *transport layer* (the Kafka/AMQP endpoint, the Kinesis API, the CloudWatch Logs subscription filter); the **payload contents** are built from the producers' documented formats
(Azure SQL audit schema, MariaDB audit plugin, pgaudit). They have not been tried against the real clouds' own samples (see [Limits](#limits)).

| Side | Emulator | Note |
|---|---|---|
| Azure Event Hubs | Microsoft's official emulator ([Azure/azure-event-hubs-emulator-installer](https://github.com/Azure/azure-event-hubs-emulator-installer)) + Azurite | `mcr.microsoft.com/azure-messaging/eventhubs-emulator`. **The Microsoft emulator licence (EULA) must be accepted**: whoever writes `ACCEPT_EULA=Y` is considered to have read and accepted it. The Kafka endpoint is `9092` (SASL PLAIN, user `$ConnectionString`, no TLS); the namespace is fixed `emulatorns1`. |
| AWS | [moto](https://github.com/getmoto/moto) (`motoserver/moto`) | The Kinesis API and the CloudWatch Logs → Kinesis subscription filter, with AWS's real gzip'd `DATA_MESSAGE` envelope. LocalStack's free image is not used because it now asks for an account/key. On the host `127.0.0.1:15000`. |

Files: `scripts/cloud-emulators/` (compose, Event Hub configuration, `stack-override.yml` for the disposable stack, `stack_e2e.py`), `cmd/control-plane/tools/cloudsim` (traffic generator).

## Supported payload formats

### Azure Event Hubs (read with the Kafka protocol)

* **Azure Monitor diagnostic setting → Event Hub** (SQL audit): `{"records":[{...,"category":"SQLSecurityAuditEvents","properties":{...}}]}`. Several records arrive in one message; each record becomes a separate event.
  `properties` mapping: `server_principal_name` → user, `database_name`, `statement` → SQL, `client_ip`, `host_name`, `application_name` → program, `session_id` (arrives as a number), `affected_rows`/`response_rows`,
  `succeeded` → `TRUE`/`FALSE`, `action_id`/`action_name` (`BCM` batch completed; `DAGS`/`DAGF`/`LGIS`/`LGIF` login succeeded/failed → `SESSION_CONNECT`, category `AUTH`), `schema_name.object_name` → object, event time `event_time` (UTC). Server type `AZURE SQL`.
  The field names with `_s/_d/_t` suffixes from Event Hubs/Log Analytics are also accepted.
* A JSON array, a single record object and QubeSight-format flat JSON (`db_user`, `sql_query`, ...) are accepted.
* **Not supported:** Avro-wrapped messages (Event Hubs Capture / Stream Analytics Avro output). They are not silently dropped: they go to quarantine ("Could not be parsed" in Pipeline → Parsing rules → Unrecognised logs).

### AWS Kinesis (CloudWatch Logs subscription filter → Kinesis)

* Envelope: gzip'd `{"messageType":"DATA_MESSAGE","logGroup":...,"logStream":...,"logEvents":[{"id","timestamp","message"}]}`. `CONTROL_MESSAGE` (target health check) is not counted as an event. Corrupt/oversized gzip is safely rejected.
* `message` can be one of:
  * An **RDS/Aurora MySQL and MariaDB audit plugin** line: `time,server,user,client[:port],connection,query_no,operation,database,'object',retcode`. `QUERY` → SQL; `CONNECT`/`FAILED_CONNECT`/`DISCONNECT` → session event (a failed connection is `FALSE`); `READ/WRITE/CREATE/ALTER/DROP/RENAME` → object access. Escaped quotes are decoded. Time is taken as UTC.
  * An **RDS/Aurora PostgreSQL pgaudit** line (with RDS's default `log_line_prefix`): `AUDIT: SESSION|OBJECT,...`; CSV-quoted statements and commas are parsed correctly. pgaudit carries no success information, so `succeeded` stays empty.
    The `%u@%d` in the prefix is written from the client's startup packet without escaping; someone without a password can place a fake `:[pid]:LOG:  AUDIT: ...` in the user/database name of a failed login. Since the FATALs raised while decoding the startup packet (e.g. `replication=invalid`) write the names without truncating them to 63 bytes, the real marker can be anywhere in the line. Therefore the line must contain a single candidate marker in the form of a real prefix end (`:[pid]:LEVEL:` + space; the level may be localised), `name@database` must not contain `:`/space, and the marker must be immediately followed by the level LOG/INFO/NOTICE/WARNING/DEBUGn and `AUDIT: `; otherwise the line is not parsed and goes **raw to quarantine**. A marker whose preceding text is too long to be a truncated name pair (63+1+63 bytes) and is followed by a pgaudit message is not counted as a candidate (pgaudit writes only in an authenticated session): `/*:[1]:A:*/` or pgaudit text in the user's own SQL text does not make their record unparsable. The remaining limit: if there is a marker of the form `:[n]:LEVEL:  ` in the SQL text the line cannot be told apart from a FATAL line with untruncated names and stays raw (the record is not lost, it is visible in quarantine). An `AUDIT: ...` message without a prefix is accepted only at the start of the text. In the MariaDB line too, a comma in the user name cannot shift the fields: after `'object'` only `,retcode` (a number) must remain.
  * Azure/QubeSight-format JSON.
  * An unrecognised text line goes **raw to quarantine**.
* **RDS/Aurora Database Activity Streams** (`{"type":"DatabaseActivityMonitoringRecords",...}`): the data key is decrypted in KMS (with the `aws:rds:dbc-id`/`aws:rds:db-id` context derived from the stream name, cached), the payload is opened in the AWS Encryption SDK format (`internal/awsdas`) and gunzipped. Since there is no KMS in the emulator this path is verified with unit tests (vectors produced with the Python ESDK, `internal/awsdas/testdata`) and on real AWS (`TestDASLiveStream`, `QUBESIGHT_TEST_DAS_STREAM`). Field mapping and error rules: aws-marketplace/database-activity-streams.md.
* Success/back-off on Kinesis: throttling is retried with an increasing wait of 1-8 s, an expired iterator is renewed from the last sequence number, and there is a 1 s wait on empty shards (it does not hammer the emulator/AWS limits).

### AWS CloudWatch Logs direct read (without Kinesis)

* Lines pass through the same parser as Kinesis's CloudWatch path (`decodeCloudWatchEvents`: MariaDB audit, pgaudit, QubeSight JSON); an unrecognised line goes to quarantine (source label `cloudwatch`). The source in the event table is `cloudwatch:<name>`.
* On restart the last overlap (default 5 min) is read again. Written events are recognised by the `log_id` in ClickHouse, events that were processed but not written (a server line not recorded, dropped by an ingest rule, sent to the queue) by `cloudwatch_logs_handled` (064) in PostgreSQL: the not-recorded counter is not incremented twice, a line deleted from the queue does not come back (`TestCWLRestartDoesNotRecountOrRequeueHandledEvents`). The integration card becomes "connected" on every successful round and "failed" on a group that cannot be read; a CloudWatch-type Kinesis integration also writes "connected" (`flow-ok`) while data flows.
* Tests (`internal/worker/cloudwatchlogs*_test.go`, `internal/awslogs`, `internal/api/cloudwatch_logs_test.go`):
  * unit: window/cursor/overlap calculation, a late event (old time, new ingest), the same `log_id` on re-read, an empty page + token, re-requesting the same page with an increasing wait on throttling, a shared per-region limiter and its penalty, the cursor not advancing on a write error, quarantine being written once, taking over from a stored cursor; the JSON 1.1 client (SigV4 headers, error classification) against a fake HTTP endpoint;
  * PostgreSQL + ClickHouse: `TestCWLEmulatorEndToEnd` with an in-process CloudWatch Logs emulator (PutLogEvents gives the event id and ingest time, FilterLogEvents filters by event time and pages 3 at a time) real client → reader → ClickHouse; the cursor in `metadata_checkpoints`, a late event, no loss on restart and no physical duplicate row, quarantine not multiplying, the eventId being the same in two reads; `TestCWLGroupLeaseTakeoverWithPostgres` takeover with a real PostgreSQL session lock;
  * moto: `TestCWLMotoEndToEnd` runs the same scenario against moto's CloudWatch Logs API (skipped if `QUBESIGHT_TEST_AWS_ENDPOINT` is not set).

## How policies apply to cloud sources

Event Hub, Kinesis, syslog and Filebeat events pass through the same point (`IngestionWorker.flushBatch`):

1. **Ingest policy** (Pipeline → Ingest Policies): ordered rules, the first match decides (`IGNORE` does not write the row, `LOG` writes; if there is no match it is written). Fields: `db_user`, `db_name`, `source_program`, `client_ip`, `server_ip`, `hostnames`, `os_user`, `service_name`, `server_type`, `objects`, `verb`, `command`.
2. **DB_ALERT system rule** (Pipeline → Parsing rules → Rules → *Layer 2*): the condition JSON is `query_category`, `db_user`, `client_ip`, `affected_tables`. A matching row gets `severity=CRITICAL`, `risk_score=100`. The table mapping is **schema aware**: a `"salary"` rule catches `salary`, `dbo.salary`, `hr.dbo.salary` queries
   (otherwise it would be possible to evade the rule by qualifying the query with the schema); a `"dbo.salary"` rule matches `dbo.salary` and `hr.dbo.salary`, it does not match `salary` without a schema (the default schema is unknown). There is no case or quote/bracket distinction. Tables are extracted from the **whole** statement: including `JOIN`, `WHERE ... IN (SELECT ...)` subqueries, derived tables, the `INSERT ... SELECT` source and `UNION` arms (previously only the top-level `FROM` list was looked at and `FROM orders o JOIN salary s` returned no tables).
3. **Quarantine:** an event that cannot be parsed or whose time is invalid is not lost; it is written to `unparsed_logs_queue` (with the source label: `eventhub`/`kinesis`) and to the PostgreSQL metadata quarantine. Payloads with binary/NUL are stored with visible escapes (`\x00`); the SHA-256 digest of the original bytes is in `raw_hash`.
   If a batch write fails midway the same batch is retried (at-least-once delivery); those quarantined in the earlier attempt are **not written a second time**.

## How to run

### 1. Go integration tests (emulators included, one command)

```bash
make test-cloud-emulators ACCEPT_EULA=Y
```

It starts the emulators clean, runs the `-run Emulator` tests and removes the emulators. For ClickHouse `QUBESIGHT_TEST_CLICKHOUSE_ADDR` (+ `QUBESIGHT_TEST_CLICKHOUSE_PASSWORD`) must be defined; a disposable database is opened. If the environment variables are missing the tests are skipped.
Coverage: real-format Azure SQL audit messages to Event Hub (batched records, login events, corrupt/Avro/raw payloads), MariaDB + pgaudit lines to Kinesis via CloudWatch; the real consumer loops and the ClickHouse write path;
ingest policy IGNORE, DB_ALERT, quarantine counts, no duplicate records on worker restart, checkpoint, "test the connection" endpoints (valid / nonexistent hub / unreachable address / TLS mismatch).

### 2. With the real stack (API → worker → ClickHouse → UI)

```bash
# 1) Emulators (clean start required: the topic must be empty)
ACCEPT_EULA=Y docker compose -f scripts/cloud-emulators/docker-compose.yml -p qs-cloud-emulators down -v
ACCEPT_EULA=Y docker compose -f scripts/cloud-emulators/docker-compose.yml -p qs-cloud-emulators up -d

# 2) A disposable stack (in a separate directory, with a separate project name/ports); add this to .env and install
echo 'COMPOSE_FILE=docker-compose.yml:scripts/cloud-emulators/stack-override.yml' >> .env
./install.sh --yes --no-restore

# 3) Verification: sets up the integrations and policies with the API, sends traffic, counts what lands in ClickHouse
python3 scripts/cloud-emulators/stack_e2e.py --env /path/to/disposable-stack/.env --disposable --restart-worker
```

`stack_e2e.py` changes the ingest policy and system rules; run it only on a disposable stack (`--disposable` is mandatory). It performs 31 checks: connection tests, parsed fields, those ignored by the ingest policy, DB_ALERT,
quarantine counts (no duplicate records), integration card counters (the API the UI reads), the same row counts after a worker restart, and every event being written exactly once in the live flow.

To watch live in the UI you can send continuous traffic to the same emulators:

```bash
cd cmd/control-plane
go run ./tools/cloudsim azure -scenario stream -count 500 -interval 100ms     # Event Hub: add an integration with bootstrap eventhubs-emulator:9092 (TLS off)
go run ./tools/cloudsim aws   -scenario stream -count 500 -interval 100ms     # Kinesis: stream qs-rds-audit, region us-east-1, key/secret key test/test
```

(The `audit` scenario sends a fixed countable set for policy tests; `stream` produces random but realistic live traffic.) On the Kinesis side the stack's worker is pointed at moto with `AWS_ENDPOINT_URL_KINESIS` (the override file sets this; this variable is not defined in production).

## Limits

* The payloads are built from the producers' documentation; no real Azure/AWS samples were available. In particular the form in which data reaches Event Hubs (plain JSON, `_s` suffixed, or Avro-wrapped) depends on your setup. **Trying once with a real Azure SQL / RDS (BUG-01) is still needed.**
* Only the Kafka endpoint was tried with the Event Hub emulator; AMQP producers were not tried. The emulator does not imitate Azure's TLS (9093), quotas and partition limits.
* pgaudit carries no success information (`succeeded` is empty); MySQL audit time is taken as UTC (RDS servers are in UTC).
* The capacity limits are those of the emulators, not of the product; for the product's ingest rate, overrun behaviour and scaling see [PERFORMANCE.md](PERFORMANCE.md).

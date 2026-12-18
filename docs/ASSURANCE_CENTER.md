# Assurance Center

This is the section that answers the questions customers and auditors most often ask about data activity monitoring systems **from the live system state**,
showing the evidence next to every answer. No answer is fixed text: each question rests on a running feature, a live probe or
a signed record; if a feature is off or missing, the answer honestly becomes "no / partly" and says what is missing.

UI: the **Assurance Center** group in the sidebar (`/assurance/**`). Source Health is in the **Data Sources** group (`/sources/health`),
Backup and DR are under **Platform → Data and Backup** (`/data`), and the cluster and platform components are under **Platform → System and cluster** (`/system`);
the old addresses redirect to their new places. All texts are bilingual (TR/EN).

## 1. Question → where the answer is

| # | Question | UI | Evidence / API |
|---|------|--------|-------------|
| 1 | Who has accessed the database systems? | Assurance Overview, Dashboards → Audit | `dash_object_access` summaries; `GET /api/v1/assurance/overview` |
| 2 | What is the password policy and is it enforced? | Identity & Access → Password and session | The policy enforced in code (`internal/auth/policy.go`); a comparison with PCI DSS 4.0; `GET/PUT …/identity/password-policy` |
| 3 | Is there LDAP/AD and SSO (OIDC) integration? | Identity & Access → LDAP / SSO | Live connection/search test, test sign-in; `…/identity/ldap`, `…/ldap/test`, `…/ldap/test-login`; `…/identity/sso`, `…/sso/test`, `…/sso/probe` (SSO: discovery, signing keys, authorization/token endpoint, incoming group and role mapping); Guardium-side LDAP configuration |
| 4 | When are backups taken, and are they verified? | Data and Backup → Backup | Encrypted (AES-256-GCM, QSB1) PostgreSQL backup + ClickHouse `BACKUP … TO S3`; verification and restore rehearsal; `…/backup/*` |
| 5 | Is there a DR environment? | Data and Backup → DR | The declared topology + a **live probe** of the replication endpoints; `…/dr/readiness` |
| 6 | If there is a problem in one zone, does it continue in another zone? | Same page — region loss simulation | A per-function survival calculation for each region; if there is no replication, the answer is "restore from backup only" |
| 7 | How is it proven that data was not modified? | Audit & Integrity → Immutable Archive | Every 10-minute block is written to a Parquet file locked with S3 Object Lock (COMPLIANCE); ClickHouse is verified row by row against the locked copy, and differences are shown in their original/current forms ([IMMUTABLE_ARCHIVE.md](IMMUTABLE_ARCHIVE.md)); `…/coldtier/*` |
| 8 | Where are the self-audit logs? | Audit & Integrity → Events, Chain verification | An append-only PostgreSQL table (protected by a trigger + privileges), hash chain + signature, forwarding to SIEM; `…/audit/*` |
| 9 | Are the people who manage accounts and the administrator separate? Where is the proof? | Identity & Access → Separation of duties | The `access_manager` role, the SoD policy, the **live role matrix** (the real decision function), records of rejected attempts; `…/identity/sod` |
| 10 | Are alerts raised when there is a problem in the system? | Alerts, Source Health | 24 built-in rules (including health); `…/alert-rules`, `…/platform/components` |
| 11 | Are problems notified by syslog/e-mail? | Alerts → Notification channels | SMTP, syslog (RFC 5424/CEF), webhook (HMAC), Slack, Teams, PagerDuty; persistent queue, retry; channel test |
| 12 | Do administrator actions go to syslog/SIEM? | Audit & Integrity → "Where does it go?" | The open syslog/webhook channels of `audit_forward`, pending/forwarded counters |
| 13 | Are actions on critical tables alerted? | Alerts → Coverage matrix | A sensitivity level × operation matrix (conditional/unconditional, does it reach a notification channel); simulation and backtest |
| 14 | Who has accessed customer (sensitive) data? | Sensitive Data → Overview / Catalog | A user × object × operation access matrix; `…/sensitive/overview`, `…/sensitive/access` |
| 15 | Actions on which tables are monitored? | Sensitive Data → Catalog | The sensitive object catalog (a live count such as 88 objects), monitored/inactive distinction |
| 16 | What was sensitivity determined by? | Sensitive Data → Catalog (rationale), Scan and Rules | Rule + matching word/ratio + weight evidence (name rules and the **active scan** that connects to the server, see §7); a manual label always takes priority |
| 17 | Does INSERT/DELETE on a sensitive table raise an alert? | Alerts | The `sensitive-insert`, `sensitive-delete` rules + e-mail/syslog delivery |
| 18 | If audit is turned off on MongoDB etc., is there an alert? | Alerts, Source Health | `audit-disabled` (engine-specific command patterns) + `source-silence` (the expected silence learned from the source's own history) |
| 19 | Is the last audit time from the server monitored? | Source Health | The last record received per source, the longest expected silence, the "audit may have been turned off" flag |

The **Assurance Overview** page calculates the 19 questions live (45 s cache, warmed in the background), gives a 0–100 score and produces a signed **evidence pack**:
`GET /api/v1/assurance/evidence?format=html&lang=tr|en` (printable) and `format=json&download=1` (SHA-256 + Ed25519 signed; independently verifiable).

## 2. Roles

| Role | What it can do |
|-----|----------------|
| `admin` | Everything (except account/session management while separation of duties is enforced) |
| `access_manager` | **Only** account and session management, separation-of-duties (SoD) setting and identity sources (LDAP/SSO settings and connection test); **reads** the password/MFA policy, sees account-related audit events. Cannot reach the data/configuration/report endpoints and cannot **write** the password/MFA policy (account management and policy management are in separate roles) |
| `analyst`, `dba` | Alerts, sensitive data, source health (read + alert acknowledge/resolve) |
| `auditor` | Read-only |

The decision is made in a single function (`auth.Decide`); the middleware and the "live role matrix" evidence use the same function, so the evidence reflects the real enforcement.
The menu is hidden by role and capability; the real authorization is on the server.

## 3. Identity and session security

* The password policy is **enforced in code** (the default is based on PCI DSS 4.0): ≥12 characters, ≥3 character classes, the last 4 passwords cannot be reused,
  90 days, a 30-minute lockout after 10 failed attempts, 15 minutes idle, 12 hours maximum session, a ban on the user name and common passwords.
  Existing weak passwords are only flagged; if `enforce_on_login` is enabled, a change becomes mandatory at sign-in.
* A temporary/expired password: no endpoint other than the `/change-password` screen opens (server and UI).
* Idle: the UI closes the session unless user input continues (shared between tabs, warns 60 s in advance); the server also applies its own counter.
* LDAP/AD: `ldaps://` or StartTLS, CA certificate, the service account password is stored encrypted (anonymous search if the service account is empty); group → role mapping (a default role if there is no match); if conflicting roles combine, the **least privileged role** is given;
  automatic account creation at first sign-in. `admin` and `access_manager` write the configuration. **While SoD is enforced**, the admin cannot add a new or changed mapping that grants the admin/access_manager role and cannot change the directory identity (server, bind DN, TLS trust, search root, user/group resolution fields) (`403`, `ldap_config_rejected`/`denied`; SEC-02 #16): the access_manager does these. Privileged mappings saved earlier remain valid (sign-in does not break); other changes are open to the admin.
* **SSO (OpenID Connect; Okta, Microsoft Entra ID, Keycloak …):** Identity & Access → SSO. The browser is redirected to the identity provider (the password / **passkey–Touch ID** is verified there), and QubeSight verifies the signed result; the role comes from the group/role mapping (the default role if there is no match, the least privileged role on conflict);
  the account is created automatically at first sign-in (source `oidc`, passwordless). `admin` and `access_manager` write the configuration (while SoD is enforced, the lock in LDAP applies here too: the privileged mapping and the provider identity are only with the access_manager); local administrator sign-in always works. Setup guide, test sign-in and details: [SSO.md](SSO.md).
* **Local sign-in rule while LDAP is active:** only the local `admin` and `access_manager` accounts can sign in with a password (emergency / break-glass; the system can be entered even while the directory is unreachable),
  everyone else signs in with a directory account. Even if the local password is correct, sign-in is rejected for analyst/dba/auditor (`403 local_login_disabled`); a wrong password always gives the generic `401` (the existence of the account does not leak).
  When LDAP is enabled, the open sessions of these accounts are terminated, the account list marks them "Local sign-in disabled (LDAP)", and the LDAP tab shows the accounts that will be closed before enabling.
  While LDAP is active, only a **local** account with the `admin`/`access_manager` role can be created (others come from the directory); LDAP cannot be enabled unless there is at least one active local emergency account.
  The old `local_fallback` setting is no longer used (the rule is fixed).
* **Account manager:** on the first installation on an empty database `accessmgr` (role `access_manager`) is created; its password is generated randomly and written to the file `secrets/accessmgr_password`, and it must be changed at first sign-in
  (`BOOTSTRAP_ACCESS_MANAGER_USER`; `none` turns it off). Role assignments are made with the fixed five roles (admin, access_manager, analyst, dba, auditor) and extra permissions per user; there are no user-defined (custom) roles.
  **There is no per-database scope:** a role sees the activity data of all monitored databases to the extent its role allows. The old "Assigned databases" (`assigned_dbs`) field was removed because it was not enforced in any query (SEC-02 #3); the API accepts this field but ignores it (a warning is returned in the response for a non-empty value) and no longer returns it. A real database scope will be added later as a separate feature.
* **Two-step verification (MFA)** is built in (TOTP + recovery codes; local and LDAP accounts that sign in with a password, SSO accounts are exempt): the policy is on the Identity & Access → MFA tab (on/off; not required / administrators / everyone), user setup is on the Account security page, reset is on the Users tab. "MFA off", "no MFA for administrators" and "unenrolled accounts" are Assurance Overview findings. Details: [MFA.md](MFA.md).

## 4. Alerts and notification

Built-in rules (`GET /api/v1/assurance/alert-rules`): DELETE/TRUNCATE, UPDATE, DDL, INSERT, bulk read, off-hours access on a sensitive object; privilege/account change;
audit disabling; sign-in density; source silence; Guardium policy alert; health rules (log integrity, self-audit cannot be written, SIEM stream behind, notification channel faulty,
pre-account delay, disk, no active channel, platform component unreachable, restore errors, backup late/failed, restore rehearsal, sensitive data scan failing repeatedly).

* The same event does not raise an alert again (fingerprint + suppression window; the counter increases), acknowledge/resolve is recorded with identity, and health alerts are resolved automatically when the condition is fixed.
* Raw SQL is not sent in the notification (there is an "include SQL text" option per channel). The alert link is based on `QUBESIGHT_PUBLIC_URL` and opens the alert detail.
* The coverage matrix clearly shows which level × operation raises no alert at all (a blind spot).
* Every rule is proven without going live by a **backtest** (on real data, without raising alerts) and a **simulation** (a synthetic event; marked `TEST`).

## 5. Data ingest paths (Guardium, Event Hub, Kinesis, Filebeat)

The assurance features work on `global_db_activity_logs`. Because the sources other than Guardium (Event Hub, Kinesis, Filebeat) do not fill the `request_type`/`objects` fields
like Guardium, the following completions are made at ingest: `request_type = DB_SQL` if there is SQL/command; the parsed tables if `objects` is empty; for texts such as T-SQL that
the MySQL-grammar parser cannot resolve, table names are extracted with a regular expression. If the producer's verb is not an operation (MongoDB `authCheck`, Azure SQL `BATCH COMPLETED`), the operation class is determined from the first
word of the command; the local address (127.0.0.1) is not counted as an asset id (the host name is used in MongoDB audit rows). The Filebeat event time is converted to UTC.

For the Event Hub and Kinesis payload formats (Azure SQL audit, RDS MariaDB/pgaudit rows, the CloudWatch envelope), account-free verification with emulators and the limits: [CLOUD_INGEST_TESTING.md](CLOUD_INGEST_TESTING.md).

End-to-end verification: `TestE2EAllIngestionSourcesRaiseSensitiveAlertsAndNotify` — raw payloads from the three sources pass through the real decoders and the ClickHouse write path, enter the sensitive object
catalog, the DELETE/INSERT/audit-disable alerts arise and reach e-mail + syslog, and source health becomes visible.

## 6. Backup and DR

UI: Platform → **Data and Backup** (`/data`): Backup · Backup settings · DR (readiness, drills, topology) · Retention.

* The PostgreSQL metadata backup (QSB1: our own format, AES-256-GCM, no `pg_dump` needed): local directory (`BACKUP_DIR`) + optional S3 (our own SigV4 client; MinIO/AWS).
  The key is `BACKUP_ENCRYPTION_KEY`, or derived from `GUARDIUM_SECRET_KEY` if absent.
* Verification: decryption, re-verification of the self-audit chain inside the backup and its agreement with the live chain head.
  Tables are written in primary key order: PostgreSQL heap order does not preserve insertion order, and chain verification expects the rows to come by sequence number.
* Restore rehearsal: the backup is loaded into a temporary schema, RTO/RPO is measured, and it is written to the append-only record. The automatic rehearsal interval is configurable.
* ClickHouse: `BACKUP … TO S3` and verification by restoring into a temporary database.
* DR: the topology (regions, placement, replicas) is declared; the replication endpoints are probed live; failover/tabletop drills are recorded by hand.
* Guardium's own backup/archiving activity is derived as evidence from the restored `ga_*` tables.

## 7. Sensitive data scan (active)

Sensitivity is fed from three sources: object names seen in the logs, **log discovery** from the SQL texts in the logs (§7.1; no account needed), and the **active scan** made by connecting to the database servers.
Catalog = log inventory + name rules + log evidence + scan findings + manual label (priority: manual > scan > name rule + log evidence > logs only). UI: **Sensitive Data → Active scan** and **Sensitive Data → Discovery from logs**.

**Flow**

1. **Discovery.** The database servers seen in the logs (`global_db_activity_logs`, including restored archives) and the databases seen on them are added automatically as targets
   (engine, address, port, Oracle service name). The port in the logs is sometimes a client/ephemeral port; therefore if the default port was seen in the logs it is chosen, otherwise the dominant and plausible port.
   Records of the same server that appear only with a host name are merged into the same engine's target with an IP. Fields you changed by hand are not overwritten at the next discovery, and a target you said to "ignore" stays ignored.
   Discovery refreshes itself every 6 hours; it can also be run by hand with "Rediscover from logs". A server can also be added by hand.
2. **Credentials.** For each target only the scan account's **user name and password** are entered (click the row → Enter credentials). The password is stored encrypted with AES-256-GCM (`GUARDIUM_SECRET_KEY`) and
   is write-only: it does not appear in any API response, on the screen, in an error message or in the audit record (there only the user name); the forms in driver error messages (URL-encoded, user info) are also
   masked. Only `admin` can enter it. **If the address or port is changed by hand, the saved password is deleted** (so that the write-only password cannot be redirected to another endpoint and tried); the user name stays, the password
   is entered again. If `GUARDIUM_SECRET_KEY` is not defined, passwords are encrypted with a development key known in the source code: the Active scan tab and the score card show this as a warning; define it in production
   (if you change it later, the passwords must be entered again). The server address can only be a server name or an IP (`address:port`, spaces, special characters and numeric-looking names are rejected; if the name resolves to a link-local
   `169.254.0.0/16` address it is rejected).
3. **Test the connection.** It tries without saving; it tells the error class (authentication / network / TLS / privilege / timeout / configuration) and what to do.
4. **Scan.** It connects read-only (PostgreSQL `default_transaction_read_only`, MySQL `SET SESSION TRANSACTION READ ONLY`, SQL Server `NOLOCK` + `LOCK_TIMEOUT`; Oracle, MongoDB and Couchbase run only
   read queries). Database → table → column metadata is read; table and column names are evaluated with the rules. Then, with the tables seen in the logs whose names are sensitive taking priority
   (at most 300 tables per database), sample values per column (default 100 rows) are taken and tested with the rules **in memory only**. The raw value is not stored; only the match count, ratio and the
   masked shape (digit → `N`, letter → `A`; a fixed shape for a connection-address finding, even the length/punctuation of an embedded password is not stored) are kept permanently. Tables with many columns are sampled in chunks of at most 60 columns
   (at most 300 columns); array fields (MongoDB/Couchbase `array`, PostgreSQL `text[]`) are expanded into their elements and evaluated; PostgreSQL materialized views are scanned too. If there is an error in one database,
   the others are scanned; the run is abandoned after 5 consecutive connection errors. If no database can be scanned (network down, connection limit, no privilege) the run counts as **failed** (back-off + alert); if only some
   cannot be scanned, it ends as "partial". In PostgreSQL and SQL Server, the connection is released when a database finishes (the connection limit does not fill up on a server with hundreds of databases).
5. **Catalog.** Findings are reflected in the table: they match the object in the log inventory (asset + table name + database/schema); sensitive tables never seen in the logs but scanned are also listed with the **scan** source (event count 0).
   If a column is deleted or a rule is turned off, the finding disappears at the next scan; the catalog is rebuilt at the end of every run. An old finding is deleted only to the extent that the run **actually re-evaluated** that table:
   the earlier value findings of a table whose content could not be sampled (timeout, privilege, limit) are kept, so that a temporary error does not lead to a "no sensitive data" result and fluctuation in the catalog; if content scanning is turned off,
   the value findings disappear; the findings of a table deleted from the server disappear.
6. **Scheduling.** Every 24 hours by default (general setting or per target 1–720 hours), at most 2 servers at the same time (the scheduler starts only as many targets as there are free slots). On error, exponential back-off
   (15 min × 2ⁿ, not exceeding the interval). Runs work with a 5-minute lease and a heartbeat extends the lease: if the control plane crashes/restarts, when the lease expires (in each minute-round) the interrupted run counts as failed and
   is retried with back-off; a driver crash does not bring the process down, it fails the run. "Scan now" and "Cancel" can be used by hand (a cancelled scan does not restart immediately: the next scan is pushed forward by the interval).
   Settings tab: interval, sample rows, table upper limit, concurrency, discovery interval, turning off content scanning.
   **TLS (SEC-02 R2 + review)**: newly added and discovered targets start with `verify`; only `verify` protects against a man in the middle (MITM) on the network: the certificate is verified with the target's
   **CA certificate (PEM)** field (Settings tab / add dialog, `tls_ca_pem`; for in-house or self-signed CAs) or, if the field is empty, with the control plane's system trust
   store and the address. `prefer`/`require` encrypt the connection but **do not verify** the certificate: an active man in the middle can terminate TLS with their own certificate and see the scan
   account's authentication; depending on the engine this is the password itself (PostgreSQL clear text/MD5, MySQL caching_sha2/sha256 full authentication, SQL Server Login7, Couchbase
   HTTP Basic; SCRAM does not send the password but the interceptor can still read the session). These targets (and `disable`, which is deliberately a plain connection) appear in the list as "unprotected (open to MITM)" and `tls_unprotected: true` is returned in the API. Old `prefer`
   records are not changed automatically and continue to work. The assurance that remains in these modes: for a target with a password entered, no mode falls back to a plain (non-TLS) connection (`prefer` = `require`;
   PostgreSQL stops on an 'N' reply, MySQL stops on a server without TLS; SQL Server is not retried with `encrypt=disable`; Couchbase does not switch to plain HTTP, MongoDB does not switch to a plain connection), so the password at
   least does not go exposed to passive eavesdropping. In Oracle `prefer` is a plain connection (choose `require`/`verify` for TLS and enter the TCPS port).

**Engines:** PostgreSQL, MySQL/MariaDB, SQL Server, Oracle, MongoDB, Couchbase. Other engines (DB2, Sybase …) are monitored only as log sources; the target appears as "Not supported".

**Default rules** (Sensitive Data → Classification rules; all can be turned off, custom rules can be added):

| Target | Type | Examples |
|-------|-----|----------|
| Table name | word list | payment card, identity, health, password/secret key, bank account, salary/payroll, customer/person, contact, user account |
| Column name | word list | card no, T.C. identity, tax no, IBAN/account, password/key, token/digest, e-mail, phone, address, person name, birth, demographic, health, finance, biometric, special-category data |
| Value | regular expression (RE2) + optional checksum algorithm | payment card (Luhn + scheme prefix), T.C. identity no, IBAN (mod 97), tax no, US SSN, e-mail, phone (TR/international), private key, connection string, AWS key, JWT, password hash (bcrypt/argon2/crypt), hexadecimal digest, vehicle plate, ICD-10 |
| Value | list | blood group, gender, person first/last name (all words must be in the list) |

Value rules require at least 20% (default) of the sampled non-empty values and at least 3 values to match; this is changed per rule. Rules with a name hint (e.g. hexadecimal digest) apply only to columns whose name fits.
The regular expressions are RE2 (they run in linear time with input length; there is no catastrophic backtracking). The **rule tester** (`POST /api/v1/assurance/sensitive/rules/test`, `admin` + `analyst`) tries a rule with sample values without saving.

**Scan account (least privilege, read-only).** The "How do I create a scan account?" dialog in the UI gives the script for each engine; in summary:

| Engine | Required |
|-------|---------|
| PostgreSQL | a `LOGIN` role + `default_transaction_read_only`; `CONNECT` on the database to be scanned, `USAGE` on the schema and `SELECT ON ALL TABLES` |
| MySQL | `GRANT SELECT ON *.*` (or only the schemas to be scanned) |
| SQL Server | `VIEW ANY DEFINITION` + `db_datareader` in each database |
| Oracle | `CREATE SESSION`, `SELECT_CATALOG_ROLE`, `SELECT` on the schemas/tables to be scanned (service name is mandatory) |
| MongoDB | `readAnyDatabase` + `clusterMonitor` (admin) |
| Couchbase | `Query Select`, `Query System Catalog`, `Data Reader`; a primary index on the collection |

**Roles and audit.** Read: `admin`, `analyst`, `dba`, `auditor`; target/credential/scan/setting write: `admin` only; rule tester: `admin` + `analyst`. Every action is written to the self-audit (`scan_target_*`, `scan_credentials_*`,
`scan_started/completed/failed`); there is no password or raw value in the records.

**Assurance integration.** The "What was sensitivity determined by?" item in the score card shows the scan coverage (how many of the servers found from the logs are scanned, the number of sensitive columns, the last scan);
if there is a server with no scan account entered or whose scan failed, it gives a **warning** and states the gap. A "Sensitive data scan" section is added to the evidence pack. The `health-scan-failed` rule raises an alert when a server's scan has failed 3
times in a row (the next successful scan resolves the alert).

**API** (`/api/v1/assurance/sensitive/…`): `scan/overview`, `scan/targets` (GET/POST), `scan/targets/{id}` (GET/PUT/DELETE), `…/ignore`, `…/credentials` (PUT/DELETE), `…/test`, `…/scan`, `…/cancel`, `…/runs`,
`scan/findings`, `scan/discover`, `scan/settings` (GET/PUT), `rules/test`.

**Limits.** Because the port is derived from the logs it may not always be right: correct it from the target's Settings tab (the password is entered again). Sampling is "the first N rows" (there is no ordering): in very large tables
   the first rows may not represent all the data. The person-name value rule is searched only in columns whose name suggests a person/name (so that ordinary values such as colour or material do not collide with the surname list). The scan sees only the objects the account can see; tables that cannot be sampled (no privilege) are skipped, the run counts as completed "Partially" and the warning appears in the target's History tab.
Oracle does not support a read-only transaction; the account should have only the `SELECT` privilege. MongoDB and Couchbase are schemaless: columns are derived from the sampled documents (nested fields are flattened as `a.b`);
Couchbase sampling uses N1QL and requires a primary index on the collection. The person-name list covers Turkish and common English names; extend the list from the rule editor.

**Test environment.** `cmd/control-plane/tools/scanfixture` creates a single-use PostgreSQL database with fake (algorithm-passing) card/T.C. identity/IBAN/e-mail data and a read-only scan account
(`-out file.json`), changes its contents (`-mutate file.json -op add|drop`) and deletes it (`-drop file.json`); it does not touch real data. `-engine mongodb` (with the QS_MONGO_ADDR / QS_MONGO_USER / QS_MONGO_PASSWORD environment
variables, an administrator account) does the same for MongoDB: a single-use database + a read-only account with the roles in the help (`readAnyDatabase` + `clusterMonitor`). An example for a local MongoDB:
`docker run -d -p 127.0.0.1:37017:27017 -e MONGO_INITDB_ROOT_USERNAME=… -e MONGO_INITDB_ROOT_PASSWORD=… mongo:7`.

**Verification status.** The connectors have been tried against live servers: PostgreSQL (16), MySQL, MongoDB (7; with `QUBESIGHT_TEST_MONGODB_FIXTURE=file.json`, `TestMongoConnectorAgainstLiveServer`). Couchbase is tested against a fake N1QL
HTTP service (credentials, arguments, before/after 7.0, error classes, TLS, redirects); the SQL Server and Oracle connectors have only unit tests (SQL generation, quoting, error classes):
when connecting these two engines to a real server for the first time, try them with "Test the connection".

### 7.1 Discovery from logs (no account needed)

It finds sensitive columns/values also for servers that have no scan account: the SQL (and MongoDB/Couchbase command) texts in the audit logs are analysed. UI: **Sensitive Data → Discovery from logs**.

1. **Analysis.** SQL texts are taken from `DB_SQL` events (those that have an object list). `internal/sqlmine` — a light, dialect-independent (PostgreSQL, MySQL, SQL Server, Oracle, N1QL, Mongo commands)
   lexical analyser — extracts from the statements the tables, the columns and the constants bound to a column: `WHERE column = 'value'`, `IN (…)`, `BETWEEN`, `INSERT (columns) VALUES (…)`, `UPDATE SET`, JSON fields.
   For a statement it does not understand it produces nothing instead of producing a wrong column; it does not crash on any input and runs linearly with input (80 thousand statements from a real log ≈ 0.4 s).
2. **Evidence.** Column names are tested with the column rules; values bound to a column with the value rules (regex, list, Luhn/T.C. identity/IBAN checksum). Constants that cannot be bound to a column (an `INSERT` without a column list)
   are evaluated only with the rules that have a checksum algorithm and are listed with the `(?)` column.
3. **Attribution.** A column qualified with an alias or table name is bound to that table; an unqualified column is bound only in a single-table statement (in a join it cannot be known which table it belongs to); SQL with no table found
   (`EXEC`/`CALL`) is not bound to a column; in JSON commands the fields belong to the command's target object. Aliases defined with `AS name`, `FROM (subquery) name` aliases, the `SELECT … INTO new_table` target and comments
   (MySQL `#`) are not counted as columns; `LIKE '%…%'` patterns and `REGEXP`/`RLIKE` expressions are not counted as values. In MySQL/MariaDB double-quoted text is a string (an identifier in other dialects). System/dictionary objects are skipped.
   **MongoDB:** Guardium's command envelope (`db.$cmd.command({…, '$db': …})`) is recognised — the command name and options (`lsid`, `ordered`…) and the wrapper fields (`filter`, `documents`, `updates[].q/u`…) are skipped, user fields are
   evaluated as `tckn` rather than `filter.tckn`; events that refer to more than one collection (`$lookup`…) are skipped because it cannot be known which of them a field belongs to.
4. **False-positive protection.** Because log samples are small, value evidence requires at least **2 distinct matches** (except those whose structure is strong by itself — e-mail, private key, connection string, AWS key, JWT, password hash, IBAN);
   the rule's own minimum ratio/match thresholds also apply.
5. **Window and sampling.** Each run samples at most `samples_per_object` (48) **distinct** statements per object (a statement is truncated to 3000 bytes, the beginning of longer ones is used), in a window that covers at most `window_days` (400) days back from the data's newest event and at most `max_rows` (30 million) events:
   millions of repeats of the same statement do not inflate the counts. If the newest day alone exceeds `max_rows`, the day is split into hours and taken from the newest
   hours until the budget is full. Very busy days are split into hourly slices. ClickHouse queries are limited to 4 threads / 600 s / 6 GB; if a slice cannot be read (e.g. a memory limit) it is split in two and retried with the sample count
   halved; on the Go side there is a memory budget for statement texts (if it fills, the run ends "partial"), and if the 25-minute time budget fills it is also "partial". If the logs, settings and rules have not changed,
   the run says "no change" and rewrites nothing (signature: newest event + event count + settings + rule fingerprint).
6. **Sticky evidence.** Because the sample may change from run to run, evidence is sticky: it is refreshed as long as it is seen, and not being seen in one run does not delete it (so that it does not flicker in the catalog); evidence **not seen at all for 60 days** is removed
   (the evidence of objects that fall outside the window goes the same way). When rules or settings change and on "Re-analyse from scratch", the evidence of the objects examined is recalculated from scratch (what is no longer valid is removed immediately). Run history is kept 180 days.
7. **Privacy.** Raw SQL and raw values are stored nowhere (`log_findings`: column name, rule, match count/ratio, masked shape). Only text that looks like a column name is stored as a column name (at most 128 characters,
   at most 2 spaces, containing no punctuation/e-mail/long digit sequence): a string read in the wrong mode or a dynamic JSON key cannot leak as a column name. The tests verify this.
8. **Catalog.** Findings appear in the catalog as `log:` evidence under the same (database, object) key as in the log inventory. Objects that the name rule and the scan did not find become new rows with the **log** source; an object already found by a name rule or
   by a scan keeps its source and gains extra evidence; a manual label is always above. Objects that hold no data, such as procedures/functions, are not included. The catalog is rebuilt at the end of every run (including the ClickHouse mirror).
9. **Scheduling.** Every 6 hours by default (1–168 hours; the first run ~90 s after startup), a single analysis in the cluster (a PostgreSQL advisory lock; the connection holding the lock is polled every 20 s, and if it drops and the lock is lost the run is
   abandoned as "lock lost"; if the process crashes the lock is released by itself and a stuck run is closed at the next startup; another instance's running run is not disturbed). If the setting cannot be read the scheduler does not run; if the record is corrupt/invalid the default
   limits are used but the "off" preference is kept. Settings: frequency, window, maximum events, statements per object, maximum objects. "Analyse now", "Re-analyse from scratch" (without the change check, recalculates evidence from scratch) and
   "Reset findings" (deletion and signature clearing in a single operation; 409 while an analysis is running — in this or another instance) are used by hand.

**Roles, audit, integration.** Read: `admin`, `analyst`, `dba`, `auditor`; run/reset/settings: `admin` only. Self-audit: `log_discovery_started/completed/failed/reset/settings_changed`.
The `health-logmine-failed` rule raises an alert when the analysis has failed 3 times in a row (the next successful or "no change" run resolves it). The "What was sensitivity determined by?" item in the score card also describes log discovery
(objects with evidence, those found only from logs, the last analysis; a **warning** if the last analysis failed); a "Sensitive data discovery from logs" section is added to the evidence pack.

**API** (`/api/v1/assurance/sensitive/log/…`): `overview`, `findings`, `runs`, `run` (POST, `{force}`), `reset` (POST), `settings` (GET/PUT).

**Limits.** Bound variables (`:1`, `?`, `@p1`) carry no value: only column-name evidence results (`bind_var_val` is not read). Values passed only as procedure parameters and data not present in the SQL text are not seen.
Unqualified columns in joins are not attributed. The columns/values in the remainder of statements longer than 3000 bytes are missed. Sampling is the first distinct statements ClickHouse meets (random): in a table with many statements a rarely occurring
value may not appear in one run — this is why the evidence is sticky. The evidence is proportional to the richness of the log: a low-traffic table may be found only by the name rule; for a definitive result use it together with the active scan (§7).

## 8. Testing and verification

```bash
# Go: all tests (needs live PostgreSQL + ClickHouse)
export QUBESIGHT_TEST_POSTGRES_ADMIN_DSN=…            # a DSN with CREATE DATABASE privilege (the tests create a single-use database)
export QUBESIGHT_TEST_CLICKHOUSE_ADDR=host:9002 QUBESIGHT_TEST_CLICKHOUSE_PASSWORD=…
cd cmd/control-plane && go test ./... -count=1

# UI: type check + translation key parity (TR/EN)
cd ui && npx tsc --noEmit --incremental false && npm run check:i18n

# UI browser smoke tests (real control-plane + UI; the session is set up with an API token, the password is not typed into the UI)
QS_SMOKE_USER=… QS_SMOKE_PASSWORD=… node scripts/assurance-ui-smoke.cjs --lang=tr   # and --lang=en
QS_SMOKE_USER=… QS_SMOKE_PASSWORD=… node scripts/auth-ux-smoke.cjs --lang=tr         # forced password change + idle sign-out
QS_SMOKE_USER=… QS_SMOKE_PASSWORD=… node scripts/assurance-actions-smoke.cjs               # forms and actions (account/channel/rule/label/verification/scan)
QS_SMOKE_USER=… QS_SMOKE_PASSWORD=… node scripts/legacy-actions-smoke.cjs                  # actions of the old pages (ingest policy/Event Hub/Kinesis/group/recheck/Filebeat) + CSRF header
# (optional) a successful scan check against a real temporary PostgreSQL: first `go run ./tools/scanfixture -dsn … -out fx.json` (inside cmd/control-plane), then run with QS_SCAN_FIXTURE=fx.json; delete with `-drop fx.json`
```

`assurance-ui-smoke` catches console errors, 4xx/5xx API calls, untranslated keys and `undefined/NaN` text on every page/tab; it writes screenshots to the `QS_SMOKE_OUT` directory.
`assurance-actions-smoke` really clicks the forms and modes: create/disable/delete an account, create an SMTP and syslog channel → test (it reaches local listeners) → delete,
the backtest mode (including the close/response race), create/delete a custom rule, a manual label in the catalog, integrity and self-audit verification, the LDAP test,
the sensitive data scan (add a server by hand, enter credentials, the connection-test hint, a failed scan, the rule tester; a real scan → findings → catalog with `QS_SCAN_FIXTURE`; it checks that the single-use password that was typed appears in no response/screen)
and discovery from logs (analyse now → a new run appears in the analysis history and finishes → save the settings).
`legacy-actions-smoke` clicks the modifying actions of the Pipeline/Stream Sources/Guardium tabs that use a bare `fetch()` (ingest policy, Event Hub, Kinesis, QubeSight group, Guardium recheck, Filebeat key); it deletes what it created and verifies that every request carries `X-CSRF-Token` (the server rejects a cookie-authenticated modifying request without the header with 403; the header is added from a single place by `ui/src/lib/csrf.ts`).
`auth-ux-smoke` creates and deletes a temporary account: the `/change-password` enforcement on sign-in with a temporary password, the weak-password breach list, continuing with a valid password,
the idle warning when time is wound forward and the `/login?reason=idle` sign-out.
That Go response structs contain no nil slices/maps (JSON `null`) is also protected by a test (`nilCollections`).
That no Turkish letters/units remain in English fields is also protected by a test (`englishLeaks`): on the server `roundDurEN` is used for English duration text, and `factL`/`factYN`/`factCode` for language-dependent fact values.

Run all Go packages sequentially with `-p 1` (the packages share the same test PostgreSQL/ClickHouse; in a parallel run, false errors caused only by parallelism are seen).
The following tests were failing before the Assurance Center too and are unrelated to this work: those that need Docker (`TestCORE03C`, `TestCORE03D`, `TestCORE03F_*`), those that need a ClickHouse admin identity
(`TestRealWorkerProcessKillAndResume`, `TestSETUP03_ExistingClickHouseDoesNotWipeData`),
and `TestGuardiumSyncAPI_SnapshotsAndRollback` (the handler has deliberately returned 410 since 12 October).

## 9. Known limits

* MFA is TOTP only (no SMS/e-mail/push, WebAuthn/passkey); for passkeys the organisation's OIDC provider (SSO) is used. Details and limits: [MFA.md](MFA.md).
* The classification that comes from the log inventory is name-based; column/value evidence comes by two routes: account-free **discovery from logs** from the SQL texts in the logs (§7.1; only statements seen in the log) and the **active scan** on servers with a scan account entered (§7;
  it samples table content). It is complemented by manual labelling and custom rules.
* The server region/replication is not discovered automatically; it is declared and the endpoints are probed.
* The `qs_sensitive_objects` and `dash_*` summaries are derived data; they are rebuilt from scratch once when the operation class/asset expressions change (`assurance_tables_v2`).

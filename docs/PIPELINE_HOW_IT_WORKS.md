# How does the Pipeline work?

The Pipeline screen (Platform → Pipeline) is made of six tabs that follow the path of a log line in order: **Flow** (overview), **Parsing**
(reading), **Storage rules** (the decision to store), **Noise management**, **Threats and marking**, **Diagnostics**. This document explains the path of a line from ingest
to storage, what each screen changes, and which lines are stored and which are not.

## 1. The data path (step by step)

```
 Source                         Transport              Parsing (READING)                     Decision (STORING)       Store
 ─────────────────────────────  ─────────────────────  ────────────────────────────────────  ───────────────────────  ───────────────────────────
 Guardium live (SNMP listener,  ─┐
   syslog, e-mail alert)          │
 Generic syslog (any device)     ─┼─► Vector 5140/6514 ─► parse_raw (VRL):                 ─► Kafka raw-db-logs ─► Worker:
                                  │   (allowlist)          1) built-in Guardium LEEF               (is_parsed flag)        ├─ is_parsed=false → unparsed_logs_queue
                                  │                        2) YOUR parse rules                                             │                    (Unrecognized logs)
                                  │                           (PARSER_RULE, newest first)                                  ├─ ingest policy (LOG/IGNORE/DIRECT)
                                  │                        3) built-in Guardium JSON template                              ├─ SQL parsing → query_category
                                  │                        4) none: is_parsed=false                                        └─ global_db_activity_logs
                                  │                      apply_policies: Ignore (IGNORE) / system alert
 Guardium archive (next day)     ─┼─────────────────────────────────────────────────────────► Worker (restore decoder) ─► global_db_activity_logs
 Filebeat (MongoDB/Couchbase)    ─┼─► Kafka filebeat-db-logs ───────────────────────────────► Worker (Filebeat envelope) ─┐
 Azure Event Hub                 ─┼─────────────────────────────────────────────────────────► Worker (Azure SQL audit)  ├─► ingest policy ─► global_db_activity_logs
 AWS Kinesis                     ─┘─────────────────────────────────────────────────────────► Worker (RDS/Aurora audit)┘
```

- **Parsing** = splitting the line into fields (user, client IP, SQL…). Rules can be written only for lines on the **syslog path**; archive,
  Filebeat, Event Hub and Kinesis formats are read in the worker with built-in decoders.
- **Ingest policy** = a **store / ignore / write directly** decision made by looking at the fields of the parsed event. It applies to all sources.
  **If no rule matches (or there is no active policy), the event IS STORED.**
- In the code: `cmd/control-plane/internal/api/vector.yaml.tmpl` (parse_raw, apply_policies), `internal/worker/ingestion.go` (appendDecoded,
  flushBatch), `internal/worker/ingestpolicy.go` (EvaluateIngestAction).

## 2. Screens (layout of 10 November 2026)

| Tab | Sub-tab | What it does | Where it is applied |
|---|---|---|---|
| **Flow** | — | For the last 1 hour / 24 hours / 7 days: the number of lines read, unrecognized (in the queue), ignored per rule, summarized and stored; a "not stored" list; a "what changes where?" guide | `GET /api/v1/pipeline/summary` |
| **Parsing** | Built-in parsers | The parsers that ship with the product (read-only) and what they read in the last 24 hours | Vector + worker |
| | Your rules | Parse rules (PARSER_RULE) and the **New rule wizard** | Vector |
| | Unrecognized logs | Lines that no parser recognised and that were **not stored** (the queue): Teach this format / Delete from queue / Stop taking these | — |
| **Storage rules** | Ingest policy | Ordered rules that look at the event's fields: store / ignore / write directly; “Import from Guardium” | Worker |
| | Built-in rules | Rules that ship with the product, OFF by default (AWS management users) | Worker |
| | Raw-text rules | Ignore rules (IGNORE) that look at the raw line text | Vector marks, the worker drops and counts |
| **Noise management** | — | Guardium ignore suggestions and QubeSight “Summarize” | Guardium / worker |
| **Threats and marking** | Threat rules | Rules that scan stored events and produce signals | Analysis |
| | Critical marking | DB_ALERT: writes the matching event at ingest with severity CRITICAL + risk 100 | Worker |
| | False positives | Signals marked as false positives | — |
| **Diagnostics** | Recent lines | Format, fields and SQL category of the latest lines; a parse rule from a line (wizard) | — |
| | Advanced | Raw Vector configuration (administrators only) | Vector |

The reason for every line that is not stored is counted (PostgreSQL `pipeline_drop_counts`, migration 062; the workers insert hourly, kept 35 days):
built-in rule (`builtin`), the ingest policy's IGNORE rule (`policy`, “policy #order description”), raw-text rule (`raw`). A raw-text
rule no longer **drops** the line in Vector: it writes the name of the first matching rule into the `qs_raw_ignore` field, and the worker does not write the line and counts it (previously it was
dropped silently and counted nowhere).

Obsolete types with no effect (no new records can be created; an existing record is listed with an “inactive” label so that it can be deleted): `SYSTEM_ALERT`,
`SYSTEM_INFO` (Vector put a label, nothing read it), `SYSTEM_EVENT` (the old “Legitimate” button wrote it), `DB_RULE`.

### New rule wizard (5 steps)

1. **Sample** — paste the line or select it from the Unrecognized logs queue (“Create a rule from this log” fills in the sample).
2. **Format and split** — the header (none / syslog RFC 3164 / RFC 5424) and the body (key=value, JSON, CEF, delimited, regular expression) are detected automatically;
   the delimiters can be changed. **Scope**: apply the rule only to lines that carry this text (e.g. the application name). On the right,
   the key/value table (the server's preview) is shown.
3. **Mapping** — each key is mapped to a column (DB user, client IP, SQL, event time…); suggestions come from synonyms. Keys that are not mapped
   are not lost, they are written to `additional_info`.
4. **Preview** — for each sample the column values that will be stored, a query-type hint, `additional_info`; a warning if the time field is in a format the worker cannot read;
   a warning if the built-in LEEF or another rule reads the line before the rule; how many of the last 500 lines of the queue match.
5. **Save** — the rule is written to `system_policies` as PARSER_RULE, and the Vector configuration is regenerated and reloaded.
   Optional: reprocess the matching lines in the queue.

The rule model (unchanged, only extended): regular expression + field mapping. Named groups are directly the canonical key
(`(?P<db_user>…)`); `(?P<json_payload>…)` is the JSON body, **`(?P<kv_payload>…)` is the key=value body** (new). The key=value delimiters
are chosen in the field mapping with reserved keys: `"__kv_field": space|pipe|comma|semicolon|tab|amp`, `"__kv_value": eq|colon`.

## 3. Questions and answers

**Are the lines I see on the screen logged or not?**
The Flow tab shows this at a glance: green = stored (reports, dashboards and alerts use this), yellow = not recognised and not stored
(in the queue in raw form), red = a rule prevented it from being stored (counted by rule name). The Unrecognized logs list shows only lines that were not stored
(previously stored events whose “type could not be determined” were in the same list). The raw line of every stored event is also kept in `raw_payload`.

**What is our parsing mechanism; does it split key=value? If a log arrives in a new format, do we parse it here?**
QubeSight parses **at write time** (schema-on-write): the line is written to ClickHouse already split into columns, so dashboards, alerts and
reports are fast, but we must know BEFORE writing which part of the line is the “DB user” and which is the “SQL”. A format we do not know
is not lost: it lands in the Unrecognized logs queue. There, **Teach this format** opens the wizard: the wizard detects the format itself and splits the line
(key=value, JSON, CEF, delimited; a regular expression for free text),
shows the key/value table on the right, and you map each key to a column (“user → DB user”, “stmt → SQL”, “client → client
IP”; recognised synonyms are suggested automatically). When the rule is saved, the matching lines in the queue are reprocessed and stored; that is, a new
rule is applied retroactively to the lines in the queue too.

**If an extra column arrives (tenant, rows, app…), do we manage it here?**
Every key you do not map in the wizard is not lost; it is written as JSON to the event's **Additional info** (`additional_info`) column; it appears in the Additional info
column of the report and can be searched as text. No new database column is created (fixed schema). If a frequently queried field can be mapped to a fixed column
(program, database, session…), map it.

**What did “Legitimate” and “Ignore/Drop” do; did they add to a rule?**
Before: **Legitimate** wrote a rule of type `SYSTEM_EVENT`, but this rule did nothing in Vector; its only effect was to delete once the lines with the same text
from the queue (and from the UNKNOWN rows in the event table); when the same line arrived again it landed in the queue again.
**Ignore** wrote an `IGNORE` rule that silently dropped matching lines in Vector from then on; the dropped lines were counted nowhere.
Now there are three explicit actions: **Teach this format** (a parse rule; from then on it is STORED), **Delete from queue** (writes no rule, only
cleans the queue, does not touch the event table) and **Stop taking these** (a raw-text rule; the lines are not stored but are counted by rule name and
appear in Flow). Each one shows what will match and how many lines it will affect before saving.

**Another product's JSON log was stored as “Guardium” (user unknown, IP 127.0.0.1, no SQL). Why?**
**It was a bug** (fixed on 10 November). The built-in Guardium JSON reader accepted every JSON object; when it did not recognise the keys
it wrote default values, and the real fields stayed in Additional info. Now, if none of the JSON's keys corresponds to a known column
(DB user, SQL, client/server address, program, database, session, rule…), the line is counted as unrecognised and lands in the queue;
from there a rule is written with the wizard.

**Sending JSON over syslog from another source:** a JSON line that does not carry a `product` field is treated as a Guardium record (that is the shape of the Guardium JSON template). Any other source that sends JSON over syslog must set `product` (and `vendor`) in each record, so its records are labelled and archived correctly instead of being filed as Guardium.

**The Rules section is empty; are there rules only for syslog, AWS, Azure? There is no rule for Guardium, yet I read live data; is that a bug?**
It is not a bug, but the screen was misleading. Guardium live lines (LEEF) and the Guardium JSON template are read with **built-in** parsers; these are not
stored as rules, they are part of the Vector template. The list showed only the rules you added. Now the **Parsing → Built-in parsers**
tab shows the built-in parsers, what they read and how many lines they read in the last 24 hours. Parse rules apply only to lines on the syslog
(5140/6514) path; the worker reads AWS (Kinesis) and Azure (Event Hub) lines with its own built-in decoder; no rule
is needed and none is applied.

**In Unrecognized logs, the log details, classification and parse result show “undefined / could not be determined”; is it because there is no rule?**
No. That list was mixing two things: lines in the queue that are really unrecognised, and the **newest** parsed events. For a parsed
event, “type could not be determined” only means the SQL type (SELECT/INSERT…) could not be extracted; the line was parsed and stored correctly.
Since 9 November, statements such as `BEGIN READ ONLY`/`ROLLBACK` (TCL), `SET` (SESSION), `SHOW` (DQL_SELECT) are also classified (see Known limits);
“type could not be determined” remains only for empty or unrecognised (garbage) text. Now the list shows only the queue and the events whose type could not be determined, the two in different
colours and with a “why is it here?” explanation. In addition, the queue was never filling up (the bug below), so you could not see any really unrecognised line.

**Ingest policies are empty; what does “Import from Guardium” do? What is the difference between an ingest policy and a parse rule?**
A parse rule **reads** the line (splits it into fields). An ingest policy looks at the fields of the split event and decides **whether to store it**: store,
ignore or write directly (without SQL parsing and the DB alert). The rules are tried in order, the first match wins. **If no rule matches, the
event is stored** (the default is ACCEPT) — this is why Guardium data is visible even when the policy is empty; the screen now says so at the top.
“Import from Guardium” copies the rules (action + criteria + group) of a policy synchronised in Guardium one to one as an ingest policy,
and activates it if you wish; the policy in Guardium does not change.

**In “Logs awaiting classification” there is “legitimate system event → drop”; if I say legitimate, what does it parse by? What is the key, what is the value?**
It does not parse anything. The old buttons made the **whole raw text** of the line an exact condition (`EXACT:<line>`):
- **Legitimate**: deletes lines with the same text from the queue; no rule is created in Vector (if the same line arrives again it lands in the queue again).
- **Ignore**: drops lines with the same text in Vector from then on and deletes them retroactively from the queue.
Both also deleted the exactly identical **UNKNOWN** rows in the event table and did not show this beforehand. Because Guardium lines carry time and
session, an exact condition almost never matches again. Now: on parsed events these buttons are absent; on queue lines the
**condition is shown first as key/value** (key `raw_payload`, condition equals/contains, value), the condition that will be written to Vector, how many queue
lines and how many event rows will be deleted are shown, and then confirmation is requested. For Ignore, “lines containing this text” can be chosen (default:
the syslog application name). To really split the line into keys/values use **Create a rule from this log** (the wizard).

**Guardium logs appear in the live logs although there is no rule; is it default accept?**
Yes, for two reasons: (1) Guardium lines are read with the built-in parser (no rule is needed), (2) the default of the ingest policy is STORE.

**In Diagnostics the source is Guardium and the query category is unknown; something odd like a syslog header came from Guardium; what did it store by?**
**It was a bug.** In the lab these lines were not coming from Guardium: they were binary probes from port scanners (MSSQL TDS, TLS handshake) and the TLS
ingest test lines (`<134>1 2026-11-03T07:40:00Z host01 qs-tls-check - - - QS_INGEST_TLS_E2E_CHECK …`). Vector could not recognise them with any
parser and marked `is_parsed=false`, but it put default values (product/log source “Guardium”, client
127.0.0.1, user unknown). The worker ignored the `is_parsed` flag and counted these defaults as a “valid event”, so the lines were written to the event
table as “Guardium / UNKNOWN” and the queue never filled (lab: 42 lines, 2–9 November). **Fixed**: the worker now
puts a line with `is_parsed=false` into the queue in raw form (source: the sender's address, e.g. `syslog:192.0.2.128`); verified in the lab. Diagnostics now also
shows the format of each line (LEEF / JSON / unrecognised); previously everything before the “{” was shown with the “Syslog header” label.

## 4. Known limits

- The preview is the Go counterpart of the user-rule path of parse_raw in Vector (built-in LEEF priority, named groups, json/kv body, mapping,
  canonical key → column, `additional_info`). The regular expression is compiled in Go (RE2), in Vector it is a Rust regex; for ordinary patterns they are the same.
- The classic syslog time (`Nov  9 18:02:14`) carries no year and the worker cannot read it; the wizard warns if it is mapped. If time is not mapped, the ingest time is written.
- Command classification (9 November, command class v3): the worker's `query_category` value and the command class of the dashboards/reports are derived from the same table
  (`internal/cmdclass`). If the SQL parser cannot give a type (a statement outside the MySQL grammar, `SET`, `BEGIN`, `SHOW`, `CREATE DATABASE`…), the beginning of the text
  is classified from this table: TCL (`BEGIN`/`COMMIT`/`ROLLBACK`/`SAVEPOINT`/`START TRANSACTION`…), SESSION (`SET`, `USE`, `ALTER SESSION`, driver
  handshake), PROC (`IF`, `DECLARE`, `WHILE`, `DO` blocks), ADMIN (`DBCC`, `BACKUP`, `ANALYZE`, `VACUUM`, MongoDB server commands,
  Couchbase `__CB` REST calls), EXEC (a procedure call with a bracketed name or a single bare name). If Vector's hint is a verb (`SET`) the worker also turns it into a category
  from this table. `BEGIN` is always TCL: when the Guardium verb says only “BEGIN”, a `BEGIN … END` block cannot be
  told apart from `BEGIN TRAN` (`BEGIN TRY/CATCH` is PROC). UNKNOWN is only empty or unrecognised text (e.g. Couchbase “invalid packet”).
- The `query_category` value of lines written before this change (UNKNOWN, ADMIN for MongoDB hello) is not updated in place: the value goes into the row fingerprint
  of the cold-tier verification (`coldRowHash`, all columns except received_at); rewriting it would show days whose cold copy was already taken as “modified”. Because the dashboards and reports compute the command class from the verb
  at read time, old lines also appear in the right class (the version marker `command_class_v3` rebuilds the summaries of the changed days once).
- Unrecognised lines written to the event table before the fix (the “old record” count on the Built-in parsers tab) are not deleted automatically.

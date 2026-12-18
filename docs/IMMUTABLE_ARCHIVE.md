# Immutable Archive (hot/cold tier, locked store)

Activity logs are kept in two tiers:

| Tier | Where | How long | Query |
|---|---|---|---|
| **Hot** | ClickHouse (local disk) | the last `hot_days` days (default 365 = 1 year, minimum 7) | fast (indexed) |
| **Cold** | S3/MinIO bucket with **Object Lock COMPLIANCE**: 10-minute files for 30 days, daily files for `cold_years` years (default 5) | all data, for the length of the lock | from the locked daily Parquet files, slower |

The locked copy does three jobs at once: it is the **proof of immutability**, the **backup**, and the **query source for old data that has left the hot tier**.

Data is written to the store twice:

1. **Every 10 minutes** the rows of the block are written as a small file and locked immediately (the bucket's default lock: 30 days).
2. **Once the event day is final** (the day is over, the Guardium live rows are final, no new block for that day arrived in the last hour; in practice about 2 days later)
   the 10-minute files of that day are merged into a single **daily file**. The row digest of the daily file is compared with that of its source files;
   if it matches, the daily file is recorded and its lock is **extended** to `cold_years` years (a COMPLIANCE lock can be extended, never shortened).
3. The 10-minute files are deleted once their day has been merged, the daily file's long lock is in place, **and their own 30-day lock has expired**.
   A file whose lock would expire before its day is merged gets its lock extended: the data is never unlocked, not even for a moment.

Merging does not touch the files: the lock prevents deletion and modification, it does not prevent reading or writing new files. Why daily: 144 small
files per day make both the query (lab measurement: the same month takes 0.6-0.9 s with 30 files, 10.5-12 s with 4,320 files) and the store (34 MiB versus 194 MiB) bigger.
Until the lock expires nobody can delete or modify the object: not the store administrator, not even the MinIO root user (COMPLIANCE mode;
there is no "governance bypass", and the lock period cannot be shortened). Overwriting creates a new version; the original version stays readable.

This design replaced the old "integrity ledger" (hourly seal, hash chain, mutation trail); that code, its screens and its tables were removed
(migration 028).

## Rules

1. **The locked copy is the record of truth.** If the data in ClickHouse differs from it, that is a violation.
2. **Every 10-minute block** (by arrival time `received_at`) is transferred 2 minutes after the block closes. Rows are written to Parquet files split by **event day**
   (`sql_timestamp`, UTC): `activity/v1/d=YYYYMMDD/blk-<block ms>.parquet`. A query reads only the days it needs from the date range;
   the rows of an old archive restored months later also land on their own day.
3. A locked **manifest** is written for every block (`manifests/v1/YYYY/MM/DD/blk-<ms>.json`): row count, days, schema, a digest computed by reading
   the written files back (row count:sum:XOR), the transferring server, the product version.
3a. The daily file is `daily/v1/d=YYYYMMDD/day-<n>.parquet` (sorted by event time); its manifest is `manifests/v1/daily/YYYY/MM/DD/day-<n>.json`
   (source blocks, row count, digest). If a late row arrives for a day after it is final (the restore of an old archive), a separate `day-2`, `day-3`...
   is written; the earlier daily file is not touched.
4. **Guardium live (SNMP/LEEF) rows are temporary:** the next day they are replaced by the detailed rows returned from the archive
   ([GUARDIUM_LIVE.md](GUARDIUM_LIVE.md)). For that reason they are not transferred in the block they arrive in. After `live_finalize_hours` (default 36), those
   with no counterpart in the archive become **final** and are locked as `fin-<ms>.parquet`; a finalized live row is no longer deleted at merge.
5. **Deleting from the hot tier** (monthly partition) happens only under these conditions: the last instant of the month is older than `hot_days`, every row of the month has been transferred, the month's
   blocks have been verified, the month's days have been merged into daily files, the daily files' long lock is in place, and the day checks show no violation.
   Disk protection does not delete a month that does not meet these conditions either. Data is never deleted without being transferred. The dropped month is
   recorded as the "hot boundary": if a late row arrives for that month later, the boundary does not move back; the late row is read from the locked store.

## Late-appearing rows (2.0.138)

`received_at` is the moment a write statement **starts**; rows become visible **later**, while the statement is still running (the restore's single 65-second `INSERT … SELECT`) or through replication from another
node (lab 2026-12-02: more than 500 `DownloadPart` events between 14:08 and 14:24). After such a block has closed and been
transferred, new rows can fall into its range. In the lab the block 14:00 was transferred at 14:12:32 with 2,228,582 rows (the range actually held 6,452,428)
and the day 2026-09-07 was sealed with 2.23 M of 6.46 M rows; the reader (days of a cold month are read only from the locked copy) showed 2.27 M.

**The archive of an audit product does not silently absorb the "extra" rows.** The locked file is never touched (deleting or modifying it remains a violation);
a row missing from the locked copy gets locked either automatically within a limited window, with a record, or with the explicit approval of an administrator.

1. **The transfer waits (prevention).** If there is a running `INSERT` in ClickHouse (`system.processes`; `clusterAllReplicas` if the cluster definition `qubesight` exists, otherwise this node only,
   and the status/alarm text says which), parts downloaded from another node in the last 2 minutes (`system.part_log` `DownloadPart`; the peer node's ClickHouse TCP port
   is not published, so this is the observable result of a long write), or a part waiting in the replication queue for more than 90 s (15 min margin), the block that reaches that moment is
   not transferred; it is transferred in full once the write finishes. Entries older than 2 hours count as stuck. The **reason** for the wait appears in the status (`late.hold`) and in the transfer-lag
   alarm (`cold_lag|hold`). The daily merge also waits while a write longer than 30 s is running in ClickHouse.
2. **Comparison before sealing.** Before a day is merged for the first time, the day's hot rows are compared with the locked files by **the `(log_id, received_at)` pair**
   (not `log_id` alone: a newer version of the same id that appears later also counts as "added"). If there is a difference, the day is not sealed in that round.
3. **Automatic completion inside the window.** If the difference is within `coldLateWindow` (**3 hours**; the worst case of the replication limit, 2 h 15 min, plus a margin) after the block's transfer
   and the event day of the rows **has not been sealed yet** (no `cold_days` record), the missing rows are written next to the original file as `late-<ms>.parquet` (`latef-` for Guardium live)
   with their own manifest and lock (at most 400,000 rows per slice). The file name number is allocated transactionally in PostgreSQL
   (`cold_late_slots`); two runners do not collide, the slot of an interrupted write is abandoned and its manifest is voided with a record that has no rows (catalog setup
   does not record it a second time). A **permanent record** is written for each file (below). At the daily merge these files enter that day as `day-2`, `day-3`...
4. **Outside the window = open violation.** A difference beyond the window, a difference belonging to a sealed day, and **all** older violations that exist at upgrade time are not locked automatically:
   the violation stays open (the alarm does not close), a day that would be sealed for the first time waits (the lock of the block files is extended by the maintenance round; the data is protected) and dropping from the hot tier is
   blocked. Only the violation really going away (the row left the hot table) or an administrator approval closes it; the closing is written to the audit trail as `cold_violation_cleared`.
5. **Administrator approval: "complete the archive with these N rows".** `admin` only, only for a violation with no deleted/modified rows (`completable`), a note is required, and the row
   count must match exactly the one shown in the violation (`POST /api/v1/assurance/coldtier/late/complete`). The approval **pins the set, not the count**: when verification records the violation it
   writes the digest of the unlocked set (`digest` = row count : sum of the `(log_id, received_at)` digests : XOR; `days` = event days) into the violation, and the request carries this digest.
   The background round recomputes the set **before writing anything**, compares it with the approved digest (minus those already locked by this approval) and checks the remaining set of the block again before each slice:
   a row swap or addition between display and execution (even if the count stays the same) is **refused, nothing is locked**, the request becomes
   `failed` (bilingual error, audit trail `cold_late_completion_failed`) and the administrator re-verifies the violation and approves again. The approved row count is shared across all blocks of a
   run and is checked BEFORE locking. A request that has not started lapses after 24 hours (`expired`, `cold_late_completion_expired`); there can be only one pending request for the same
   scope (partial unique index: a concurrent second request gets `409`). When completed, the day check of the affected days is refreshed **in the same round**
   (it does not wait for the rotating check; it closes the day check even if the original block was deleted); if the violation is still open the request does not become "done". The administrator's note is copied to `cold_late_completions.note` and
   to the locked record object. Rows stamped **before** the first transferred block (no block record at all) can be approved at day scope. If a row is a new version of an id that already exists in the archive with a different
   `received_at`, it is marked in the dialog as "a new version of an archived row" (`samples[].newer_version`).
   UI: Audit & Integrity -> Immutable archive -> on the violation row "Complete the archive with N rows" (1 row / N rows) -> dialog (row count, **event day**, block, sample rows, warning, note).
5b. **Administrator decision: "do not take these rows into the archive" (locked quarantine).** Details: the "Locked quarantine" section below. The rows **are never lost**: they do not enter the archive record (daily files,
   blocks, late-row files); they are written to a separate locked object in the locked store.
6. **Permanent record.** For every late-row file, in the same PostgreSQL transaction as the file, a `cold_late_completions` record ("N late rows were locked at time T by X"; X = `system`, the administrator's user name, or `earlier build`; mode `auto | acknowledged | earlier_build`; `note` = the administrator's note; `tuple_digest` = digest of the
   pairs in the file) and a `late-records/v1/<id>.json` object in the locked store (long lock). The object key **never overwrites any existing object**: catalog setup writes the records
   back to PostgreSQL with the object's OWN id and advances the sequence (`setval`); if the id still collides (the sequence fell behind), the write picks the key `<id>-N.json`.
   The record appears in the status (`late.recent`), in the UI, in the verification output (`late_rows`, `late_records`) and in the evidence package (Immutable archive section); it is never deleted.
7. **Rows locked by the earlier build.** A build before 2.0.138 had locked late rows automatically without a window (lab: day 2026-09-07, block 14:00,
   13 files, 4,223,846 rows; irreversible and legitimate). Migration 088 derives an `earlier_build` record from the existing `late/latef` records ("locked automatically by the earlier build",
   time = the files' transfer time); no new locking and no change to existing locked objects is made. These records are also written to the locked store
   (`late-records/v1/<id>.json`, a new object).

**Errors.** A completion or comparison error for one day/block does not stop the sealing of other days: the error and the attempt time are written to the record
(`heal_error` + `heal_error_en`, `heal_tried_at`) and appear with their reason in the status (`late.issues[].message / message_en`) and in the transfer-lag alarm (Turkish and English summaries separately); the retry
happens every 10 minutes and is applied in SQL before `LIMIT` (failing days do not starve a healthy day). A completion that is **error-free but not finished** (time/slice limit) is not
backed off: a large late set finishes within the 3-hour window. When a block is verified ok (or the approval completes), the block's old error is cleared and the alarm resolves. An error
caused by losing the lock (failover) does not count as the day's/block's error: it is not written to the record, no backoff starts, and the new owner continues immediately. The comparison is bounded by `cityHash64(log_id)` slices (at most
4 M hot rows per slice, a 16-byte UUID + time on the locked side), `max_execution_time` and a memory retry; hundreds of late files are collected in a single `s3()` pattern.
In a **block-scoped** comparison (heal, approval, block verification) the locked side carries only the pairs in the block's `received_at` range (a filter is added to each `s3()` part; the whole
of a large sealed day is not loaded into memory); in automatic mode only the files of unsealed days are read.

**Purged block files.** In ClickHouse 24.3, `s3()` gives an **error** (404) for a single missing key, but with the `{exists,missing}` form it **silently skips** the missing member (it reads only
the one that exists). For that reason the locked source (`lockedSourceFor`) never refers to purged block files: the day's daily files + the family files that were not purged
(`TestColdS3MissingKeyBehaviourIsRecorded`, `TestColdTierPurgedOriginalBlockIsNeverReadOrDuplicated`).

**Dropping from the hot tier (`HotDropAllowed`).** A short, unverified or stale day blocks the drop: for every event day that has hot rows in the partition the day check must be
`ok/cold_only` **and** must have started after the partition's last part change (`cold_day_checks.hot_mod_at`; a late row brings a new part), an
event day with no record (a new day that appears later in an empty/merged block) is put into the verification queue and blocks; the `block_start` of late files (block start + ms) is included in the range.
After an upgrade the old day checks have no `hot_mod_at`: the month is not dropped until the days have been re-verified once (the oldest month first: ~3 rounds; details in "Final check right before DROP and the post-upgrade verification order").

**Dashboard summaries.** Rebuilding the summaries at the end of the daily file series is queued ONLY if the series contains a late-row file or if the day was already sealed before the series started
(`cold_days.series/more/late`); the queue key is days in the ClickHouse server time zone.

**Fencing.** The production loop (`Start` -> `runOnce`) takes the cluster lock with `clusterTryLockFenced` and holds it as `s.fence` for the whole round; `Alive` is verified before the transfer, the daily merge, each late-row slice and
manifest writes (a runner that loses the lock on PostgreSQL failover, `pg_terminate_backend` or a network outage stops writing and its round ends). The second gate is the slot:
when a new runner allocates a slot, the old runner's "writing" slot is abandoned and the old runner's record transaction is rejected; the locked source is rebuilt **after the slot is allocated** (slices locked by another runner
are seen, the same row is not written twice). If the manifest of an abandoned slot cannot be voided, the slot stays `void_pending` and is retried every round.
Test: `TestColdTierProductionStartPathFencesAfterPostgresFailover` (two runners, production path, mid-heal `pg_terminate_backend`).

**Transfer-hold alarm.** `cold_lag|hold` opens only for a transfer whose wait lasts longer than ~10 minutes (in normal replication a part download causes a one-round wait; it is always visible in the
status); the start of the wait is kept even if the reason text changes. The scope (`scope` / `scope_en`) is in two languages. If `system.part_log` cannot be read the limit cannot be applied: this is written to the log once.


## Locked quarantine (2.0.138, third review F1-F4) — the single focus of the fourth review

Code: `internal/api/coldtier_quarantine.go` (model, locking, scope, supersede, drop proof, catalog), `coldtier_quarantine_http.go` (accept and download endpoints). Migration 090. No other
file contains quarantine logic; there are only these **seams**: the `condWithQuarantine` calls (`blockScopeCond`, `verifyDay`, `preSealCheck`, `ackScope`, `exceptionScope`,
`hotDropQuarantineCheck`), `sealPendingExceptions` in `tick`, `supersedeArchived` in `verify`, and `pendingExceptionsBlockMonth` + `hotDropQuarantineCheck` in `HotDropAllowed`.

**Decision.** `POST /api/v1/assurance/coldtier/late/accept` (`admin` only; note, `confirm: true`, **`expected_rows` and `expected_digest` are required**; scope `day` (default) or `block`;
it can also be given for sealed-day and block violations, and it does not touch the archive). The decision is written to `cold_late_exceptions` as **`pending`** (`201`, `valid: false`). No row is excluded at this stage.

**Locking (runner round, `sealOneException`).** (1) the unlocked set of the scope is recomputed and compared with the digest the decision pinned; if different, the decision becomes **`refused`** (nothing is
written). (2) the rows are written to `late-exceptions/v1/<id>/rows.parquet` (`rows-2.parquet` ... for a large multi-slice set), read back, and their digest must equal the decision's. (3) the permanent decision
record `late-exceptions/v1/<id>/manifest.json` is written (who/when/note, the violation's sample rows, file list, digest, `received_at` range, event days). (4) the lock of the manifest and of **all** files
is extended to `ColdYears` years and verified with `Retention`. (5) only then does the decision become **`sealed`** (`sealed_at`) in a single `UPDATE`. If the locked store cannot be written (store down, lock could not be extended,
manifest could not be written) the decision **stays `pending` and is not valid**: the day is kept, the month is not dropped, the error appears in `last_error`/`last_error_en` and in the status (`late.pending_exceptions`); the next round continues **where it
left off** (if the manifest is already written, the files are verified against the digest in the manifest and the lock is completed; an existing object is never overwritten). State machine: `legacy` (089's decision without quarantine;
not valid, a new decision is required) | `pending` | `sealed` | `refused`; plus `superseded_at`.

**This is how verification counts a "known, excluded" row.** `condWithQuarantine` adds to the hot-side condition "except those in the sealed quarantine by `(log_id, received_at, CONTENT digest)`";
so block verification, day verification, the pre-seal comparison, approval and completion all see the **same** known set. A hot row that is neither in the archive nor in the sealed quarantine is an open violation. If a quarantined row
leaves the hot table (deletion, merge, partition drop) the quarantine stands down and there is no violation. If the set **grows, only the difference** becomes a violation (a new decision or complete); if it **shrinks** there is no violation. Rows added to the range of an empty transferred
block and a day with no locked file at all close the same way (a single decision closes the block and day violations together; `received_at` range + event day match).
Scope selection: `days @> {day}` for a day, and for a block the intersection of the quarantine's `recv_min/recv_max` range with the block's.

**Row content enters the digest (F2).** `coldTupleHashFor` = `cityHash64(log_id, received_at ns, coldRowHash(all data columns))`; the violation digest, decision, approval, late-file digest and quarantine digest
all use it. A row with the same key but changed content changes the digest: the decision is `refused`, the approval is `failed` (nothing is locked/quarantined). `expected_digest` is required on both endpoints
(`400`); a mismatch returns `409 "digest mismatch"` / `"özet uyuşmuyor"` (a row-count mismatch is separate: `"row count mismatch"`).

**Dropping only with the archive OR a sealed quarantine (F1).** `HotDropAllowed`: for days that have a decision (`hotDropQuarantineCheck`), that every hot row is in the archive or in the sealed quarantine is **proven again
row by row, content included** (even if the `hot_mod_at` in the day check is bypassed); if the quarantine objects cannot be read (hidden/deleted/store absent) the month is not dropped; a decision whose quarantine is not locked (`pending`/`legacy`)
also blocks the month. It is re-tested right before DROP (below).

**Quarantine is not an archive record.** The daily file/block/late-file lists, the catalog, restore, reports and queries never read the `late-exceptions/` prefix: restoring from the archive does **not load** the quarantine
(`TestColdTierQuarantineIsNotLoadedByRestoreFromArchive`). Only an administrator downloads it: `GET /api/v1/assurance/coldtier/late/exceptions/{id}/rows?part=N` (Parquet from the locked store as is; **the audit trail record
`cold_late_quarantine_downloaded` is written first and SYNCHRONOUSLY (the file is not served without a durable record, `503`)**; the pinned version is read; only a `sealed` decision; in the UI an administrator-only "Download rows" link on the decision row). On disaster recovery, catalog setup writes the decision back from the `manifest.json` files under its
own id (`sealed` if the files exist in the store).

**Evidence.** The verification output (`accepted_exceptions`, `accepted_exceptions_total/_more`), the status (`late.exceptions`, `exceptions_total`, `exceptions_more`, `exception_rows`, `pending_exception_rows`,
`superseded_rows`) and the evidence package list **all** decisions (upper limit 200; the number of decisions that do not fit is EXACT in the `more` counter). The total covers only the rows of valid, non-superseded decisions (no double counting);
if all the rows were later taken into the archive, the decision is marked with `superseded_at` (it does not say "not in the archive", the record is not deleted; at most 10 decisions are checked per verification round). Audit events:
`cold_late_rows_accepted_exception`, `cold_late_quarantine_sealed`, `cold_late_quarantine_refused`, `cold_late_quarantine_superseded`, `cold_late_quarantine_downloaded`.

**Mutual exclusion (F3d).** While a `complete` request is pending for the same day/block, accept returns `409`; while a decision is pending, `complete` returns `409`. For new rows added after a sealed decision (the difference) both are free.

**Known limits (quarantine).** (1) There is no product path to later take quarantined rows into the archive ("release from quarantine"); a decision is superseded only if they were taken into the archive. (2) The quarantine
read is a `NOT IN` subquery in ClickHouse: scale (millions of quarantine rows) has not been measured; the quarantine is by nature a small set. (3) A UTC day that straddles local-time month partitions (a non-UTC server): `TZ=Europe/Istanbul` is
really set up in ClickHouse and tested by dropping the first month (`TestColdTierQuarantineDayStraddlingTwoLocalMonthPartitionsDropsTheFirstWithoutReopeningTheViolation`, `cold-tier-ci.md` §5). (4) Scale: on a quarantined day of 50 M rows `sealOneException` takes ~4 min / 1.0 GiB, and `hotDropQuarantineCheck` before DROP ~2 min / 1.2 GiB (6.4 M: 13 s / 8 s, ~0.7 GiB; see `cold-tier-runtime-notes.md`).

## Version gate and rolling upgrade (2.0.138)

`coldtier_gate.go`. Before a round (while holding the cluster lock): (1) `system_settings` `cold_tier_gate` = the lowest version; if this binary (`runningVersion`) is older than the gate's version the round is **skipped** and the reason appears in the status
(`version_gate`: `required`, `running`, `reason`, `reason_en`); only the node that will run the round raises the gate, it **never lowers** it. (2) If there is another node whose heartbeat was written in the last 15 minutes (`coldGateOldNodeWindow`)
and whose version is **older** than required (or unknown), the round does not run and `waiting_on` names those nodes. A build whose version cannot be resolved (dev) passes. **Limit:** binaries that do not know this gate
(earlier ones) do not obey it; against them only (2) and the upgrade finishing the nodes quickly one after another protect: if the old node's heartbeat is older than 15 minutes the new node starts the round, and if the old node
comes back later it may run its old round (the schema only adds; the old round does not read the 089/090 tables, but it does not see the quarantine decisions either). This cannot be called "impossible" without being proven in the lab
(lab review: the "Lab" list below). Tests: `TestColdTierVersionGateSkipsOldNodesAndMixedVersionRounds`, `TestColdTierVersionCompare`.

**The gate does not silently stop the archive (fourth review H2).** (1) The `VERSION` file cannot be older than `coldTierMinVersion`: `TestColdTierMinVersionIsNotAboveTheVERSIONFile` (a Go unit test; it is red until the version is raised, deliberately) and
the release script (it stops the release build). Otherwise an image built from source would get stuck on its own gate and every round would be skipped. (2) While the gate holds the round the reason is
**visible**: `status.version_gate` in the ArchiveTab status card (`coldtier-version-gate`, TR/EN, running/required version, `waiting_on` = the waiting old nodes as `name@version`), the backup screen's `cold_tier` check **fails** (title "The immutable archive is waiting at a version gate", the detail states the reason and
versions in two languages) and the `cold_lag|gate` alarm (two languages; `waiting_on` in the evidence). A peer node that stays on the old version and keeps writing heartbeats (in local store mode, even if the old node cannot take the round, `beat` is written every round) becomes an alarm **by name** this way; until the node is upgraded no new data is written to the archive, and this is stated plainly
(`TestColdTierGateReasonReachesTheAssuranceCheckAndTheAlarm`). (3) `/healthz` (control-plane and worker) reports the version embedded in the image with `-ldflags "-X main.buildVersion=${QUBESIGHT_VERSION}"`; the gate uses the same value (`runningVersion`; `api.BuildVersion = buildVersion` in both `main`s; dev builds `dev-<sha>` count as unknown and pass:
a hot deploy stamps the worker too, `e7467a3c`) — `TestShippedImagesStampTheVersionTheHealthEndpointsAndTheGateReport`.

**Rollback.** The gate is **never lowered**. If a node is rolled back to 2.0.137 against the schema of 2.0.138 (088-091): the 2.0.137 binary ignores only the tables/columns it does not know in the schema (migrations only add; measured),
and can run its own round with its own (old) logic: it does not recognize the new quarantine decisions and late-row approvals. To prevent this, the rolled-back node's heartbeat is caught by the new nodes' gate (2): nodes on the new version do not run the round and the `cold_lag|gate` alarm names the rolled-back node; if the rolled-back node stays silent for more than 15 minutes
(or there is no new node at all) the round runs on the old node, and none of the rows locked in the quarantine is lost (quarantine objects are locked; the old binary does not touch them) but that node does not know the quarantine in the drop decision: **if a quarantined month exists while hot-month dropping is on in the rolled-back version, upgrade again first**. Lab review: the "Lab" list below.

## Final check right before DROP and the post-upgrade verification order

`LifecycleService.drop` (the activity table when the cold tier is on, `hot_tier`/`disk_guard`) runs `preDropCheck` right before DROP (`coldtier_dropguard.go`): (1) `SYSTEM SYNC REPLICA` on the replicated table
(60 s; **changed to `... LIGHTWEIGHT` by N1, see the "Final audit round" section below**) and in `system.replicas` the queue must be empty / no pending inserts / not read-only / `absolute_delay` <= 30 s / the log pointer must be past the last entry. **In ClickHouse `log_pointer` means "the NEXT entry to copy": on a fully synchronized replica `log_pointer = log_max_index + 1`** (measured on a real lab HA pair: 27286/27285, 25008/25007, 2/1; 0/0 when the log is empty). An equality (`==`) check would have refused EVERY drop on every replicated cluster (fourth review H1); the correct test: while the log has entries (`log_max_index > 0`), if `log_pointer <= log_max_index` the replica is behind (since SYSTEM SYNC REPLICA first pulls entries into the queue, this does not happen on a synchronized replica). The same real-ClickHouse test found a second bug too: the `system.replicas` columns are a mix of UInt32/UInt64/UInt8 and the old code scanned all of them into `uint64` ("converting UInt32 to *uint64": every drop would have been refused with a read error); the query now converts each column with `toUInt64`. The decision is in the pure function `replicaLagReason` (the lab rows are fixed data in the test); `syncReplicasForTable` takes the table name as a parameter. **Proof:** the real test `TestColdReplicaPreDropCheckOnARealTwoReplicaClickHouse` that sets up a two-replica `ReplicatedReplacingMergeTree` + Keeper (CI: `QUBESIGHT_TEST_CH_REPL_A/_B`, `cold-tier-ci.md` §5): a synchronized pair is allowed, a replica whose fetches are stopped is refused because of rows the peer added ("replica could not be synchronized" / queue), and it is allowed again once fetching resumes. If the peer's fetching is stopped, this node's view is not affected (the peer's lag does not create rows hidden from this node: the peer's own inserts are in the log, in this node's queue); the test logs this for the record. (2) `HotDropAllowed` **again** (including the row-by-row proof on quarantined days), (3) **live store check (2.0.140)**: the store must be reachable from this process RIGHT NOW (a fresh probe) and every daily data file and manifest of the month must exist in the store in its PINNED version, the lock mode must be the mode in the settings, and the lock expiry must be in the future (`hotDropStoreLive`; otherwise "the archive cannot be reached right now: not dropped" / "N objects in the archive could not be verified: not dropped"; this refusal is not remembered for 10 minutes,
the next round drops once the store is back). Previously only the PostgreSQL state was checked, and a month would be dropped even while the store was down. If it does not pass, the partition is not
dropped and is retried in the next round. DROP is applied on all replicas of a replicated table; if the peer node's row has not yet landed here, (1) pulls that part and the `hot_mod_at` comparison (2) makes the day check stale. **Remaining** (because the product does not expose another node's API or `remote_servers` in the cluster): an insert processed AFTER DROP's block number is allocated is already outside the dropped range; an insert processed BEFORE allocation
is in the replication log and is seen by (1). In the micro-window (ms) between the two steps there is no additional product-level protection for a part processed on the peer node and landing in the log (ClickHouse's own DROP range semantics apply).
After an upgrade the `hot_mod_at` of all day checks is empty and no month is dropped until each month has been re-verified: the verification order is **(1) never verified, (2) days with empty `hot_mod_at`, OLDEST day first (10 days per round, without waiting for
the rotation), (3) the oldest of the rotating verified ones**. Since the oldest month is the next drop candidate it is opened first: a ~30-day month is about 3 rounds (3 minutes, if days verify quickly); the earlier order (only the rotating oldest `verified_at`,
10 days / 10 min) would have taken about 6 hours in the worst case for 365 days. If large days exceed the round budget (90 s) the rest is left for the next round.

## Fourth review fixes (M1-M4, L1-L6)

| Finding | What changed | Code | Test |
|---|---|---|---|
| M1 | In the **same job** as the SFTP backup location, the quarantine objects (`rows*.parquet` + `manifest.json` of sealed decisions, **from the version pinned at sealing**) and the `late-records/` records are encrypted with the backup passphrase and written (`quarantine/v1/<id>/...qsb`, `records/v1/<id>.json.qsb`; outside `logs/`: loading logs from SFTP does not load these). `backup_aux_copies` (091) keeps which object was written to which target; the second round does not rewrite; `aux_files` in the status. | `backup_offsite.go` `offsiteCopyAux` | `TestColdTierOffsiteCopiesQuarantineAndLateRecordsEncrypted` |
| M2 | An administrator **can withdraw a pending decision** (`POST .../late/exceptions/{id}/withdraw`; note + `confirm` required; state `withdrawn`; who/when/why recorded; audit `cold_late_exception_withdrawn`; TR/EN dialog in the UI). legacy/refused can be withdrawn too; when a new decision is sealed for the same day the legacy record is withdrawn **automatically** (the month is not blocked forever). A failed decision backs off **10 minutes** (`tried_at`; `tried_at`/`retry_after` in the status, the decision error in `late.issues` + the `cold_lag|heal|decision|#N` alarm). Catalog: if decision #N in the locked store differs from the one in PostgreSQL (the id was reused after restoring from an older backup) it is **not skipped**: the pending/legacy/refused PostgreSQL decision is moved to a new id and the decision in the store is written back (`cold_late_exception_rekeyed`); if both are sealed it is recorded in `cold_catalog_conflicts` (091), with `late.catalog_conflicts` in the status + the `cold_lag|catalog_conflict|<id>` alarm + a `cold_catalog_conflict` audit record. If the manifest of a pending decision belongs to another decision, `sealOneException` moves the id instead of erroring every minute; a manifest whose files do not match the decision makes the decision `refused`. | `coldtier_quarantine.go` (`withdrawException`, `rekeyCollidingPending`, `catchUpQuarantines`, `withdrawSupersededLegacy`), `coldtier_quarantine_http.go` | `TestColdTierWithdrawPendingDecisionIsAuditedAndFreesTheScope`, `TestColdTierDecisionBackoffUsesTriedAt`, `TestColdTierRestoredOlderBackupThenNewDecisionDoesNotLoopOnTheCollidingId`, `TestColdTierCatalogReportsSameIdDifferentDigestConflict`, `TestColdTierLegacyDecisionDoesNotBlockItsMonthForever` |
| M3 | The `groupUniqArray(31)` limit in the quarantine event-days array was removed (in a block decision of more than 31 days the last days dropped out of the array and their rows showed as open violations). | `quarantineExtent` | `TestColdTierBlockQuarantineKeepsEveryEventDay` |
| M4 | The **object version ids** of the quarantine files and of the decision record are pinned in the manifest (`files[].version`) and in PostgreSQL (`files` JSONB, `manifest_version`). Before reading, verification and drop check that the topmost version equals the pinned one (a delete marker or an overwrite -> **verification errors**, the month is not dropped); the admin download reads the **pinned** version; `sweepStore` also scans the `late-exceptions/` and `late-records/` prefixes (delete markers are removed, the original version of an overwritten quarantine object is copied back on top and its lock extended, and the intervention is recorded). An old record without a pinned version is pinned in the first maintenance round. | `checkQuarantinePins`, `sweepQuarantine`, `pinFileVersions` | `TestColdTierQuarantineDeleteMarkerMakesVerificationErrorAndDropRefused`, `TestColdTierQuarantineReplacedVersionIsDetectedDownloadReadsPinnedAndSweepRestores`, `TestColdTierSweepScansQuarantineAndLateRecordPrefixes` |
| L1 | The F8 gap is closed: in approval mode, for each slice, before the manifest is written, **the remaining set = the approved set minus the file digest, with the written file added to the source** must hold (including a partial file; if the approved {A,B,C} has B,C deleted and X added, a file of {A,X} is rejected). | `sliceBuild.Remainder`, `lockedSourceWith` | `TestColdTierPartialSliceOfTheApprovedSetIsCheckedBeforeTheManifest` |
| L2 | The mutual exclusion of accept and complete is **atomic**: check + insert in one transaction under a single advisory lock; block scope and day scope are checked against each other through the event days (the `days` column, 091); a block decision whose days are unknown (digest truncated) conservatively conflicts with every opposing decision. | `insertDecisionExclusive` | `TestColdTierAcceptAndCompleteAreAtomicUnderConcurrency`, `TestColdTierBlockAndDayDecisionsExcludeEachOther` |
| L3 | The quarantine lock target is that of the daily files (`DailyRetainUntil`): if the pinned version's lock is shorter than the target the decision is not sealed. | `sealOneException` | `TestColdTierQuarantineLockMeetsTheRetentionTarget` |
| L4 | The audit record of the quarantine download is written **synchronously** (`auditReqSync`); if it cannot be written the file is not served (`503`, bilingual). | `auditReqSync`, `handleColdQuarantineDownload` | `TestColdTierQuarantineDownloadNeedsADurableAuditRecord` |
| L5 | A day check that keeps failing enters exponential backoff (`verify_fails`, `verify_tried_at`; 5 min x 2^n, at most 6 hours): the oldest ten failing days are no longer re-selected every round and starve the next days. | `daysToVerify` | `TestColdTierVerifyBacksOffDaysThatKeepFailing` |
| L6 | The supersede note is bilingual (`superseded_note` + `superseded_note_en`); `sealPendingExceptions` takes the OLDEST 20 pending decisions (it used to take the newest 20); the download link and the withdraw button are for the STRICT administrator only (`isAdmin = role === 'admin'`). | `lateExceptionsOrdered`, `ArchiveTab` | `TestColdTierSupersedeNoteIsBilingual`, `TestColdTierSealsTheOldestPendingDecisionsFirst`, `ui/scripts/cold-tier-review4.test.cjs` |

Migration **091** (additions only): `cold_late_exceptions` (`manifest_version`, `manifest_read_version`, `withdrawn_*`), `cold_late_acks.days`, `cold_day_checks.verify_*`, `cold_catalog_conflicts`, `backup_aux_copies`.

## Final audit round (N1-N4, 2.0.138)

**N1 — the pre-DROP check must not leave the hot drop stuck on a busy HA pair.** A plain `SYSTEM SYNC REPLICA` in ClickHouse 24.3 waits for EVERY entry in the queue (merges included) and may not finish in 60 s; then the condition
"`queue_size = 0` for the whole table" would also have counted the merges/fetches of the current month. Now (`coldtier_dropguard.go`, `syncReplicasForTable`): (a) `log_max_index` is read at the start of the check; (b) `SYSTEM SYNC REPLICA <table> LIGHTWEIGHT` (exists in 24.3; if a syntax error, code 62, occurs it falls back to a plain sync and
refuses on the 60 s timeout: it fails in the safe direction); (c) after the sync `log_pointer` must be past the last entry from (b) (the old criterion "`log_max_index` AFTER the sync" always tripped while inserts continued: found on the first attempt on a real pair, it refused when `log_pointer = max`);
(d) in `system.replication_queue` there must be no `GET_PART` / `ATTACH_PART` / `REPLACE_RANGE` / `MERGE_PARTS` / `MUTATE_PART` entry for **the month being dropped** (`new_part_name LIKE '<month>\_%'`) (merges of other months do not count; on a replica without the source parts a merge entry DOWNLOADS the merged part), and `parts_to_check` must be 0 (DROP_RANGE does not count); (e) `is_readonly = 0`, `is_session_expired = 0`, `zookeeper_exception = ''`, `absolute_delay` <= 30 s.
If the month id is not 6 digits the check refuses (a LIKE that matches nothing would silently pass).

**N2 — the drop is NOT refused while the peer replica is down (a decision).** There is no loss path: every accepted insert is in the Keeper log and the dropping node syncs the log before the drop (N1's (a)-(d)); when the peer returns it applies the same `DROP_RANGE` entry itself
(the dropped range is dropped there too); refusing would fill the disk of the only surviving node (hot dropping is needed exactly in that situation). If `system.replicas.active_replicas < total_replicas`, the drop's lifecycle log row and the `storage_partition_deleted` audit record say so **explicitly**:
`peer replica was unreachable (1/2 active): this node synced the Keeper log and dropped; when the peer returns it drops the same range itself` (TR; the English is in the audit record as `detail_en`, plus `peer_unreachable`, `replicas_total`, `replicas_active`). `HotDropAllowed` still proves again that every row is
in the archive or in the sealed quarantine. The test (`TestColdReplicaPreDropCheckOnARealTwoReplicaClickHouse`, stage 5) ASSERTs this outcome: the peer is `DETACH`ed, 40 more rows are written to A while it is down, the check passes and reports 1 unreachable peer, the DROP is applied,
and when the peer is `ATTACH`ed the 100 rows of the dropped month are gone there too, and the other months are equal on both replicas.

**N3 — reading back the quarantine / record copies on SFTP.** Previously `quarantine/v1/<id>/*` and `records/v1/*` were only written: when the locked store was lost PostgreSQL would still say `sealed` and `checkQuarantinePins` would error forever on those days.
`restoreOffsiteAux` (`backup_offsite_aux_restore.go`; in the disaster restore it runs BEFORE the catalog capture, `disaster_restore_job.go`): for each sealed decision, if the pinned version of the files and the decision record can be read in the store it does not touch them; otherwise it opens the SFTP copy with the backup passphrase,
writes it to the new store with `Store.Put`, extends the lock to the daily files' target (`DailyRetainUntil`) and verifies the lock, compares the row digest with the one the decision pinned (`verifyQuarantineFiles`; on a mismatch the decision is written to `Failed`, PostgreSQL is not touched), rewrites the decision record
(manifest) with the NEW file versions, re-pins the new versions in PostgreSQL (`files`, `manifest_version`) and writes `cold_quarantine_restored_from_offsite` to the audit trail. If PostgreSQL was lost too (no decision row) the record is written from SFTP to the store and the catalog capture brings the decision back `sealed`
under its own id. If late-row records (`cold_late_completions.object_key`) are not in the store they are written from the SFTP copy and locked. A decision that cannot be written back (no copy, could not be opened, digest differs) does not stop the job: it is written to the `Failed` list and to the restore status.
The write side was tightened too: if the day-file copy fails, the auxiliary copy error is no longer **masked** (`mergeOffsiteErrs`); after each write every copy is reopened from SFTP and its first byte read (`offsiteStillThere`), and only after that is it recorded in `backup_aux_copies` / `backup_log_copies`
(if a write is silently lost the object is not counted as copied). Out of scope: the DAILY archive files of a lost store come back not by this step but by loading the SFTP `logs/` copies (`restoreOffsiteLogs`).

**N4 — supersede verifies the version pins first.** `supersedeArchived` now tests the pinned versions of the quarantine files (`checkQuarantinePins`) BEFORE superseding a decision: a quarantine file overwritten with another (e.g. empty) version or hidden with a delete marker
does not count as proof that "the rows are in the archive" (the old code treated an empty set as "all in the archive" and would supersede the decision); when the original version is back (maintenance round) it becomes superseded.

| Finding | Code | Test |
|---|---|---|
| N1 | `coldtier_dropguard.go` `syncReplicasForTable`, `replicaLagReason`, `lightweightSyncUnsupported` | `TestColdReplicaPreDropCheckOnARealTwoReplicaClickHouse` (stage 2/4), `TestColdReplicaLagReasonUsesTheRealSystemReplicasShape`, `TestColdReplicaPeersDown` |
| N2 | `preDropCheckPeers`, `storage_lifecycle.go` `drop` | the same real test stage 5; `TestColdTierPreDropRefusesAndDropsOnlyAfterTheFinalCheck` (record text) |
| N3 | `backup_offsite_aux_restore.go`, `backup_offsite.go` (`mergeOffsiteErrs`, `offsiteStillThere`), `coldtier/store.go` `Put` | `TestColdTierQuarantineAndRecordsRestoredFromTheSFTPCopyAfterLosingTheStore`, `...WhenPostgresLostTheDecisionToo`, `TestOffsiteDayCopyErrorDoesNotMaskTheAuxCopyError`, `TestOffsiteCopyIsReadBackBeforeItIsRecorded` |
| N4 | `coldtier_quarantine.go` `supersedeArchived` | `TestColdTierSupersedeChecksQuarantinePinsFirst` |

## Verification

New blocks are checked against their own files the minute they are transferred. Once a day is merged, the check moves to the day level: every 10 minutes (and manually:
Audit & Integrity -> Immutable archive -> Verify now) days that have not been checked come first, then the oldest checked ones (rotating);
the day's recorded daily files (and any block files not yet merged) are compared with that day's ClickHouse rows by `log_id`.
Blocks not yet merged are also checked in rotation:

| Finding | Meaning |
|---|---|
| **deleted** | present in the file, absent from ClickHouse (while the row's month is still hot) |
| **modified** | present on both sides, content differs |
| **added later** | present in ClickHouse within the block's time range, absent from the file |
| *cold only* | the month has been dropped from the hot tier: natural, not a violation |

The row fingerprint is computed from all columns except `received_at` (if the same event redelivered by Kafka is written again in a later block the table deletes the older one itself;
verification finds the row by its id and does not count it as a violation if the content is the same). For a violation, the sample rows are shown field by field in their
**original (locked) and current state**.

## Tampering with the store

The COMPLIANCE lock prevents deleting and modifying the original version, but in a versioned bucket someone with the store credentials can do two things:
**hide a file with a delete marker** (an unversioned DELETE), or **write a new version over it**. In both cases the original version
stays locked (the evidence is not lost), but ClickHouse always reads the latest version (24.3 does not support reading by `versionId`; tested in the lab).
That is why:

* The product records the version id of the daily file and its manifest that it wrote.
* The maintenance round (every 10 minutes) scans the bucket's version list: delete markers are removed (allowed in a locked bucket), and if the latest version of a daily file
  is not the product's version, the original version is copied server-side back on top and locked with the long lock.
* The digest of the 10-minute files is recomputed once before merging; if it does not match the one at transfer time the merge stops.
* Every intervention is written to `cold_store_events` and to the critical audit record, and the alarm "File hidden / overwritten / block file
  changed in the locked store" stays open for 7 days. Since 2.0.141 the **vault integrity check** (next section) adds findings of the same kind that the product cannot repair itself. The store credentials are kept encrypted in QubeSight; in the Enterprise vault the administration of the store server belongs to a separate
  team.

## What the vault guarantees, what 2.0.141 fixed, and checking an existing vault

**What the vault guarantees (qs4, the 2.0.141 build).** In a bucket created with Object Lock and COMPLIANCE retention, a version of an object cannot be deleted, overwritten in place
or have its retention shortened until the retain-until date, not even by the vault's root user; a delete marker only hides the latest version and the locked version stays. The product
(a) extends the lock of the daily files to the configured retention, (b) records the version id of each archive file it wrote, (c) puts a hidden or overwritten file back, and (d) since
2.0.141 compares the store against its own records (below). The guarantee is the lock of the vault server software: it holds only for versions of the server that enforce it.

**What was possible on the builds up to 2.0.140 (`-qs1`, `-qs2`).** Only a holder of the vault's own credentials (the root key the product keeps encrypted, or any key with delete
permission on a versioned bucket) could, through gaps in the patched MinIO build: write a delete marker over a locked object of another bucket; after such a marker, physically remove a
COMPLIANCE-locked version; damage the stored lock configuration and versioning of a bucket (effective after a restart of the vault), so that later writes were no longer locked; and reset
the retention of an object through an overwrite of a directory object or of a GOVERNANCE version (SN-2026-015/016/020, public advisories of the pgsty/silo fork; the product's tests are in
`scripts/minio/test-advisories.sh`). Nobody without those credentials could do this, and nothing in the product does it. A request signed in the unsigned-trailer mode could also be replayed
without a time limit (SN-2026-023); that could only add a version.

**What 2.0.141 changes.** The vault image is `-qs4` (patches 1-8): the operations above are refused per request. The build **does not repair** a bucket that was already changed. The web
Console of the vault is off for new installs (`MINIO_BROWSER=off`, no Console port). New: the integrity check below.

**The vault integrity check.** It runs in the first maintenance round after the control plane starts, after a vault image update, and every 24 hours, and never changes the vault. It compares what
the product recorded with what the vault reports:

| Finding (event kind) | Meaning |
|---|---|
| `bucket_lock` | the bucket is missing, has no object lock / default retention, or its default mode or period is weaker than the setting asks for |
| `bucket_version` | versioning is not enabled on the bucket |
| `version_gone` | a version id the catalog recorded (daily file, manifest, sealed quarantine file) is not in the vault: a locked version may have been removed |
| `retention_short` | a recorded version's lock ends earlier than recorded, the lock is gone, or its mode is weaker than the check has seen before (COMPLIANCE -> GOVERNANCE; see below) |
| `marker_stray` | a delete marker the product did not write (the product never writes markers) outside the places the maintenance round cleans, or on a key that has no data version left |

A delete marker over one of the product's own files is not a new kind: the maintenance round removes it and records "File hidden" as before. An object the vault cannot read at the moment is counted as *unchecked*, never as a finding.

**Reading the result.** Findings appear (1) as events in Assurance > Archive (Interventions in the locked store, with the kind names above), (2) in the alert "Tampering with the locked store" (the same rule as before; the
message names the object, what differs, and the next step), (3) in the archive status count of interventions and (4) as critical `cold_store_tampering` audit records. They are **not repaired**; an
administrator investigates and closes each event with a note. A closed finding with the same object and detail is not reported again; a changed situation is. For an operator on the server:

    control-plane -cold-vault-check --text        # read-only; records nothing; exit code 1 if something is found

**A store that is not set up yet is not a finding (fixed in 2.0.141).** Right after a clean install the first maintenance round creates the locked bucket (`Ensure`, once per process) and the vault check
runs in the same round. A round whose setup step failed because the store was not ready (a minute-old install) once went on to the check, which saw no bucket and reported "the bucket is not in the
store" with the advice to treat the credentials as compromised; the next round was clean. Now (1) the check does not run in a process that has not finished setting the store up, and (2) an absent
bucket is a finding only when the product's own records say it existed: the row `cold_vault_bucket` (endpoint and bucket, written after every successful setup) or any catalog row that names objects
in the store (daily files, transferred block files, sealed quarantine objects). With neither, the run judges nothing, records no event and no alarm, stores `not_set_up: true` in `cold_vault_check`
and is repeated in the next round. A bucket that is gone although the records say it existed is still reported as before.

The last run is stored in the setting `cold_vault_check` (time, reason `start` / `requested` / `daily`, counts). After updating the vault image by hand, ask for a check at once with one row:
`INSERT INTO system_settings (key, value, updated_at) VALUES ('cold_vault_check_request', '{}', NOW()) ON CONFLICT (key) DO UPDATE SET updated_at = NOW()`; the next maintenance round (within about 10 minutes) runs it.

**What to do about a finding.** `version_gone`: recover the file from a copy of the archive (the second copy / the disaster-recovery store), find out who held the vault credentials, then close the event with a note.
`retention_short`: a lock can be extended, never shortened; if the change was not authorised, rotate the vault credentials. `marker_stray`: the product removes nothing here by itself. A marker that hides nothing of value can stay;
otherwise remove only that marker version (never a data version) by hand with the vault's own administration tool, and note it. `bucket_lock`, `bucket_version`: treat the vault credentials as exposed and rotate them; Object
Lock cannot be switched back on for an existing bucket on every server version, so plan a new locked bucket (move the archive: see "Moving the archive") and keep the old bucket as evidence; turning versioning on again protects new writes
but does not undo earlier changes.

**Lock mode.** The catalog records when a lock ends but not its mode, so the check remembers which versions it has already seen under a COMPLIANCE lock (setting `cold_vault_modes`: a short hash of key and version per entry, entries of versions that are no longer recorded are dropped). From then on a version that shows GOVERNANCE or no lock while its recorded lock still runs is a `retention_short` finding. A version that was downgraded before the first run that saw it cannot be detected, and a version sealed in the trial period (GOVERNANCE) is never expected to be COMPLIANCE. The operator form (`-cold-vault-check`) reads the memory but never writes it.

**What this check cannot show.** A version removed and recorded nowhere (for example a 10-minute block file whose lock had expired, which the product deletes itself); records written by old builds without a version id;
a change made and undone between two runs; and anything that was done with a stolen credential on a build that already enforces the lock (the lock refuses it). It cannot prove that the vault was never changed, only that it
now agrees with what the product recorded.

## Who runs the background jobs

Transfer, daily merge, verification and store maintenance run in the worker; in a cluster, only one process at a time (cluster lock). The control-plane
runs them as a fallback only if no worker has had a heartbeat in the last 3 minutes.

* **Per-node record** (`system_settings` -> `cold_tier_runner:<kind>@<host>#<pid>`): each process writes only its own record.
  The record holds the heartbeat, version, the last moment it took the cluster lock and ran a round, the last error-free round, the last transfer and the last error. A worker that
  is not running cannot erase another's last transfer time or error. A record that has not been written for 24 hours is deleted.
* **Screen** (Audit & Integrity -> Immutable archive -> Advanced): the "Background job runners" table shows every worker. States: most recent round runner,
  ready, not responding, last round failed. An old container replaced by a new one is not shown. "Last transfer" is the newest of all records. "Last error" is the error of a
  still-running process whose last round ended with an error: another node's error-free round does not erase it, and the alarm does not flicker.
* **Old readers** (2.0.3 and earlier, while the cluster is being upgraded): the worker that runs the round writes the shared `cold_tier_runner` record. An idle worker
  refreshes this record only if it has not been written for 90 seconds. Only the process running the round adds to the `cold_tier_runtime` record, and only the fields that changed.
  The `runner` and `runner_info` fields in the API show the process that ran the round most recently. The per-node view is in the `runners` field.
* **Version:** the worker, the SNMP receiver and the control-plane take the version from the image: the binary carries the version at build time, the image makes `QUBESIGHT_VERSION` an environment
  variable. The compose file and the cluster node's `node.env` file do not provide a version. When a patch changes only some services, the version in `.env`
  is not that of the other images. The cluster auto-update also changes only the image lines.

## The archive is unreachable: the reachability gate (2.0.140)

**Problem (lab, jobs 11/12/30):** in today's layout MinIO is only on the first node (`minio:9000`, the name resolves only there). On node 2 a report asking for an archive day waited 60 s, background counts 642 s, and 9 statements
stuck on the server for 8,022 s. The S3 client of ClickHouse 24.3 enters its own retry loop on a dead store and **no setting** ends it (`s3_retry_attempts`, `s3_max_single_read_retries`, `s3_*_timeout_ms`,
`max_execution_time`: unresolvable name, closed port, dropped packets, TLS error, a store that dies mid-read; none ended in 300-420 s). `max_execution_time` works only
when the store is alive but slow. ClickHouse 24.3.18 over TLS verifies only the certificate chain, not the IP/name; without a CA it hangs for hours.

**Solution (three layers, every process on every node on its own):**

1. **Gate** (`coldtier_reach.go`, `coldtier.Store.Health`): the store health endpoint (`/minio/health/live`; for an S3-compatible store without a health endpoint, a signed HEAD bucket) is probed without touching ClickHouse: connection 1 s, total 2 s,
   TLS with normal Go verification (system roots + `ca_pem`; name/IP included). Refreshed every 10 s while in use and while closed, every 60 s while idle. **Two consecutive failures = closed, one success = open.** On the first failure the state
   is "suspect": requests do not send archive statements (fast response) but the kill, record and alarm happen on the second failure. Reason codes: `timeout`, `refused`, `dns`, `tls`, `http`, `other`. The result is persisted per node
   (`system_settings` -> `cold_tier_store_probe:<node>`; API `coldtier/status` -> `reach[]`).
2. **While closed:** `SourceSQL` does not build the archive branch; reports answer with live data and `source.partial=true` + `source.archive_unreachable={since, reason, node, endpoint, place, days_unread, text, text_en}` in at most ~2 s
   (in the UI a red inline notice: "The archive is unreachable ({place}): {N} days could not be read. Showing results from live data."). `-live-only` is added to the name of the export file, the sentence goes in the `X-QubeSight-Archive-Unreachable`
   header, and the PDF prints the sentence. A **scheduled delivery** is still sent: the sentence is in the email body and the PDF, the audit record has `archive_unreachable`, and the "do not send if empty" setting does not skip it. A **report alarm**
   whose window covers archive days is SKIPPED (with missing data it neither opens an alarm nor resolves an open one; run status `skipped_archive`, audit `report_alert_skipped_archive_unreachable`, the window does not advance).
   Background jobs (round, verification, evidence, restore, SFTP copy, ClickHouse backup) do not start: the process records "waiting: archive unreachable". **Runner eligibility** is now "does this process see the store"
   (formerly `localStoreHere`): in today's layout node 2 waits for the right reason and says so, and the process that sees the store takes the round.
3. **Kill:** the moment the gate closes, all running archive statements (`query_id LIKE 'qs-arch-%'`) are terminated with `KILL QUERY ... ASYNC` (if a cluster definition exists, `ON CLUSTER` is also tried for node-labelled ids) and polled until gone
   (at most 30 s). The kill delay is about 0.7 times the statement's age: that is why event-driven kill is essential. Every archive statement gets `max_execution_time` from its `qs-arch-` id and the context duration (**per statement only, never in `users.xml`**:
   a value in the profile also cut the KILL statement); an unbounded context gets 15 min. Once a minute a sweeper kills statements that exceed their budget.

**Certificate:** `cold_tier.ca_pem` (public CA; a private key is rejected) and `placement` (`""` | `witness`). The Go clients (`internal/coldtier`, `internal/backupdest`) verify NORMALLY with system roots + this CA. Because ClickHouse does not check name/IP,
the Go probe against the same endpoint takes over name verification for both clients; the certificate fingerprint and expiry are recorded, if less than 60 days remain the `cold_store|cert_expiring|<node>` alarm opens, and if the fingerprint changes
a `cold_store_certificate_changed` audit record is written. "Test connection" shows the certificate expiry and the clock skew.

## Alarms

| Rule | When |
|---|---|
| Log data differs from the locked copy (critical) | verification found a violation |
| Transfer to the locked store is late | the transfer is failing or is more than 60 minutes behind |
| The locked store is unreachable | the store is unreachable or the bucket's default lock is not COMPLIANCE/at least 30 days |
| The locked store is unreachable (`cold_store\|unreachable\|<node>`) | a node could not see the store in two consecutive probes: the reason (timeout, refused, name could not be resolved, certificate, error) and since when; closes when it sees it again |
| The archive server's certificate is about to expire (`cold_store\|cert_expiring\|<node>`) | less than 60 days remain until the certificate expires |
| Intervention in the locked store (critical) | a file was hidden, overwritten, or a block file changed (the original version is restored) |
| The long lock of daily files could not be set | the `cold_years` lock of a daily file could not be set for an hour (the maintenance round retries) |
| Cold-tier round is waiting at the version gate (`cold_lag\|gate`) | there is a node older than this binary's schema or an older version writing heartbeats: no new data is written to the archive; the alarm names the node |
| Decision could not be quarantined (`cold_lag\|heal\|decision\|#N`) | a pending "seal without these rows" decision cannot be written to the locked store (retried every 10 minutes; the administrator can withdraw it) |
| Decision conflict (`cold_lag\|catalog_conflict\|<id>`) | the sealed decision with the same id in the locked store and in PostgreSQL carries different sets of rows |

## Setup and settings

It is asked at first installation (`install.sh`, browser installer, offline wizard): hot days, cold years, store mode. Afterwards it is changed in Data and Backup ->
Retention -> **Hot / cold storage**; "Test connection" shows that the lock really works by trying to delete a test object
(the delete MUST BE REFUSED). The lock period cannot be shortened for the same bucket. The bucket's default lock is 30 days (10-minute files);
the long lock is applied per object to the daily files. The default of a bucket opened in years by an earlier version is brought down to 30 days; the lock of existing
objects does not change.

| Mode | Edition | Protects |
|---|---|---|
| `local`: MinIO on the same server | Community | against application and database administrators. The server's root can delete the files on disk. |
| `external`: a locked MinIO on a separate server, or the organization's Object Lock-capable store | Enterprise (`immutable_vault`) | also against the root of the QubeSight server (a separate administration domain). |

**Set up the vault server (Enterprise):** an address of a server is given in Settings; the product connects with its own SSH identity (the password the first time, not stored),
installs MinIO (`qubesight-vault`, with strong random credentials), opens the locked bucket, tests that deletion is refused and that ClickHouse can write and
read, and points the cold tier there. Access from the QubeSight server to the vault's S3 port (default 9400/tcp) is required.

Environment variables (written by the installation, turned into a setting at first start): `QUBESIGHT_COLD_MODE`, `QUBESIGHT_HOT_DAYS`, `QUBESIGHT_COLD_YEARS`,
`QUBESIGHT_COLD_S3_ENDPOINT` (host:port; may not be a name with underscores), `QUBESIGHT_COLD_S3_SECURE`, `QUBESIGHT_COLD_S3_BUCKET`,
`QUBESIGHT_COLD_S3_ACCESS_KEY`, `QUBESIGHT_COLD_S3_SECRET_KEY`.

## In the backup, DR and topology screens

* **Data and Backup -> Backup:** the "Activity logs · locked store" row (no problem / a condition needs review, with a link to the Immutable archive for details; numbers only on the archive tab) and the "Activity logs are being written to the locked store" check. Nightly backups (PostgreSQL metadata, the non-activity tables of ClickHouse) are a separate
  layer: if the backup location is the locked store they go to the same store (`backups/`), if SFTP they go to the SFTP server. The activity table is not in the nightly backup
  (2026-10-27): its backup is this locked copy; if the backup location is SFTP, every sealed daily file is also copied encrypted to SFTP
  ([DISASTER_RECOVERY.md](DISASTER_RECOVERY.md)). An old error later closed by a successful run of the same kind no longer
  produces "Attention"; the band counts which topics need review.
* **Topology / DR:** the locked store (`cold_store`) and the backup store (`backup_store`) are probed as components; in a region-loss simulation the
  "Immutable archive" and "Remote copy of backups" functions are shown. On the cluster map the two stores are external connection cards (which
  server exits to which port, the firewall table); if the store runs on a cluster server this is stated as a warning.
* **System and cluster -> Map:** if the cold tier is on (vault or external S3) a "Locked store" box appears in the diagram: the address is the `host:port` in the store settings, the status is a live TCP probe to that address every 10 s (ERR if unreachable); it connects from ClickHouse (it writes the locked Parquet
  files with ClickHouse `s3()`). In local mode the store is the same MinIO, so a separate "minio-s3" box is not drawn. If the cold tier is off
  there is no box. The address comes from the store setting of the assurance service, cached for 30 s (the topology collector has no database connection of its own).

## Query

If the report range extends beyond the hot tier, the activity table in the query is
replaced by the union of "hot rows + locked Parquet files"; the split is made at the hot boundary (the greater of the oldest month remaining in ClickHouse and the day after the last month dropped), with no double counting. On the cold
side only the daily files recorded in PostgreSQL and block files not yet merged are read **by their explicit names**: a write that was interrupted
is never read. The report screen shows the "Read from cold storage (slower)" marker.

Lab measurement (37.7 M rows, ~3 years; best times): user summary with 1 year hot 2.5 s / cold 4.5 s; user filter 12.5 / 21.6 s;
search in SQL text 11.8 / 35.5 s. With 1 year hot, a 3-year report reads the last year from ClickHouse and the earlier part from the daily files.

## MinIO version and upgrade

**Version (2.0.96; image tag `-qs4` since 2.0.141):** `qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4` (server) + mc `RELEASE.2025-08-13T08-35-41Z`, Go 1.27.5,
Alpine 3.24 (`deploy/minio/Containerfile`). Previous: `RELEASE.2024-03-30T09-41-56Z`.

* **Why this version:** the MinIO community repository is not maintained (README, February 2026: "no longer maintained"; the community edition is source only,
  under AGPLv3; no binary/image is published). `RELEASE.2025-10-15T17-29-55Z` is the last community source tag; later fixes exist only in the
  commercial AIStor. Since there will be no newer community release, the fixes are made by us:
  * `deploy/minio/patches/*.patch` (eight files): (1) a small patch for three vulnerabilities not fixed in the community release — CVE-2026-41145 (unsigned write with
    the identity in the query string), CVE-2026-40344 (no signature check in Snowball auto-extract), CVE-2026-39414 (S3 Select unbounded row
    memory; row limited to 64 MiB); (2) since 2.0.141 CVE-2026-34204 (SSE metadata through a replication header; a backport of the source part of pgsty/silo
    commit 56fa63bf, which MinIO itself has not reviewed); (3) since 2.0.141 an own change that makes S3 Select JSON Lines always use the bounded reader (the simdjson reader on AVX2 CPUs bypassed
    the limit of patch 1); (4) since 2.0.141 (`-qs4`) **SN-2026-020**: a `DeleteObjects` entry whose key leaves the bucket (`../other-bucket/key`, `../.minio.sys/...`) is refused per key (before, a credential holder with only `s3:DeleteObject` on any versioned bucket could write a delete marker on a locked object of another bucket, remove a COMPLIANCE-locked version with a VersionId once a marker existed, or damage the stored lock configuration of a bucket); (5) **SN-2026-016**: Object Lock now also holds against in-place overwrites (`?versionId=` on PutObject / CopyObject / CompleteMultipartUpload) and against directory objects (a key ending in `/`) in PutObject and DeleteObjects; (6) **SN-2026-015**: `PutObjectRetention` always needs `s3:PutObjectRetention`, and weakening a GOVERNANCE lock needs the bypass header AND `s3:BypassGovernanceRetention`; (7) `.minio.sys` and `minio` are refused as a copy source; (8) **SN-2026-023**: an upload in the `STREAMING-UNSIGNED-PAYLOAD-TRAILER` mode is now subject to the same 15-minute request-date window as every other signed request (before, a captured signed request of that mode could be replayed for ever and wrote another version of the key; it could not remove or change an existing locked version). Patches 4-8 are our own changes (the behaviour of 4-6 is described in the public advisory ledger of the pgsty/silo fork; no fork code was copied). Evidence: `docs/testing/2.0.141/minio/` and `scripts/minio/test-advisories.sh`. So that the Containerfile can be built on its own, the patches are embedded as base64
    (`scripts/minio/embed-patch.sh`; `TestMinIOContainerfileEmbedsPatches` checks that they match). They touch request handlers and S3 Select only, not the disk format.
  * Dependencies are pulled to patched versions at build time (`MINIO_GO_GET`/`MC_GO_GET`); the MinIO code does not change.
  * Left unfixed: CVE-2026-33322 (OIDC JWT), CVE-2026-33419 (LDAP STS brute force). The product does not use OIDC or LDAP (root key + bucket); the vault port must be open only to QubeSight servers.
    CVE-2026-42600 (ReadMultiple) affects multi-node MinIO only; the product runs one node. The write-once claim of the vault holds against the lock bypasses SN-2026-015/016/020
    since `-qs4` (docs/plans/VENDOR_IMAGES_2_0_141.md, section 4.8: what was tested and what was not).
* **Changes between 2024-03-30 and 2025-10-15 that matter to the product** (836 commits reviewed): the disk format (xl.meta v3) and the lock
  API (Object Lock, retention, legal hold, GOVERNANCE bypass) behave the same; the authorization check of `PutObjectRetention` was tightened
  (2025-02, does not affect the root key); FIPS and s390x builds were removed; console 2.x (the product does not use the console). The environment variables
  (`MINIO_ROOT_USER`/`_PASSWORD`) are the same.
* **Rollback limit (important):** on first start the new MinIO writes `.minio.sys` in the new format; the old MinIO will NOT open that directory again
  (`decodeXLHeaders: Unknown xl header version 3`). If the copy of `.minio.sys` taken before the upgrade (a few hundred KB) is put back, the old
  version opens. This rollback is exact only **before** the new version has written to the store: MinIO keeps all versions of a key in a single xl.meta,
  so the old versions of a key the new version wrote are also invisible to the old MinIO (not deleted; they come back when you go forward again). For that reason the product's
  upgrade holds the cold tier and does not write until the read-only gate has passed; after the gate has passed the way is forward.

**How it reaches existing installs.** The QubeSight patch does not change MinIO (`patch.ServicePolicy`: patches carry only QubeSight
services; infrastructure images go by a separate method). The methods:

| Install | Method |
|---|---|
| Vault server (Enterprise, `external`, the `qubesight-vault` the product installed) | `POST /api/v1/assurance/coldtier/vault/upgrade` or `control-plane -coldtier-vault-upgrade [--dry-run]` (below) |
| MinIO on the same server (Community, `local`, the compose `minio` service) | **Update infrastructure** (Patch Management) since 2.0.141: the writers are held (a stored hold with a lease), the inventory of every version is taken, `.minio.sys` is copied to `<data dir>.minio-sys-before-<time>`, the compose block and `.env` get the new image and no Console, the gate compares the inventory again, a failing gate puts the old image, the old files and the copy back. `./install.sh` run again does the same image move without the gate (`./minio_data.minio-sys-before-2025-10-15`, once). The user's own `MINIO_IMAGE` value is not touched by either. |
| Cluster | The vault is on a single server (the vault method above); the cluster's own nodes have no MinIO. In local mode MinIO is the compose service on the source node (the install.sh method). |
| The organization's own S3/Object Lock store | The product does not touch it. |

This is also the pattern for third-party/infrastructure images: a "refresh" job in the product code (tag -> prepare the image -> stop -> copy -> new image with the same
arguments -> health + read-only gate -> rollback), not the patch itself.

**Vault upgrade job** (`internal/api/coldtier_vault_upgrade.go`): connect (the product's SSH identity) -> inspect the container (port, `DIR/data`,
`DIR/minio.env`, image id; the port must equal the one in the settings) -> inventory -> prepare the new image (streamed, a copy from the cluster source node, or a
build from source) -> hold the cold tier (`QSCOLD` cluster lock; it does not start if a Guardium restore is running) -> inventory + sample content
digests -> stop, a `DIR/minio-sys-before-<time>` copy, same arguments with the new image -> gate: inventory (every version: id, ETag, size,
lock mode/expiry, legal hold; the bucket lock setting, versioning) and content digests must match exactly -> if not, the copy is put back, the old image is opened and the
inventory is compared again -> if it passes, the lock test + ClickHouse test. It makes no change on a vault already running the same version. "Set up the vault
server" no longer changes the version silently: if the vault is running a different MinIO version a reinstall is refused.

**Test (2026-11-13, disposable containers on .128):**
* `TestMinIOUpgradeKeepsWORMVault`: a vault written to the old MinIO through the product's own paths (block, finalized Guardium, manifest, daily + long
  lock, settings backup, test, legal hold, GOVERNANCE bucket) -> in-place upgrade: 17/17 versions exact, deletion refused on 16 locked versions
  (also with the bypass flag), as were shortening and converting to GOVERNANCE, the version with a legal hold was not deleted, log_id verification 793/0 violations ->
  rollback before writing exact -> writing to the new version (a new day, merge, repair of an overwritten daily file, backup, test;
  1323/0) -> rollback after writing (untouched versions the same, 9 keys invisible) -> forward again: 27/27 versions, the dropped month was queried from the locked
  files.
* `TestColdVaultUpgradeOverSSH`: the product's code path, real SSH + Docker: dry run (touches nothing) -> an image that cannot be opened -> automatic rollback,
  inventory exact -> real upgrade -> again to the same version (no change) -> the product writing to the new version.
* `TestColdVaultDeployFreshOverSSH`: a clean vault install with the new version, writing, verification; a reinstall with a different version is refused.
* The existing packages against the new MinIO: all `TestColdTier*`, `TestMinIODestinationLocksBackups`, `TestLiveS3RoundTrip`, ClickHouse
  S3 backup/restore (full + incremental, DR), `TestDisasterRestore*`, `TestColdRehydrateRange*`.

### Lab vault (.183) upgrade procedure

The lab vault `qubesight-vault` (.183:9400, `/srv/qubesight-vault`, bucket `qubesight-worm`, ~20 GB, COMPLIANCE) is upgraded after 2.0.96 is installed
and with the user's approval. The locked data is here; steps in order, each looking at the result of the previous one.

1. **Pre-check** (writes nothing):
   * 2.0.96 installed on both lab nodes; `GET /api/v1/assurance/coldtier/status` without errors, no violation in the last verification, no open
     `cold-tier-tamper` alarm; the Guardium restore job is not running.
   * .183: `df -h /srv` (a few MB is enough for the copy), `docker ps` -> `qubesight-vault` is `Up`, `docker inspect qubesight-vault` (the image
     id is noted: the rollback uses it).
   * Independent inventory (outside the product's tool): `docker exec qubesight-vault sh -c 'mc alias set l http://127.0.0.1:9000 "$MINIO_ROOT_USER" "$MINIO_ROOT_PASSWORD" >/dev/null && mc ls --versions --recursive l/qubesight-worm' > /root/vault-inv-before.txt` (the variables in the env-file are defined in the container); `wc -l`, `mc retention info --default l/qubesight-worm`, `mc version info l/qubesight-worm`.
2. **Dry run:** `podman exec qslab-control-plane-1 ./control-plane -coldtier-vault-upgrade --dry-run` -> the `inspect` step shows the old image,
   `inventory` the version count (which must match step 1), and that the `image` is ready. If the image is not on .183 the job copies it from the source node
   or it is streamed with `QS_VAULT_IMAGE_STDIN=1` (`docker save qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4 | podman exec -i …`).
3. **Upgrade:** the same command without `--dry-run`. Expected: `pause done` -> `swap done` (copy `/srv/qubesight-vault/minio-sys-before-…`)
   -> `verify done` (inventory exact) -> `commit done`. Duration: the inventory is about the version count x 2 requests (a few minutes for 20 GB).
   * If the gate does not pass the job goes back to the old version by itself and reports an error (`rollback done`, data the same). The vault stays on the old version; the cause
     is investigated.
4. **Final check:** `mc ls --versions` from step 1 is taken again on the new version and the `diff` must be empty (the lock test adds a single object under `probes/`
   only); `POST /api/v1/assurance/coldtier/verify` without violations; within 10 minutes a new block is transferred and verified; a cold range is read on the report
   screen.
5. **Manual rollback** (exact only if the new version has never written; if it has, see the limit above, going forward is correct):
   `docker stop qubesight-vault && docker rm qubesight-vault && rm -rf /srv/qubesight-vault/data/.minio.sys && cp -a /srv/qubesight-vault/minio-sys-before-<time> /srv/qubesight-vault/data/.minio.sys && docker run -d --name qubesight-vault --restart=always -p 9400:9000 -v /srv/qubesight-vault/data:/data --env-file /srv/qubesight-vault/minio.env <old image id> server /data`.
6. The copy directory (`minio-sys-before-…`) can be deleted after a few days.

## Archive location: the company's S3 first, the product-managed archive second (2.0.140)

**Positioning.** The first choice for the archive is your company's own S3 (managed by your systems team; a bucket with Object Lock + versioning on). The product-managed archive (MinIO) is for all-in-one installs that have no such S3; it can later be moved to the company's S3.
*Positioning: your company's own S3 (managed by your systems team) is the first choice for the archive. The product-managed archive (MinIO) is for all-in-one installs without such an S3 and can be moved to your company S3 later.*

| Topology | Archive store | Note |
|---|---|---|
| Single server | Local MinIO on this server (`mode=local`) | Can be moved to the company S3 |
| Cluster, not moved | Local MinIO on the first node only | A recommendation is shown (dismissible), not forced; while the first node is down the archive cannot be read |
| Cluster, on the witness | `archive` service on the witness node: MinIO, https 9400, certificate from the cluster CA (`placement=witness`) | Both full nodes read/write/back up; single copy |
| Separate vault (Enterprise) | `qubesight-vault` server | Unchanged |
| Company / cloud S3 | The customer's S3 (Object Lock) | Unchanged |

### Archive on the witness

The witness becomes **both the witness and the archive**: it carries the cluster votes (Keeper, etcd, queue copy) and the immutable archive (locked MinIO store). `archive` is a compose service of the witness (same MinIO image as the source, `server /data --address :9400 --certs-dir /certs`, no console, data in `/srv/qubesight-archive` by default, its own `archive.env` 0600, memory min(2 GiB, 25 % of RAM), CPUs max(1, cores/4), lower IO and CPU weight than the vote services). The endpoint is the witness IP, the certificate is the cluster CA's node certificate (the Go clients get `ca_pem`; ClickHouse checks the chain only), a firewall rule for the two full nodes is written only when firewalld/ufw is active. Requires 2.0.140 on every node; the cold-tier gate is raised to 2.0.140 at the switch.

- **Disk: warn, never block** (only when today's archive does not fit: free < current store x 1.2 + 5 GiB, or 20 GiB for an empty store). The estimate (`GET /api/v1/assurance/cluster/archive/estimate`): `b_arch` = measured bytes per row when at least 1M rows are archived, else 0.8 x the ClickHouse bytes per row; `need = (daily + blocks + manifests + backups) x 1.2 + 10 GiB`. With defaults the witness disk is about 4 x the activity disk of one data node.
- **Single copy**: if the witness disk is lost, days no longer in hot data are lost too; an offsite SFTP copy is strongly recommended (not mandatory).
- **Witness down**: reports show the live part and the red notice; exports, merges, backups and archive reads wait; the hot drop is refused. Quorum does not depend on the archive.
- **New cluster**: "Place the archive on this node" is ticked by default when the archive is product-managed, never asked when it is on an external S3; existing clusters only get the dismissible recommendation.
- **Detach** of the witness is refused while it hosts the archive.

### Moving the archive (to the witness, to your own S3)

One state machine, two targets (`cold_store_moves`, migration 104). Every step is idempotent and re-entrant after a restart; every state change is audited. Admin only, with password re-authentication. UI: Platform -> System and cluster (cluster tab) and the archive screen; API `GET/POST /api/v1/assurance/cluster/archive/move` (+ `/plan`); CLI `control-plane -cluster-archive-move --plan|--start|--cutover|--status|--rollback|--retire-old`.

**Target witness (physical copy).** Only a byte-identical copy of the MinIO data directory keeps version ids, retain-until dates and legal holds, so pinned versions and table-read proofs stay valid. Steps: prechecks -> provision (image identical to the source, env, certificate, firewall) -> online bulk copy host to host through the control plane (`tar` over two SSH sessions; 91-103 MB/s measured from a LAN host) -> sha256 lists -> **cutover window** (cold/backup/SFTP locks held, "the archive is being moved: unreadable for a few minutes", manual archive actions return 409) -> final source inventory + content digests -> **stop the source** -> final delta + sha256 lists on both sides -> start the target -> gate (inventory diff empty, content digests of all manifests and a sample equal; MinIO checks bitrot on read) -> every full node reads the target (Go + ClickHouse, through PostgreSQL requests) -> **switch in one PostgreSQL transaction** (cold_tier, cluster definition, version gate) -> verification re-read. A failed gate or any failed window step rolls back automatically (source serving again, target wiped). The old store stays 14 days; removal only by typing the cluster name (admin) and is the only irreversible step.

**Target company S3 (verified copy).** A physical copy is impossible, so every archive-of-record object (daily files, manifests, blocks, late records, quarantine objects, `backups/` only if chosen) is read at its pinned version and written with the same key; the SHA-256 on both sides must match (manifest digests are compared with `cold_days.digest`), retention is set to the same retain-until and legal holds are copied, and the recorded version ids are re-pinned in ONE audited transaction at the switch (old id -> new id, digest, who and when stay in the append-only `cold_store_pin_history`). The target bucket must already have Object Lock and versioning; a bucket without Object Lock is refused. **What does not move** (listed in the plan): superseded older versions, delete markers, hidden keys, backups when not selected. Table-read proofs sign `(batch, data_key, digest)` and stay valid. Works on a single node too; needs the same capability external S3 needs today (`immutable_vault`). Rollback is possible until the switch (the source is never touched) and afterwards while the target holds nothing written after the switch; otherwise it is refused with an explanation (the old store is kept 14 days unchanged; the administrator can keep running on the new store or copy the objects written since the switch back by hand; a move in the opposite direction is not part of 2.0.140).

### Certificate and root credential rotation (archive on the witness)

- **Certificate**: the node certificate of the witness (cluster CA) is re-issued and only the `archive` service restarts (a few seconds, absorbed by the gate). The re-render job (`-cluster-rerender`, step `archive_cert`) renews it automatically when fewer than 90 days are left or it no longer verifies against the cluster CA; `control-plane -cluster-archive-rotate-key --cert-only` forces it. The Go clients' `ca_pem` is updated in the same job if the CA changed.
- **Root credential**: `control-plane -cluster-archive-rotate-key` takes the cold/backup/SFTP locks and the "archive is being moved" flag, writes a new `archive.env`, restarts the archive, checks the new key works and the old one is refused, saves `cold_tier` and the cluster definition in ONE transaction, lets every full node read an object with the new key (PostgreSQL probe) and resumes. If any step fails it goes back to the old credential. Re-renders write the same credential (it lives encrypted in the cluster definition, not in the data directory).


## Known limits

* Between writing and transfer, up to ~12 minutes of data is not yet locked.
* The daily merge happens after ~2 days; until then reports read those days from the 10-minute files (rare in the cold range).
* If a merge is interrupted before its record is written, the version that was written is never read; it is rewritten under the same name and the half-written version stays in the store as an old (invisible)
  version (with only the 30-day lock; it takes space, is not read).
* No file is written for empty blocks; only a record is kept (if rows are later added to that range, verification catches it).
* The rows of a Guardium archive that arrives after finalization (36 h) stay as a second record next to the finalized live copy.
* ClickHouse 24.3 cannot write UUID to Parquet: `log_id` is text in the file and is converted on read.
* The lock of a locked bucket cannot be opened later; for a bucket set up with a wrong period, give a new bucket name.
* The vault integrity check reports; it does not repair. It checks only what the catalog records by version id (daily files, manifests, sealed quarantine objects) and the bucket settings; block files are protected by the digest check before the merge.

Code: `internal/coldtier/` (settings, object names, store client, lock extension), `internal/api/coldtier*.go` (transfer, daily merge and
maintenance `coldtier_daily.go`, verification, query, API, vault setup, alarms; the vault integrity check `coldtier_vaultcheck.go`, `internal/vaultcheck/`, `internal/coldtier/vaultfacts.go`), `migrations/postgres/028_cold_tier.sql`, `029_cold_daily.sql`, `030_cold_versions.sql`.

# Data lifecycle: retention period and disk protection

**Data and Backup → Retention** (administrator only). Determines how long event and log data is kept and what to do when the ClickHouse data disk fills up. Work plan record: EE-21.

**Principle:** live events keep being written during deletion and archiving. Live events are lost only if the customer knowingly chose "drop incoming". In every other case, as long as the disk stays full, events are **held** at the source and are written without loss when space is freed.

## What is deleted, what is not

| Managed (can be deleted) | Not managed (never deleted by this setting) |
|---|---|
| `global_db_activity_logs` (database activity events), `unparsed_logs_queue` (logs that could not be parsed) | Assurance and audit records (self-audit, alarm history), settings, Guardium configuration tables, dashboard summary tables |

The list is in a single place in code: `internal/lifecycle` → `ManagedTables`. Deletion is done in units of **monthly partitions** (`DROP PARTITION`). Dropping a partition does not block live writes (new events are written to the partition of the current month).

## Retention period

* **Default: unlimited.** Data is not deleted.
* **If given in days:** a partition is deleted if even **the last moment of its month** is older than the cut time (`now - days`). Month boundaries are computed in the ClickHouse server's time zone. Data is kept for at most one extra month, **never deleted early**.
* **The cut is by event time** (`sql_timestamp`). If a Guardium archive older than the retention period is restored, those rows are deleted again within a minute. To prevent this extend the period before restoring.
* A round runs immediately on save; then once a minute. Rounds run in sequence; Save and the per-minute loop cannot delete at the same time.

## Disk protection

All of ClickHouse's local disks are measured once a minute. Disks on the same file system (for example if the hot disk and the local cold tier are on the same partition) are evaluated together; the decision is made on the fullest file system.

**Measurement rules:**
- Parts that have been deleted but whose files ClickHouse has not yet removed count as "will be freed within a few minutes" (`effective_percent`).
- On an inconsistent measurement (total 0, free space larger than the total) no deletion is made; the previous decision is kept and the error is shown.

| Setting | Default |
|---|---|
| Enabled | yes |
| Threshold | 90% |
| Release | 5 points below the threshold (85%): prevents flapping |
| Behaviour | **hold incoming** |

**Hold incoming (`pause_new`, default, lossless):** Nothing is deleted and no event is lost.
- **How it works:** The worker does not write to the main table and does not advance the Kafka/Event Hub/Kinesis position; the batch stays in memory and when the buffer fills reading stops. Events wait at the source and are written in order when space is freed.
- **During this time:** Events do not reach the screens or the real-time DB_ALERT rules.
- **Limit:** Redpanda's retention period (no special setting in this install, Redpanda's default is 7 days) and Redpanda also growing on the same disk. The disk must be enlarged or space freed within that time.

**Delete from the oldest (`free_oldest`):**
- **What is deleted:** Starting from the oldest months that will **really free space** on the full file system, enough data is deleted to bring usage below the release level. All managed tables of the same month are deleted together.
- **Untouched months:** Months whose bytes sit on another disk (for example those in the S3 cold tier) are not deleted; deleting would not free space, it would only destroy history. **The current month and a month whose end is less than a day old are never deleted.**
- **Wait between deletions:** At least **10 minutes**. This time is read from the persistent deletion record; a restart does not reset it.
- **Extra rule:** If the retention period deleted something in the same round, disk protection does not delete in that round.
- **Live events:** While space is being freed and while the area is emptying they are **never dropped**; if the disk is still above the threshold they are held for a short time. They are also held if there is no old month left to delete.

**Drop incoming (`drop_new`, lossy, chosen only knowingly):**
- **What happens:** Old records are kept, but new events are not written and are lost. The position is advanced, otherwise the same messages would be re-read forever.
- **Counting:** Events are counted minute by minute per DB user and source (`storage_dropped_events`). If the count cannot be written (disk full) it is kept in memory and retried. In a cluster the table is replicated: the count is written with block duplicate protection off (`insert_deduplicate=0`), otherwise a second count with identical content (same minute, user, source, number) would be discarded.

**Record and duration:**
- The decision lives in the control-plane and is written with a time limit (5 min) to `storage_lifecycle_state`. If the control-plane stops or the state cannot be read, when the time runs out the worker returns to writing on its own.
- Benchmark (the isolated worker) is not affected.
- Every deletion is written to `storage_lifecycle_log` and to self-audit (`storage_partition_deleted`). The start/end of holding and dropping are also written to self-audit (`storage_hold_started` / `storage_hold_stopped`).

**Alarm:** the built-in rule "Disk protection active" (`health_storage_lifecycle`, critical). An alarm is produced if events are being held or dropped and disk protection deleted data in the last 24 hours; when the state improves the alarm closes by itself.

## Benchmark

Benchmark uses the same retention setting (if the request does not give `retention_days`).

* **If unlimited** there is no "required disk". What is shown:
  * the daily disk need at this load,
  * how many days the current free disk will last until the protection threshold,
  * what happens when the disk fills.
* **If a period is given** the disk required for that period is computed with a 25% margin and if it is not enough "increase" is said.
* **"How many days is enough" is approximate:** If the cold tier is on a separate disk (for example S3), data moves there after 7 days and the hot disk fills more slowly.

## Known limits (stage 1)

* **Scope of holding and dropping:** Applies only to the worker's live ingest (Kafka, Event Hub, Kinesis). Archive restore and the Guardium paths the control-plane writes directly do not pass through this gate. Do not start a restore while the disk is full.
* **Clock difference:** The state's duration is written with the control-plane clock and checked with the worker clock; a clock difference larger than 5 minutes between the two machines breaks the mode. Use NTP.
* **Clustered (`ON CLUSTER`) install:** In configurations set up with a working account that has only SELECT/INSERT permission, partition deletion and table creation are rejected. The error is shown on the settings page.
* **End-to-end trial:** Not yet tried by actually filling a real disk in the lab or on the Ubuntu server.

## Hot/cold tier (locked store)

The archive target came as an immutable archive: while the cold tier is on, the activity table is kept in ClickHouse for only `hot_days` days. Every 10-minute
block is written with S3/MinIO Object Lock (COMPLIANCE) to Parquet files locked for `cold_years` years. A month is deleted from the hot tier only if:
all of its rows have been transferred and its blocks verified. Disk protection also does not delete untransferred data. A deleted month is read in reports from the locked
files. Details: [IMMUTABLE_ARCHIVE.md](IMMUTABLE_ARCHIVE.md). While the cold tier is on, `hot_days` applies to the activity table instead of the "retention period";
the other tables (unparsed logs, system events) keep following the retention period.

**Hot data limit (2026-10-23):** `hot_mode` has two modes.

* `days` (default): the last `hot_days` days in the hot tier. If the disk reaches the protection threshold (`disk_guard.threshold_percent`) before this period, before holding incoming
  the **oldest activity month** that has been transferred to the locked store and verified is dropped from the hot tier (the data stays in the cold tier, no loss). If there is no month left to drop
  the disk protection setting (hold / drop) is applied.
* `disk`: no day limit; as much data as possible stays hot until the ClickHouse disk reaches `hot_disk_percent` fullness (50-95%, recommended 85-90%),
  and when the limit is exceeded the oldest transferred months are dropped in order.

In both modes only transferred months of the activity table are dropped; the other log tables and untransferred months are not touched. Between drops
`FreeCooldown` (10 min) is waited; the record reason is `hot_tier`. At install `--hot-mode days|disk`, `--hot-disk-percent N` (install.sh, web wizard,
Go wizard: `QUBESIGHT_HOT_MODE`, `QUBESIGHT_HOT_DISK_PERCENT`); afterwards Data and Backup → Retention → Hot / cold storage.

The disk percentage is explained in one place on the screen: the last line of the Retention → Disk status card writes, according to the saved setting, what will happen at which fullness
(first transferred months dropping from the hot tier, then disk protection and the chosen action). In disk mode, if `hot_disk_percent` is not lower than the protection threshold a warning appears in the same place
(otherwise disk protection would act first).

## API

`GET /api/v1/admin/storage-lifecycle` returns:
- the setting,
- the last measurement (fullness, space to be freed, mode and reason),
- events dropped in the last 24 hours (per DB user),
- the deletion history.

`PUT /api/v1/admin/storage-lifecycle` validates and saves the setting and immediately runs a round (the round completes even if the client disconnects). Example body:

```json
{"retention_days": 0, "disk_guard": {"enabled": true, "threshold_percent": 90, "action": "pause_new"}}
```

Only the administrator can use it; the change is written to self-audit with before/after values. The UI asks for separate confirmation for every change that could delete data (giving or shortening the retention period, switching to "delete oldest", lowering the threshold with it).

## Server resources and fill forecast (2.0.139)

Every 60 s the worker measures the disk, memory and processor of the server it is on; it keeps them in the heartbeat (`host_resources`) and in the ClickHouse
`host_metrics` table (90 days). Alarm types: `health_host_disk` (default warning 80%, critical 90%; on upgrade the changed thresholds of the old rule are kept), `health_host_memory`
(90% for 10 min), `health_host_cpu` (15-minute average 90%), `health_disk_forecast` (less than 14 days to the protection threshold). Screen:
System and Cluster → Status → "Server resources"; the "fits / does not fit" line on the Retention screen. Endpoint: `GET /api/v1/assurance/platform/host-resources`.

Read-only mounts are needed on the worker for measurement:

| Mount | Environment variable | If missing |
|---|---|---|
| `/proc` → `/hostfs/proc:ro` | `QUBESIGHT_HOST_PROC=/hostfs/proc` | Memory/processor are the container's view; these two alarms are **not evaluated** |
| data directory → `/hostfs/data:ro`, backup → `/hostfs/backup:ro` | `QUBESIGHT_HOST_PATHS=data,backup` | The disk is read from ClickHouse `system.disks` (the alarm still works) |

Who gets the mounts:
- **A new install / re-running `install.sh`** (single server and the first node of the cluster): the repo's `docker-compose.yml` is used, the mounts come.
- **AWS / Azure images:** at first start `install.sh` runs with the bundle's `docker-compose.yml`, the mounts come.
- **Cluster members:** they come when the node files are regenerated (adding/removing a member, Kafka TLS, return of the first node).
- **Installs updated by patch from the UI do NOT get the mounts** (the compose file is not changed). The status card says this in a single line.
  To attach them: on a single server (and on a node of the cluster installed with install.sh) a 2.0.139 or later bundle is unpacked into the install directory
  (the existing `.env` and data are kept) and `./install.sh --recreate` is run. A plain re-run is not enough: on a patch-managed install
  install.sh does not recreate running services (`--no-recreate`), the worker stays with the old mounts. The files of a
  cluster member added with the wizard are regenerated only by member add/remove or cluster TLS jobs; there is no separate "regenerate node" action
  yet. The update service was not changed in this version.
- In an environment where `/proc` cannot be mounted, `QUBESIGHT_HOST_PROC_SOURCE` in `.env` can be pointed at an empty directory (measurement returns to the container view).

Forecast: the daily growth of the data disk is the median of the last 7 days of the first/last measurement of the full days (UTC) in `host_metrics`
(missing days excluded; with less than 3 days of history "collecting data"). Remaining days = (protection threshold - used) / daily growth; if protection
is off the threshold is 95%. If a retention period is given "fits / does not fit", if unlimited a retention period that will fit is suggested.

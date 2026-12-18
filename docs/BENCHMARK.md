# Benchmark (System and cluster → Capacity) and capacity recommendation at install

This document covers two things: **measuring this environment's average events per second (TPS) yourself after installation** (System and cluster → Capacity) and **stating the expected TPS during installation to get an
environment recommendation** (`install.sh` and the setup wizard). Both use the same calculation: the capacity model [`cmd/control-plane/internal/capacity`](../cmd/control-plane/internal/capacity)
(Go) and `scripts/loadtest/sizing.py` (Python) read **the same `model.json`** file; a golden-file test (78 cases) enforces that the two languages give equal results.
For the laboratory measurements the model is based on, the overload behaviour and the "flat records" question, see [PERFORMANCE.md](PERFORMANCE.md).

## Short answers

| Question | Answer |
|---|---|
| What does the benchmark measure? | How many events per second **one worker replica** can process on average in this environment: event decoding + SQL parsing + signature/identity generation + batched writes to ClickHouse (including the views that feed the summary tables). It runs the same code as the real ingest path. |
| Does it touch real throughput? | **No.** The ingest tables and views are copied into a temporary database (`qubesight_bench_<8 hex>`), the measurement is made there, and the database is dropped when the job ends (including cancel/error). The tests compare the row counts of the production tables before and after. |
| How long does it take, how much load does it add? | 5-60 s per profile (default 20) + 1-3 s warm-up; two profiles ≈ 1 minute. During this time the worker uses ≈ 1 core and ClickHouse uses extra CPU/disk I/O; if live ingest is running it may slow down (the confirmation dialog warns about this). |
| How many TPS as it stands, what is the target, what should I increase? | The **Current environment and target** card below the result section: the pipeline's capacity as it stands (narrowest layer: the worker, or Vector on the syslog path), the safely sustainable rate, the target and the percentage met; right below it the **What to increase for the target?** table: for each component (worker, ClickHouse, Vector, Redpanda, machine) the current CPU/RAM/replica count, the value needed for the target, the "Increase +Δ" status and the `.env` key to change. |
| Who can run it? | **Administrators** only. Start, cancel and target changes are written to the self-audit log (the user's SQL text is **not** written, only the statement count). |
| What is not measured? | Vector (syslog parsing), Kafka/Redpanda, the network, Event Hub/Kinesis quotas and the query load on ClickHouse. These components in the recommendation are calculated with laboratory coefficients; the confidence level is written in the result. |
| How reliable is the result? | Compared on the same server with an independent load test (end to end, including Kafka): 9.3-9.5 thousand events/s for short SQL (load test 8.2 thousand), 3.5-3.7 thousand for heavy SQL (load test 3.3 thousand). Because the benchmark does not include reading from Kafka, it is an **upper bound**; the recommendation therefore uses the measured rate **reduced by 10%**. The difference between runs is 2-4%. Details: [Verification](#verification). |

## How it works

```
browser ──▶ control-plane (admin API, audit) ──▶ processing worker ──▶ temporary database (same ClickHouse)
Settings →     /api/v1/admin/benchmark/*             /api/v1/worker/benchmark/*   qubesight_bench_ab12cd34
Benchmark     (RequireRole admin)                    (internal service token)    main table + summary tables + views
```

1. **Preparation.** The worker reads the ClickHouse version, the table engine, the free disk, the CPU/memory limits (cgroup) and its own CPU usage before the measurement (live ingest). If the table engine
   is `Replicated*`/`Distributed` or the free disk is below 4 GiB, it **does not start at all** (clear error code).
2. **Isolated schema.** `global_db_activity_logs`, `unparsed_logs_queue`, the target tables of the materialized views and the views themselves are copied with `CREATE` statements;
   the database references in the statements are rewritten to the temporary database. It is then verified in the statement text that **no reference to the production database remains**
   (if a view JOINs a table that was not copied, the run stops with `schema_isolation_failed`: protecting real data matters more than the measurement).
3. **Measurement.** The product's own `flushBatch` path (batches of 5000 events) runs over a separate connection bound to the temporary database. Events come in a loop from a pre-generated pool
   (so that the production CPU does not steal the worker's CPU); the `session_id` field of each event, which goes into the signature, changes with a counter so that no event is merged in ReplacingMergeTree.
   The isolated worker **does not apply the ingest policy or the DB_ALERT rules** (so that synthetic events do not raise alerts and are not caught by an "ignore" rule).
4. **Result.** The **average** rate is calculated from the events processed between the completion of the first measured batch and the last one (a half batch at the window edge does not distort the rate), together with the median and peak from the per-second series,
   batch-duration percentiles, worker CPU/memory, host CPU busy time and disk bytes per event; everything is stored in ClickHouse (`qubesight_benchmark_runs`).
5. **Cleanup.** The temporary database is dropped. `qubesight_bench_*` databases left over from a crashed run (older than 30 minutes) are dropped at the next start.

## Usage: System and cluster → Capacity

| Section | What it does |
|---|---|
| **Target rate** | The expected TPS asked at install is the starting value here (`EXPECTED_TPS` etc.; the source is written below it). You choose the ingest path (Guardium/syslog → Vector, or Filebeat/Event Hub/Kinesis/Kafka) and the SQL type (short / long-batch). *Calculate recommended environment* tries it without saving; *Save target* stores it in ClickHouse. |
| **Measurement** | Duration per profile (5-60 s) and profiles: **Short SQL** (the fastest scenario), **Long/batch SQL** (ORM SELECT, batch INSERT, large IN list, T-SQL; slower) and **Your own SQL** (one statement per line; at most 500 statements / 1 MiB). Before starting, a confirmation dialog describes the load. |
| **Live progress** | Phase (preparation, schema, warm-up, measurement, cleanup), percentage, estimated remaining time, current rate and its curve; *Cancel* works in every phase. |
| **Measurement result** | **Average events/s** per profile (large number), median, peak, batch duration (p50/p95), worker CPU (`x / limit` if there is a limit), worker memory (Linux), host CPU busy time, disk and message size per event, per-second bars; a "Measurement environment" expandable section (CPU, limits, ClickHouse version/CPU/memory, free disk, table engine). |
| **Warnings** | `live_ingest_active` (the worker was also busy with live ingest during the measurement: the result may be low), `worker_cpu_below_one`, `worker_cpu_bound` (hit the CPU limit: raising the CPU raises the rate), `worker_memory_high`, `few_batches` (slow environment: the window was extended but there are few batches, the result is approximate), `temp_db_not_dropped` (the database could not be dropped: run `DROP DATABASE` by hand). |
| **Current environment and target** | The capacity as it stands (**narrowest layer**: for the worker the measured rate × 0.9 × replica count; for Vector on the syslog path an estimate from the CPU limit), the safely sustainable rate (with the default 30% capacity margin deducted), the **target** and what percentage of the target is met; which layer is the bottleneck. Verdict: **meets** or **falls short**; confidence level (`measured in this environment` / `within the laboratory range` / `extrapolation`); a warning if the measurement is older than 30 days. A manually supplied `measured_worker_eps` is used as it is (the 10% reduction is not applied). |
| **What to increase for the target?** | A per-component table: **Now**, **Needed** for the target, **Status** (`Sufficient` / `Increase +Δ` / `Borderline` / `Unknown`) and **How** (the `.env` key to change and the recommended value, or a command). A summary of "what needs increasing" at the top. Details: [Current environment](#current-environment-how-many-tps-as-it-stands-and-what-to-increase-for-the-target). |
| **Recommended environment** | Worker replicas × CPU/RAM, ClickHouse CPU/RAM/disk (with the retention period), Vector instances (on the syslog path), Redpanda, the machine total and **copyable `.env` values**. The numbers in the table are the same as in the `.env` block. |
| **History** | The last 20 runs (time, who started it, status, average per profile); *Show* opens an old result. On opening, the page shows **the last successful run that has a result**. |

To apply the recommended `.env` values: write the values to the Compose `.env` file and run `docker compose up -d` (the changed services restart).
If many replicas are needed (the capacity is not enough for a single worker), the replica and partition counts are increased **by hand** (the product does not do this automatically yet; details: [PERFORMANCE.md](PERFORMANCE.md) → Recommendations):

```bash
docker compose exec redpanda rpk topic add-partitions raw-db-logs -n <PARTITIONS-1>     # if the topic has 1 partition; -n is the number of partitions to add
docker compose up -d --scale worker=<REPLICAS> worker
```

## Current environment: how many TPS as it stands and what to increase for the target

The measurement result only tells the rate of one worker replica; the user's real question is "**how many events/s does my installation carry as it stands, what is my target, which part should I add CPU/RAM to?**". The tab answers this by reading the current environment.

**Capacity as it stands (narrowest layer).** Worker layer = the average measured by the benchmark × 0.9 (Kafka consumption share) × replica count (with several replicas, using the model's 94% scaling efficiency). On the syslog path, Vector layer =
instance count × estimate per instance (`min(3500, 0.8 × CPU ÷ 0.38 × 1000)`; at 0.5 CPU ≈ 1,050 lines/s: consistent with the 1,063 measured in the laboratory; it is an estimate and is labelled as such). Pipeline = the smaller of the two; the bottleneck is written on the card by name
(e.g. "Vector (syslog parsing)": a single Vector with the default 0.5 CPU stays far below the worker). Redpanda and the network are not counted as limiting in this calculation (a single core is enough up to 40 thousand events/s).

**Where are the "Now" values read from?**

| Component | Value | Source |
|---|---|---|
| Worker | replica count | the DNS record of the service name in `WORKER_URL` (compose returns one address for each replica of a scaled service); 1 if it cannot be resolved ("assumption") |
| Worker | CPU / RAM (per replica) | the **cgroup limit** the worker read during the measurement; otherwise the `.env` limit (`LIMIT_WORKER_*`) |
| ClickHouse | CPU / RAM | the `.env` limit (`LIMIT_CLICKHOUSE_*`); otherwise the values ClickHouse saw during the measurement (CPU may be the machine total) |
| ClickHouse | free disk | the free space read from ClickHouse during the measurement |
| Vector | instance count, CPU / RAM | DNS (`vector`) and the `.env` limit (`LIMIT_VECTOR_*`) |
| Redpanda | cores (`--smp`), memory | `.env` (`LIMIT_REDPANDA_*` ← `REDPANDA_SMP`, `REDPANDA_MEMORY`) |
| Machine | CPU / RAM | the machine the worker saw during the measurement; without a measurement, the machine the control-plane itself sees |

`docker-compose.yml` passes the limits in `.env` to the control-plane as `LIMIT_*` (for information only); this way the table shows **the keys you will actually change in `.env`**. **In non-Compose installations** (e.g. separate servers) these variables do not exist:
the related cells show **"Unknown"** and only the "Needed" value is shown; the replica count and machine values are still read. (The `REDPANDA_SMP` and `REDPANDA_MEMORY` keys for Redpanda were added together with this feature; the defaults are the same as before: 1 core / 1G.)

**Statuses.** `Sufficient`: now ≥ needed. `Increase +Δ`: now < needed (Δ = the missing amount; the "How" column gives the key and the recommended value or the command). `Borderline`: the minimum is met, the recommended value is not (only for resources that have only a measured minimum: the machine total and Redpanda memory;
this is a warning, not a mandatory increase). `Unknown`: the current value could not be read. In a single-machine installation all components share the same machine, so the **"Machine total"** row must also be checked: even if the component rows are green, if the machine is below the minimum the resources are in fact not enough.

**The values needed for the target** are the values of the recommended environment (the same numbers as the "Recommended environment" table and the `.env` block below it): worker replica count and (per replica) CPU/RAM, ClickHouse CPU/RAM and disk according to the retention period, Vector instances and CPU/RAM on the syslog path, Redpanda cores/memory, the machine total.
If a single worker is not enough, the replica count is increased by hand (`docker compose up -d --scale worker=N worker` + Kafka partitions; see the commands above). Without a measurement the table still comes with the model's values and the verdict is "Unknown".

## Expected TPS at install

It is asked in one of three ways; the target is written to `.env` as `EXPECTED_TPS`, `EXPECTED_INGEST_PATH`, `EXPECTED_SQL_PROFILE` and appears as the **target** in System and cluster → Capacity.

| Path | How |
|---|---|
| `./install.sh` (interactive) | "How many events per second (TPS) do you expect?" (can be left empty; asked once) → ingest path → SQL type → recommended environment table → "write the resource limits to .env? [Y/n]". |
| `./install.sh --expected-tps N` | `[--ingest-path syslog\|kafka] [--sql-profile simple\|heavy] [--no-apply-sizing]`: asks no questions; prints and applies the recommendation (`--no-apply-sizing` only saves the target). Can be used together with `--yes`. |
| **Web setup wizard** (`npm run setup`), step 5 "Load" | TPS, ingest path and SQL type are entered; the recommendation table (worker, Vector, Redpanda, ClickHouse, disk) comes **with a verdict on whether it fits this machine**; "apply the recommended resource limits" is translated into `install.sh --expected-tps … [--no-apply-sizing]` (the same calculation). Can be left empty. |
| `qubesight-setup` wizard, step 5 "Capacity" | "Expected load" block: TPS, ingest path, SQL type → *Calculate recommended environment* → *Apply recommendation* fills in the resource fields; in addition there are optional CPU/memory fields for ClickHouse and Vector. |

In both paths:

- The calculation is compared with **this machine's** resources (wizard: CPU/RAM are read; `install.sh`: the CPU Docker sees). Compose does not allow a container's CPU limit to exceed the number of cores on the machine
  (`range of CPUs is from 0.01 to N`); therefore the CPU limits written are **reduced to the machine's core count** (`install.sh` warns) and the wizard says "this machine is below the minimum/below the recommended".
- If a single worker is not enough for the target, the **scaling commands** to run after installation are printed (the two commands above).
- If `python3` is missing, `install.sh` only skips the calculation (the target is still saved); after installation, get the recommendation from System and cluster → Capacity.
- The recommended resources pass the wizard's own validation (feature test: 12 rates × 2 paths × 2 SQL types). The wizard's fields and the `.env` recommendation of System and cluster → Capacity are **the same numbers** (single source of truth: the model's `env` output).

## Verification

On the same laboratory server (8 vCPU Xeon Gold 5218 @ 2.3 GHz, 31 GB; 17-18 October 2026), with a single-use ClickHouse 24.3 separate from the live stack (4 CPU / 8 GB; the real `init.sql` and views) and the product's own connection
setup (`db.NewClickHouseRepo` / `OpenConnForDatabase`; compose's default `CLICKHOUSE_COMPRESSION=lz4`), with the worker on the server on the same machine as ClickHouse, each measurement 20 s/profile:

| Profile | Measurement 1 (avg / median / peak) | Measurement 2 | Independent load test (including Kafka, PERF-02) | Ratio (load test ÷ benchmark) |
|---|---|---|---|---|
| Short SQL | 9,317 / 9,330 / 9,509 events/s | 9,541 / 9,516 / 9,906 | 8,184 | 0.86-0.88 |
| Long/batch SQL | 3,509 / 3,543 / 3,667 | 3,655 / 3,657 / 3,776 | 3,325 | 0.91-0.95 |

Batch duration p50 ≈ 385-400 ms (short) and ≈ 1.2 s (heavy); worker ≈ 0.85-0.92 core, memory ≈ 113 / 215 MiB; disk per event ≈ 225 / 690-710 bytes (load test: 260 / 765). The difference between the two runs is 2-4%.
Because the benchmark does not include the Kafka consumer (reading, offset handling), it comes out **6-17% above** the end-to-end ceiling; for this reason the recommendation calculation multiplies the measured rate by `0.9` (`benchPipelineFactor`; the average of the two ratios).
(When the connection compression is left at ZSTD — the code default — on the same server short SQL measured 8,687-9,320 and heavy SQL 3,261-3,516 events/s: for the product's worker, compose's lz4 default applies.)
**Run it twice in your own environment and check the difference.**

End-to-end browser verification (real control-plane + worker + ClickHouse + PostgreSQL): the target arriving filled with the install value, start/confirmation/progress/result, the **current-environment card and the component table** (limits read through `LIMIT_*`, the "Increase" rows and their summary, consistency with the verdict), history, saving the target, cancel, no horizontal overflow on a narrow screen, TR/EN
(`ui/scripts/benchmark-ui-smoke.cjs`; this run was made in a shared Docker Desktop VM and **does not represent absolute numbers**: it is a functional check only). On the install side: the wizard's real browser contract and a real embedded-server smoke test
(`ui/scripts/setup02d-browser-*.cjs`, 9/9) and, for `install.sh`, interactive (pty) and flag-driven scenarios in an isolated trial directory.

**Not verified:** the benchmark with several worker replicas (it measures a single replica; multi-replica scaling is calculated with the model's 94% efficiency coefficient), Replicated/Distributed ClickHouse (not supported), Windows, the accuracy of the measurement while live ingest is running (it warns),
installations where the worker writes to ClickHouse over a remote network (the result depends on network latency; it may give a `few_batches` warning), the product's worker running in a container (with cgroup limits), and a full installation on a real `docker compose` stack (verified on a light local stack).

## Security and data protection

- **Administrators** only (every endpoint under `/api/v1/admin/` is protected twice, by `auth.Decide` and `RequireRole(admin)`); the worker endpoints require the internal service token (a rejected token is passed on as a `worker_rejected` 503 instead of 401 so that the UI is not forced to log out).
- **The user's SQL text** goes only in the start request; it does not appear in the status, the history, the audit log or the browser storage (only the statement count).
- Self-audit: `benchmark_start`, `benchmark_cancel`, `benchmark_settings_update` (successful and failed attempts).
- The ClickHouse user needs the `CREATE DATABASE`/`DROP DATABASE` privilege (otherwise `create_database_denied`); the write privilege on the production tables is not used.
- At most one run at a time (a second start returns 409 `already_running` with the status of the running one); the total duration is limited to 8 minutes.

## API

Admin (control-plane, session + CSRF): `GET /api/v1/admin/benchmark/status`, `POST …/start` (`{duration_seconds, profiles[], sql_samples[]}`), `POST …/cancel`, `GET …/history?limit=`,
`GET …/recommend?eps=&path=&sql_mix=[&headroom=&retention_days=&buffer_hours=&measured_worker_eps=]` (if no measurement is given the last successful measurement is used; response: `plan`, `measured`, `verdict` {`current_eps`, `safe_eps`, `bottleneck`, …}, **`current`** {capacity as it stands, and the machine} and **`gaps[]`** {`component`, `resource`, `now`, `need`, `status`, `delta`, `key`, `source`}), `GET|PUT …/settings` (`{expected_tps, ingest_path, sql_profile}`).
Worker (internal token): `POST /api/v1/worker/benchmark/start`, `GET …/status`, `POST …/cancel`, `GET …/history`.

Error codes (the `error` field): `already_running`, `invalid_request`, `invalid_tps`, `invalid_path`, `invalid_profile`, `worker_unavailable`, `worker_not_configured`, `worker_rejected`, `clickhouse_unavailable`,
`schema_missing`, `unsupported_engine`, `schema_clone_failed`, `schema_isolation_failed`, `create_database_denied`, `insufficient_disk`, `insert_failed`, `too_slow`, `timeout`, `cancelled`.

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| "Cannot reach the processing worker" in the tab | `WORKER_URL` is wrong / the worker is down (`docker compose ps worker`). `worker_rejected`: `INTERNAL_API_TOKEN` must be the same on the control-plane and the worker. |
| `create_database_denied` | Grant the ClickHouse user the `CREATE DATABASE` privilege or configure it with an administrator account; the benchmark does not work without a temporary database. |
| `unsupported_engine` | The ingest tables are `Replicated*`/`Distributed`: measurement is not supported (single-node MergeTree family). |
| `schema_isolation_failed` | A view on the ingest path references a table that is not copied; to protect real data no measurement is made. Keep the view definition simple or ask for support. |
| `insufficient_disk` | There is less than 4 GiB free on the ClickHouse disk (the measurement writes hundreds of MB). |
| `too_slow` / `few_batches` | Fewer than 2 (or 4) batches finished in the window: the environment is very slow or busy (e.g. the worker writes to ClickHouse over a remote connection). Increase the duration, repeat at an hour when ingest is low. |
| `temp_db_not_dropped` | The temporary database could not be dropped: `DROP DATABASE qubesight_bench_<code> SYNC` (those older than 30 minutes are dropped automatically at the next measurement). |
| Result lower than expected | Check the `live_ingest_active` warning; the worker/ClickHouse CPU limits (`WORKER_CPUS`, `CLICKHOUSE_CPUS`); a remote network to ClickHouse; the heavy SQL profile. If the worker CPU hit the limit (`worker_cpu_bound`), raising the CPU raises the rate; if it **did not**, it does not (the consumer loop is serial, see PERFORMANCE.md). |

## Developer notes

- Code: `internal/worker/benchmark*.go` (engine, support, HTTP; DDL rewriting, pool, statistics), `internal/worker/benchgen.go` (event generator; `tools/loadgen` uses it too), `internal/api/benchmark_admin.go` (admin API),
  `internal/capacity` + `scripts/loadtest/sizing.py` (model), `internal/setup/capacity*.go` + `web/` (wizard), `install.sh` (sizing block), `ui/src/components/settings/BenchmarkView.tsx`.
- Tests: unit (`go test ./internal/worker ./internal/capacity ./internal/api -run 'Bench|Capacity'`); those that need **a real ClickHouse** (`QUBESIGHT_TEST_CLICKHOUSE_ADDR`): isolation, cancel (including the preparation phase; verified by mutation), double start, rejection of a view with a JOIN, the HTTP flow;
  the rewrite test with real DDLs (`internal/worker/testdata/benchddl`); `ui/scripts/benchmark-ui-smoke.cjs` (headless browser against a real stack).
- To measure an environment **with the product's own connection setup** and print JSON (against a single-use ClickHouse): `QUBESIGHT_BENCH_REPORT=1 CLICKHOUSE_ADDR=… CLICKHOUSE_PASSWORD=… go test ./internal/worker -run TestBenchmarkReportsRealNumbers -v`
  (`QUBESIGHT_BENCH_DURATION`, `QUBESIGHT_BENCH_PROFILES`). If the server has no Go, the test binary is cross-compiled (`GOOS=linux GOARCH=amd64 go test -c ./internal/worker`).
- If you change the model coefficient, run `python3 scripts/loadtest/sizing.py --write-golden`; the equality of the two languages is protected by the `internal/capacity` and `scripts/loadtest/test_sizing.py` tests.

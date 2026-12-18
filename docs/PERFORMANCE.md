# Ingest pipeline performance: capacity, sizing and overload behaviour

This document answers three questions: **how many events per second can be ingested healthily** into QubeSight (TPS), **how many resources are needed for N events/s**, and **what happens when capacity is exceeded** (where events pile up, where they can be lost, whether there is a buffer like a "flat log").
Measurements are made with `scripts/loadtest/ingest_load.py` and `cmd/control-plane/tools/loadgen`; sizing is calculated with `scripts/loadtest/sizing.py`. **To reproduce them on your own server**, see the "Measuring on your own server" section.

> **Measurement environment.** The numbers were taken on 17 October 2026 on the laboratory server (Oracle Linux 8.9, **8 vCPU Intel Xeon Gold 5218 @ 2.3 GHz**, 31 GB RAM, local disk, podman + docker-compose), in a **single-use second stack** separate from the live stack (the live stack was not touched).
> The events are synthetic: on average ≈ 1.9 KB (the full schema Vector produces), a short and narrow SQL set (the heavy SQL mix was measured separately). On another processor the absolute numbers change: the same Vector configuration processed ≈ 4.5 thousand lines/s on a laptop M4 (0.5 CPU), while on this server it processed ≈ 1.06 thousand lines/s;
> **ratios and behaviours** are more portable. Next to every number its status is written: *measured*, *extrapolation* (a linear estimate outside the measured range), *assumption*. For a real capacity plan, verify the numbers on your own hardware and with your own traffic.

## Short answers

| Question | Answer |
|---|---|
| How many events per second are ingested healthily? | **Kafka path** (Filebeat, direct Kafka; the Event Hub/Kinesis consumers also pay the same worker decode/write cost; worker → ClickHouse): **≈ 8 thousand events/s per worker** (after the improvements; 7.2 thousand before; the newest event ≤ 3 s behind; healthy at 6 thousand/s, the ceiling at a 10 thousand target). **13.5 thousand/s with 2 partitions + 2 workers** was sustained (with the pre-improvement image; healthy at a 14 thousand target). **With the heavy SQL mix** a single worker ≈ 3.3 thousand/s.<br>**Syslog path** (Guardium → Vector → Kafka): Vector's parsing is the bottleneck: with the default 0.5 CPU **≈ 1.1 thousand lines/s**, with ≥ 1.5 CPU **≈ 3.5 thousand lines/s** per instance. |
| Is TPS proportional to resources? | **Partly.** A single worker's ceiling (≈ 7-8 thousand) **cannot be exceeded** by adding CPU (worker 1 → 2, ClickHouse 2 → 6 cores): the consumer loop is serial. Scaling is ≈ linear with **the number of partitions + workers** (2 workers = 2 × 94% of a single worker). On syslog, Vector scales with **the number of instances** (a single instance tops out at ≈ 3.5 thousand). ClickHouse CPU is linear with the event rate (≈ 0.12 core / 1000 events/s + 0.1 constant). |
| What is needed for 10 thousand events/s? | The "Sizing" table below: on the Kafka path **2 workers (4 partitions), ClickHouse ≈ 1.3 cores average / 2.6 peak for ingest (7 vCPU / 12 GiB with the query share), Redpanda 1 core / 1 GiB; on the syslog path additionally ≈ 4 cores of Vector (≈ 5 instances)**. **Host total** (minimum = ingest only; recommended = with the query share): Kafka path ≈ 7 → 12 vCPU, 9 → 20 GiB RAM; syslog path ≈ 12 → 18 vCPU, 10 → 21 GiB RAM. Disk: ClickHouse ≈ 210 GiB/day (260 B/event), Redpanda on the Kafka path uncompressed ≈ 1.6 TiB/day, on the syslog path with lz4 ≈ 0.4 TiB/day. With heavy SQL (3.8 KB event) workers 2 → 5, ClickHouse disk ≈ 615 GiB/day. |
| What happens if a limit is exceeded? | **Events are not lost immediately, they pile up**: on the Kafka path on Redpanda's disk (lag grows, dashboards and DB_ALERT arrive that much later); on the syslog path in front of Vector on the sender side (TCP back-pressure). **Loss** starts only when a buffer fills/times out: if the backlog exceeds Redpanda's retention limit (default 7 days, no size limit → the disk fills; measured: when the limit was exceeded **227,500 of 301,500 events were silently deleted**) or (up to 2.0.101) if Vector's Kafka output is interrupted for more than 5 minutes (measured: **51,050 lines dropped** in 330 s). **Since 2.0.102** Vector retries Kafka indefinitely and keeps the waiting events in a disk buffer (400 s outage + Vector restart: 4000/4000); events Vector has to discard are counted, and there is a "Log loss" and a critical alert in Pipeline → Flow ([INGEST_DELIVERY.md](INGEST_DELIVERY.md)). The product does not show consumer lag. |
| How do I find my own environment's TPS? | **System and cluster → Capacity** (administrator): measures the average events/s rate of one worker replica in this environment in a temporary database, compares it with the target and recommends an environment (the [In-product benchmark](#in-product-benchmark-and-install-recommendation) section below, details: [BENCHMARK.md](BENCHMARK.md)). The expected TPS is also asked at install. |
| Is there a "flat log"? | **No, not as such**: Redpanda is a buffer but **after parsing**; Vector's (expensive) parsing is in front of the buffer. A two-stage setup is possible with configuration and was tried: raw intake ≈ 22-56 thousand lines/s (per Vector) → Redpanda → parsing Vectors; with 1 raw intake + 3 parsers 9 thousand lines/s was ingested **without loss**. The product does not manage this. |

## Pipeline and buffers

```
sender ──TCP──▶ Vector ─────────▶ Redpanda (disk) ───▶ worker(s) ───▶ ClickHouse (+ summary tables)
(Guardium,        (syslog parsing    topic: raw-db-logs     a single consumer   writes + materialized views
 rsyslog…)         VRL, very expensive) filebeat-db-logs     loop / partition     feeding the summary tables
Filebeat ─────────────────────────────▶ (the Event Hub and Kinesis consumers run inside the worker)
```

| Stage | Buffer | What happens when it fills / cannot keep up |
|---|---|---|
| Sender | its own queue (Guardium, rsyslog, Filebeat…) | If Vector slows down, the TCP window fills and the sender waits or takes it into its own queue. **UDP syslog is not supported** (it has no buffer). |
| Vector | memory: small buffers between source → transform → output (default 500 events on the Kafka output), the librdkafka queue, TCP buffers (MBs). **No disk buffer.** | If parsing cannot keep up, TCP back-pressure (the sender slows down; measured, no loss). If Redpanda is unreachable, see "What happens if a limit is exceeded". |
| Redpanda | **disk**; retention 7 days, no size limit | The only real place for a backlog. If the disk fills, writes are rejected; if retention fills, **old segments are deleted even if not consumed** (silent loss, measured). |
| worker | a single loop: a batch of 5000 events / 32 MiB; commit after the durable write | It slows down, the backlog grows in Redpanda. On a ClickHouse error the same batch is retried (at-least-once delivery; the record identities are deterministic, `ReplacingMergeTree` merges the duplicates). |
| ClickHouse | disk; `TTL … TO VOLUME 'cold'` only **moves** to the cold disk after 7 days, does not delete | If writes slow down the worker waits (reflected to the above). **The product does not delete events by itself** (note below). |

## Measurements (real server)

"Healthy": it holds the generated rate, the Redpanda consumer lag stays bounded and the newest event visible in ClickHouse is not older than a few seconds. Each row is a 2-3 minute run **with a clean topic/table**; in none of them was there **loss or duplicate records**.
Default resources: worker 1 CPU / 1 GiB, ClickHouse 2 CPU / 4 GiB (changed ones are written below), Redpanda 1 CPU (`--smp 1`), a single partition.

### Kafka path: worker → ClickHouse (≈ 1.9 KB messages as Vector produces them)

The first runs (S0-S6) were taken with the pre-improvement worker image; the last two rows are with the improved image ("Improvements made").

| Configuration | Target/s | Ingested/s | Peak lag | Oldest visible event | Drain after load | Healthy? |
|---|---|---|---|---|---|---|
| default | 1,000 | 984 | 5.6 thousand | 6.1 s¹ | 27 s | yes |
| default | 2,000 | 2,017 | 5.8 thousand | 3.2 s | 28 s | yes |
| default | 4,000 | 3,946 | 6.6 thousand | 2.3 s | 30 s | yes |
| default | 6,000 | 6,003 | 9.6 thousand | 2.6 s | 29 s | yes |
| default | 10,000 | 7,131 | 520 thousand | 52 s | 105 s | **no** (ceiling) |
| default | 14,000 | 6,878 | 1.28 million | 91 s | 228 s | **no** |
| ClickHouse 4 CPU | 10,000 / 14,000 | 7,231 / 7,303 | 504 thousand / 1.20 million | 50 / 86 s | 99 / 203 s | no (the CPU increase did not lift the ceiling) |
| worker 2 CPU + ClickHouse 4 CPU | 10,000 / 14,000 / 18,000 | 6,812 / 7,380 / 7,299 | 0.57 / 1.19 / 1.92 million | 57 / 86 / 107 s | 113 / 194 / 292 s | no (same ceiling) |
| worker 2 CPU + ClickHouse 6 CPU | 18,000 / 22,000 | 7,364 / 6,884 | 1.91 / 2.71 million | 106 / 125 s | 290 / 408 s | no (same ceiling) |
| **2 partitions + 2 workers** (1 CPU each), ClickHouse 4 CPU | **14,000** | **13,621** | 74 thousand | **4.5 s** | 35 s | **yes** |
| 2 partitions + 2 workers | 20,000 | 13,522 | 979 thousand | 50 s | 108 s | no (the ceiling of two workers) |
| **improved worker** (pre-filter fix), ClickHouse 4 CPU | 10,000 | 7,974 | 308 thousand | 31 s | 72 s | no (ceiling ≈ 8 thousand; 7.2 thousand before the improvement) |
| improved worker + `CLICKHOUSE_COMPRESSION=lz4` | 10,000 | 8,184 | 274 thousand | 27 s | 64 s | no (ceiling ≈ 8.2 thousand) |

¹ At a low rate the latency is determined by the batch fill (5000 events or 30 s); at 1,000 events/s a batch fills in ≈ 5 s. At 100 events/s the newest event can come from up to 30 s behind (it can be lowered to 5 s with `INGEST_FLUSH_INTERVAL`).

Reading:

* **A single worker's ceiling is ≈ 7.0-7.4 thousand events/s and it does not move with resources**: raising the worker CPU 1 → 2 and ClickHouse 2 → 4 → 6 cores (S1-S4, 11 runs) did not change the ingested rate. At the ceiling the worker was using only 70-77% of one core: the bottleneck is not resources but **the loop being serial**
  (a single partition = a single consumer in the group; each event is decoded, parsed, appended, then written to ClickHouse in the same loop).
* **Scaling is with the number of partitions + workers**: with two partitions and two workers 13.5-13.6 thousand/s (1.86 times a single worker; each worker ≈ 6.75 thousand). Adding a second worker on a single partition does not help: in a consumer group only one member reads a partition (Kafka's design; not separately measured on this server).
* In the overload runs there is **no loss or duplicates**; the lag grows linearly and when the load ends the consumer drains the backlog (the 2.7 million event backlog of a 3-minute run with a 22 thousand/s target melted away in 408 s).
* Batch size is not decisive: lowering the batch to ≈ 1,100 events with a byte limit (4.5 times smaller) only lowered the ceiling from 7.3 → 6.3 thousand/s (14%); **the cost is per event** (≈ 130 µs/event + ≈ 32 ms per batch), so a larger batch does not gain anything. For why it is CPU-bound, see "Recommendations" 3 (profile).

### Resource cost per event (Kafka path)

| Events/s | worker CPU | ClickHouse CPU (avg / peak) | Redpanda CPU | ClickHouse RAM | worker RAM |
|---|---|---|---|---|---|
| 1,000 | 0.10 | 0.22 / 0.54 | 0.10 | 1.2 GiB | 0.4 GiB |
| 2,000 | 0.19 | 0.31 / 0.78 | 0.12 | 1.3 GiB | 0.4 GiB |
| 4,000 | 0.36 | 0.51 / 1.36 | 0.16 | 1.5 GiB | 0.5 GiB |
| 6,000 | 0.58 | 0.86 / 1.96 | 0.19 | 1.5 GiB | 0.5 GiB |
| ≈ 7,200 (single worker ceiling) | 0.71 | 1.18 / 3.34 | 0.19 | 2.1 GiB | 0.6 GiB |
| 13,600 (2 workers) | 1.27 (total of two workers) | 1.69 / 3.23 | 0.25 | 2.2 GiB | 0.8 + 0.5 GiB |

Rule: **worker ≈ 0.1 core, ClickHouse ≈ 0.1 + 0.12 core, Redpanda ≈ 0.02 core / 1000 events/s**; the ClickHouse peak is ≈ 2 times the average (background merges). RAM grows slowly with the event rate (ClickHouse 1.1 GiB + 0.1 GiB / 1000 events/s; Redpanda ≈ 1 GiB constant with `--memory 1G`).

### Syslog path: sender → Vector → Kafka (Guardium's path)

Vector **parses** the event (≈ 180 lines of VRL: LEEF/JSON/key=value, ≈ 70 field mappings); this is the most expensive step in the pipeline.

| Vector CPU limit | Target/s | Sustained processed/s | Vector CPU (avg / peak) | Result |
|---|---|---|---|---|
| 0.5 (default) | 1,500 / 3,000 / 4,500 | **1,063 / 1,065 / 1,065** | 40% / 41% / 42% (at the limit) | TCP back-pressure: the sender cannot reach the target (1.5-1.7 thousand/s accepted until the first buffers fill), **no loss** |
| 2.0 | 3,000 | 3,024 (healthy, freshness 2.4 s) | 121% | healthy |
| 2.0 | 6,000 / 9,000 | 3,515 / 3,448 | 126% / 126% (peak 195%) | ceiling ≈ 3.5 thousand/s: **no gain above 2 cores** (the parsing step is bound to one thread), no loss |

**Vector's parsing cost is ≈ 0.38 core / 1000 lines/s**, that is, 2-4 times that of ClickHouse (≈ 0.12-0.2) and the worker (≈ 0.1) at the same event rate. In the laptop micro-measurement (M4, Vector 0.38, 200 thousand lines) the whole of the VRL processed ≈ 12.5 thousand lines/s per core,
while JSON parsing alone processed ≈ 190 thousand lines/s: the cost is **in the field mapping** (≈ 64 `string(kv.x) ?? string(kv.y) ?? ""` chains, writing ≈ 70 fields to the event object; each ≈ 1 µs). Rewriting the chains with an `is_string`-guarded `if` gained only 4-13%; there is no easy win.

**Raw intake (the "flat log" step, without parsing)**: socket → Kafka, writes the line as it is: with Vector 0.5 CPU **22.1 thousand lines/s** (CPU 43%), with 2 CPU **56.1 thousand lines/s** (CPU 130%), that is ≈ 20-50 times faster than parsing (≈ 0.02 core / 1000 lines/s).

## Sizing: how many resources for N events/s?

`python3 scripts/loadtest/sizing.py --eps 10000` (a single rate) or `--table` (the tables below; `--markdown` produces the format in this document) calculates from the measurements above. Options: `--path syslog|kafka`, `--sql-mix heavy`, `--event-bytes`,
`--retention-days`, `--buffer-hours`, `--compression`, `--ch-bytes-per-event`, `--headroom`, `--query-cores`, `--spike-eps/--spike-minutes` (overload analysis), `--json`. Each of the coefficients is written in `sizing.py` with its measurement source and status (measured / assumption).

**How it is calculated** (30% headroom: to run at 70% of capacity; changed with `--headroom`):

| Component | Rule | Basis |
|---|---|---|
| worker | replicas = ⌈ rate ÷ 0.7 ÷ (8,000 × 0.94) ⌉ (short SQL; 3,300 for heavy SQL), each 1 CPU / 1 GiB (2 GiB for heavy SQL); topic partitions ≥ 2 × replicas | S1-S6, S10, S13 |
| Vector (syslog only) | instances = ⌈ rate ÷ 0.7 ÷ 3,500 ⌉, each with a 2 CPU limit; CPU use ≈ 0.38 core / 1000 lines/s | S5 |
| ClickHouse | average ≈ 0.1 + 0.12 core / 1000 events/s (heavy SQL: 0.25), peak ≈ 2 × average; RAM ≈ 1.2 GiB + 0.1 GiB / 1000 events/s | S0-S6, S10 |
| Redpanda | CPU ≈ 0.08 + 0.015 core / 1000 events/s (1 core is enough, `--smp 1` up to 40 thousand/s); RAM `--memory 1G` (≈ 1 GiB, reserve 2 GiB for cache); disk = rate × message size × time | S0-S6 |
| Disk | ClickHouse ≈ 260 B/event (main table 216 + summary tables 44); Redpanda 2.6 KB/event on the syslog path (≈ 0.3 KB with lz4), message size on the Kafka path (≈ 1.9 KB) | S0, S12 |

"**Minimum**" carries only ingest (no dashboard/report queries); "**recommended**" adds 4 cores + 8 GiB to ClickHouse for queries (the product's 6 GiB per-query limit + operating system) and reserves 2 vCPU / 4 GiB for the other services.

**Why a query share?** The same laboratory ClickHouse, while **a single UI session** was open against the 37.7 million row table (the development backend was querying dashboards/reports), used **an average of 4.5-5.5 cores and 2.9 GiB** according to its own `system.metric_log`
(55-70% of the 8 vCPU machine); when the session was closed it fell to **0.01-0.11 core / 1.2 GiB**. That is, **the query load can be larger than ingest**; the ClickHouse cost of ingesting 10 thousand events/s is ≈ 1.3 cores on average. Adjust the query share to your own usage (`--query-cores`).

Tables for the short SQL mix (the mix used in the measurements):

**Syslog path (Guardium → Vector → Kafka → worker → ClickHouse)** — short SQL, ClickHouse retention 30 days, Redpanda buffer 24 hours, message compression: lz4 (Vector)

| events/s | Vector | worker (partitions) | Redpanda | ClickHouse minimum → recommended | TOTAL host minimum → recommended | ClickHouse disk/day | Redpanda disk/day | confidence |
|---|---|---|---|---|---|---|---|---|
| 1,000 | 1 × 2 CPU (≈ 0.4 core) | 1 × 1 CPU/1 GiB (1 partition) | 1 CPU / 2 GiB | 2 vCPU/2 GiB → 6 vCPU/12 GiB | ≈ 6 vCPU/6 GiB → 11 vCPU/19 GiB | 20.9 GiB | 43.9 GiB | measured |
| 2,000 | 1 × 2 CPU (≈ 0.8 core) | 1 × 1 CPU/1 GiB (1 partition) | 1 CPU / 2 GiB | 2 vCPU/2 GiB → 6 vCPU/12 GiB | ≈ 6 vCPU/6 GiB → 12 vCPU/19 GiB | 41.8 GiB | 87.9 GiB | measured |
| 5,000 | 3 × 2 CPU (≈ 1.9 core) | 1 × 1 CPU/1 GiB (1 partition) | 1 CPU / 2 GiB | 2 vCPU/2 GiB → 6 vCPU/12 GiB | ≈ 8 vCPU/7 GiB → 13 vCPU/20 GiB | 104.6 GiB | 219.7 GiB | extrapolation |
| 10,000 | 5 × 2 CPU (≈ 3.8 core) | 2 × 1 CPU/1 GiB (4 partitions) | 1 CPU / 2 GiB | 3 vCPU/4 GiB → 7 vCPU/12 GiB | ≈ 12 vCPU/10 GiB → 18 vCPU/21 GiB | 209.2 GiB | 439.3 GiB | extrapolation |
| 20,000 | 9 × 2 CPU (≈ 7.6 core) | 4 × 1 CPU/1 GiB (8 partitions) | 1 CPU / 2 GiB | 5 vCPU/4 GiB → 9 vCPU/12 GiB | ≈ 22 vCPU/13 GiB → 27 vCPU/24 GiB | 418.4 GiB | 878.7 GiB | extrapolation |
| 50,000 | 21 × 2 CPU (≈ 19.0 core) | 10 × 1 CPU/1 GiB (20 partitions) | 1 CPU / 2 GiB | 13 vCPU/8 GiB → 17 vCPU/16 GiB | ≈ 52 vCPU/26 GiB → 58 vCPU/37 GiB | 1.0 TiB | 2.1 TiB | extrapolation |

**Kafka path (Filebeat / Event Hub / Kinesis / direct Kafka → worker → ClickHouse)** — short SQL, ClickHouse retention 30 days, Redpanda buffer 24 hours, message compression: none

| events/s | Vector | worker (partitions) | Redpanda | ClickHouse minimum → recommended | TOTAL host minimum → recommended | ClickHouse disk/day | Redpanda disk/day | confidence |
|---|---|---|---|---|---|---|---|---|
| 1,000 | - | 1 × 1 CPU/1 GiB (1 partition) | 1 CPU / 2 GiB | 2 vCPU/2 GiB → 6 vCPU/12 GiB | ≈ 5 vCPU/6 GiB → 10 vCPU/19 GiB | 20.9 GiB | 160.5 GiB | measured |
| 2,000 | - | 1 × 1 CPU/1 GiB (1 partition) | 1 CPU / 2 GiB | 2 vCPU/2 GiB → 6 vCPU/12 GiB | ≈ 5 vCPU/6 GiB → 10 vCPU/19 GiB | 41.8 GiB | 321.1 GiB | measured |
| 5,000 | - | 1 × 1 CPU/1 GiB (1 partition) | 1 CPU / 2 GiB | 2 vCPU/2 GiB → 6 vCPU/12 GiB | ≈ 5 vCPU/6 GiB → 10 vCPU/19 GiB | 104.6 GiB | 802.7 GiB | measured |
| 10,000 | - | 2 × 1 CPU/1 GiB (4 partitions) | 1 CPU / 2 GiB | 3 vCPU/4 GiB → 7 vCPU/12 GiB | ≈ 7 vCPU/9 GiB → 12 vCPU/20 GiB | 209.2 GiB | 1.6 TiB | measured |
| 20,000 | - | 4 × 1 CPU/1 GiB (8 partitions) | 1 CPU / 2 GiB | 5 vCPU/4 GiB → 9 vCPU/12 GiB | ≈ 11 vCPU/11 GiB → 16 vCPU/22 GiB | 418.4 GiB | 3.1 TiB | extrapolation |
| 50,000 | - | 10 × 1 CPU/1 GiB (20 partitions) | 1 CPU / 2 GiB | 13 vCPU/8 GiB → 17 vCPU/16 GiB | ≈ 25 vCPU/21 GiB → 30 vCPU/32 GiB | 1.0 TiB | 7.8 TiB | extrapolation |

**With the heavy SQL mix** (45% heavy statements: a ≈ 1 KB 30-column ORM SELECT, a 100-value batch INSERT, a 500-value IN list, T-SQL; message ≈ 3.8 KB; the proportions are an **assumption**, not customer data) a single worker's ceiling fell to **2.8 thousand events/s** (3.3 thousand with the improved worker; 39-41% of the short mix),
worker memory rose to 0.88 GiB and the ClickHouse cost roughly doubled. The same table (Kafka path only):

**Kafka path (Filebeat / Event Hub / Kinesis / direct Kafka → worker → ClickHouse)** — heavy SQL, ClickHouse retention 30 days, Redpanda buffer 24 hours, message compression: none

| events/s | Vector | worker (partitions) | Redpanda | ClickHouse minimum → recommended | TOTAL host minimum → recommended | ClickHouse disk/day | Redpanda disk/day | confidence |
|---|---|---|---|---|---|---|---|---|
| 1,000 | - | 1 × 1 CPU/2 GiB (1 partition) | 1 CPU / 2 GiB | 2 vCPU/2 GiB → 6 vCPU/12 GiB | ≈ 5 vCPU/7 GiB → 10 vCPU/20 GiB | 61.6 GiB | 321.1 GiB | measured |
| 2,000 | - | 1 × 1 CPU/2 GiB (1 partition) | 1 CPU / 2 GiB | 2 vCPU/2 GiB → 6 vCPU/12 GiB | ≈ 5 vCPU/7 GiB → 10 vCPU/20 GiB | 123.1 GiB | 642.1 GiB | measured |
| 5,000 | - | 3 × 1 CPU/2 GiB (6 partitions) | 1 CPU / 2 GiB | 3 vCPU/2 GiB → 7 vCPU/12 GiB | ≈ 8 vCPU/11 GiB → 13 vCPU/24 GiB | 307.8 GiB | 1.6 TiB | extrapolation |
| 10,000 | - | 5 × 1 CPU/2 GiB (10 partitions) | 1 CPU / 2 GiB | 6 vCPU/4 GiB → 10 vCPU/12 GiB | ≈ 13 vCPU/17 GiB → 18 vCPU/28 GiB | 615.6 GiB | 3.1 TiB | extrapolation |
| 20,000 | - | 10 × 1 CPU/2 GiB (20 partitions) | 1 CPU / 2 GiB | 11 vCPU/4 GiB → 15 vCPU/12 GiB | ≈ 23 vCPU/27 GiB → 28 vCPU/38 GiB | 1.2 TiB | 6.3 TiB | extrapolation |
| 50,000 | - | 24 × 1 CPU/2 GiB (48 partitions) | 1 CPU / 2 GiB | 26 vCPU/8 GiB → 30 vCPU/16 GiB | ≈ 52 vCPU/59 GiB → 57 vCPU/70 GiB | 3.0 TiB | 15.7 TiB | extrapolation |

**Verify with real traffic:** capacity depends strongly on the length and dialect of the SQL. Give your own SQL samples (one statement per line) to the load generator with `--sqlfile` and feed the result back into `sizing.py`.
For the **real disk bytes** per event in ClickHouse, after a day or a test load:

```sql
SELECT round(sum(bytes_on_disk) / (SELECT sum(rows) FROM system.parts WHERE active AND database = 'default' AND table = 'global_db_activity_logs')) AS bytes_per_event
FROM system.parts
WHERE active AND database = 'default' AND table IN ('global_db_activity_logs', 'activity_dim_states_v2', 'activity_event_states_v2', 'dash_facts_hourly', 'dash_object_access', 'dash_asset_hourly', 'dash_objects_daily');
```

It came out at 260 B on synthetic data; on the laboratory's restored Guardium data the main table is **27.7 B/row** (37.7 million rows, 996 MiB; compression 20×) — because most columns are empty/constant it is a lower bound; with real live SQL it can rise above 260 B.

**Not included** in the calculation: the network, high availability/replication, backup, TLS, a separate Event Hub/Kinesis consumer ceiling, the operating system share (≈ 10%). **The product does not delete events by itself**: the `init.sql` TTL only **moves** data to the cold disk after 7 days; a deletion logic that consumes the setup wizard's `CLICKHOUSE_RETENTION_DAYS`
(`LOG_RETENTION_DAYS`) setting could not be found in the code base (only `report_count_snapshots` is deleted after 1 day). The disk grows in proportion to the retention period; you must clean old months by hand (`ALTER TABLE … DROP PARTITION`) or with a new feature.

## What happens when a limit is exceeded

A capacity overrun **does not by itself create loss**; the event waits in the buffer of that stage of the pipeline. **Loss** starts when the buffer itself fills or times out. What was measured:

| Situation | What happened (measured) | Loss? |
|---|---|---|
| **worker/ClickHouse cannot keep up** (target 1.3-3 × capacity, Kafka path) | Redpanda accumulates, the lag grows linearly (3 min at a 22 thousand/s target → a 2.7 million event backlog), the newest visible event is 125 s behind; when the load ends the consumer drains it (408 s). Because DB_ALERT is evaluated when the event is written, the alert also arrives that late. | **None** (11+ runs) |
| **Vector parsing cannot keep up** (syslog, a 1.5-4.5 thousand/s target at 0.5 CPU) | Vector reads the source socket slowly, the TCP window fills: **the sender slows down** (1.5-1.7 thousand/s accepted), no backlog forms in Redpanda; the backlog stays at the sender/in the TCP buffers (MBs). | **None**, but the sender must wait or take it into its own queue |
| **Redpanda unreachable for 20 s** (`docker pause`, syslog 2 thousand/s × 120 s) | Vector's producer waits, the source socket slows down (the sender catches up to the target rate later); when Redpanda returns the flow continues | **None**: 239,954 lines sent, 239,954 lines in ClickHouse |
| **Redpanda unreachable for 330 s** (syslog 1.5 thousand/s × 420 s) | 466,882 lines sent, **415,832** seen in ClickHouse | **51,050 lines (10.9%) lost**: at the end of the 300 s `message.timeout.ms` (Vector `message_timeout_ms`, default 300,000) Vector's Kafka producer drops the queued messages; the loss is exactly those produced in the first ≈ 34 seconds of the outage. The sender sees no error. **Mitigation verified:** with `message_timeout_ms: 1800000` (30 min) on Vector's Kafka output, in the same 330 s outage 441,817 lines were sent and 441,817 lines were in ClickHouse (**loss 0**). |
| **The backlog exceeds Redpanda retention** (the topic limited to 128 MiB, 301,500 events while the worker was stopped; the worker had processed 10,500 of them earlier) | Redpanda deleted the old segments **even though they were not consumed**: the topic's start offset went 0 → 238,000; when the worker restarted it read only the remaining **74,000** events | **227,500 events (75.5%) silently deleted**: not a single line in the worker log, no counter/alert (the product shows consumer lag or the offset gap nowhere) |
| ClickHouse paused for 60 s (laptop, 5 thousand/s) | the worker retries the batch, lag rose to 311 thousand, it recovered in 30 s after the load ended | None |
| worker `SIGKILL` + start 5 s later (laptop) | record identities are deterministic: no loss, no duplicates | None |
| Large events (≈ 20 KB, laptop) | previously the worker would go into an OOM loop (0 rows); after the byte limit + memory ceiling 51,500 events complete | None (fixed) |

**Not measured:** **the Redpanda/ClickHouse disk filling up** (Redpanda refuses writes on a full disk, which is reflected as back-pressure to Vector and from there to the sender; on ClickHouse the worker retries the insert and the backlog moves to Redpanda — the expected behaviour, not tried).

**Calculation** (`sizing.py --spike-eps … --spike-minutes …`): backlog = (incoming − capacity) × duration; latency (newest event) = backlog ÷ capacity; drain time = backlog ÷ (capacity − base rate); extra Redpanda disk = backlog × message size.
**On a sustained overrun**, loss starts if the oldest unprocessed event exceeds the retention period: time = retention × capacity ÷ (incoming − capacity) (e.g. 10 thousand/s incoming, 7 thousand/s capacity, 7 days retention → ≈ 16 days).

**Mitigations:**

* **Redpanda disk/retention:** the default retention is 7 days and there is **no size limit** (`retention.bytes = -1`): at 10 thousand events/s uncompressed ≈ 1.7 TB/day (Kafka path) → a 7-day backlog ≈ 12 TB. Give per topic `rpk topic alter-config raw-db-logs --set retention.bytes=<disk × 0.6 ÷ partitions> --set retention.ms=<buffer duration>`;
  a size limit protects the disk but brings the silent-loss boundary closer for a consumer that cannot keep up, so **watch the lag** (`rpk group describe qubesight-enrichment-group-v2`; the product does not show this value).
* **Vector → Redpanda:** to withstand a Redpanda outage longer than 5 minutes, raise `message_timeout_ms` on Vector's Kafka output (measured: with 1,800,000 loss 0 in a 330 s outage). The cost is memory: the waiting messages are held in the librdkafka queue (≤ 100,000 messages; ≈ 2.6 KB × 100 thousand ≈ 260 MB, ≈ 500 MB with heavy SQL), so raise `VECTOR_MEMORY` (default 512M) accordingly; if Vector restarts before the time runs out, those in the queue are still lost (they are not written to disk).
* **Compression:** Vector's Kafka output now uses `lz4` (S12): on the same stream the topic disk went 2,594 → 312 B/event (8.3 times; 4-8 times is expected on real audit data), Vector/worker CPU unchanged; the Redpanda buffer and disk requirement shrink accordingly.
* **Sender side:** the TCP syslog sender (Guardium, rsyslog, Filebeat) must enable its own disk queue; UDP must not be used.

## Is there a "flat log"?

In other products a "flat log" means incoming packets are **written to disk without any processing, and processed afterwards**: even if processing slows down, the sender does not stop, the raw data is not lost, and it can be reprocessed when wanted.

**There is not one as such in QubeSight.** The pipeline is this: Vector first **parses** (the most expensive step: ≈ 0.38 core / 1000 lines/s), then writes to Redpanda. Redpanda is a buffer on disk but **after parsing**; if parsing cannot keep up, because the buffer has not come into play yet, the pressure is reflected to the sender (TCP back-pressure).
Filebeat writes directly to Redpanda; the Event Hub and Kinesis consumers run inside the worker and do not pass through Redpanda at all (the buffer is the cloud itself: Event Hub/Kinesis retention): these are not affected by Vector's parsing. There is also no "raw archive" that stores the raw line separately (the `raw_payload` field of the parsed event carries the raw line, but in ClickHouse).

**A two-stage setup is possible with configuration** (measured, not managed by the product): stage 1 only takes the line from the socket and writes it to Kafka **without parsing** (raw intake, **22.1 thousand lines/s** with Vector 0.5 CPU, **56.1 thousand lines/s** with 2 CPU); in stage 2, Vector instances reading from Kafka parse with the same VRL and write to `raw-db-logs`
(they scale horizontally with the consumer group, and if they fall behind the raw data waits in Redpanda and can be reprocessed).
**S11 (1 raw intake + 3 parsing Vectors + 2 workers, 9 thousand lines/s × 90 s):** 809,963 lines sent, 809,963 lines in ClickHouse, **no loss/duplicates**; the intake Vector used only 18% CPU, the parsers ≈ 1 core (81%/89%/114%), the newest event 1.4 s behind, the lag of the parsing consumer group 0 at the end of the load.
**S11b (durability):** with the parsers stopped, the raw intake accepted 5 thousand lines/s for 30 s **without slowing down at all** (149,961 lines, errors 0, sender rate 4,998/s); the lines were seen accumulating in the `raw-syslog` topic (total of 4 partitions 149,961) and 0 rows in ClickHouse; when the parsers restarted **all 149,961 lines** were processed (loss 0).
The product itself does not offer this setup: when the rule/parser policy changes, the control-plane writes the **single-stage** configuration, and stage 2 must be managed by hand. The configuration tried in S11:

```yaml
# stage 1 (a single instance; socket → raw line → topic `raw-syslog`, no parsing)
sources:
  syslog_in: {type: "socket", address: "0.0.0.0:5140", mode: "tcp", decoding: {codec: "bytes"}}
sinks:
  raw_out: {type: "kafka", inputs: ["syslog_in"], bootstrap_servers: "redpanda:29092", topic: "raw-syslog", encoding: {codec: "text"}}   # in production add compression: "lz4" and message_timeout_ms

# stage 2 (N instances; the `transforms:` and `sinks:` section of pipeline/vector/vector.yaml exactly as it is, only the source changes)
sources:
  syslog_in: {type: "kafka", bootstrap_servers: "redpanda:29092", group_id: "vector-parse", topics: ["raw-syslog"], auto_offset_reset: "earliest", decoding: {codec: "bytes"}}
```

The topic must be partitioned first (`rpk topic create raw-syslog -p 4 --brokers redpanda:29092`: number of parsing instances ≤ number of partitions).

There are two ways to get a "real" flat log inside the product: (1) remove parsing from Vector, write the raw line to Kafka, and move the VRL mapping to the worker (Go) (**an estimate, not measured:** decoding in Go ≈ 10-30 µs/event while VRL ≈ 380-470 µs/event; the parsing cost falls by an order of magnitude and the worker scales with partitions + replicas), or (2) make the two-stage Vector above an official option of the product.

## Is it proportional to resources?

* **Worker CPU/memory (a single worker):** no. 1 → 2 cores and ClickHouse 2 → 6 cores did not change the ingested rate (7.0-7.4 thousand/s). With **partitions + workers** ≈ linear (2 workers: 13.5 thousand/s, 94% efficiency). The profile ("Recommendations" 3) shows that the single loop uses ≈ 83% of one core at the ceiling and that the weight is carried by ParseQuery and JSON decoding.
* **ClickHouse:** linear with the event rate (≈ 0.12 core / 1000 events/s), it set no ceiling on its own (at 13.6 thousand/s 1.7 cores average, 3.2 peak, 2.2 GiB). The query load is added separately (above).
* **Vector:** 0.5 CPU → 1.06 thousand/s; 2 CPU → 3.5 thousand/s; **no gain beyond that** (the parsing step is bound to one thread); for scale, the number of instances (a TCP load balancer in front) or the two-stage structure above is needed.
* **Redpanda:** 1 core used 25% CPU at 13.6 thousand/s; it was not a bottleneck. Disk is proportional to rate × duration × message size (the largest item).
* **Storage type:** consistent results came out while ClickHouse and Redpanda were on local disk (this server); in the laptop run on a macOS shared disk (bind mount) 8 thousand/s could not be sustained with the same CPU (lag 184 thousand, ClickHouse CPU 97%) — use local SSD in production.
* **ClickHouse system logs** (`query_log`, `trace_log`, `asynchronous_metric_log`…) have no TTL by default: on the laboratory server they had grown to 17.6 GiB in 7 weeks (the audit data itself ≈ 1 GiB). For new installations `pipeline/clickhouse/system-logs.xml` sets a TTL (3-7 days).

## Improvements made (as a result of these measurements)

* **The decode chain** fell from 34.0 µs / 212 allocations to 11.9 µs / 9 allocations per message: parsing each message three times and writing each message's payload to the log (SQL texts were landing in the container logs) were removed (`BenchmarkMainPathDecode`).
* **The Azure/Event Hub pre-filter** (every main-path message passes through it) was 12.9% of the worker CPU in the profile on the server (eight `bytes.Contains` + a hand-written case-insensitive loop); it was changed to a single-pass Aho-Corasick automaton (it only widens the positive set; the decision does not change; a test compares it with the old version on payloads with randomly corrupted case). **A single worker's ceiling on the server went 7.2 → 8.0 thousand events/s (10%), 8.2 thousand together with `lz4` (13%); with heavy SQL 2.8 → 3.3 thousand (18%).**
* **The batch** is now limited not only by count but also by **bytes** (`INGEST_BATCH_MAX_BYTES`, default 32 MiB) and for the worker 80% of the container limit is the **GC memory ceiling**: events with large SQL do not put the worker into an OOM loop.
* `INGEST_FLUSH_INTERVAL` (default 30 s) and `VECTOR_CPUS`/`VECTOR_MEMORY` are configurable; the worker → ClickHouse connection compression is `lz4` by default in compose (`CLICKHOUSE_COMPRESSION`).
* **The Vector configuration** was being rewritten from an outdated template (every syslog event was going into quarantine as "event time missing"): the template is now the same as the pipeline file in the repository.
* **Vector's Kafka output compresses with `lz4`** (2.6 KB → 0.3 KB per message on the topic disk).
* **A TTL on the ClickHouse system logs** (`pipeline/clickhouse/system-logs.xml`; in new installations).
* **The DB_ALERT table mapping** is now schema-aware (the `salary` rule also catches `dbo.salary`) and tables are extracted from the whole statement: `JOIN`, subquery, derived table, `INSERT … SELECT`, `UNION` (previously `FROM orders o JOIN salary s` returned no table and the rule could be bypassed with a JOIN).

## Recommendations (not applied; a product decision)

Ordered by impact:

1. **Disk protections:** `retention.bytes`/`retention.ms` on the Redpanda topics (default: 7 days, unlimited), `message_timeout_ms` on the Vector Kafka output (+ `VECTOR_MEMORY`), a retention period for ClickHouse (currently nothing is deleted) and **visibility for consumer lag/offset gap** (currently the product does not show these; silent loss is not even written to a log).
2. **Making horizontal scaling a product feature:** a setting for the topic partition count (currently the Redpanda default is 1; `rpk topic add-partitions` by hand), workers replicated with `docker compose up -d --scale worker=N` (the update engine preserves the replica count: `rollout.go`: `want := len(running(oldR))`),
   an ingest-only worker role (the current `processing` role also starts the Event Hub/Kinesis consumers and the schedulers; with Kinesis, multiple replicas can read the same records twice) and, for syslog, multiple Vector instances/a load balancer or the two-stage structure above.
3. **The CPU cost of a single worker** (pprof, 30 s at the ceiling; the loop is serial and at ≈ 81-83% of one core, the rest is ClickHouse/Kafka waiting):

   | Share (CPU) | Short SQL (10 thousand target) | Heavy SQL (5 thousand target) |
   |---|---|---|
   | `ParseQuery` (sqlparser AST; ≈ 29 KB of allocations per statement; including the regular-expression fallback for T-SQL that the MySQL grammar rejects) | 25.8% | **44.1%** |
   | ClickHouse block compression (default ZSTD) | 5.7% | **17.7%** |
   | RawLog decoding with `encoding/json` | 19.9% | 10.4% |
   | Azure/Event Hub pre-filter (fixed) | 12.9% | 7.2% |
   | event id/signature and `sql_hash` (sha1/sha256) | ≈ 8% | ≈ 8% |
   | ClickHouse `Append` | 6.5% | 4.5% |

   The gain comes from **reducing the CPU** or from spreading decoding/preparation over several cores; only separating the ClickHouse write from the loop (pipelining) gains at most ≈ 20% speed (17% of the loop time is waiting).
   `CLICKHOUSE_COMPRESSION=lz4` (if ClickHouse is on the same host; the default ZSTD is for slow/remote networks) cuts the compression share to about a quarter (an extra 2.6% on short SQL, 18% in total with the pre-filter on heavy SQL; the compose default is now `lz4`). On very long statements (batch INSERT, IN with hundreds of values), using the regular-expression fallback instead of the full AST lowers the ParseQuery cost but changes behaviour (a decision is needed).
4. **Vector parsing:** the cost is in the field mapping (≈ 70 fields × ≈ 1 µs); changing the VRL gave no gain (see above). The lasting fix is to move the mapping to Go (or to increase the number of parsing Vectors).
5. **The Event Hub/Kinesis consumer ceiling** was not measured in this work (the emulators limit capacity; Azure/AWS's own quotas also apply: Kinesis 1 MB/s and 1000 records/s write per shard).

## In-product benchmark and install recommendation

The numbers in this document belong to the laboratory hardware. You can find **your environment's** rate and the resources it needs in two places (details and verification: [BENCHMARK.md](BENCHMARK.md)):

- **System and cluster → Capacity** (administrator; after installation): measures the decode + parse + ClickHouse write rate of one worker replica (including the summary views) in a temporary database without touching real data (short SQL, long/batch SQL
  or your own SQL; 5-60 s per profile). It compares the result with the **target TPS** entered at install: if a single worker is enough, "meets"; if not, a recommended environment with the required replica/partition counts and `.env` values.
- **Expected TPS at install**: `./install.sh` (the interactive question or `--expected-tps N --ingest-path syslog|kafka --sql-profile simple|heavy`) and the setup wizards (the web wizard `npm run setup` step *Load*; `qubesight-setup` step 5). The calculation is the same as the model in this document
  (`internal/capacity` and `scripts/loadtest/sizing.py` read the same `model.json`); the resource limits are written to `.env` so that they do not exceed the machine's core count.

The benchmark does not include reading from Kafka or Vector; compared with an end-to-end load test on the same server it came out as an **upper bound** (short SQL: benchmark 9,317-9,541, load test 8,184; heavy SQL: 3,509-3,655 ↔ 3,325 events/s).
The recommendation therefore uses the measured rate **reduced by 10%**; the Vector and Kafka/Redpanda resources of the syslog path are calculated from the coefficients in this document and the confidence level (`measured in this environment` / `within the laboratory range` / `extrapolation`) is written next to them.

## Measuring on your own server

On a single-use stack (NOT a stack with real data: synthetic events are written to the main table and the summary tables and cannot be cleaned up), on the host machine where the stack runs (Docker/podman access and low latency are required). Python 3.6+ is enough.
If the target machine has no Go, cross-compile the load generator elsewhere and copy it:

```bash
cd cmd/control-plane && GOOS=linux GOARCH=amd64 go build -o loadgen ./tools/loadgen     # copy it to the server, point to it with --loadgen
# on the server:
python3 scripts/loadtest/ingest_load.py --env /path/to/stack/.env --disposable --mode kafka --burst 600000 --loadgen ./loadgen                    # maximum drain rate
python3 scripts/loadtest/ingest_load.py --env /path/to/stack/.env --disposable --mode kafka --steps 4000x180,8000x180,12000x180 --loadgen ./loadgen # constant-rate steps
python3 scripts/loadtest/ingest_load.py --env /path/to/stack/.env --disposable --mode syslog --steps 1000x60,2000x60,4000x60 --loadgen ./loadgen   # the Vector (parsing) path
python3 scripts/loadtest/ingest_load.py --env /path/to/stack/.env --disposable --mode kafka --steps 3000x120,5000x120 --mix heavy --loadgen ./loadgen            # heavy SQL mix
python3 scripts/loadtest/ingest_load.py --env /path/to/stack/.env --disposable --mode kafka --steps 3000x120,5000x120 --sqlfile your_sql_samples.txt --loadgen ./loadgen  # your own SQL
python3 scripts/loadtest/sizing.py --eps 10000 --path syslog --event-bytes 2600 --ch-bytes-per-event 260                                          # turn the result into a resource plan
```

For each step the output gives the events generated/ingested, loss/duplicates, peak lag, freshness, drain time and the worker/ClickHouse/Redpanda/Vector CPU and memory; with `--out` all the per-second series are written to JSON. If you are generating load over a slow connection, `--compress zstd` lowers the bandwidth.
Between steps, wait for ClickHouse to drain (CPU below 5%, `system.merges` empty); clear the `system.*_log` tables before measuring. For multiple workers: `rpk topic delete/create raw-db-logs -p N`, `docker compose up -d --scale worker=N worker`.
Unit tests: `python3 -m unittest discover -s scripts/loadtest -p 'test_*.py'`.

## Limits

* The events are synthetic and uniform (short mix: on average 1.9 KB, a narrow SQL set; heavy mix: 45% heavy statements, 3.8 KB; **the proportions are an assumption**). In real traffic the variety, length and dialect of the queries move the worker ceiling between 2.8-7.2 thousand events/s; measure with your own SQL.
* A single server, a single piece of hardware (8 vCPU Xeon 2.3 GHz), runs of 2-3 minutes; the difference between repeats of the same configuration is 1-6% (S1/S2: 7,131 ↔ 7,231 and 6,878 ↔ 7,303 events/s). Endurance over hours, query + ingest together on a very large table in ClickHouse, and the disk filling up were not tried.
* On the syslog path, multiple Vector instances and the two-stage structure were tried only in a 90 s run (3 parsers, 9 thousand lines/s); multiple workers were tried with at most 2 replicas (2 partitions), beyond that is a linear extrapolation.
* The "recommended" column of the sizing tables **assumes** the ClickHouse query share (4 cores + 8 GiB) and the other services (2 vCPU / 4 GiB); these come from laboratory observation/product limits, not from the ingest measurement.
* The laptop measurements (the appendix below) are indicative.

## Appendix: preliminary laptop measurements (indicative; Apple M4, Docker Desktop)

Behaviours found on a shared laptop before the server measurement (runs varied 2-3 times) and not repeated on the server:

| Scenario | Result |
|---|---|
| Before/after the code change (decode chain), same stack | burst (drain) rate ≈ 12 thousand → 17-24 thousand events/s; a 12-14 thousand events/s target was first unhealthy, then healthy |
| ClickHouse paused for 60 s (`docker pause`, 5 thousand/s) | no loss, no duplicates; lag 311 thousand, freshness 62 s; recovered ≈ 30 s after the load ended |
| Worker `SIGKILL` + start 5 s later | no loss, no duplicates (record identities are deterministic). A container stopped with `docker kill` did not start by itself despite the restart policy; on a crash/OOM it does |
| Large events (≈ 20 KB, 50 thousand) | **Before:** the worker exceeded 1 GiB and died with OOM, re-read the same messages and died again (21 restarts, 0 rows). **Now:** byte-limited batch + memory ceiling → 51,500 events complete, peak 827 MiB |
| Storage | with ClickHouse and Redpanda on a macOS shared disk (bind mount) 8 thousand/s could not be sustained (lag 184 thousand, ClickHouse CPU 97%); on a Docker disk volume it was sustained (lag 21 thousand, 62%) |
| Producer compression | a producer writing to Kafka with `lz4`/`zstd` is ≈ 4 times faster (62 → 241 thousand events/s, network limited); the worker reads compressed messages without problems (zstd, lz4, snappy tried) |
| Syslog (Vector 0.5 CPU) | 2 and 4 thousand lines/s without problems; at an 8 thousand target the sender slowed to ≈ 4-5 thousand/s (TCP back-pressure, no loss); Vector 2 CPU: 8 thousand fully ingested, 9-10 thousand/s at a 12 thousand target |
| 4 partitions + 3-4 workers | the ingest rate did not increase: on the laptop Redpanda with a single core (`--smp 1`) gave reactor stalls, at a 24 thousand target the ClickHouse container (4 GiB) died; clean scaling was shown on the server (above) |

### The cost of adding TLS to ingest (indicative; Apple silicon Mac, Docker Desktop)

Question: if the syslog (Vector) and Kafka (Redpanda) inputs use TLS, does ingest slow down? The measurement is in single-use `timberio/vector:0.38.0-alpine` and `redpanda:v23.2.28` containers; the metric is the CPU the container's cgroup (`cpu.stat` → `usage_usec`) spent under load divided by the lines/messages sent. Plain and TLS runs were back to back, 3 repeats; the certificate is a self-signed ECDSA P-256 (TLS 1.3). In the Vector runs the product's `pipeline/vector/vector.yaml` parsing was used exactly as it is, with only the Kafka output replaced by `blackhole`; the load was with `tools/loadgen` (`-tls -tls-insecure`; ≈ 395 B lines, 4 connections, 1 writer on Kafka).

| Path | Plain | TLS | Difference |
|---|---|---|---|
| Vector, the product's real parsing (µs CPU / line) | 103.9 (99-108) | 105.5 (104-106) | **+1.6 (1.5%)**: within the spread between repeats (±4%), not measurable |
| Vector, raw pass-through, no parsing (worst ratio) | 1.79 | 2.21 | +0.42 µs (23%) |
| Redpanda, lz4 messages (µs CPU / message; Vector's Kafka output writes this way) | 0.62 | 0.89 | +0.28 µs |
| Redpanda, uncompressed 1.9 KB messages | 2.78 | 5.07 | +2.29 µs |
| New connection setup (Vector, server-side µs CPU / connection) | 98 | 989 (ECDSA P-256), 1,406 (RSA-2048), 3,999 (RSA-4096) | ×10 / ×14 / ×41 |

* **In a sustained stream TLS adds ≈ 1 ns/byte** (≈ 1 GB/s per core; AES-GCM hardware accelerated). At 10 thousand lines/s this is ≈ 4 ms CPU/s = 0.4% of one core; at the same rate the product's parsing is ≈ 1 core on this Mac and ≈ 3.8 cores on the server (above: 0.38 core / 1,000 lines/s). TLS is below 0.5% of the parsing cost. In an architecture where parsing is moved away from Vector (raw pass-through) the ratio rises to 23% but the absolute value is still below a microsecond.
* **The real cost is connection setup:** ≈ 1-4 ms CPU per connection and 1-2 round trips of latency. It is negligible on a long-lived connection (syslog senders, Filebeat, Vector's Kafka output). It becomes visible in two cases: (1) a sender that opens a new connection per message (≈ 1 ms/message → 1,000 messages/s ≈ 1 core); (2) thousands of clients reconnecting at the same time when the service restarts: at Vector's default 0.5 CPU limit (`VECTOR_CPUS`) 1,000 clients take ≈ 2 s with ECDSA and ≈ 8 s with RSA-4096. The key type of the certificate the customer brings (RSA-4096 is ≈ 4 times as expensive as ECDSA) is decisive here.
* **Limits:** an Apple silicon Mac + a Docker Desktop VM (10 vCPU), a single-run design; these are relative costs, not a capacity figure. Repeat with the same method on the server: a single-use Vector/Redpanda container, `loadgen syslog|kafka -tls -tls-insecure` (or with verification using `-tls-ca file`) and the container's `cpu.stat` difference. The only difference between the plain/TLS outputs should be the `tls:` block (Vector) or `kafka_api_tls` (Redpanda). On Kafka only the production (what Redpanda receives) direction was measured; consumption (sending encrypted) is of the same order per byte but was not measured separately.

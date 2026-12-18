# Ingest delivery guarantee: which path is lossless, where the limits are

This document explains, path by path, whether a log line can be **lost** after it enters QubeSight. The short rule: once a line has been written to Kafka
(Redpanda) it is not lost; until it is written to Kafka it waits in Vector's **disk buffer** (2.0.102). Loss is possible in only two places: in the sender itself (e.g. UDP, or a node
that dies while a line is in flight on a TCP connection) and when Kafka **permanently rejects** the event (message size, authorisation); the latter is counted and raises an alarm.

## Paths

| Path | Delivery | Situation where loss can occur |
|---|---|---|
| Syslog TCP / TLS (Guardium live, generic syslog) → Vector → Kafka | **At least once**, after reaching Vector | There is **no application-level acknowledgement** on the sender ↔ Vector connection: if a node dies suddenly, lines that are in flight on the TCP connection at that moment can be lost (2 of 6000 lines in the AWS cluster test). The sender sees the connection drop and reconnects; it does not resend what it already sent. |
| Filebeat → Kafka (MongoDB, Couchbase, file) | **At least once** | Filebeat waits for Kafka's acknowledgement and resends what is not acknowledged (duplicates possible, no loss). The Kafka topic must have 3 replicas (verified at cluster install). |
| Event Hub / Kinesis / CloudWatch Logs → worker | **At least once** | The cursor advances only after the ClickHouse write. |
| Kafka → worker → ClickHouse | **At least once; a stored batch is not stored again (2.0.141)** | The Kafka cursor advances only after the ClickHouse write. Before the Kafka acknowledgement the worker records the highest stored offset per partition (see "Redelivery after a stored batch" below), so a batch whose acknowledgement was lost is not stored a second time. The only way left to store a row twice is the window described there. If it happens the row has the same id and the table (ReplacingMergeTree) collapses it when the parts merge. |

**For sources that need zero loss:** use Filebeat (Kafka output) or a sender with RELP / a disk queue (rsyslog `action.resumeRetryCount=-1`
+ disk queue, syslog-ng disk buffer) and send the logs to the **virtual IP**. The limit of plain TCP syslog is the limit of the protocol, not of the product:
the sender does not know that the line reached the other side.

## Redelivery after a stored batch (2.0.141)

The worker stores a batch in ClickHouse and only then acknowledges it to Kafka. If the acknowledgement does not arrive (the consumer group rebalanced while the batch was in flight, which
happens when a patch swaps the workers one node after the other; the group coordinator was unreachable; the worker was stopped between the two), the next reader of the partition starts from
the last **acknowledged** offset and used to store the same messages again (AWS cluster runs of 2.0.141: one batch of 5,000 rows and one of 883 rows stored twice).

Since 2.0.141 the order of one batch is: take a per-partition PostgreSQL advisory lock and read the "already stored" marks (`ingest_offset_marks`: cluster id, topic, partition, highest stored
offset and its message time) → drop the rows whose message is at or below the mark of its partition → store the rest in ClickHouse → write the new marks and release the lock → acknowledge to Kafka. The skipped
messages are acknowledged, not stored. Both workers of a cluster use the same table, so two owners of one partition are serialised: the second sees the first one's mark. Cost: one short PostgreSQL
transaction per batch (not per row), about 5 round trips, a few milliseconds against a batch of up to 5,000 rows.

- **A mark can cost at most a duplicate, never a row.** A message is skipped only when all three conditions hold, each one independent of the others:
  1. **the Kafka cluster id read at flush time** is the id the mark was written under (one Metadata call per guarded flush, about a millisecond, never cached: the id read at flush time can only be as
     new as, or newer than, the cluster the messages were fetched from, and a newer id finds no marks, so the batch is stored). The Redpanda replacement builds brokers with empty data directories on the
     same addresses; offsets start again at 0 in a cluster with another id, so an id remembered from before would judge the new log against the old log's marks;
  2. **the message offset** is at or below the mark's `stored_to`;
  3. **the message time** (Kafka timestamp) is known and at or below the mark's `stored_ts`, the highest time among the messages handled. A redelivered message is the same message with the same time; a
     message of a re-created log is newer than everything the old log handled. If any message of a partition at or below the mark fails this test, or the mark has no time, the mark of that partition is
     not honoured for the whole batch (nothing of it is skipped) and is overwritten. The log end the broker reported with the messages is deliberately not a test: a batch fetched before the other worker stored past it carries an older log end than that worker's mark, and that batch is exactly the redelivery to skip.
- **A mark is never trusted when it cannot be read.** PostgreSQL down, the cluster id unknown or not answered within 2 s (no earlier id is reused), the table not there yet: the batch is stored as before and a line says so (at most once a minute).
  A batch is never dropped for want of a mark. If another worker holds the partition lock the batch waits and is tried again.
- **What remains.** (1) The process dies after ClickHouse accepted the batch and before the mark was committed in PostgreSQL (a few milliseconds per batch): that batch is stored again on redelivery,
  as before 2.0.141. (2) PostgreSQL unavailable at that moment (see above). (3) Quarantined and policy-ignored lines count as handled; only the rows written to the event table are deduplicated this way.
  Event Hub, Kinesis and CloudWatch Logs keep their own checkpoint in PostgreSQL and are not affected.
- Lines re-sent from the "unrecognised logs" queue (and any re-send) are new Kafka messages with new offsets; the marks never cover them.

## Vector → Kafka (2.0.102)

`vector.yaml` → `sinks.redpanda_out`:
- `message_timeout_ms: 0` - librdkafka retries the message **indefinitely**. Previously, when 5 minutes (the default) ran out the message was dropped with `MessageTimedOut`:
  logs going to a partition with no leader (e.g. when a broker went down on a single-replica topic) were lost after 5 minutes.
- `librdkafka_options`: the queue is limited to 20,000 messages / 64 MB (within Vector's 512 MB memory limit). When full, Vector waits.
- `buffer: {type: disk, max_size: ${QS_VECTOR_BUFFER_BYTES:-2147483648}, when_full: block}` - an event is removed from the buffer **only when the Kafka write is acknowledged**.
  If Vector restarts the events in the buffer are sent again (duplicates possible, no loss). The buffer fills only while Kafka cannot be written to; if it fills Vector holds the source back
  (TCP senders slow down, the event is not dropped). The upper limit is `VECTOR_BUFFER_BYTES` (.env; at least 256 MiB). The disk buffer is in the `vector_data` volume (`/var/lib/vector`).
  - **Cost:** at moderate rates there is no latency difference, Vector CPU rises ≈ 10%; Vector's ceiling rate (0.5 CPU) drops ≈ 17% (measurement: test record).
    If the syslog volume is close to the ceiling increase `VECTOR_CPUS`.
  - **Upgraded installs:** a patch does not recreate the Vector container; the configuration is written with the new template and the buffer is kept in the container's
    `/var/lib/vector` (kept across restarts, not kept if the container is deleted and recreated). The persistent volume arrives with a clean install or `docker compose up -d vector`.

## Making loss visible

Vector's own metrics (`qs_internal_metrics` → `qs_metrics_out`, `:9598` on the container network only) are read by the worker every 30 s.
Events that an output or its buffer drops **unintentionally** (`component_discarded_events_total` / `buffer_discarded_events_total`,
`intentional="false"`, `component_kind="sink"`) are added to the PostgreSQL `pipeline_drop_counts` table as `kind = vector_loss`:
- **Pipeline → Flow:** a red "Log loss: N events were dropped before they could be written to Kafka" warning (component and last hour).
- **Alarm:** the "Platform component" (`health_component`) rule opens a critical "Log loss: Vector could not write events to Kafka" alarm if there was loss in the last 24 hours.
- `GET /api/v1/pipeline/summary` → `lost`.

**If Vector did not load the configuration:** if the configuration contains the metrics output and is older than 3 min while Vector's metrics endpoint does not answer, a critical
"Vector did not load the new configuration" alarm opens (Vector may be running with the old configuration: the disk buffer and the loss counter are not in effect). Fix: `docker compose restart vector` on that node;
the "Reload was not successful" / "failed to lock buffer.lock" line in the Vector log shows the cause. On upgrade the new template is written after 4 min so that the old control-plane copy can be retired.

In a lossless configuration this counter must stay zero. If it grows there is a persistent Kafka error: look in the Vector log (`docker logs
<project>_vector`) for a message size, authorisation or topic error.

Extra protection in the cluster (2.0.102): the replica count of the log topics (`raw-db-logs`, `filebeat-db-logs`) is verified at cluster install; with 3 brokers
up, a log topic with fewer than 3 replicas appears in the cluster status as a problem and as a critical "Platform component" alarm.

## Measurements

Details and numbers: testing/2.0.102/lossless-ingest.md.

# High-Availability Cluster (Enterprise)

> Capability id: `ha_cluster` (Enterprise). This document describes the cluster structure as it stands in development and its state in the lab.

QubeSight runs on several servers together: if one server goes down, the others keep ingesting logs, answering queries and raising alarms.

## Why at least 3 nodes

Automatic takeover is decided by "majority". When the link between two servers breaks, neither holds a majority; if both think they are the primary, the data
splits in two. That is why:

| Nodes | Result |
|---|---|
| 1 | A single server. Protection: backup + restore ([DISASTER_RECOVERY.md](DISASTER_RECOVERY.md)). |
| 2 | Data in two copies, load can be shared; takeover is manual (one button). |
| 3 | Automatic takeover: if any one goes down, the remaining two are a majority. The third node can be just a small **witness** that only votes. |
| 5 | Survives the loss of 2 nodes at once. The number must be odd. |

## Components

| Component | In the cluster | Status |
|---|---|---|
| ClickHouse Keeper | 3 nodes (Raft, TLS). Coordination of ClickHouse replication. | Running in the lab |
| etcd | 3 members (TLS + password). Coordination for Patroni only (DCS). | Running in the lab |
| ClickHouse (logs) | Every table is `Replicated*`: written to both nodes, parts move to the other side by themselves. | Running in the lab |
| PostgreSQL (settings) | Patroni: a single writer + a synchronous replica, automatic promotion. Coordination in the product's own etcd. The application always connects to the primary through a multi-host connection. | Running in the lab |
| Redpanda (queue) | 3 brokers, replication factor 3 on all topics. | Running in the lab |
| Worker | Shared consumer group: partitions are shared, if one goes down the other takes over. | Running in the lab |
| Control-plane | On every node; scheduled jobs run as a single copy through a PostgreSQL lock. | Running in the lab |
| Log intake | Virtual IP (keepalived, VRRP unicast): Vector stops on the healthy node. | Running in the lab |

## ClickHouse

### Model

- **Database engine:** stays the ordinary one (Atomic). The Replicated database engine is not used because it is experimental in ClickHouse 24.3.
- **Tables:** every table of the MergeTree family moves to its `Replicated*` counterpart under the same name.
- **Keeper path:** derived from the table name and fixed: `/clickhouse/tables/{shard}/<database>/<table>`. A table created with the same name on each node joins the same replication group.
- **Runtime DDL:** in cluster mode (`QUBESIGHT_CH_REPLICATED=1`) the ClickHouse connection of the control-plane and the worker converts the MergeTree tables created at run time (about 70 DDL paths) into the replicated engine in one place. Changes (ALTER) and month deletion (DROP PARTITION) propagate to the other side by themselves on replicated tables.
- **Tables created at run time exist on every node (2.0.4):** a table created on one node only (the Guardium archive mirror `ga_*`,
  `guardium_restore_mirror_stats`, feature tables that arrive later) was not created on the other nodes by itself even if it was replicated; the data
  stayed only on that node and disappeared when the node was removed (lab, Oct 27: 52 orphan Keeper paths with a single copy). Now the definition of a newly created table
  is written to the cluster schema (`qs_cluster_schema`) immediately; the control-plane of every node reads the schema once a minute (`chcluster.SyncSchema`):
  - a table that is not here and has a **live** copy on another node is built with the current columns from Keeper, and the data is copied from the cluster
    (a table with no live copy left is not recreated);
  - a replicated table that is here but not named in the schema is written to the schema (tables that older versions created on a single node).
  - **Deleting in the cluster (2.0.4 review):** a cluster table the application deletes (for example the Guardium mirror rebuilds an empty table with a new sort key) used to be deleted
    on that node only: the recreation hit the old copy on the other node and failed with `METADATA_MISMATCH`, and the sync
    brought the old definition back every minute. Now the deletion writes a "deleted" marker (an empty definition) to the schema; the sync does not recreate the table and removes the copy built before the marker on the other
    nodes; the recreation waits until the other copies are gone (at most 3 min), then the table is built with the new definition
    and published. Node-specific/temporary tables and copies with no record (read-only) are deleted locally only. While the stale copy of a node that is down
    remains, the recreation fails with an error; it continues once the node comes up and syncs.
- **What stays node-specific:**
  - Caches with the `Join` engine (`guardium_object_join`, `guardium_sentence_join`). They are loaded from the replicated mapping tables. A mapping newly learned on one node reaches the other node through the replicated lookup table; in cluster mode the cache is refreshed incrementally at most every 2 minutes when used (`guardium_join_refresh.go`).
  - Working tables (`chcluster.LocalOnly`): restore/verification intermediate tables (`__qs…`, `qs_restore_check_…`) and the view pause
    marker `activity_aggregation_pause`. The marker describes this node's DETACHed summary views (views are node-specific);
    when it was replicated, another node would "recover" it at start-up and delete everyone's marker. The replicated marker table of the old version is removed when empty
    and rebuilt locally.
  - The benchmark's isolated database.
- **Materialized views:** exist on every node and process only inserts made to that node. Parts coming from the other side do not trigger the view, so the summaries do not double count. This was verified in a test.

### Server configuration (every ClickHouse node)

`config.d/qs-cluster.xml`: macros (`{shard}`, the node-specific `{replica}`), the three Keeper addresses and the inter-node credential
(`interserver_http_credentials`; so that parts cannot be fetched without authorization).
- **TLS cluster (default, see "In-cluster TLS"):** Keeper addresses `9281` + `<secure>1</secure>`; replication traffic is https `9010`
  (`interserver_https_port`, `interserver_https_host` = the node's LAN address); the `openSSL` block uses the cluster CA. 9010 must be opened to the outside.
- **Old install without TLS:** Keeper `9181`, replication traffic http `9009` (`interserver_http_host`).

### Commands

```bash
control-plane -cluster-ch-status                  # replication summary
control-plane -cluster-ch-convert --yes           # FIRST node: converts tables that hold data in place
control-plane -cluster-ch-join [--discard-local]  # NEW node: joins the cluster, data comes from the cluster
```

**Convert (first node):**
- For each table a temporary `Replicated*` table is created and the partitions are moved with file links, without copying.
- Row counts are compared, then the two tables are swapped atomically with `EXCHANGE TABLES`.
- **Writers must be stopped:** control-plane, worker and scheduler. Meanwhile events wait in Vector -> Redpanda; nothing is lost.
- If the row count does not match the tool stops and does not delete the old table.

**Join (new node):**
- Local tables are created with the same Keeper path; the data comes from the cluster by itself.
- If there is local data (for example a DR server restored from a backup) it refuses without `--discard-local`. Otherwise that data would be added to the cluster a second time.

**Cluster schema (`qs_cluster_schema`):** carries the table definitions, is itself replicated, and its content is derived (rewritten from the node's
tables). If it is found non-replicated (e.g. on return from a backup) it is dropped and rebuilt as replicated; the publish does not write if the table
is not in `system.replicas`, it errors. The ClickHouse restore skips this table (report: `skipped: cluster_schema`).

### Verification (2026-10-20)

- **Real trial cluster:** tested with two ClickHouse 24.3 nodes and Keeper (`internal/chcluster` tests):
  - The product schema and the MV source/target were converted in place with data on the first node; the second node joined and received the data.
  - With writes in both directions the MV did not double count; ALTER and DROP PARTITION propagated to the other side.
  - A node holding data could not join without permission.
  - Runtime DDL created a replicated table on both nodes; the Join cache stayed node-specific.
- **Mutations:** 3/3 caught. When the partitions could not be linked the tool stopped and deleted nothing.

## A replication queue entry that never succeeds (2.0.141)

**Incident (2026-12-14, lab cluster).** A replicated table had a `GET_PART` entry in `system.replication_queue` that failed with `NO_REPLICA_HAS_PART`
thousands of times: the part it wanted to fetch no longer existed on any replica (a lost part). A job that had been waiting for an `ALTER TABLE ... DELETE`
with `mutations_sync = 2` sat on the server for hours (`KILL QUERY` does not end that wait), later mutations queued behind it, replication delay reached about 10 hours
and nothing alarmed. Four changes came out of it; this section is the reference, the user-facing page is
"ClickHouse replication and mutations" (user guide, Troubleshooting).

**Mutations are no longer waited for on the server (all editions).** Every `ALTER TABLE ... DELETE / UPDATE / MATERIALIZE / CLEAR / APPLY` that goes through
the product's ClickHouse connection (`internal/chmem`, which calls `internal/chmut`) is submitted with `mutations_sync = 0`. The caller that asked for a wait
(`mutations_sync` 1 or 2) polls `system.mutations` itself (this replica for 1, every replica through `clusterAllReplicas` for 2) with its own deadline: the
caller's context, and in any case `QUBESIGHT_CH_MUTATION_WAIT_SEC` (default 1800 s). When the deadline passes the call returns `chmut.ErrPending`; the mutation
keeps running on the server and nothing is killed. Background jobs that delete before they insert (dash-rollup repair, dimension backfill, Guardium live
reconcile, unparsed reprocess) additionally refuse to *submit* a mutation of the same kind on the same tables while an earlier unfinished one exists: the round is skipped, one
log line is written when that state changes, and the DELETE-before-INSERT order is kept (nothing is inserted while its DELETE is unfinished).

**Stuck entries are reported (Enterprise).** An entry counts as stuck when it has an exception, at least 5 tries and is older than
`QUBESIGHT_CH_STUCK_REPORT_AFTER_MIN` (default 10). It appears (a) in `GET /api/v1/assurance/cluster/status` under `clickhouse.stuck_queue` /
`stuck_queue_count` / `repair_problems` and in the problems list of the Cluster tab, and (b) as a platform alert of the component health rule
(`component|clickhouse-stuck-queue|<table>|<part>`, severity high for `NO_REPLICA_HAS_PART`, otherwise medium). The text names the table, the part, what it
means and the next step. The same rule now also alarms on replication delay (`replication_delay_seconds`, default 300 s, fingerprint
`component|clickhouse-replication-delay`). Before 2.0.141 the delay was only a line on the Cluster page, computed when somebody opened it; the alert engine never read it.

**Automatic repair of the proven pattern (Enterprise).** `ee/chheal` decides, `internal/api/ch_stuck_ee.go` reads the system tables, takes the locks and
executes. A round runs every `QUBESIGHT_CH_STUCK_HEAL_INTERVAL_SEC` (default 300). A partition is repaired with
`ALTER TABLE t DETACH PARTITION ID '<id>'` followed by `ALTER TABLE t ATTACH PARTITION ID '<id>'` on **one** replica only when **all** of these hold:

1. the entry is `GET_PART` and its exception is `NO_REPLICA_HAS_PART` (code 234);
2. the entry has at least 5 tries and has been stuck for at least `QUBESIGHT_CH_STUCK_HEAL_AFTER_MIN` (default 30; never less than the report threshold);
3. every replica of the table answers, is active, not read-only and has no expired Keeper session;
4. the missing part's block range (`<partition>_<min>_<max>_<level>`) is exactly covered by **active** parts of this replica: they start at `min`, end at `max` and are
   contiguous (a gap in block numbers is refused unless `QUBESIGHT_CH_STUCK_HEAL_ALLOW_BLOCK_GAPS=1`, because aborted or de-duplicated inserts also leave gaps);
5. no part of the partition is already in this replica's `detached/` with no reason prefix (ATTACH would re-attach it as a duplicate);
6. this part was never tried before (one try per part, kept in PostgreSQL `system_settings`, key `ch_stuck_heal`; no migration);
7. the repair runs on the replica this control plane talks to, under the cluster lock `lockCHHeal`, and no backup, cold-tier move, off-site log copy or lifecycle
   job holds its lock (they are taken on the same session, so a crashed holder frees all of them). While another job holds one of them the round waits.

All entries of a partition must qualify (all or nothing). At most three partitions are repaired per round and the round stops at the first one that does not end in
`done`. The active row count of the partition is read before DETACH and after ATTACH: for plain `MergeTree` engines `after >= before`; for engines that merge rows away
(Replacing, Aggregating, Summing, Collapsing, Graphite) `after >= before - 10 %` (`QUBESIGHT_CH_STUCK_HEAL_ROWS_TOLERANCE_PCT`, at most 50). Between the two statements
no part of the partition is active on the replica, so no merge of it can run in that window; a loss smaller than the tolerance cannot be told apart from a merge, and the
other replica keeps its own copies in its `detached/` for inspection.

The state is saved **before** DETACH. If the control plane stops between the statements, or ATTACH fails, the record stays in state `detached`, a high alert with the
exact ATTACH statement is raised, and every following round (even when the automatic repair is switched off) retries only the ATTACH on the replica that ran DETACH. DETACH is
replicated, so while the record is open the partition is invisible on every replica. Every step writes a `[ch-heal]` server log line, a self-audit event
(`ch_stuck_heal_start`, `_done`, `_failed`, `_attach_failed`, `_verify_failed`, `_resumed`) and a health event.

**Switches.** `QUBESIGHT_CH_STUCK_HEAL=0` (or `off`, `false`, `no`, `disabled`) turns the repair off; the finding, the alert and the status text stay. The other
variables above tune it. They are read by the control plane: pass them in a `docker-compose.override.yml`.

**A per-user memory limit with a quiet server (all editions).** ClickHouse code 241 with `(for user)` in the text is the user's memory counter, not the server's. When the
server's `MemoryTracking` is below half of the user limit, the product does not retry with smaller tiers (a counter that has drifted does not recover by
shrinking batches). `chmem.UserMemoryStuckError` is returned with the limit, the server's real memory and the five oldest queries of `system.processes`. The
product never kills a query; the operator decides.

**Not covered.** The repair does not handle a part that exists on some replica but fails to fetch, a corrupted part, `MERGE_PARTS` or mutation entries that fail, nor a
partition whose missing range is not covered on the running replica: those get the finding and the manual steps only.

## PostgreSQL

**Connection:** `POSTGRES_HOST` can take several servers separated by commas (`pg-a,pg-b`; `POSTGRES_PORT` is a single value or a list in the same order). The connection
is made with `target_session_attrs=read-write`: the driver tries in order and connects only to the writable primary. When the primary moves to another node
the configuration does not change. lib/pq supports multiple hosts only in key=value form; DSNs in URL form are converted with `internal/pgdsn.Normalize`.

**Automatic promotion (Patroni 4.1.6; clusters before 2.0.101 use 4.0.4):** the image is `deploy/cluster/patroni/` (the same `postgres:16-alpine` base as the existing install). `entrypoint.sh`
generates `patroni.yml` from the `QS_*` environment variables.
- **Coordination (DCS):** the product's own etcd (3 members; client 12383 https, member 12384). Patroni connects with its own restricted user;
  `failsafe_mode` is on (while the DCS is unreachable the leader stays primary if it sees all members). The user's etcd on `.128` (2379/2380) is not touched.
  - Why not Keeper: with kazoo + a ClickHouse Keeper session, an "xids do not match" error dropped the Patroni leader (2026-10-21, ~8 min outage).
- **REST API:** calls that change things (switchover, restart, settings) require a password. Patroni has no password support for status reads:
  when `tls.patroni_rest_mtls` is on (from the start in a new cluster; `-cluster-patroni-tls` in an old one) **every request** requires a client certificate
  from the cluster CA (`restapi.verify_client: required`); a read without a certificate fails at the TLS handshake.
- **Settings:** `ttl` 20, `loop_wait` 5, `retry_timeout` 5; `synchronous_mode` on, not strict (if the replica goes down the primary keeps writing);
  `pg_rewind` + `wal_log_hints` (the old primary returns as a replica).
- **Replication user:** `qs_replicator`.

## Redpanda

Three brokers, each advertising its own LAN address (`PLAINTEXT://<ip>:29092`, or with Kafka TLS on `INTERNAL://<ip>:29093`, `OUTSIDE://<ip>:9092`, RPC 33145). Replication factor 3 on all topics
(`__consumer_offsets` included). `raw-db-logs` has 6 partitions, `filebeat-db-logs` 3.
- **Replication factor is verified (2.0.102):** the join step verifies the replication increase of the log topics from rpk's per-topic status and from the topic list,
  re-requests any that have not settled every 15 s, and fails if they have not settled in 5 min (`rpk topic alter-config` exits with 0 even when rejected). While all 3 brokers
  are up, a log topic with fewer than 3 replicas is a problem in the Cluster tab and a critical "Platform component" alarm. Delivery guarantee: [INGEST_DELIVERY.md](INGEST_DELIVERY.md).
- **Worker:** `KAFKA_BROKERS` takes a comma-separated list; the reader also consumes partitions added later through `WatchPartitionChanges`.
- **Vector:** `QS_KAFKA_BOOTSTRAP` lists all brokers. If not given it stays `redpanda:29092`. If the local broker goes down while Vector is running the client
  continues with the other brokers it has learned; the list is so that Vector can restart while the local broker is down.
- **Authentication (SASL/SCRAM + ACL):** SCRAM users and ACLs are cluster data; `./install.sh --enable-kafka-auth` on the first node writes them
  once. The passwords are saved (encrypted) to the cluster definition with `control-plane -cluster-spec-kafka`; a node set up with **Add node** gets only the
  environment files: `node.env` (`qs-worker`), `vector.env` (`qs-ingest`), `cp-kafka.env` (the Filebeat user), `kafka-rpk.env` (rpk:
  `qs-admin`; witness included), all 0600. Wizard nodes set up earlier are not updated by themselves. Steps: [KAFKA_AUTH.md](KAFKA_AUTH.md#cluster-enterprise-ha_cluster).

### Redpanda version and the broker upgrade (2.0.141)

New clusters run Redpanda **v26.2.8** (`DefaultRedpandaImage`, `deploy/images.lock`). The version a node runs is its **broker generation** in the cluster definition (`rp_gen`, absent/1 = the 23.2 broker of 2.0.140 and older, 2 = 26.2); "Re-render node files" renders the image of the node's generation, so a node on the old generation is never offered the new image by accident. The command line is the same for both generations.

Moving an existing cluster from 23.2 is a **drain and replace of every broker together** (the witness included; a 23.2 and a 26.2 broker cannot be in one cluster): deliver the image to every node, quiesce intake (stop Vector cleanly, then prove that no external sender can still write: with a virtual IP the address leaves once Vector is stopped everywhere and must stop answering on the Kafka ports, without one the outside Kafka ports (9092 plain, 9093 TLS) of every old broker are republished on 127.0.0.1, one broker at a time, and every new broker starts closed and is opened only after the bootstrap (`resume-input`); everywhere `filebeat-db-logs` must not grow, the last guard for a sender on the node itself; the Filebeat write ACL is never touched, because Filebeat drops events an authorisation error refuses but retries a refused connection), wait until the worker lag is 0 and the partition ends are stable, stop the worker and brokers, rename `redpanda_data` (kept, never deleted), start the lowest-numbered broker as the founding broker (no `--seeds`) and the others after it, run `kafka-auth.sh` with `QS_KAFKA_TOPIC_SHAPE` (partitions and replicas captured from the old cluster), start the worker and Vector. Edge intake is down for a few minutes; no event is lost or duplicated for TCP/TLS/Filebeat senders that retry (plain TCP syslog has no acknowledgement; there is no UDP syslog listener). Rollback is a rename until intake is reopened. Design, no-loss argument and lab procedures: `docs/plans/REDPANDA_UPGRADE_2_0_141.md`; decision code and runner: `cmd/control-plane/internal/rpupgrade`.

## Log intake: virtual IP

The image is `deploy/cluster/keepalived/` (alpine + keepalived). It runs on the host network with `NET_ADMIN`/`NET_BROADCAST`/`NET_RAW`.
- **VRRP unicast:** no multicast needed; the password file is `/srv/qs-keepalived/vrrp.pass` (0600).
- **Health criterion (2.0.141):** `/etc/keepalived/qs_check.sh`, 3 s interval, `fall 2 / rise 2`, `nopreempt`, priorities unchanged. A node is *fit* for the virtual IP when (a) port 5140 of the local Vector accepts and (b) `GET https://<node>:<GUI port>/_qs/ready` returns 200: the control plane behind the front gateway has PostgreSQL metadata and ClickHouse (before 2.0.141 only a TCP connect to the GUI port was made, which stays "open" while the control plane or ClickHouse is down). Port 5140 closed: the node steps down at once (about 6 s). Application not ready: it steps down only after **6 consecutive failed probes** (about 18-21 s, `QS_APP_FALL`) **and only while a fit peer exists** (peer fit = its 5140 accepts and its `/_qs/ready` is 200); once down it counts as fit again after 3 good probes (`QS_APP_RISE`). If no peer is fit (for example both control planes are down) nobody steps down and the IP stays where it is. Details, numbers and the case analysis: `docs/plans/VIP_HEALTH_TRACKING.md`.
- **`nopreempt`:** when the old owner comes back it does not take the IP back; no unnecessary second outage.
- **Sources send to the virtual IP.** Logs sent directly to a node's IP are lost when that node goes down.

### Operator notes: virtual IP health (2.0.141)

- **What moves the IP:** Vector not accepting on this node (fast), or the control plane / ClickHouse / PostgreSQL metadata behind this node's gateway not ready for about 20 s while the other node is fit. What does not: a worker restart (the worker is not part of the check), a control-plane update by Patch Management (blue/green, no gap), a restart shorter than the fall window.
- **Look at it:** `curl -ks -o /dev/null -w '%{http_code}\n' https://<node>:<GUI port>/_qs/ready` (200 = fit, 503 = not ready; no login, the answer is only `ready` / `not ready`); `docker exec qs-keepalived cat /run/qs-check.state` (`fails goods down`); `docker logs qs-keepalived`; `ip addr show <iface>` for who holds the address.
- **Tuning:** `QS_APP_FALL` (default 6), `QS_APP_RISE` (3), `QS_APP_TIMEOUT` (2 s, 1-5) in the keepalived service environment of the node's compose file; recreate the keepalived container to apply (`docker compose up -d keepalived`; do the node that does NOT hold the IP first, recreating the holder moves the IP once).
- **Existing clusters:** a signed patch does NOT update keepalived (the updater only replaces control-plane, worker, ui, snmp-trap, gateway and updater, never infrastructure). Each full node in the cluster definition carries a keepalived generation (`vip_check`: absent/1 = the 2.0.139/2.0.140 definition with `qubesight/keepalived:2`, 2 = the check with `qubesight/keepalived:3`). The renderer renders by that generation, so Re-render node files stays `current` before and after the upgrade and never touches keepalived. Until the action below runs, the old TCP check keeps running (safe, just not application-aware).
- **The upgrade action (2.0.141):** this is the first step of **Update infrastructure** (Cluster -> Access, section below): the screen lists it next to the other services and runs it in order; there is no separate panel any more. The API routes (`GET/POST /api/v1/assurance/cluster/vip-health`, `POST .../vip-health/preview`) stay as the endpoints of the same job (automation can still call them). Preview, admin password, one cluster job at a time (`lockClusterJob`), audit `cluster_vip_health` (alone) or `cluster_infra_update_finished` (in the suite). Preflight refuses (and writes nothing) when a node is unreachable or not fit (5140 accepts and `/_qs/ready` 200), the VIP has no or several holders, other node-file differences are pending (run Re-render first), or no node has the image. The image is copied node to node over SSH from a node that has it (a node's image is trusted only if `qs-keepalived` in it contains `QS_APP_FALL`). Order: nodes without the VIP first (by name), the holder last; each node: image, compose file (or `applyVIP` on an `install.sh` node), recreate only keepalived, wait until it is fit; a node that does not become fit is rolled back to its old definition and the job stops (re-run resumes). The VIP moves once, when the holder is recreated; the job reports the measured seconds without an answer. A single full node needs `confirm_gap` (recreated in place, the VIP is silent for a few seconds; the suite refuses it with the reason). New joins and new clusters start on generation 2 when the image source node has the new image. Design: `docs/plans/KEEPALIVED_UPGRADE_PATH.md`.
- **Manual fallback (only if the action cannot run; every full node, the node WITHOUT the virtual IP first, the holder last; the IP moves once):**
  1. Find the holder: `ip -4 addr show <iface> | grep <virtual IP>` (the node that prints a line holds it).
  2. On the node: put the 2.0.141 files in the install directory, then build the image `docker build -t qubesight/keepalived:3 -f deploy/cluster/keepalived/Containerfile deploy/cluster/keepalived` (or `docker load` it from the 2.0.141 offline bundle).
  3. The node's compose file and the cluster definition of an existing cluster still name `:2`: `docker tag qubesight/keepalived:3 qubesight/keepalived:2`. Check that `docker image inspect --format '{{.Id}}' qubesight/keepalived:2` and `...:3` print the same ID.
  4. Recreate the container: `docker compose up -d --force-recreate keepalived` in the node's compose directory (on an `install.sh` first node: re-run `install.sh` with the virtual IP, which also passes `QS_GUI_PORT`).
  5. Verify: `docker exec qs-keepalived cat /run/qs-check.state` shows `0 <n> 0`, `curl -ks https://<node>:<GUI port>/_qs/ready` prints `ready`, and exactly one node holds the address. Wait until the node is fit again before doing the next one.

### Update infrastructure: the whole infrastructure on an existing cluster (2.0.141)

A signed patch never restarts an infrastructure service on a new version. An installation updated from 2.0.140 keeps the vendor components of 2.0.140 until an administrator runs the cluster action **Update infrastructure** (Cluster -> Access; API `GET /api/v1/admin/infra-update` (list), `POST .../preview`, `POST /api/v1/admin/infra-update` (start), `GET .../summary` (the standing notice); audit `infra_update` and `cluster_infra_update_finished`). While anything is behind, every administrator page shows a strip and the Assurance Center has the item `infra_current`.

- **The list** (answered from the cluster definition, no SSH): virtual-IP health check (keepalived), Keeper, Vector, Redpanda, ClickHouse, Patroni, etcd, MinIO. Each row shows what runs, the target, what the step costs (what is down, for how long, whether it can be undone), the position in the run and the refusals.
- **What the screen starts on a cluster:** every service, in this order: keepalived -> Keeper -> etcd -> Patroni -> Vector -> Redpanda -> MinIO -> ClickHouse (keepalived first so the virtual IP follows a healthy node during the later steps; Keeper before ClickHouse because the ClickHouse gate needs the Keeper quorum; etcd and Patroni early because they are outside the data path, short, and refuse without touching anything when their group is unhealthy, so a problem shows before the long steps; Vector before Redpanda; MinIO after Redpanda and before ClickHouse so the backup taken before the ClickHouse step already goes to the patched store; ClickHouse last, it is the longest and irreversible step). No row is "Not automated" or "Pending". Costs the screen states: **etcd** none expected (a majority stays up; the leader's election takes about a second); **Patroni** the metadata database pauses writes for the seconds of a controlled switchover (replica first, then the leader is handed to an upgraded replica, the old leader last), and the step refuses when the group is not healthy (no leader, lag, timeline mismatch, paused, a scheduled switchover, no synchronous standby, a single member); **Vector** intake does not listen for seconds per node (the virtual-IP holder last); **Redpanda** all brokers, the witness included, are replaced together and edge intake stops for minutes (plain TCP syslog lines in flight at the cut can be lost; there is no UDP syslog listener); **MinIO** the archive store (on the witness, or a separate vault server) is unavailable for 1-3 minutes while the cold-tier round is held, behind an inventory gate (every version, retention, legal hold, sample content, a refused delete) with automatic return to the old image if the gate fails. The signed patch does not carry the Patroni or MinIO images; they reach the nodes by pull or by copy from a node that has them. A single server's local `minio` profile is not on the screen (the installer refreshes it).
- **One run, one lock.** The suite takes the cluster job lock once and keeps it for the whole run; the digest of the confirmed preview (selection + each service's plan) is re-verified under the lock; every irreversible step needs its own confirmation (`redpanda:downtime`, `clickhouse:downtime`, `clickhouse:no_rollback`); before every service and every node step the run proves that it still holds the lock (**fencing**: a lost lock stops the run before the next node is touched); the run stops at the first failure and marks the rest skipped; a new start continues with what is still behind. The run record is the setting `cluster_infra_job` (per-service steps).
- Design, engine, order and why, how a service plugs in: `docs/plans/INFRA_UPGRADE_MECHANISM.md`; the 24.3 to 26.8 analysis: `docs/plans/VENDOR_IMAGES_2_0_141.md` section 4.3; lab procedures for every service: `docs/plans/CLICKHOUSE_UPDATE_LAB_TESTS.md`.

ClickHouse on a cluster (unchanged, the third step):

- **Generation per node and service.** `SpecNode.svc_gen` (cluster definition JSON, no database migration; `vip_check` stays readable) records the definition generation a node runs for a service (absent = 1 = the 2.0.139/2.0.140 definition, 2 = ClickHouse 26.8). The renderer renders the generation each node runs, so **Re-render node files** stays `current` before and after the update and never moves a node. A node that is created on 2.0.141 (first node of a new cluster, a node that joins) starts on the generation the cluster runs; a join into a cluster whose nodes run different generations is refused until the update is finished.
- **Strategy.** The vendor supports two versions side by side only inside one year / two LTS lines (https://clickhouse.com/docs/operations/update). 24.3 to 26.8 is 29 months, so the plan is **all stop**: every node is made ready (replication queue <= 10, no mutation running), the replication queues of every replica are drained (up to 2 minutes, a timeout is only a note, a stuck entry refuses the run before anything is stopped), every node is stopped (`stop -t 180`), then started on the new version one after the other, the first alone, each passing the gate (answers, version line, no read-only table, queue within limit, canary round trip with the product's insert settings) before the next; the node started last stays untouched until the first passed. While a node is gated the nodes after it are still stopped: a `GET_PART` queue entry that fails with `NO_REPLICA_HAS_PART` and whose source is one of those nodes is not counted as stuck (the step detail says "waiting for <node> to come back: N parts"), because only the stopped node holds that part; every other stuck entry fails the gate. After the last node is up a final gate requires the queue of every replica to be free of stuck entries, within the normal wait; otherwise the job fails naming the table, the part and the replica. **A run that stopped half-way is resumed, never undone:** when at least one node answers on the new line and another does not answer and its container is stopped on the old definition (read from the nodes; no record is kept), the next run is a resume plan: no drain, no stop of the stopped nodes, the old version is never started, the nodes already on the new version are gated and recorded first (their gate excuses entries that wait for a stopped node), the stopped nodes then get `Apply`, `Gate`, `Commit` in the usual order and the last of them carries the final gate. A failure leaves the old definition back on the node that failed and does not start it. **The control plane of a node whose ClickHouse is down still starts** (2.0.141, F-CP1): its startup repeats the ClickHouse schema steps in the background until ClickHouse answers (`cmd/control-plane/ch_startup.go`; a real schema error of a reachable ClickHouse still exits), the data endpoints answer 503 meanwhile, the administration surface including this resume works, and `/readyz?scope=serving` (so `/_qs/ready` and the virtual-IP check) says not ready. The job record carries no runner identity: a dead runner's `running` record with a stopped heartbeat (90 s) is closed as interrupted by the first control plane that reads it, and the resume is recognised from the nodes' facts, from any node (a node without the update service forwards to the source node's front door). A node that is down for another reason still blocks. If every node is on the target but a queue still holds a stuck entry (the final gate failed), the check lists it as a finding (table, part, replica) instead of calling the step done. The holder of the virtual IP is first in an all-stop run and last in a rolling one. Rolling is used for a move inside the vendor window.
- **Preflight (refuses, writes nothing).** Node unreachable, ClickHouse not answering, read-only tables, queue above 100 or entries failing repeatedly, a backup / cold-tier / off-site / lifecycle / repair job running (their advisory locks are taken for the run, and `ee/chheal` is kept away), a disaster restore running, free disk below 2 GiB or 10 %, no AVX2 (26.6+ x86 build), other node-file differences pending, image unavailable, missing confirmations (`downtime`, `no_rollback`, and `single_node` for one node). The administrator's own password and the `plan_hash` of the previewed facts are required to start.
- **Ingest hold.** `system_settings` key `infra_maintenance` (lease 10 minutes, renewed while the run lives) pauses the worker's flush and the ClickHouse background jobs (`restoremode.Gate`); events stay in Kafka uncommitted, so nothing is lost; it is released by the last step of every run.
- **Images.** By the locked digest (`deploy/images.lock`): an online node pulls `repo@digest` and the image ID is verified against the lock; an offline node loads an archive (`<dir>/infra-images/*.tar`, single server) or receives the image from another node over SSH (`docker save | load`) and the ID is verified; nothing unverified is started.
- **Rollback rule.** Before the new container started, the old definition (`docker-compose.yml.qs-prev`, `users.xml.qs-prev`, `memory.xml.qs-prev`, or the rendered files) is put back and the old container started when the node was running; after it started the run stops (the vendor does not support a downgrade after the data was opened) and the job says what to do. The run is resumable: nodes already on generation 2 are skipped.
- **Keeper.** Not moved by this action. Pre-2.0.141 definitions have no Keeper image of their own; the action pins the old ClickHouse image as `images.keeper` before it moves `images.clickhouse`, and the existing `-cluster-keeper-upgrade` moves Keeper separately.
- **Single server (any edition).** The same plan, run by the update service on the server (it owns the Docker socket and the install directory): routes `GET /v1/infra`, `POST /v1/infra/preview`, `POST /v1/infra/start` (and, for the local MinIO step, the internal token routes `GET /v1/infra/minio/run`, `POST /v1/infra/minio/swap`, `/rollback`, `/progress`, `/finish`: the update service does the host half, the control plane the gate); the control plane adds the PostgreSQL-side facts and the settings files of the release. See the user guide page "Update infrastructure".

### UI: virtual IP and DNS name

- `https://<virtual IP>:3000` opens the UI on whichever node holds the virtual IP. No redirection to the "primary" node is needed: the UI and API of every full node use the same PostgreSQL (the Patroni leader), and sessions are also kept there (`auth_sessions`); a session does not drop when the IP moves to another node.
- For this the front gateway listens on port 3000 on **all addresses** while the virtual IP is present (`0.0.0.0:3000`); the management API 8085 is only on `127.0.0.1`
  (like the install script's `BIND_ADMIN` default; until 2026-11-10 it was on the node address on a wizard node). API clients on the network use the `/api/v1/*` path on 3000
  (the same control-plane, the same authentication). Cluster jobs (join, update) ask whether the node is ready over SSH, on the node itself, from inside the front gateway container (`nodeGatewayReadyz`); the DR view polls the applications on 3000.
- Certificate: `GATEWAY_TLS_HOSTS` = the node address + the virtual IP (+ `vip.gui_name` in the cluster definition, an optional DNS name). At start-up the front gateway regenerates its **own** self-signed certificate (its own or one the install generated) if it does not cover these names; the old one can be restored. A certificate uploaded by an administrator is not touched: the DNS name or virtual IP must be added to that certificate (Settings -> GUI Certificate).
- DNS: a name -> virtual IP record in the corporate DNS is enough. For links in notifications `QUBESIGHT_PUBLIC_HOST` must be set to that name; and if SSO is used, the return address at the identity provider too.

## In-cluster TLS

The cluster CA (ECDSA P-256, 10 years) is kept in the cluster definition; its private key is encrypted with `GUARDIUM_SECRET_KEY` (within the scope of `-rotate-secret-key`).
Each node is given both a server and a client certificate for its own IP, `127.0.0.1`, the node name and `localhost` (5 years).

| Traffic | Port | Protection |
|---|---|---|
| etcd client (Patroni, control-plane) | 12383 | https + password (no client certificate requested) |
| etcd between members | 12384 | mutual certificate |
| Keeper client (ClickHouse, control-plane) | 9281 | mutual TLS: Keeper requires a client certificate signed by the cluster CA; ClickHouse digest identity (`keeper_acl`) |
| Keeper raft | 9234 | mutual TLS (`tls.keeper_raft_mtls`, Keeper 26.8 image; from the start in a new cluster, `-cluster-keeper-upgrade` in an old one): members present the node certificate from the cluster CA. In the Keeper of the ClickHouse 24.3 image only the server certificate (no client certificate requested) |
| ClickHouse replication traffic | 9010 | https + inter-node password |
| PostgreSQL (applications, replication) | 5432 | TLS (after `-cluster-pg-tls`): the server with the node certificate; applications and replication verify the server with the cluster CA (`verify-ca`) + SCRAM password |
| Patroni REST (control-plane, between members, patronictl) | 8008 | mutual TLS (after `-cluster-patroni-tls`): with PostgreSQL's server certificate; every request, reads included, requires a client certificate from the cluster CA (the control-plane generates it in memory, members present their own certificate under `ctl`); requests that change things also require a password |
| Redpanda between brokers (RPC) | 33145 | mutual TLS (after `-cluster-kafka-tls`): the client certificate must be from the cluster CA |
| Syslog intake (Guardium, other senders) | 6514 | TLS (after `-cluster-ingest-tls`): an intake certificate from the install's root certificate; plain 5140 stays open until `--only` |
| Filebeat Kafka (external) | 9093 (19190+id on the virtual IP) | TLS + SASL/SCRAM (after `-cluster-ingest-tls`); plain 9092 stays open until `--only` |
| Redpanda internal Kafka (worker, control-plane, trap receiver, Vector) | 29093 | TLS (after `-cluster-kafka-tls`; plain text 29092 first): clients verify the broker with the cluster CA and by IP name + SASL/SCRAM |

- **Files:** on a node set up by the wizard, `/opt/qubesight-node/tls/` (Keeper, etcd) and `tls-ch/` (ClickHouse, owner 101).
  Lab: `/srv/qs-tls/`; the Keeper copy `/srv/qs-keeper/data/qs-tls`, the ClickHouse copy `clickhouse_data/qs-tls`.
- **Commands:** `-cluster-tls-init` (CA), `-cluster-tls-issue NAME IP…` (node certificate), `-cluster-tls-etcd CLIENT MEMBER`,
  `-cluster-tls-etcd-peers PORT`, `-cluster-tls-keeper` (converts the definition to TLS Keeper/ClickHouse; new joins are set up accordingly), `-cluster-keeper-acl` (opens the ClickHouse Keeper identity in an old cluster), `-cluster-pg-tls` (PostgreSQL TLS, below), `-cluster-kafka-tls`
  (Redpanda in-cluster TLS, below), `-cluster-patroni-tls` (Patroni REST TLS, client certificate and PostgreSQL hostssl, below),
  `-cluster-keeper-upgrade` (Keeper 26.8 image and raft mutual TLS, below).
- **New cluster:** when moving to the first node all in-cluster traffic is set up with TLS from the start (etcd, Keeper/ClickHouse, PostgreSQL + hostssl, Patroni REST,
  Redpanda RPC and the internal listener). The commands above are for old clusters.
- **External inputs:** syslog 6514 and Filebeat Kafka 9093 use TLS (`-cluster-ingest-tls`, below); plain 5140 and 9092 stay open until the senders have
  switched (`--only` closes them). SNMP trap (162/udp) is a protocol without TLS; it does not change.

### Redpanda (Kafka) in-cluster TLS

- **Scope:** the inter-broker RPC (33145; topic replicas, Raft) uses mutual TLS; the internal listener `INTERNAL` 29093 that applications connect to
  uses TLS (identity through SASL/SCRAM). Previously both were plain text: raw audit data (SQL text included) could be read on the LAN. The external listener
  (`OUTSIDE` 9092, Filebeat) does not change.
- **Certificate:** the node certificate; because Redpanda runs as user 101 its copy is in the `tls-rp/` directory (wizard node
  `/opt/qubesight-node/tls-rp`, install node `<install>/cluster/tls-rp`; owner 101, key 0600; `/qs-tls` in the container). Redpanda
  is opened with `--set redpanda.rpc_server_tls=…` and `--set redpanda.kafka_api_tls=[{"name":"INTERNAL",…}]`.
- **rpk:** the rpk in the container (health check, cluster jobs, the update service's consumer-group probe) connects to the TLS listener with the environment `RPK_BROKERS=127.0.0.1:29093`,
  `RPK_TLS_ENABLED`, `RPK_TLS_CA`. rpk would by itself choose a listener without TLS (tried).
  A separate local listener reachable only from inside the container does not work: on that listener every broker advertises 127.0.0.1, and rpk cannot reach the leader on another
  broker or the consumer-group coordinator.
- **Clients:** the worker, control-plane and trap receiver connect with `QUBESIGHT_KAFKA_TLS_CA` (the cluster CA, base64) (`internal/kafkaauth`).
  Vector connects with `QS_KAFKA_TLS_ENABLED` / `QS_KAFKA_TLS_CA_FILE` (`vector.yaml` -> `sinks.redpanda_out.tls`); librdkafka verifies the IP
  name in the certificate.
- **Turning on (running cluster):** `control-plane -cluster-kafka-tls`. With `--plan` the compose difference of each member can be seen first. The command
  proceeds in this order:
  1. It connects to all members that have brokers (the witness included). If one is unreachable, or the worker/control-plane of the full members is older than 2.0.45, it writes
     nothing. It also writes nothing if the Vector configuration does not carry the new template (the TLS setting); the template arrives at the first sync after the version is installed.
  2. It writes the certificate copy to each broker.
  3. `listen` stage: the brokers restart one by one with TLS RPC and 29093; 29092 stays open for applications. On each broker, 29093
     (reading the cluster info with the cluster CA and SASL) and RPC (handshake with a client certificate, rejection of a connection without a certificate) are checked.
     If a broker does not come up in the target state it is restarted with its old files and the command stops.
  4. `on` stage: applications (worker, trap receiver, Vector, control-plane) switch to 29093; then the brokers restart one by one with 29092 closed,
     and the closing is verified. The control-plane of the node running the command restarts last, after ~20 s.
  5. After each stage `rpk cluster health` must be healthy; the stage is written to the definition (`tls.kafka`). The command can be run again and
     continues from the stage in the definition.
- **Outage:** while RPC is in a mixed state (one broker with TLS, the other without) the two cannot talk; in a three-broker cluster the majority is lost for a few seconds while the second broker
  restarts. In the 3-broker trial a continuously writing client got errors for ~4 s, no data was lost. Vector and
  Filebeat retry.
- **New join:** if on in the definition, the new broker is set up with TLS (`Render`/`RenderSource`; `tls-rp` ownership is given in the setup job).

### PostgreSQL TLS

- **Turning on (running cluster):** `control-plane -cluster-pg-tls`. The command proceeds in this order:
  1. It connects to all full members; if one is unreachable it writes nothing.
  2. It writes to each member the server certificate signed by the cluster CA into Patroni's mounted secret directory (`secrets/patroni/pg-server.{crt,key}`,
     owner 70, 0600; `/s` in the container) and checks that the container can read the file.
  3. It writes `ssl=on` and the file paths into the Patroni shared configuration (`PATCH /config`). It takes effect with a reload; PostgreSQL does not
     restart, the leader does not change.
  4. It checks by opening a TLS connection on each member.
  5. It cuts the replicas' plain-text connection. Because libpq's default is `prefer`, the replica reconnects with TLS; the command verifies this
     with `pg_stat_ssl`.
  6. It writes `tls.postgres` to the definition and re-renders the members' environment and compose files.
     - Applications (control-plane, worker, trap receiver) verify the server with the cluster CA through `QUBESIGHT_PG_TLS_CA` (`verify-ca`;
       `internal/pgdsn`).
     - The Patroni container starts with `PGSSLMODE=verify-ca` the next time it is recreated; replication becomes verified from then on.
     - Applications restart after ~30 s (the same as a membership refresh).

  The command can be run again. It also regenerates the certificate.
- **New join:** if on in the definition, the new node is set up with its certificate and with verifying clients (`Render`/`RenderSource`).
- **Enforcement:** `-cluster-pg-tls` alone also accepts connections without TLS (`pg_hba` `host`); `-cluster-patroni-tls` (below)
  accepts connections from the network only with TLS (`hostssl`).

### External intake TLS (syslog, Filebeat)

- **Inputs:** Vector listens for TLS syslog on 6514 (the RFC 5425 port), and Redpanda opens a TLS external Kafka listener on 9093 (`EXTERNAL`). While there is a virtual
  IP, the brokers advertise `<virtual IP>:19190+id`, and the front gateway of the server carrying the virtual IP forwards that port to the broker's 9093 (the TLS counterpart of plain
  9092 / 1909x). The Kafka identity is still SASL/SCRAM; the intake source allow list is also applied on the TLS input.
- **Certificate:** from the install's root certificate (Settings -> GUI Certificate; unauthenticated `GET /api/v1/tls/ca.crt`) an intake
  certificate for each node: the node address, the virtual IP, the DNS name of the virtual IP; 5 years (there is no 397-day limit because it is not presented to a browser). Senders
  trust the root; as long as the root does not change nothing is done on the sender when the certificate is renewed. Files: Redpanda `tls-rp/ingest.{crt,key}` (owner
  101), Vector `pipeline/vector/ingest-tls/server.{crt,key}`.
- **Senders:**
  - Guardium (every collector and aggregator): `store remotelog add encrypted daemon.all <virtual IP>:6514 tcp`, and when asked the root certificate
    (PEM) is pasted (`/etc/pki/rsyslog/ca.pem`). Guardium 9.1+; verify the syntax for your version in the Guardium documentation.
  - Filebeat: the sample configuration on the Filebeat page gives the TLS address and the `ssl.certificate_authorities` line; the root certificate
    is downloaded as `/etc/filebeat/qubesight-ca.crt`.
- **Turning on (running cluster):** `control-plane -cluster-ingest-tls` (`--plan` first). In-cluster Kafka TLS must be on.
  1. It connects to all members that have brokers.
  2. It writes the intake certificates.
  3. It restarts the brokers one by one with 9093 and checks each with the root certificate.
  4. It writes the stage (`tls.ingest: on`) to the definition. The control-plane of each node regenerates the Vector configuration at sync (`i=on` in the
     marker). Vector (the 6514 publication) and the front gateway (1919x) are recreated, and 6514 is checked.
  Plain inputs stay open.
- **Closing the plain inputs:** after all senders have moved to TLS, `control-plane -cluster-ingest-tls --only`.
  - Redpanda's 9092 listener and the 1909x forwards are removed.
  - Vector's 5140 stays open for QubeSight's own internal forwarding (the SNMP listener, reprocessing; `QSINT` prefix). A plain line coming from the network
    is rejected and counted as a rejected source in Ingest Sources.
  - A sender that has not moved to TLS loses logs from this moment on.
- **New cluster:** if the root certificate exists it is set up at the `on` stage.
- **Single server:** not yet; this section is specific to the cluster.
- **Trial (Vector 0.38, `only` configuration, Kafka output turned into a file):**
  - A plain line from the network was rejected and summarized.
  - An internal forward (QSINT) line passed.
  - A TLS line passed (`qs_via=tls`).

### Patroni REST TLS and PostgreSQL hostssl

- **Scope:** the Patroni REST API (8008) is https; the certificate is PostgreSQL's server certificate (`/s/pg-server.{crt,key}`). Patroni
  writes the members' address to the DCS with its scheme (`api_url https://…`); members connect to one another with that address, and patronictl verifies with the cluster CA
  (`ctl.cacert`). When `tls.patroni_rest_mtls` is on, REST requires a client certificate from the cluster CA on every request, reads included
  (`QS_REST_VERIFY_CLIENT=required` -> `restapi.verify_client`, `restapi.cafile`); the member's own certificate is also
  given as `ctl.certfile/keyfile` (Patroni's inter-member requests: handover, failsafe, the leader race), and the container's health check asks with `curl --cert`. PostgreSQL connections from the network are accepted only with TLS
  (`hostssl`; a client without TLS gets `no pg_hba.conf entry … no encryption`). The container's own loopback address (127.0.0.1) and local socket
  do not change.
- **Entry script:** the options are in Patroni's entry script (`deploy/cluster/patroni/entrypoint.sh`: `QS_REST_CERTFILE/KEYFILE/CAFILE`,
  `QS_PG_HBA_HOSTSSL=1`, `QS_PG_SSL_*` local ssl parameters). The copy of the script that comes with the control-plane version is mounted into the container
  (wizard node `config/patroni/qs-patroni`, install node `cluster/patroni/qs-patroni`): the image is not rebuilt and not
  transferred to the nodes. If the compose file mounts the script, the script file is written together with the compose file (otherwise Docker would create a directory at that path).
- **Clients:** the control-plane's Patroni client verifies https addresses with the cluster CA (`QUBESIGHT_PG_TLS_CA`) and, if the server asks, presents the client certificate
  generated in memory from the cluster CA (the same as the Keeper probe's); the definition is read from PostgreSQL once a minute.
  The "is the cluster up" probe on return from a backup (`PatroniAliveFor`) generates the certificate from the cluster CA in the backup (the key is decrypted with the
  `GUARDIUM_SECRET_KEY` of the server that took the backup). If the port is open but the status cannot be read, the cluster **counts as up**: a wrong "down" decision would make the server
  the first node that opens a second cluster from the backup; with a wrong "up" decision "return in place" is tried, and if the cluster is really down that step visibly fails. If the http address in the environment
  fails at connection level the request is repeated with https (while members switch one by one); a request carrying credentials is tried with https first, so
  the password does not go in plain text to a member that has switched to TLS. It never steps down from https to http.
- **Turning on (running cluster):** `control-plane -cluster-patroni-tls` (compose difference with `--plan` first). PostgreSQL TLS must be turned on first.
  1. It connects to all full members. If any member has a client connected from the network without TLS (`pg_stat_ssl`) it lists them and stops.
  2. The replicas first, then the leader is recreated (the script, REST TLS and hostssl environment). The leader is first handed over to a replica that has already switched to TLS
     (an authenticated `POST /switchover`, over https only). For each member it checks the https health (with a client certificate), that a read without a certificate is
     rejected, that plain-text REST is closed, hostssl in `pg_hba_file_rules`, and that replication flows. The control-plane of all nodes must first
     be on this version (the version that presents the client certificate).
  3. `tls.patroni_rest`, `tls.patroni_rest_mtls` and `tls.pg_hostssl` are written to the definition; it checks that connecting without TLS from the network is refused on each member; the applications'
     Patroni addresses become https (after ~30 s).
- **Outage:** a replica restart does not stop writes; handing over the leader stops writes for a few seconds.
- **Trial (2 Patroni + 1 etcd on a separate network on .183, Patroni 4.0.4):** in a mixed state (one member https, the other http) the cluster worked, replication flowed with TLS;
  the leader was handed over with credentials over https; when the leader was killed the replica became leader in ~24 s (ttl 20), and the old leader returned as a synchronous replica.

### Keeper access control (SEC-02 #18)

- **Client certificate:** the Keeper `openSSL` server section has `verificationMode strict` (+ `RejectCertificateHandler`): 9281 can be reached only with a certificate signed by the cluster
  CA; a client without a certificate fails with `certificate required`, a client from another CA with `unknown ca`.
  ClickHouse presents the node certificate (the `openSSL` client section); the control-plane's probe (`srvr`) generates a 24-hour client certificate in memory from the cluster CA
  (CN `qubesight-control-plane-<node>`). ClickHouse's own server side (https between replicas) did not change.
- **Raft (9234):** opened with the same setting. The raft server of ClickHouse 24.3 does not request a client certificate (an `openssl s_client` handshake without a certificate and
  with another CA passes), and NuRaft's accept loop has a bug: a client that connects and immediately sends RST (a port scan)
  **permanently** stops the raft listener with `asio worker thread got exception: remote_endpoint …`; since established connections continue the cluster
  looks healthy, but if a connection drops that member cannot be reconnected (lab: from 2026-11-02 to 11-09 on .10 and .183; the listener's accept
  queue is full, `ss -tln` Recv-Q > 0). Both are fixed in ClickHouse Keeper 26.8 LTS (raft applies the `openSSL.server` setting; the accept
  loop re-listens first). For this reason Keeper runs with a separate image from the ClickHouse server (`images.keeper`,
  `docker.io/clickhouse/clickhouse-keeper:26.8.65.19`; the client protocol is compatible, ClickHouse 24.3 does not change). A new cluster is set up this way from the start.
- **Keeper upgrade (running cluster):** `control-plane -cluster-keeper-upgrade [--image REF] [--plan]`. It connects to all Keeper members;
  the majority must be healthy (a single leader, the leader's synchronized follower is member 1). The image is pulled on each member (if it cannot be pulled it is transferred from a member that has it).
  Intermediate step: members are recreated one by one (followers first, the leader last) with the new image and server verification `relaxed` (a member of the old version
  presents no certificate in raft; a new `strict` member would reject it). Then all are restarted one by one with `strict`. After each step the majority
  is awaited; at the end it is checked that each member's raft port rejects a connection without a certificate and handshakes with a certificate from the cluster CA, and `images.keeper` + `tls.keeper_raft_mtls`
  is written to the definition. While the intermediate step lasts, 9281 does not require a client certificate either (the ACL continues).
  Trial (3 Keepers + ClickHouse 24.3 on a separate network on .183, 2026-11-09): ReplicatedMergeTree writes continued through 24.3 -> 26.8 relaxed -> strict;
  26.8 strict rejected certificate-less raft with `certificate required` and another CA with `unknown ca`; after 500 RST connections the listener
  kept working (in 24.3 it stopped on the first attempt). A mix of a 24.3 leader + a 26.8 strict follower does not work (the follower cannot sync): hence the intermediate step.
- **Digest identity (`keeper_acl`):** if on in the definition, ClickHouse connects with `<zookeeper><identity>qubesight:…</identity>`; the ACL of every Keeper
  record it creates allows only this identity (a client that has a certificate but no identity gets `Not authenticated`). The identity is derived from the cluster secret
  (the inter-node password), is not in `.env`, and is the same on all nodes. It is on from the start in a new cluster.
- **A half migration stops replication:** a ClickHouse without the identity cannot reach the records of an identity cluster at all (the first step of the session fails). Therefore
  in an old cluster the identity is turned on for all full members together with one command: `control-plane -cluster-keeper-acl` (it connects to all members first; if one is
  unreachable it writes nothing; if the write fails in the middle it rolls back what was written, including the failed member; `qs-cluster.xml` is written in place, ClickHouse
  re-reads it itself in a few seconds, no restart needed). The content first goes to a temporary file in the same directory and is copied to the target only when
  it has fully arrived. Before and after writing it checks on each member that the running ClickHouse sees the file on disk (MD5): if the file was written via a temporary file + mv the container sees the deleted old file and never reads the identity (lab, 2026-10-28); in that case the file's group is set to 101 and ClickHouse is restarted once, and if it still does not see it the command errors. The command holds the cluster job lock (it does not run while setup/removal/update is in progress) and works only on a cluster with Keeper TLS
  (after `-cluster-tls-keeper`) and with the inter-node password filled in. The ACL of existing records does not change (the client certificate protects them).
- **Version rollback:** if you go back to an older version on a cluster with `keeper_acl`, cluster membership must not be changed: the old version does not know the identity, and the
  `qs-cluster.xml` it re-renders has no identity, so when that node's ClickHouse restarts it cannot reach Keeper.
- **Client certificate requirement on an old cluster:** the Keeper setting is rewritten only on a membership change; to apply it immediately use
  `control-plane -cluster-orphans --remove` (the Keeper setting looks different from the definition and is written to all members), then the Keepers are restarted **one by one**
  (`openSSL` is read only at start; after each step 3/3 and `system.replicas` read-only 0 are checked). All control-planes must first be on this version (the old probe
  connects without a certificate and shows Keeper as down).
- **Manual inspection:** `clickhouse keeper-client` now requires a client certificate; the keeper-client of 24.3 cannot read `<identity>`, and records with an identity are
  read through `system.zookeeper` (with ClickHouse's identity).

### Moving a live cluster to TLS (done in the lab on 2026-10-21)

Order matters; after each step Keeper 3/3 and `system.replicas` read-only 0 are checked.
1. **Keeper client TLS:** `tcp_port_secure` 9281 is added to each member (9181 stays open), and the members restart one by one.
2. **ClickHouse -> Keeper TLS:** on each node the `openSSL` block + Keeper `9281`/`secure`; that node's worker is stopped and ClickHouse restarted.
3. **Replication traffic https:** `interserver_https_port` 9010 + **`interserver_https_host`** (without it the replica advertises the container name, and part fetching stops with a DNS
   error). ClickHouse does not allow mixed schemes ("Interserver schemes are different"): when the first node switches replication stops, when the last node
   switches the queue drains by itself. No data is lost, lag accumulates; the nodes must be switched one after another.
4. **Raft TLS:** `<secure>true</secure>` on all Keepers at the same time; the two workers are stopped, the three Keepers restart together (lab: ~16 s).
5. **Plain ports are closed:** `QUBESIGHT_KEEPER_NODES` to `:9281`, `-cluster-tls-keeper`, the control-planes are recreated, then `<tcp_port>9181</tcp_port>` is removed from each
   Keeper one by one.

## Archive on the witness node (2.0.140)

If the cluster works with a product-managed archive (local MinIO), MinIO can be moved to the witness node; the witness becomes **both witness and archive** (on the map a "Witness + Archive" badge, a MinIO box in the witness's frame, reachability to the `:9400` endpoint from each full node as colored edges). When a new witness is added, "Place the archive on this node" is ticked by default (never asked if the archive is on the company's S3). If the disk is insufficient it warns, it does not block; it blocks only if today's archive does not fit. A single-copy warning and an SFTP recommendation are shown. A witness cannot be removed from the cluster while it hosts the archive. Details and the move procedure: [IMMUTABLE_ARCHIVE.md](IMMUTABLE_ARCHIVE.md).
*English: the witness can also host the product-managed archive ("Witness + Archive"); the add-node wizard ticks "Place the archive on this node" by default, warns about disk size and the single copy, and a witness that hosts the archive cannot be detached. Your company's own S3 remains the first choice.*

## Scheduled jobs

The control-plane runs on every node. Jobs that would do harm if run in two copies at the same time run as a single copy through one PostgreSQL session lock per job (`clusterTryLock`):
- Dash rollup, the alarm engine, SNMP health, ignore-duration jobs: were already locked before.
- **Newly added:**
  - Scheduled backup and rehearsal.
  - Disk protection and retention: if two copies ran at the same time they could delete an extra month.
  - Audit record forwarding (SIEM): the same record could be sent twice.
  - The Guardium health report round.

If the session holding the lock drops, the lock is released by the server itself and another copy takes over.

These locks are useful on a single server today as well: during a patch two control-plane copies run together for a short time.

## Lab status (2026-10-20)

| Step | Status |
|---|---|
| Keeper cluster | **Running.** `qs-keeper` containers, 9181/9234 on the host network, data in `/srv/qs-keeper`. Nodes: `.10` (id 1), `.183` (id 2), `.128` (id 3, witness). At first setup the leader was `.183`, and the two followers synced. |
| `.128` (witness) | Keeper only. The user's own PostgreSQL 17, MinIO and etcd services run on this machine; they were not touched. |
| Cluster setting on the lab ClickHouse | **Done:** the container was recreated with the cluster setting (~12 s outage, counts the same). The old container is kept under the name `qubesight_clickhouse_pre_cluster` for rollback. |
| Conversion of the lab tables | **Done:** 133 tables / 94.7 million rows, 22.5 s. Writers were stopped and restarted, no event loss. |
| `.183` joining | **Done:** 134 replicated tables, queue 0, event counts the same on both nodes. |
| PostgreSQL (Patroni) | **Running.** `lab10` (`.10:5432`, API 8008) and `dr183` (`.183:15432`, API 18008). The old containers are kept under the names `*_pre_patroni` / `*_pre_cluster`. Application DSNs are in key=value form with two servers. |
| Redpanda | **Running.** Node 0 `.10`, 1 `.183`, 2 `.128` (`qs-redpanda`, data in `/srv/qs-redpanda`). |
| `.183` applications | **Running.** Built from HEAD; control-plane, worker, UI connected to the cluster. UI `https://192.0.2.183:3000`. |
| Virtual IP | **Running.** `192.0.2.200`, `.10` (`eth0`, priority 150) and `.183` (`ens160`, priority 100). |

**Found when `.183` joined:**
- **Column order difference:** in the old install, columns added later are at the end of the table; in the new install they are in the middle.
- **Engine setting difference:** for example `filebeat_integrations` was created as `ReplacingMergeTree(created_at)` in the new install.
- **Behavior:** ClickHouse does not accept different definitions in the same replication group. The tool stopped safely on both.
- **Solution:** the first node writes the exact definition of every table into the replicated `qs_cluster_schema` table (at the end of `-cluster-ch-convert`, or `-cluster-ch-publish`). A joining node sets up the tables with this definition and also creates those that are in the cluster but not on itself.

### Lab: recreating ClickHouse with the cluster setting (done; for other installs)

The preparation was done on the server:
- `/root/qs-ch-inspect-pre-cluster.json`: the configuration of the existing container (0600).
- `/root/qs-ch-mkrun.py`: produces from this configuration exactly the same `podman run` command; only the cluster settings file, port 9009 and the file limit are added.
- The settings file carries the same inter-node credential as `.183`'s file. Claude copies this file to the server or gives it to you.

The old container is not deleted, it is renamed. The data directory is the same.

```bash
ssh root@<node-1 address>
install -d -m 0755 /srv/qs-clickhouse && install -m 0640 -o root -g 101 /tmp/qs-ch-cluster.xml /srv/qs-clickhouse/cluster.xml
python3 /root/qs-ch-mkrun.py /root/qs-ch-inspect-pre-cluster.json > /root/qs-ch-run.sh
podman stop -t 60 qubesight_clickhouse && podman rename qubesight_clickhouse qubesight_clickhouse_pre_cluster
bash /root/qs-ch-run.sh
```

Rollback: `podman stop qubesight_clickhouse && podman rm qubesight_clickhouse && podman rename qubesight_clickhouse_pre_cluster qubesight_clickhouse && podman start qubesight_clickhouse`.

## UI: the Cluster tab and "Add cluster node"

**Where:** Platform -> System and cluster -> **Cluster** (`/system?tab=cluster`; with the `ha_cluster` and disaster recovery capability, visible to the administrator and the auditor). The Status tab also holds a one-line health summary of the cluster.

**Live status (`GET /api/v1/assurance/cluster/status`, administrator and auditor):** probed at that moment every 15 seconds, nothing is stored.
- ClickHouse: the `system.replicas` summary and the replicas' activity.
- Keeper: `srvr` on each node (leader/follower); if the definition uses TLS, to 9281 with a client certificate generated from the cluster CA.
- etcd: members and health.
- Patroni: REST `/cluster` (leader, replicas, lag).
- Redpanda: broker metadata; partitions without a leader and with missing replicas.
- Virtual IP: a TCP attempt to the log port.
- Endpoints come from the environment: `QUBESIGHT_KEEPER_NODES`, `QUBESIGHT_PATRONI_API`, `KAFKA_BROKERS`, `QUBESIGHT_INGEST_VIP`, `QUBESIGHT_NODE_NAME`.

**Add cluster node (administrator only):**
1. **Server:** name, IP, SSH port, user, role (full node / witness).
2. **Host key:** the server's SSH host key is read before authentication. The user verifies the fingerprint on the server's console (the `ssh-keygen -lf …` command is shown) and confirms; the fingerprint is **pinned**. If it does not match the password is never sent.
3. **Password (once):** the product's ed25519 public key is added to `authorized_keys` (through standard input, not the command line; it is not added if already there). Then it reconnects **with the key only** and verifies. The password is not stored, not logged, and does not enter the audit record.
4. **Pre-check (read-only):** operating system, CPU, memory, free disk, Docker/Podman, whether the required ports are free, clock skew and reachability of the existing nodes (ports from the cluster definition: Keeper 9281/9234, ClickHouse 9010, Redpanda 33145, etcd 12383/12384). Thresholds vary by role.

- **The product's SSH identity:** in PostgreSQL (`system_settings.cluster_ssh`) encrypted with `GUARDIUM_SECRET_KEY`. Every control-plane in the cluster uses the same identity; `-rotate-secret-key` re-encrypts this location too.
- **Record:** the `cluster_nodes` table (migration 026).
- **Removal:** the node is removed from the list. If requested (on by default) the product's key is taken back from the server; other `authorized_keys` lines are not touched.
- **Join the cluster (re-authentication with the administrator password):** connect -> plan -> images (`save | load` from the source node) -> files (compose,
  settings, certificates) -> etcd membership -> Keeper membership -> ClickHouse replica (`--discard-local`) -> Patroni replica -> Redpanda broker ->
  applications -> virtual IP (asked at the first join if there is none in the cluster) -> record. The job is followed step by step in `cluster_nodes.job`; one job at a time.
  - **Front gateway before the broker (2.0.4):** the new broker advertises itself as `<virtual IP>:<19090 + broker number>`. Before the broker starts, the front gateway of every
    full member is reopened with this port (`gateway` only); previously the forwarding was opened at the end of the join, and on a rejoin VIP:19094
    stayed unresponsive for ~68 s. A member that cannot be opened is written to the step's detail and does not stop the join.
  - **Old replica records:** when a node returns in place, its Keeper records are deleted; also the records of tables opened only on that node (with no counterpart on this server)
    (`SYSTEM DROP REPLICA … FROM ZKPATH`; if it was the last replica the path is removed entirely). Removal from the cluster does the same.
    Conservative (2.0.4 review): this server's own replica name is refused; the decision is made if the replica is not active in four consecutive reads within ~30 s
    (if it is seen active once, no record is touched and the join continues); the record of a table that sits in the node's own ClickHouse is not deleted;
    a record that is the only copy of the data is deleted only if it is known that the table does not exist on the node (it was deleted and rebuilt), and on removal from the cluster
    (the node is down) it is left and written to the job's detail.
  - **At the end** the node information (operating system, memory, disk, ports, pre-check) is read again.
  - **Job history:** when a new job starts the previous job is moved to `cluster_nodes.job_history` (newest first, at most 20; migration 041). If a job still
    shows as "running" it was interrupted and is stored as "interrupted". The node list API (`job_history`) and the node detail
    show "Previous jobs". The owner of jobs the product starts itself (restore from backup, automatic update) is `system` in the job and the audit record.
- **Remove from the cluster:** in the same order reversed (virtual IP, applications, Patroni, ClickHouse, etcd, Redpanda `decommission`, the Keeper slot is emptied).
  The components on the server are stopped (`compose down`); the data directories stay in place. The etcd and Redpanda data is cleaned on rejoin
  (a new member/broker number is not opened with old data).
  The last step (`wipe`, SEC-05 #5): the files on the node that carry secrets (`node.env`, the other `.env`s, `secrets/`, `tls*/`, `vector.yaml`,
  `ch-cluster.xml`) are deleted, and at the very end the product's SSH key is removed from the node's `authorized_keys`. Anything that could not be deleted is written in the step's detail.
- **What removal does NOT do: secret rotation.** The cluster's shared secrets (the PostgreSQL superuser/replication/application passwords, the etcd and Patroni
  REST passwords, the Kafka SASL passwords, the internal API token, the ClickHouse in-cluster password, the VRRP password, the secret key and the MFA key) and
  the node's 5-year cluster certificate stay the same on the remaining nodes; the product cannot rotate them. If the removed server has been compromised, or if the secrets may have been
  copied before they were deleted, the remaining nodes can be connected to with these secrets. The most critical chain is the live PostgreSQL: the cluster's SSH
  private key and the CA key are kept there encrypted, and the encryption key (`GUARDIUM_SECRET_KEY`) was in the node's `node.env`.
  When removing a server that is suspected of being compromised or is not trusted:
  1. Right after removal, block that server's address at the network level on the remaining cluster nodes (server firewall, a security
     group in the cloud). The ports to block are visible on the edges in Cluster -> Map (PostgreSQL, Patroni REST, etcd, Keeper, Kafka, ClickHouse in-cluster).
     The product does not generate firewall rules.
  2. If the server leaves service entirely, also delete the data directory (`/srv/qubesight-node`; it contains the PostgreSQL and ClickHouse replicas) or destroy the
     disk.
  3. Do not change the secrets by hand: the cluster's definition (encrypted in PostgreSQL) holds the old values; a password changed by hand causes a mismatch between nodes at the next join,
     update or re-render.
  A supported "Rotate cluster secrets" job is recorded as an open job (below); because each secret has to be changed on the nodes in turn and needs a restart
  (if etcd access is cut the PostgreSQL leader may step down; the Filebeat password is also written on the customer's servers) it will not be added
  without being tried on the lab cluster.

**Verification (2026-10-21):**
- **Unit/integration:** an in-process SSH server (a real `sh`).
  - The key is added once; other lines are preserved; file permission 0600.
  - The password is not sent on a wrong fingerprint; rollback works.
  - A malformed peer address does not enter the script.
- **API (real PostgreSQL):** the password is not in `audit_events`, `cluster_nodes` or `system_settings`; the audit has failed and successful records.
- **Real OpenSSH (Alpine sshd):**
  - Exactly 1 login with the password, later ones with the key.
  - The password left no trace in the log/PG/CH; the pre-check is right (no Docker -> not suitable).
  - On deletion the key was removed.
- **Browser:** with `ui/scripts/cluster-wizard-smoke.cjs`, add -> list -> delete by taking back the key, passed from start to end.
- **Pre-check script on real servers:** `.128` (AlmaLinux 9.8) and `.183` (Ubuntu 22.04) were parsed correctly.
- **Bugs found and fixed:**
  - On a system without `/etc/os-release` the `.` command stopped the script.
  - The `system.replicas` UInt8 columns could not be read.

## UI: the Map tab — the live cluster map

**Where:** Platform -> System and cluster -> **Map** (`/system?tab=map`). The DR topology form is in Data and Backup -> the DR tab.

**Endpoint:** `GET /api/v1/assurance/cluster/map` (administrator and auditor; `ha_cluster`). The response is shared for 8 s, the UI refreshes every 10 s.
- **Per server** (registered nodes, a single read-only session with the product's SSH identity): the state and published ports of the product containers
  (only `qubesight*`/`qslab*`/`qs-*` names), whether the virtual IP is on that server, the log senders connected to Vector over TCP (those coming through the container network
  gateway, that is the server itself and the keepalived health check, are not counted), the rows ClickHouse wrote locally and pulled from
  replicas in the last 60 s, the replication queue.
- **Cluster level:** Redpanda events/s (the offset difference between two measurements; "measuring" on the first request), the worker consumer group (the container id in the client id
  -> server), the Keeper/etcd/Patroni status.
- **A server that is not registered (the witness):** no container state; components from probes.
- **A server without SSH (e.g. a dead node):** the component state comes from the cluster probes. Keeper and etcd are probed; if the broker is not in the Redpanda metadata,
  if the PostgreSQL member is not in the Patroni list or is not streaming, or if the ClickHouse replica is not active, it counts as "not running".
- **Reachability and last seen (2.0.4):** derived for each node from the component state (`nodes[].reach`). The "In the cluster" column of the cluster nodes table
  shows it:
  - **unreachable** (red): no SSH and no component answers the cluster probe; or none of the core components with a known state
    (Keeper, etcd, Redpanda, ClickHouse, PostgreSQL) is running. Next to it the reason (components not running, the SSH error) and the last seen time.
  - **partial** (yellow): some components are not running, or only SSH is missing. No extra marker on a healthy node.
  - On the witness only Keeper, etcd and the broker count. It is not shown during an ongoing join/update job (components restart on purpose).
  - The last seen time is in `cluster_nodes.last_seen_at` (migration 042; it stays even if the control-plane restarts). It is written when the node is found healthy or partially
    working (at most every 30 s, it does not go backward). Every control-plane builds the map every two minutes even when nobody is looking;
    the last seen time is at most that old.
  - The table silently refreshes the map every 30 s: the previous result stays in place. While the first read is running a "…" appears in the row.
- **Deliberately not done:** whether a log arrived at the virtual IP or at the node IP cannot be told apart on the server carrying the virtual IP (Vector is on a bridge network,
  and on .183 the connection-tracking table cannot be read); a connection arriving at the server that does not carry it is shown as "direct" with a warning.
- **Changing ports:** ports come from the cluster definition; in this version only the virtual IP can be changed from the UI.

**External connections (the top row of the map):**

| Path | Direction, port | Receiver/connector | Then |
|---|---|---|---|
| Guardium SNMP trap | incoming UDP 162 (`smtp_settings.snmp_port`); the target in Guardium is `public_host` | worker (lab: a single worker), `snmp-trap` on an added node | Vector 5140 -> `raw-db-logs` |
| Guardium REST | outgoing HTTPS 8443 | worker (a single worker per round, with a lock) | health/report tables |
| Guardium SNMP health | outgoing UDP 161 | control-plane (single, with a lock) | `guardium_snmp_health_history` |
| Azure Event Hubs | outgoing Kafka/TLS (mostly 9093) | worker (consumer group) | directly `global_db_activity_logs` |
| AWS Kinesis | outgoing HTTPS 443 | worker (each shard on a single worker with a PostgreSQL session lock) | directly `global_db_activity_logs` |
| Filebeat | incoming Kafka 9092 (Redpanda external listener) | Redpanda | `filebeat-db-logs` -> worker |
| Guardium archive | outgoing SSH 22 / SMB 445 | worker (restore MySQL on every full node; scheduling once a day with atomic claiming) | restore MySQL 3306 -> ClickHouse |

Event counts are for the last hour, by event time (the `source` column: `eventhub:<name>`, `kinesis:<name>`, `filebeat:…`; the rest is the Vector path).
Warnings: if the Guardium trap target is not the virtual IP; if no server listens on the trap port; if the archive restore is on a single server.

## Patch distribution (2026-10-22)

System and cluster -> Update (patch management) updates only the source node (the one where the update service runs). Every two minutes the control-plane on the source node:
1. syncs the application images and the version in the cluster definition with the update service's `/v1/state` response;
2. updates wizard nodes that run a different version one after another with the "Update" job: missing images are transferred from the source, the worker -> trap
   receiver -> control-plane -> UI -> front gateway restart one by one; a service that does not come up healthy returns to its old image; at the end `readyz`.
The job owner is "system", and the audit record is `cluster_node_update_auto`. A node that failed on the same target is not retried for an hour.
The comparison also looks at the **running containers** together with the compose file (2.0.4): if the control-plane running the job restarts
mid-job (e.g. its own patch), the file may show the new image while the container runs the old image or stays stopped; the next round sees this
and reopens the service. A service that does not come up healthy returns to the old image the container was running. Containers are found not by name but by the compose label
(`com.docker.compose.project`/`.service`, `io.podman.compose.project` in podman-compose): docker-compose v1 and old podman-compose
names are `qubesight-node_<service>_1`, and a recreated/scaled container is `-2`; looking only at the v2 name would make every service look "missing" and the job
rerun every two minutes. If no application container is found only the compose file is looked at; if the same difference
persists after the job has finished, the node is not retried for an hour (2.0.4 review). The
Update button in the Cluster tab does the same without waiting. The version of the database/coordination services is not within the scope of this job.
Verified in the lab: ~1.5 min after the 2.0.41 patch node-2 updated itself (control-plane, UI, front gateway), the job succeeded, ready.

**Regenerating node files (2.0.139).** An update changes only the image; the compose changes of the new version (e.g. the worker's mounts of server
resources) reach wizard nodes through the *Regenerate node files* job in the Cluster tab: the preview shows per node what will
restart, only the application services are recreated one by one, and the job refuses if the definition of a data service has changed.
For the first node (set up with the install script) the job gives commands; `install.sh --recreate` is not safe there. Details:
CLUSTER_RERENDER.md.

## Single-run jobs in the cluster and node parity (2026-10-22)

- **Kinesis:** a PostgreSQL session lock per shard (on a dedicated connection). If the connection drops, reading stops; when the owner goes down the waiting
  worker takes over and continues from the shared checkpoint. Test: two readers never overlapped, and a takeover happened when the session was forcibly cut.
- **Guardium device/S-TAP health (worker, once a minute):** a round lock; if PostgreSQL is unreachable the round is still run.
- **Cold tier (transfer to the locked store, merge, verification):** a single worker runs it with a cluster lock. Each worker writes a heartbeat and the round result
  to its own node record. The Immutable Archive screen shows every node and who ran the round (see IMMUTABLE_ARCHIVE.md).
- **Archive scheduling:** the built-in scheduler and the separate `scheduler` service use the same atomic claim (`scheduled_jobs`
  conditional UPDATE); an environment is processed once a day.
- **What is carried from the source node to an added node:** the restore MySQL (a node-specific password, the volume is reset at join), the etcd image (offline
  install), the front gateway's certificate management (Settings -> GUI Certificate works on every node). Guardium certificate trust is in PostgreSQL
  (`system_settings 'guardium_tls'`): all nodes read from the same database, `node.env` does not carry it.
- **Tokens:** the front gateway's administrator and certificate tokens are in the 0600 `gateway.env` / `cp-gateway.env` files (compose is 0644).
- **Ports published on all addresses:** 5140, 162/udp, 9092; traffic is accepted while the virtual IP is on that node.
- **keepalived peers:** after a join the peer list of the existing nodes is refreshed (the owner of the virtual IP last; the address moves
  once for a few seconds). VRRP does not run on a single node; the address is added directly (see INSTALL.md, `--vip`).

**Virtual IP and trap (2026-10-21 fix):** on a node set up by the wizard, Vector was published only on the node address; when the virtual IP
moved to that node, logs would be rejected. Now 5140 and 162/udp are published on all addresses and every full node has a trap receiver. Verified in the lab by moving
the virtual IP to node-2 and back: in three rounds the syslog and trap sent to the virtual IP are present in both replicas.

**Topology is automatic:** if there is no saved topology, or its source is `cluster`, the region/placement/replication is derived from the cluster definition and saved when it changes
(first setup, every join/removal). Recovery targets are preserved. "Edit manually" clears the source and freezes the topology.

## Node crash test (2026-10-21, lab)

**Virtual IP:** Vector was stopped on `.10`. The IP moved to `.183` within ~6 s. A test log sent to the virtual IP in the meantime reached ClickHouse (on both nodes).
When Vector was brought back the IP stayed on `.183` (`nopreempt`).

**Full back-end crash:** `/root/failover-test.sh` ran independently on the server and at the end brought the services back in every case.
- **Scope:** on `.10` the control-plane, scheduler, worker, PostgreSQL, ClickHouse, Redpanda and Keeper were stopped for 6 minutes. Vector stayed up so that live logs arriving directly at `.10` would not be lost.
- **Load:** a pair of test logs was sent every second: one to `.10:5140`, one to the virtual IP. 540 pairs in total, no send errors.

| Criterion | Result |
|---|---|
| PostgreSQL | `dr183` became leader by itself (timeline 3). When `.10` returned, `lab10` rejoined as a synchronous replica, lag 0. |
| `.183` API | `readyz` was ready throughout the outage (clickhouse/metadata/worker ok). |
| Redpanda | With 2/3 brokers there was no leaderless partition. Healthy on return. |
| Log loss | **None.** All 1080 events are in Redpanda. By dedup key, 576 of 576 unique events are in ClickHouse. The two nodes are identical, replication queue 0. |

**Counting note:** `global_db_activity_logs` is a ReplacingMergeTree and `log_id` is derived from fields, not from the raw text (time-second, client/server IP, user, SQL…).
- Test rows with no SQL that fall in the same second collapse into one record on purpose. So the raw row count is not a measure of loss.
- The few extra rows seen during the outage are the reprocessing of messages the stopped worker had not acknowledged (at-least-once delivery). They collapse on merge.

**Could not be done:** the step to move leadership back to `lab10` with a planned switchover (`patronictl switchover`) was refused by the automatic check. The leader is on `dr183`.
This is not a problem: applications find the leader themselves with the multi-host DSN.

## First node and restore from backup (2026-10-26)

**Purpose:** to set up the cluster from the UI, and, even if all the servers are lost, to bring every device back from backup **in its own cluster position**.

**Cluster definition = the record of every device.** `system_settings.cluster_spec` holds, for each node, its name, address, role (full/witness), Keeper vote
number, broker number, PostgreSQL/REST ports, virtual IP interface and priority, and placement (install script / wizard);
the cluster secrets and the CA are encrypted. This record is in the settings (PostgreSQL) backup: every backup carries the cluster of that moment, device by device.

**Membership grows.** The Keeper vote list (`keeper_slots`) starts with one member, the first node; each join adds a vote, each removal removes one.
ClickHouse Keeper 24.3 applies the change from the settings file itself ("Add server N" / "Remove server N"; verified in a local trial). The new
Keeper starts first, then the existing members' files are updated (the reverse would lose the majority). etcd membership and Redpanda brokers already
grew at run time.

**First node (Cluster tab -> "Make this server the first node").** It converts a server set up with the install script into the first node of the cluster:
the definition is generated (secrets, CA, Keeper 1 vote, etcd 1 member, broker 0), etcd and Keeper start; then a script that runs independently on the server
stops the writers, opens Redpanda with the LAN address, PostgreSQL as Patroni with the same data, ClickHouse with the cluster setting, converts the tables
in place to replicated tables (`-cluster-ch-convert`) and starts the applications with the cluster environment. Meanwhile logs wait in Vector -> Redpanda.
The script is not affected by the control-plane restarting; the new control-plane follows the job from where it left off.

**At least three votes.** The cluster is set up with one full node + a witness, or with two full nodes: in a two-vote cluster, when one server goes down the Keeper, etcd and
Redpanda majority is gone; ClickHouse and the queue cannot write, and logs are lost (there is no disk buffer in Vector). While the cluster has fewer than three members, "Join
cluster" has the missing servers chosen in the same job (`also_node_ids`); the chosen ones join in order, by themselves (`cluster_join_queue`); if one fails, the rest of
the queue is deleted.

**A failed join is rolled back.** If the join of a wizard node fails at one step, its changes are rolled back: the broker is
decommissioned from the cluster, the etcd membership is deleted, the Keeper vote is removed from the existing members' list, the services on the node are removed (the data directory stays);
the job's error ends with "rolled back: …". The Redpanda replication factor is an odd number (Redpanda does not accept even): 1 up to three live brokers,
then 3. For the traces of an old half join: `docker compose exec control-plane ./control-plane -cluster-orphans` (lists) and
`--remove` (removes the etcd members, Keeper votes and brokers that do not belong to the members in the definition).

**Join the cluster, when there is no cluster.** A single-server install does NOT ADD the product's SSH key to the root account (SEC-05 #4: the private half of the key goes into the settings
backup; a backup opened with the default backup passphrase would hand out root on the server). When moving to a cluster, this server is first registered once with "Add cluster node" using its
own address and root password (the password is used only to add the key, not stored). If `install.sh --cluster-enroll`
or `--cluster-ssh-user U` (cloud images) is given, the install adds the key at the last step and registers the server as `node-1`
(`control-plane -cluster-ssh-pubkey`, `-cluster-self-enroll`; the host key must be one of the fingerprints in the server's own files);
if it fails the install does not stop, it warns. `uninstall.sh` deletes the product's key lines (with the comment `qubesight-cluster`). When there is no cluster definition, "Join
cluster" on another server first makes this server the first node (the job above), the chosen server enters the queue (`cluster_join_after_init`,
"queued" in the list) and joins by itself once the definition is saved. If the first node job fails the queue is deleted. For older installs
not registered at install time, this server is first registered with "Add cluster node".

**Restore from backup (install wizard -> Restore from backup).** When the backup is opened a plan is produced first (`-disaster-restore --plan`): the cluster
definition in the backup is read, and it checks whether this server's address matches a node in the definition and whether the other nodes are up.

| Situation | What happens |
|---|---|
| No definition / this address is not in the definition | Returns as a single server (the old behavior). |
| This server is in the definition, none of the full nodes of the cluster is up | **The first to return:** the data returns from the backup, and the server starts as a one-member cluster with its own name and numbers from the definition (logs are not lost). The other nodes stay "lost" in the definition; the Cluster tab shows them as "cannot connect". |
| This server is in the definition, the cluster is up | **Rejoins:** the data comes from the cluster, not from the backup. The install adds the product's SSH key and tells the cluster the new host key; the control-plane in the cluster sets this server up in its place in the definition (wizard placement). |

The install wizard makes this decision at *Test the backup* (2.0.4): on a rejoin the Network and Components steps are skipped, the values come from the node's place in the cluster and from the install
settings in the backup (`install_profile`); the last page says under which name the server rejoined the cluster and links to the Cluster tab
([DISASTER_RECOVERY.md](DISASTER_RECOVERY.md#install-settings-from-the-backup-2026-10-27)). If the data is going to return from the backup (the first node) and the backup's schema is newer than this package,
the restore stops before it starts ("an install package of at least version X is required").

**The product's SSH key is added with confirmation (SEC-02 #12).** On the first return and on a rejoin, the product SSH key in the backup is added to the root account only if the operator
confirms the fingerprint: if the backup is encrypted with the default passphrase, someone who can write in place of the backup could plant their own key with a forged backup.
`install.sh` in an interactive install shows the fingerprint (`ssh-keygen -lf`) and the comment and asks (default no); in a non-interactive install the fingerprint is given
with `--trust-backup-ssh-key SHA256:...` (or `QUBESIGHT_TRUST_BACKUP_SSH_KEY`) and the key is added only if it is the same, otherwise the install stops.
The wizard takes the fingerprint from the backup that *Test the backup* read and asks with a checkbox in the summary; if *Test the backup* could not read the backup (in an online install the
image is not there yet) the question is asked during the install, on the progress screen when `install.sh` reads the backup (the install waits for the answer). Without confirmation the rejoin stops (the control-plane in the cluster
connects to this server with that key); the first server to return restores from the backup but cluster jobs cannot connect to this server until the key is added by hand.

## Rebuilding a lost node from the live cluster (2.0.140)

**Which node is rebuilt which way?** Full nodes set up with the install script (`install.sh`) are rebuilt **with the rejoin kit** (the steps below). Nodes added with the install wizard (those registered with **Add cluster node** in the Cluster tab and tried with **Join cluster**) are not rebuilt with a kit: for them, register the node again and use **Join cluster**; for a node of this type that asks for a kit, the Cluster screen says clearly "this node was added with the wizard ... Join cluster". A witness node is not rebuilt with a kit. / *English: nodes installed with the installer script are rebuilt with a rejoin kit; nodes added by the wizard are rebuilt by registering them again and using **Join cluster**; the Cluster screen says so when a kit is asked for a wizard-added node. A witness is never rebuilt with a kit.*

If the install directory or server of a node set up with the install script is lost and **the other nodes in the cluster are up**, the node is rebuilt without the backup passphrase and without writing SQL by hand
(the lesson of the 2026-12-09 lab incident: there was no passphrase, the cluster had its own record).

1. In the UI of a node that is up, **Cluster -> the lost node's row -> Generate rejoin kit** (the administrator password is asked again). The response shows a kit file and its passphrase **once**.
   Endpoint: `POST /api/v1/assurance/cluster/nodes/{id}/rejoin-kit` ([OpenAPI](../cmd/control-plane/internal/apidocs/openapi/25-continuity-admin.yaml)). Administrator only; audit records
   `cluster_rejoin_kit` (generation), `cluster_rejoin_kit_used` (when the cluster accepts) and `cluster_rejoin_kit_refused` (when the cluster refuses the request).
2. Reinstall the server **at the same address**, copy the file there and run it in the install package's directory:
   `QUBESIGHT_REJOIN_PASSPHRASE='...' ./install.sh --yes --rejoin-kit qs-rejoin-<node>.kit --trust-backup-ssh-key SHA256:...` (the UI shows the full command, with the fingerprint of the cluster's product SSH key, when the kit is generated; with `--yes`, without this fingerprint the install stops with "key not added").
3. The install opens the kit (the server keys are written to `.env`) and leaves the "rejoin in my place" request with the cluster **using the single-use token in the kit**; the control-plane in the cluster runs the job with the existing rejoin
   machinery (the same job as a rejoin from a backup): the data comes from the other nodes.

**Security model.** The token is single use, valid for 2 hours, bound to the node name, a new kit invalidates the old one, it burns after 5 wrong attempts, and only its digest is stored in the database.
The kit file is an **encrypted** file carrying the cluster's server keys and the cluster definition (scrypt + AES-GCM); the file and the passphrase together count as a secret. The kit is used only on a server that has
the address of the node in the kit (on a server at another address the install stops) and is only for full nodes set up with the install script (`without the wizard`); for nodes added with the wizard use **Join cluster**.
**Cluster certificate verification (kit format 2).** The kit carries the cluster's CA certificate (the public part only; the CA's private key is not in the kit in any form), the expected server names (the addresses of the full nodes other than the node in the kit) and an explicit TLS mode. The rebuilt server connects to the cluster's PostgreSQL only against this CA, **with full verification** (CA + server name; no `InsecureSkipVerify`); a single attempt is made, with no fallback to plain text or to unverified TLS. If the CA does not match, the server name does not match, the certificate has expired or the server presents no TLS, the join stops with a bilingual (TR + EN) message stating the reason, and nothing is sent to the cluster. If the cluster's PostgreSQL runs without TLS (clusters set up with 2.0.140 are always TLS; only an old cluster that was never moved to TLS with `-cluster-pg-tls` may be without TLS) the kit writes this explicitly as `tls_mode: none`; plain text is used only then, with a warning, and `tls_mode` is visible in the audit records (`cluster_rejoin_kit`, `cluster_rejoin_kit_used`). Kits in the old format (without a CA) are refused: ask the cluster for a new kit. Refused requests are written to the audit record as `cluster_rejoin_kit_refused` with the reason. There is no additional secret in the kit file other than the single-use token: the file is still encrypted and carries the server keys (above), but it does not carry the CA private key.
*English: the kit (format 2) carries the cluster CA certificate (public part only, never the CA private key), the expected server names and an explicit TLS mode. The rebuilt server connects to the cluster PostgreSQL with full verification (CA + server name, no `InsecureSkipVerify`), one attempt, no fallback to plaintext or unverified TLS; a mismatch stops the rejoin with a bilingual message naming the reason, before anything is sent. A cluster whose PostgreSQL runs without TLS (clusters created by 2.0.140 always use TLS; only an old cluster never moved with `-cluster-pg-tls` can lack it) gets the explicit mode `none` in the kit and in the audit events. Old-format kits are refused; refused requests are audited as `cluster_rejoin_kit_refused` with the reason.*

**Revoking the kit.** A kit generated by mistake or whose file was lost is revoked at once in the Cluster screen (the kit's status row or the node row menu, **Revoke kit**) or with `DELETE /api/v1/assurance/cluster/nodes/{id}/rejoin-kit` (administrator only): the token stops working, and even if the file has reached the server, a later use is refused with the message "the rejoin kit was revoked by an administrator" (`cluster_rejoin_kit_refused`). Revoking is repeatable (the second call also succeeds); if there is no valid kit for the node, 404 is returned. There is only one valid kit in the cluster at a time: generating a new kit invalidates the previous one (`cluster_rejoin_kit_superseded`). The revocation is written to the audit record as `cluster_rejoin_kit_revoked` (who, when, which node). / *English: an admin can revoke the outstanding kit at once (Cluster screen, "Revoke kit", or `DELETE .../nodes/{id}/rejoin-kit`); a later use is refused as "revoked"; revoking twice is fine, 404 when no live kit exists for the node; only one live kit per cluster (a new kit replaces the old one, audited as `cluster_rejoin_kit_superseded`); the revocation is audited as `cluster_rejoin_kit_revoked`.*

The kit does NOT OPEN a new authentication gate: there is no new, identity-less endpoint in the cluster; the request is processed through the existing `cluster_rejoin_request` path in the cluster, with the token verified.

**Fixed during the join (same version).**

* *PostgreSQL ownership:* the join's file step sets the ownership and permission of the metadata data directory (Patroni uid 70, `0700`) as in a fresh install; on a replica error the real error text (`replica error: ...`) is in the step
  detail, and the job fails without waiting after three consecutive "Permission denied".
* *Pinned install path:* the rebuilt server reports its real install directory (`--install-dir`); the cluster updates the `cluster_spec.nodes[].dir`, `cluster_self.dir` and `install_profile` records during the join
  (no manual editing). An invalid path (relative, containing `..`) is refused.
* *Tuned limits:* the install record (`install_profile.tuning`) carries the server's ClickHouse/worker/Vector/control-plane core-memory limits, the Redpanda settings and the cold/hot store mode
  (only allowed keys, no secrets). The join writes these back over the defaults the new install derived from the server (if a core limit exceeds the server's cores it drops to the core count) and
  says in the job detail what changed. If there is no value in the record (an old record) it says that the values derived from the server were kept.

**Limits / next step.** (1) `tuning` in the record exists only after a 2.0.140 install or the first `install.sh` run after an update; for clusters with an old record the job says "old record" and suggests a manual fix.
Suggestion: the update service should itself write `tuning` from `.env` when it starts. (2) The kit works only if the address is the same; if the address has changed, the **Cluster -> Delete node / Join cluster** path is needed first.
(3) Moving the install directory to a permanent path (`/opt/qubesight`) has not been done on existing installs (moving changes the container mounts and the update service's path); the marker file and the alarm reduce the risk.

*English: a lost installer-script node is rebuilt from the live cluster, no backup passphrase: an admin issues a one-time, 2-hour kit for the lost node (Cluster, node row, Issue rejoin kit), the reinstalled server (same address) runs `install.sh --rejoin-kit FILE` with the passphrase in `QUBESIGHT_REJOIN_PASSPHRASE`, and the cluster runs the existing rejoin machinery. The token is single use, bound to the node, replaced by a newer kit, burned after 5 wrong tries, only its hash is stored. The join also fixes the metadata data-dir ownership (uid 70, 0700) and shows the replica's real error, records the real install directory in `cluster_spec`, `cluster_self` and `install_profile`, and restores the tuned limits from `install_profile.tuning` (or says what was kept).*

## Open items

- Syncing the Vector configuration between nodes in the cluster (a policy change writes only the file of the node that received the request).
- The join updates the DSN/peer lists of existing hand-installed nodes only for new addresses; it does not propagate a port change.
- Cluster traffic that remains unencrypted (the "Not yet encrypted" list above).
- Pointing Guardium's syslog target at the virtual IP (a user decision; done on the Guardium side).
- Giving the lab Vector `QS_KAFKA_BOOTSTRAP` (when the container is recreated).
- **Cluster secret rotation (SEC-05 #5, open).** A job that, after a node is removed, changes the cluster's shared secrets in turn: PostgreSQL roles
  (including the Patroni configuration, replicas first, then a leader handover), the internal API token, the ClickHouse in-cluster password, etcd/Patroni REST, Kafka SASL
  (excluding Filebeat, or by notifying the customer), VRRP. It will not be released without being tried end to end on the lab HA cluster (lab10 + node-2 + .128 witness).

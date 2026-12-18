# Kafka (Redpanda) authentication: SASL/SCRAM + ACL

QubeSight's own Kafka (Redpanda 26.2 on new installations, 23.2 on older ones until the broker is replaced) requires **SASL/SCRAM-SHA-256** on all listeners (internal `29092`, external `9092`) and uses
**ACLs** to give each component only the permission its job needs. On a new install it is turned on automatically; an old system installed without SASL
is migrated with a single command (below). **External** Kafka endpoints such as Event Hub are not affected by this: they connect with their own credentials.

## Users and permissions

| User | Who uses it | Permission (ACL) |
|---|---|---|
| `qs-admin` | `rpk` in the Redpanda container (health check, management commands, the update service's consumer group polling), install | **superuser** (`superusers`) |
| `qs-ingest` | Vector (syslog/SNMP → Kafka) | `raw-db-logs`: WRITE, DESCRIBE |
| `qs-worker` | worker, SNMP receiver, control-plane (queue/cluster polling) | `raw-db-logs`, `filebeat-db-logs`, `eventhub-*` (prefix): READ, DESCRIBE · `qubesight-*` (prefix) consumer groups: READ · cluster: DESCRIBE |
| `qs-filebeat` | the customer's Filebeat clients (external listener 9092) | `filebeat-db-logs`: WRITE, DESCRIBE |

The topics are created in advance at install (`raw-db-logs`, `filebeat-db-logs`; the partition/replica count is the cluster default, the same as what used to be
created automatically with the first message). With authorisation on, clients have no permission to create topics.

Users, topics and ACLs are written with `pipeline/redpanda/kafka-auth.sh`. The script runs in the Redpanda container, **can be re-run**
(the password of an existing user is synchronised with the value in `.env`, existing topics and ACLs are not touched) and preserves existing topics
and data.

**One script for both broker versions (2.0.141).** `rpk acl …` became `rpk security acl|user …` in Redpanda 24.1; the script uses the new names when the container's rpk has them and the old ones otherwise. After SASL is on it also sets, only when the property exists on that version: `partition_autobalancing_mode=node_add`, `core_balancing_continuous=false` (vendor enterprise balancing features, which would otherwise need a licence key and block updates) and `enable_metrics_reporter=false` (the vendor's daily usage report). Optional `QS_KAFKA_TOPIC_SHAPE="raw-db-logs=6:3 filebeat-db-logs=3:3"` (topic=partitions[:replicas]) creates the topics with those partition and replica counts; the broker upgrade sets it from the old cluster. Client settings (Filebeat, Vector, worker) do not change.

## Where the passwords are

| Place | Contents |
|---|---|
| `.env` (0600) | `KAFKA_ADMIN_PASSWORD`, `KAFKA_WORKER_PASSWORD`, `KAFKA_INGEST_PASSWORD`, `KAFKA_FILEBEAT_PASSWORD` (each 48 random hexadecimal characters), `KAFKA_SASL_ENABLED=true` |
| `secrets/kafka_rpk.env` (0600) | `RPK_USER=qs-admin`, `RPK_PASS`, `RPK_SASL_MECHANISM` - only for the Redpanda container (`env_file`) |
| Cluster definition (Enterprise) | `kafka_*_pass_enc` (encrypted with GUARDIUM_SECRET_KEY); a new node receives these in 0600 environment files |

The components' environment (compose generates these from `.env`; the user names are fixed):

- worker, snmp-trap, control-plane: `KAFKA_SASL_USERNAME=qs-worker`, `KAFKA_SASL_PASSWORD`, `KAFKA_SASL_MECHANISM=SCRAM-SHA-256`
- control-plane (Filebeat page): `QS_FILEBEAT_KAFKA_USERNAME=qs-filebeat`, `QS_FILEBEAT_KAFKA_PASSWORD`
- Vector: `QS_KAFKA_SASL_ENABLED=true`, `QS_KAFKA_SASL_USERNAME=qs-ingest`, `QS_KAFKA_SASL_PASSWORD`, `QS_KAFKA_SASL_MECHANISM`
- Redpanda (rpk): `RPK_USER`, `RPK_PASS`, `RPK_SASL_MECHANISM` (only when `secrets/kafka_rpk.env` exists; even if rpk is given an **empty** `RPK_USER`
  it tries SASL and a broker without SASL rejects it with `ILLEGAL_SASL_STATE` - that is why it is not in compose but in the file that exists only when SASL is on)

While `KAFKA_SASL_ENABLED` is empty the clients connect without credentials (an old install without SASL). Do not change this value by hand: the install writes it
**after** SASL is enabled on the broker.

Redpanda's health check first tries `rpk cluster info` with credentials and, if that fails, without; so it gives the right result both on the first start before SASL is turned on
and afterwards.

## New install

Nothing extra is needed. `./install.sh` (and the browser wizard, `qubesight-setup`) works in this order if `redpanda_data` is empty:

1. Generates the passwords (`.env`).
2. Starts only Redpanda and waits for it to be healthy.
3. Runs `kafka-auth.sh`: users → `superusers` → `enable_sasl` (also turns authorisation on; `kafka_enable_authorization` must stay empty/null - if explicitly set to `true` the listeners reject SASL in 23.2 and no client can connect) → topics → ACLs.
   The script and the passwords go to the container through **standard input** (they are not visible with `ps` on the command line or in the `docker inspect` environment list).
4. Writes `secrets/kafka_rpk.env` and `KAFKA_SASL_ENABLED=true`, recreates Redpanda with this file.
5. Starts the whole stack: the clients receive the credentials on first start.

Every later `./install.sh` run re-runs step 3 (idempotent): a deleted ACL or a changed password is repaired.

## Upgrade: an old install without SASL

```bash
./install.sh --enable-kafka-auth
```

In order: generates the passwords; writes the users, topics (if missing) and ACLs on the running Redpanda and turns SASL on; writes `secrets/kafka_rpk.env` and
`KAFKA_SASL_ENABLED=true`; recreates Redpanda (`--force-recreate`) and then the clients with the new credentials
(on a patch-managed install - `QUBESIGHT_RELEASE` in `.env` - `vector control-plane worker snmp-trap` are explicitly recreated).
The topics and the messages in them are preserved.

Things to know:

- **Short outage:** the moment SASL is turned on, old (credential-less) clients cannot connect; log ingest stops for a few seconds until they are recreated.
  Vector buffers, the worker continues from where it was in the consumer group.
- **Filebeat clients** ask for a user name/password after the switch: distribute the sample `filebeat.yml` on the QubeSight → Data Sources → Filebeat page
  (it now contains `username`, `password`, `sasl.mechanism`) to the source servers. Only an administrator sees the password, with **Show**; every reveal is
  written to the audit record (`filebeat_kafka_password_reveal`).
- Tools that write directly to the local Kafka (the load test `tools/loadgen`, `tools/cloudsim`) now also ask for a SASL identity.
- Run `rpk` commands inside the container (`docker compose exec redpanda rpk ...`): the `qs-admin` identity comes from the environment. E.g. to add partitions:
  `docker compose exec redpanda rpk topic add-partitions raw-db-logs -n 2`.

If you need to roll back (emergency only): `docker compose exec redpanda rpk cluster config set enable_sasl false`, `KAFKA_SASL_ENABLED=` (empty) in `.env`,
`rm secrets/kafka_rpk.env`, `docker compose up -d --force-recreate redpanda vector control-plane worker snmp-trap`.

## Cluster (Enterprise: ha_cluster)

SCRAM users and ACLs are **cluster data**: written once, seen by all brokers. Order:

1. On the first node (installed with install.sh, where the update service runs) `./install.sh --enable-kafka-auth` - while all brokers are up and
   the cluster is healthy (`rpk cluster health`: `Healthy: true`).
2. Write the passwords into the cluster definition (new nodes are installed with them; the passwords are read from standard input and stored encrypted):

   ```bash
   set -a; . ./.env; set +a
   printf '{"admin_pass":"%s","worker_pass":"%s","ingest_pass":"%s","filebeat_pass":"%s"}' \
     "$KAFKA_ADMIN_PASSWORD" "$KAFKA_WORKER_PASSWORD" "$KAFKA_INGEST_PASSWORD" "$KAFKA_FILEBEAT_PASSWORD" |
     docker compose exec -T control-plane ./control-plane -cluster-spec-kafka
   ```

   (If the definition is imported for the first time the same values can also be given in the `-cluster-spec-import` input as `plain.kafka_admin_pass` ... `plain.kafka_filebeat_pass`.)
3. From then on every node installed with **Cluster → Add node** receives its environment ready: `node.env` (worker/control-plane/SNMP: `qs-worker`),
   `vector.env` (`qs-ingest`), `cp-kafka.env` (the Filebeat user), `kafka-rpk.env` (rpk: `qs-admin`; every broker including the witness), all 0600.
4. **Nodes installed earlier with the wizard** are not updated automatically (a node update only changes the images). Either remove the node from the cluster
   and add it again, or create the files above with the same contents under `/opt/qubesight-node` on the node and add the `env_file`
   lines to compose (redpanda: `./kafka-rpk.env`, vector: `./vector.env`, control-plane: `./cp-kafka.env`) and
   run `docker compose up -d --force-recreate redpanda vector control-plane worker snmp-trap`.

## Verification

```bash
docker compose exec redpanda rpk security user list           # (23.2: rpk acl user list) qs-admin, qs-worker, qs-ingest, qs-filebeat
docker compose exec redpanda rpk security acl list            # (23.2: rpk acl list) the table above
docker compose exec redpanda rpk cluster config get enable_sasl   # true
docker compose exec redpanda env -u RPK_USER -u RPK_PASS -u RPK_SASL_MECHANISM rpk cluster info   # without credentials: must be rejected
docker compose exec redpanda rpk group describe qubesight-enrichment-group-v2   # the worker is consuming, lag is low
```

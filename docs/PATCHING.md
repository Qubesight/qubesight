# Patch Management — zero-downtime updates to the live system

A signed patch package (`.qspatch`) is uploaded from the System and cluster → **Update** tab and **Start** is pressed; the system brings up the new version **next to** the old one,
checks its health, moves traffic to it, and retires the old version only after it has drained. The UI and API stay open meanwhile; even if the UI itself is being updated it is not interrupted.
Every step is followed from the UI, replica by replica and with an event log; if a step fails, everything automatically returns to the previous version.

> **Automatic update (Enterprise):** the same packages are checked and downloaded automatically from the `updates.qubesight.io` channel and applied in the maintenance window with this
> mechanism — details in UPDATES.md. This page describes the manual upload and apply mechanism.

> This document writes the **verified** behaviour and the **unverified** separately. For the verification summary see [Verification](#verification-what-was-tried); for the limits see [Limits and known gaps](#limits-and-known-gaps).

## Contents

1. [How it works](#how-it-works)
2. [Operator guide](#operator-guide)
3. [Patch package format and security chain](#patch-package-format-and-security-chain)
4. [Preparing a patch (release engineering)](#preparing-a-patch-release-engineering)
5. [Database change rules](#database-change-rules-expand--contract)
6. [Security model](#security-model)
7. [Limits and known gaps](#limits-and-known-gaps)
8. [Verification: what was tried](#verification-what-was-tried)
9. [Troubleshooting](#troubleshooting)

## How it works

```
                       ┌────────────────────────── host machine (Docker) ─────────────────────────┐
  browser ──:3000──▶   │  gateway ──/api/v1/*──▶ control-plane  (replica A ─ ─ replica B)         │
  (UI + API)           │     │    ──  other   ──▶ ui             (replica A ─ ─ replica B)         │
                       │     │                                                                    │
                       │     └─ upstreams.json (written by: updater) · /_qs/status (coarse progress) │
                       │                                                                          │
  Settings ▶ Patch     │  control-plane ──token──▶ updater ──docker.sock──▶ compose / docker      │
  Management (admin)   │   (admin only, CSRF,         (verifies signature+digest, writes the steps │
                       │    self-audit)               to the log, rolls back)                      │
                       │  worker (replica A ─ ─ replica B)   snmp-trap (UDP 162)   vector   …     │
                       └──────────────────────────────────────────────────────────────────────────┘
```

* **gateway** — the only door open to the outside (`UI_PORT`, `API_PORT`). `/api/v1/*` goes to the control-plane, the rest to the UI. During an update it moves traffic from one replica to the other
  **without dropping requests**: the new replica becomes primary and the old replica becomes the backup; it waits until the open requests on the old replica finish. If both are unreachable it shows
  a maintenance page that refreshes itself.
* **updater** — the small service that carries out the update; the **only** component that reaches the Docker socket. It writes the steps to a persistent log: even if it restarts itself, it continues from where it left off.
* **control-plane / worker / ui** — services with no host port and no fixed container name, of which two replicas can run at the same time (`docker compose --scale … --no-recreate`).
* **snmp-trap** — a separate process that holds UDP 162 (the same image as the worker, `WORKER_ROLE=snmp`); because it leaves the processing worker without a port, the worker can start as a second replica side by side.

### Strategy per service

| Service | Strategy | State during the update |
|---|---|---|
| `worker` | **side by side** (blue/green) | The new replica joins the same Kafka consumer group; the old replica drains gracefully (≤ ~75 s, `stop_grace_period: 100s`). Delivery is *at least once* + a deterministic event identity → no loss and no lasting duplicates. |
| `control-plane` | **side by side** | When the new replica is healthy the gateway switches to it; the old replica stays as the backup and is stopped when its open requests finish. |
| `ui` | **side by side** | Same. Open tabs get a "a new version was installed, reload the page" warning. |
| `snmp-trap` | in-place refresh | The UDP listener stays down for a few seconds (traps arriving in this interval are **lost**; because it is UDP the sender does not retry). The patch plan warns about this explicitly. |
| `gateway` | self-update | The door open to the outside is cut for a few seconds (not the UI code, only the router). Do not put it in a patch unless needed. |
| `updater` | self-update | A new helper container recreates the update service; the run continues from the log. The UI may show "cannot reach the update service" for a few seconds meanwhile. |
| ClickHouse, Redpanda, metadata PostgreSQL, Vector, MySQL | **out of scope** | This mechanism updates only the product images. A version upgrade of these is a separate, planned procedure. The database **schema** is part of the patch (see below). |

### Steps

| # | Step | If it fails |
|---|---|---|
| 1 | **Preflight checks**: Docker/Compose, is the installed version suitable for the patch (lower/upper bound, architecture, *a downgrade is rejected*), are ClickHouse/Redpanda/PostgreSQL healthy, is the gateway reachable, is every service running | stops with nothing changed |
| 2 | **Re-verify the signature and digests** (so that nothing changes on disk after the upload) | stops |
| 3 | **Backup**: `.env`, the compose file, the metadata PostgreSQL dump (`pg_dump`, verified) | stops |
| 4 | **Load the images** (`docker load`) and compare the id of every image with the signed manifest | stops |
| 5 | **Update the schema** — with the new control-plane image, a one-time `control-plane -migrate-only` (under a PostgreSQL advisory lock, atomic per transaction, additive only) | stops; the database is not left half-done |
| 6 | **For each service**: start the new replica → health → *canary* (readiness query + whether the version in `/healthz` or `/version.json` is the same as in the patch; for the worker, whether it joined the Kafka group) → switch traffic → wait for the requests on the old replica → retire the old replica | automatic rollback |
| 7 | **Write to the configuration**: the new version and **all** service images are pinned in `.env`; `docker compose config` is verified | rollback (from the `.env` backup) |
| 8 | **Post-verification**: the health of the services, that no replica is left on the old image, the gateway health | rollback |
| 9 | Cleanup, history record (package SHA-256, signing key, operator, result) | — |

**Automatic rollback:** on failure the new replicas are removed; the replicas with the old image (restarted if necessary) return to traffic, and `.env` is written back from the backup. The schema change is **not rolled back**: because it is additive only,
the previous version keeps working with the new schema.

## Operator guide

**Prerequisites:** the `updater` profile must be on (the `./install.sh` default; `--no-updater` to turn it off); sign in with the administrator role. Users with the role `analyst`, `dba`, `auditor`, `access_manager` do not see the tab, and its API gives 403.

1. **Upload:** choose the `.qspatch` file with *Choose file*. If you wish, paste the **package SHA-256** value announced by the publisher into the box: the uploaded file is also compared with it.
   When the last byte arrives, the package's signature and the SHA-256 digest of every file are verified; **a package that cannot be verified can never be applied** and leaves no trace on disk.
   The upload is made [in chunks and is resumable](#upload-chunked-and-resumable): going to another page does not interrupt the upload (on every page a small progress indicator
   is shown with a percentage and *Cancel*, and a notification appears when it finishes); if the tab is about to be closed or reloaded the browser warns first. If the connection drops the upload
   retries by itself; if the tab was closed, **choose the same file again**, and the upload continues from where it left off on the server. If another upload is running on this node, who started it,
   when it started and how much has arrived appear in the *Running and interrupted uploads* list; an administrator can cancel it.
2. **Verification result:** the signing key, package SHA-256 (copyable), file digests, suitability for the installed version, the services that change and their strategies, schema change, reversibility, warnings and the apply plan are shown.
3. **Start:** it is enabled only if the package was verified and is applicable; after the confirmation dialog the run starts. Only one run proceeds at a time.
4. **Monitoring:** the step list, progress bar, service table (each replica: image, role *old/new*, health) and the event log stream live. Even if the connection wobbles briefly while the API/UI replica changes, the page recovers by itself;
   the front door's coarse status (`/_qs/status`, percentage only) is shown as a fallback when the API cannot be reached.
5. **Stop and roll back:** possible before it is written to the configuration (up to step 7).
6. **Return to the previous version:** after a successful patch, it appears if the patch is marked *reversible*; it returns to the previous images with the same side-by-side method (the schema stays).
6a. **Rollback preflight (2.0.140):** it is checked whether the previous version's images still exist on this server (image cleanup may have deleted them). If not, the UI **does not offer** the rollback and says why
   ("the images of the previous version no longer exist on this server", with what to do in an (i)); `POST /api/v1/admin/patches/rollback` rejects with `409 rollback_images_missing` and an error text in Turkish and English, and no service is touched.
   The fix: reload that version's images (offline package, `docker load`) or move forward with a newer patch.
7. **History:** every run (patch and rollback) is recorded with the user, versions, result, package and signing key. In addition every action is written to the **Assurance Center self-audit** record (category `system`: `patch_upload_begin`, `patch_upload`, `patch_upload_cancel`, `patch_start`, `patch_abort`, `patch_rollback`, `patch_discard`); the individual upload chunks are not written.
8. **Interruption and recovery:** if the updater restarts in the middle of a run, the run continues from the persistent log where it left off. If it cannot continue (the prepared package can no longer be verified, or more than 3 interruptions in a row) it is not left half-done:
   if it was not yet written to the configuration it is **rolled back automatically with the recorded image ids** (no rollback package needed); if it was written, it can be completed without the package too. A manual rollback is done only if the installation is still as the update service left it
   (if `QUBESIGHT_VERSION` in `.env` is the same as the recorded version); if the version was changed by hand on the server it is not overwritten and the reason is shown.

### Upload (chunked and resumable)

Previously the package went in a single request and the upload lived in the page's own component: going to another page or a dropped connection lost a 144 MB upload from the start;
a request that stayed open but received no data also held the "another upload is running" lock for hours (the lock was in the control-plane's memory). Now:

* **The upload manager lives in the application shell** (`ui/src/lib/patchUpload.tsx`); it continues when the page changes. The package goes in 8 MB chunks with
  `PUT /api/v1/admin/patches/uploads/{id}?offset=N`; the update service appends each chunk to the partial file in the state volume (`uploads/<id>/data`) and
  after writing it to disk records it in its record (`upload.json`). Re-sending the same chunk is harmless (it is compared with what is on the server), a chunk that leaves a gap
  is rejected with `409 upload_offset` and the client continues from the offset the server states. If the browser is in a secure context, every chunk is checked with `X-Chunk-SHA256`.
* **Resuming:** when the upload is opened, the file's name, size and the SHA-256 of its first 1 MB are given. If there is a partial upload with the same triple (the tab was closed, the page
  was reloaded, the network was down for a long time) it is returned and the upload continues from where it left off. The head of the file is also compared with the digest announced when it reaches the server.
* **Verification:** after the last byte, `…/uploads/{id}/complete` runs the partial file through the **unchanged** preparation path (signature, digest of every file, optional package
  SHA-256). Verification continues to the end even if the client has gone; its result is read from the upload record. The data of a rejected package is deleted; only if the expected
  SHA-256 that was typed is wrong is the data kept: when the value is corrected and the same file is chosen, it is verified without being sent again.
* **A single upload place, on the node where the patch is applied:** the lock is now in the update service (in a cluster, the update service of the source node), not in the memory of a relaying
  control-plane. If data arrived for an upload in the last 60 s or it is being verified, the place is its; another upload is rejected with `409 upload_busy`, and the response says which upload holds the place (who, when, how many bytes, last data). A paused (no data arriving) upload makes room
  for another file's upload (it is deleted).
* **Idle limit:** a 60 s read time re-established on every read (not a total time): a flowing upload is never cut, a stalled body drops in a minute
  (`408 upload_idle`) and the place is freed. This limit is applied separately at the front door, in the control-plane, in the node that relays the request to the source node in a cluster (previously that node's 30 s read limit
  was cutting the relayed upload) and in the update service. A newer request that arrives for the same upload immediately terminates the older one whose connection has dropped.
* **Expiry:** a partial upload not resumed for 1 hour is deleted by itself (swept once a minute; the record remains even if the update service restarts).
* **Visibility and cancel:** `GET /api/v1/admin/patches/uploads` lists the running and interrupted uploads (including the old single-request upload); the UI shows them.
  `DELETE …/uploads/{id}` stops any upload (another administrator's too) and deletes its data. It is not necessary to restart the control-plane to release the lock.
* **Free space:** when an upload is opened, twice the package size + 20% free space is looked for in the update service's state volume (during verification the package is unpacked once more
  under `tmp/` while the partial file stays); on resume the bytes still to come + 1.2 times the size, on completion 1.2 times the size before verification starts. If it is not enough,
  `507 disk_full`; the data of an upload rejected on completion stays, and when space is freed it completes without being sent again.
* **The old endpoint (`POST /api/v1/admin/patches/upload`)** remains for the command line and scripts; it uses the same upload place, is subject to the same idle limit and appears in the list
  as `stream`. If the update service on the node is older than 2.0.4 (no `/v1/uploads`) the control-plane returns `501 updater_outdated` on the chunked upload endpoints;
  the UI then sends the package to this endpoint in a single request (progress is visible, a dropped upload restarts from the beginning) and says that the update service should also be updated.

### Adding a trusted key

By default only the product's embedded release key is trusted. To accept patches signed by your own organisation, put the publisher's **public** key (`*.pub`) into the update service's trust directory; no restart is needed:

```bash
docker compose cp release.pub updater:/var/lib/qubesight-updater/trust/release.pub
```

Trusted keys are listed in the tab. The signing (private) key is **never** put on this server.

### If the infrastructure is outside the compose project (`UPDATER_EXTERNAL_INFRA`)

The update service checks the health of ClickHouse, Redpanda and the metadata PostgreSQL before and after a patch (it touches none of them). By default it finds them as the `clickhouse`, `redpanda` and `metadata-db`
services of the same compose project. If these three were **installed separately** (another compose project or containers run by hand), introduce the roles by a **fixed container name**; the service looks the name up with `docker inspect`:

```
UPDATER_EXTERNAL_INFRA=clickhouse=qubesight_clickhouse,redpanda=qubesight_redpanda,metadata-db=qubesight_metadata_db
```

Only these three roles can be defined; a role with no name written is looked up as a compose service. If the container does not exist or is unhealthy, the preflight stops with "… is not healthy" and changes nothing. The `pg_dump` in the backup step and the worker's
Kafka-group join check (`rpk`) also run inside these containers; therefore `pg_dump`/`pg_restore` must exist in the PostgreSQL container and `rpk` in the Redpanda container (they are in the official images).

### Command line (if the UI is unreachable)

Put the file in the project directory (the update service is mounted at the same path) and run it in the container:

```bash
docker compose exec updater qubesight-updater apply --sha256 <package-sha256> "$PWD/patches/qubesight-2.1.0.qspatch"
docker compose exec updater qubesight-updater rollback
docker compose exec updater qubesight-updater status
```

The same verification, the same steps, the same log; the run is visible in the UI too.

> **Do not run `docker compose up -d` by hand (or add `--no-recreate`).** A patch pins **all** service images in `.env`; so `up -d` changes no image. However,
> the containers are created with the update service's Docker Compose version: if the Compose on the host is a different version it calculates the configuration digest (`config-hash`) differently and `up -d`
> **needlessly recreates** the running services (a brief outage). In the trial the host was 5.5.1 and the update service 2.27.0, and `up -d` recreated three services; `up -d --no-recreate` touched nothing.
> `docker compose start/stop/restart/logs/ps` is enough for day-to-day operations. On patch-managed installations `./install.sh` does this by itself: it does **not build** the images from source (the source on disk may be old)
> and does not recreate the running services; to force it, `--force-build` / `--recreate`.

## Patch package format and security chain

`.qspatch` is a plain `tar` archive:

```
manifest.json          the bytes that are signed (strict JSON: unknown fields are rejected)
manifest.sig           {"algorithm":"ed25519","key_id":"…","signature":"…"}   — over the bytes of manifest.json
payload/images/*.tar   docker save outputs (the manifest lists the SHA-256 and size of each file)
```

Order of verification (each one, on failure, **rejects** the package and deletes everything on disk):

1. The first two entries must be `manifest.json` and `manifest.sig`; **the signature is verified, without reading any other entry,** with the key in the trust store. The key is not taken from the package: it is found by `key_id` in the *local* trust store (a self-signed package is rejected).
2. The manifest is decoded strictly and validated: only the allowed services (`control-plane`, `worker`, `ui`, `snmp-trap`, `gateway`, `updater`) and strategies; the image name `qubesight/<service>:<tag>`; the schema policy `expand_only` or `none`.
3. Every file in the archive must be listed in the manifest **exactly once**, and its size and **SHA-256** must match; symbolic links, `..`, absolute paths, extra/missing files and extra data after the archive are rejected. Size limits apply.
4. Optionally the SHA-256 of the whole file is compared with the publisher value the operator typed.
5. At the start of the run the copy on disk is **re-verified**, and **once more** right before the images are given to Docker (after the backup step); after `docker load` the ids (`sha256:…`) of **all** images are compared with the signed manifest (a later archive cannot shift an earlier tag).
   The new replica is started with the verified tag (`--pull never`: nothing is pulled from a registry); **right before every start** it is re-checked that the tag still points to the signed id, and a replica whose id does not match the signed value is never counted as "new".
6. Compatibility: `min_installed_version ≤ installed < version ≤ …`, architecture match. **A downgrade and the same version are rejected.**

Manifest fields: `id`, `version`, `title`, `notes`, `created_at`, `min_installed_version`, `max_installed_version`, `architecture` (`amd64`|`arm64`), `schema {target, policy}`, `services[] {name, strategy, image {ref, id, file}}`, `files[]`, `rollback_safe`.

## Preparing a patch (release engineering)

```bash
make build-patchtool                                  # bin/qubesight-patch
bin/qubesight-patch keygen --dir ~/qs-release --name release-2026      # ONCE: .key (secret, keep offline) + .pub (distribute to the servers)

scripts/patch-e2e/build-images.sh 2.1.0               # qubesight/{control-plane,worker,ui}:2.1.0 — the version is embedded in the image (/healthz, /version.json, tag)

bin/qubesight-patch build --key ~/qs-release/release-2026.key \
  --version 2.1.0 --min-installed 2.0.0 --title "Notification queue lease stamp" --notes-file notes.txt \
  --schema-target 20 \
  --service control-plane=qubesight/control-plane:2.1.0 \
  --service worker=qubesight/worker:2.1.0 \
  --service ui=qubesight/ui:2.1.0 \
  --out qubesight-2.1.0.qspatch
bin/qubesight-patch verify --trust ~/qs-release/release-2026.pub --sha256 <value> qubesight-2.1.0.qspatch
```

* **The image id is read from the archive.** `build` saves the image with `docker save` and writes to the signed manifest not the `docker image inspect` value but **the digest of the archive's own configuration document** (`sha256:…`): that is the id `docker load` reports on the target machine
  (Docker or podman). On a build machine whose local image store is containerd (the Docker Desktop 4.34+ default) `inspect` gives the digest of the image *index* and would cause an "id mismatch" error on the target.
  To build a package from a ready archive (e.g. an image built on another machine for another architecture) give `--archive qubesight/control-plane:2.1.0=cp.tar` (repeatable); the archive's architecture must match `--arch` (read from the archive if not given).
* Publish the **package SHA-256** from the output next to the file; the operator independently verifies the integrity of the download by pasting it into the box in the UI.
* `--schema-target` is the highest PostgreSQL migration number the new control-plane image applies (`cmd/control-plane/migrations/postgres`); it is not given for a patch with no schema change.
* The `snmp-trap` image is the same as the worker: `--service snmp-trap=qubesight/worker:2.1.0` shares the same archive.
* The version number must be **MAJOR.MINOR.PATCH** (no prefix/suffix). When the images are built, `QUBESIGHT_VERSION` must be **the same** as the patch's `version` field; otherwise the canary step rejects the new replica (a safeguard against a wrong build).

## Database change rules (expand / contract)

The precondition for a zero-downtime update is that **the old and new versions can run with the same schema at the same time** (the old replica keeps taking traffic even after the new schema is applied; rollback also relies on this). Therefore the migrations that come with a patch are **additive only**:

* Allowed: a new table/column/index (`ADD COLUMN IF NOT EXISTS`, with a default or nullable), new objects without constraints.
* **Forbidden (in a single patch):** dropping or renaming a column/table, `NOT NULL`/narrowing a type, changing the meaning of a column in use. These are the *contract* step: first the new version is released and the code stops using the old column, and the column is dropped in a **later** patch.
* The code-side rule: the old version does not know the new column → do not use a positional `Scan` with `SELECT *`; **add** a new field to the API, do not remove an existing field; the UI should detect new features with `capabilities`.
* Migrations run under a PostgreSQL advisory lock (two replicas started at the same time cannot run the same migration); each migration is atomic in its own transaction. The old version can start on a newer schema (`schemaCurrent` looks only at the migrations it knows).
* Changes that cannot be rolled back (contract) are **not applied** with this mechanism: `schema.policy` can only be `expand_only` or `none`; any other policy is rejected even if signed. Such changes need a backup + a maintenance window (`qubesight-setup upgrade-postgres`).

## Security model

* **Authorization:** `admin` only. The endpoints are under `/api/v1/admin/patches/*` (`auth.Decide` rule 6.1 + `RequireRole`); session + CSRF are mandatory; every action is written to the self-audit.
* **The Docker socket = root on the host.** Only the `updater` container carries it; the control-plane does not. The updater listens on the internal `ops_private` network (it opens no host port) and authenticates the caller with its **own** `UPDATER_API_TOKEN`
  (constant-time comparison; the service does not start if the token is empty). This is **separate** from the stack-wide `INTERNAL_API_TOKEN`: the worker, the SNMP receiver and the internet-facing front door also know that one; none of them can drive the update service.
  **No free-form command is accepted**: every Docker call is a fixed argument template; the service name, container id and image reference are validated before running; no shell is used; the `docker`/`compose` subprocesses do **not inherit** the update service's environment
  (only what is needed to run, such as `PATH`, `HOME`, `DOCKER_*`; the compose process environment takes precedence over `.env`, so that an old value does not override the new `.env`). The updatable services are on an allow list. If you do not want it, `./install.sh --no-updater`.
* **Secret values:** in logs/error messages, passwords, tokens, DSNs, `Cookie`/`Authorization` and the stack's own secret names (`INTERNAL_API_TOKEN`, `*_PASSWORD`, `*_SECRET_KEY` …; JSON, YAML, `NAME=value` and in-URL password forms) are masked;
  backups are `0600`, the state directory `0700`. When the update service rewrites `.env` it **preserves the file's owner and permissions** (since it runs as root, otherwise the user running `docker compose` and `install.sh` would be unable to read the file).
* **Network:** the gateway management listener (`:9091`) is not opened to the host; it is reached only from containers on the network and asks for the `GATEWAY_ADMIN_TOKEN` that **only the update service and the front door know** (a read-only status view).
  On the same listener, GUI certificate management (`/tls…`) asks for a **separate** token (`GATEWAY_TLS_TOKEN`; only the control-plane and the front door know it): the update service cannot touch the certificate, and the control-plane cannot touch routing. The certificate and key are in the front door's persistent volume (`qubesight_gateway_tls`); they are preserved even if the front door is updated/recreated. The internet-facing front door carries no token that opens any other service.
  The public `/_qs/status` returns only status and percentage (no version/address).
* **Client headers:** the gateway discards headers coming from the client such as `Forwarded`, `X-Forwarded-*`, `X-Real-IP`, `X-Original-URL` and writes the real connection address (the IP in the audit record cannot be forged). If there is a TLS terminator/load balancer in front of you, give its address
  in `.env` as `GATEWAY_TRUSTED_PROXIES` (comma-separated addresses/CIDRs): only the `X-Forwarded-For/-Proto` coming from it is considered, and the chain is read from the right, skipping trusted hops (nothing the client wrote on the left is used).
* **Resource protection:** because the gateway is the only public entry, it accepts at most `GATEWAY_MAX_CONNS` (default 1024) connections at the same time, cuts a request whose body has stalled for `GATEWAY_BODY_IDLE_SECONDS` (default 60 s) (idle time, not total time: a multi-gigabyte upload that keeps flowing is not affected),
  and holds only bodies ≤ 64 KiB in memory for retry.
* **Data path:** upload chunks are streamed directly to the updater and not held in memory; instead of the server's 30 s read limit, a 60 s idle limit re-established on every read is applied (a package of hundreds of MB arrives without trouble over a slow connection, a stalled request drops in a minute); a single upload per node, the lock in the update service. Details: [Upload](#upload-chunked-and-resumable).
* **Live logs (System and cluster → Service logs, 2.0.4):** because the control-plane has no Docker socket, live logs also come from the update service:
  `GET /v1/logs` (the services installed on this node that can be followed; cached for 10 s) and `GET /v1/logs/{service}?tail=N` (an NDJSON stream), both of which require
  `UPDATER_API_TOKEN`. Only product services can be followed (control-plane, worker, ui, gateway, snmp-trap, vector, redpanda, clickhouse,
  metadata-db, restore-mysql, minio, updater); helpers such as `data-init`/`minio-init` and containers of other projects are rejected. The service's
  **currently running** replica is found by compose labels (during a side-by-side switch the ready and newest replica; for infrastructure in `UPDATER_EXTERNAL_INFRA`, by
  container name), `docker logs --follow --tail N <id>` runs with fixed arguments, stdout/stderr come separately. Limits: at most 16 concurrent
  streams, 8 KiB per line, 200 lines per second (the excess is skipped and its count is reported), 32 MiB and 30 minutes per stream (the browser
  reconnects); when the client goes away the `docker logs` process is stopped. Every line is masked in the update service and in the control-plane.
  In a cluster, a node without an update service (installed with the wizard) relays the request to the source node like Patch Management; the screen says "no live logs
  on this node" and shows the source node's logs. An update service older than 2.0.4 does not know these endpoints: the screen says "the update service
  does not offer live logs".
* **Diagnostics:** the updater's unexpected errors (file paths, command outputs) are written to the updater log, not to the UI; a token mismatch between the control-plane and the updater does not look like the session ended (503 `updater_unavailable`).

## Limits and known gaps

* **Verified environment:** Docker Desktop on macOS arm64. **It has not been run on Ubuntu 22.04/24.04 amd64 + Docker Engine** (especially `docker compose` version differences and socket permissions).
* Updates of `snmp-trap`, `gateway` and `updater` **cannot be called zero-downtime** (table above). Only `control-plane`, `worker` and `ui` are updated side by side.
* A single `control-plane`/`ui` replica is supported (the gateway picks a single primary); horizontal scaling (load distribution) is outside the scope of this work. The worker replica count can be 1 or more (all are replaced).
* Short-lived state held in memory at the moment of the switch (e.g. a half-finished report-export preparation, sign-in rate-limit counters) is not carried to the new replica; the client retries. Sessions are in PostgreSQL and are preserved.
* **A multi-host (distributed) installation and Helm do not include this mechanism.**
* The Vector configuration (`pipeline/vector`) and third-party images (ClickHouse, Redpanda, PostgreSQL, Vector, MySQL) are not updated by a patch package.
* The root of trust is the embedded **signing** and **recovery** keys in `internal/releasekeys` (the private halves are not in the repository); revoked keys (the embedded list or a `*.revoke` record signed with the recovery key) are trusted by no path. Keys, the release process and what to do if a key is stolen: RELEASING.md.
* Accepted residual risks (from the independent review): new replicas are started with the tag (right before every start it is checked that the tag points to the signed id; starting with the tag ensures `up -d` does not touch running services if the host Compose version is the same);
  between `docker load` and `docker run` someone with root on the state disk could change the file (with root they already reach the Docker socket too); the address field of the `gwstate` file is written only by the update service and is not validated; `/_qs/status` publishes coarse status information (deliberate).
* In an offline (air-gapped) installation the package is a single file; the images are inside the package. To create a package, the images must have been built/pulled on a machine.

## Verification: what was tried

On real Docker (macOS arm64, Docker Desktop; an isolated `qspatch` project, alternative ports), starting from a **clean install** (`./install.sh`); every scenario was driven **from the browser** (Puppeteer: a real file input, START, the confirmation dialog, live monitoring).
During the scenario, 10 requests per second (login page, public API, `/version.json`, `/healthz`) were sent to the front door and numbered syslog events at 20 per second; at the end they were counted in ClickHouse (the event table is `ReplacingMergeTree`: the temporary duplicate rows of at-least-once delivery become unique with `FINAL` / after merging). Scripts: `scripts/patch-e2e/`.

| # | Scenario | Result |
|---|---|---|
| 1 | 2.0.0 → 2.1.0: control-plane + worker + ui, **schema 19 → 20** | `succeeded`, 72 s; **1060 requests, 0 errors**; **1652 events sent, 1652 in the store, 0 lost**; the 2.0.0 replicas also took traffic after schema 20 was applied; after refresh the installed version and the UI were 2.1.0, the "new version" warning appeared |
| 2 | All services in a single patch (+ `gateway`, `updater`, `snmp-trap`: self-update) | `succeeded`, 104 s; only an outage of ≈0.1 s while the front door was recreated (10 failures in 1318 requests, all "connection refused"); 2230 events, 0 lost |
| 3 | **Return to the previous version** from the UI | `succeeded`, 82 s; an outage of ≈0.05 s while the front door was restored (4 in 1134 requests); 1763 events, 0 lost |
| 4 | **After** the new worker is brought in and the old one retired, the new control-plane crashes and restarts (deliberately broken) | The crash was noticed in 2 s → **automatic rollback** (31 s): the previous worker image was restarted, and **after it was healthy** the new worker was removed; **436 requests, 0 errors**; 747 events, 0 lost |
| 5 | After the worker is retired, the operator presses **"Stop and roll back"** | `rolled_back` (38 s); **526 requests, 0 errors**; the card says "Update stopped and rolled back — stopped by the operator" (not an error); 877 events, 0 lost |
| 6 | In the middle of a run the **updater is killed** and started 20 s later | **Continued from where it left off** from the log, `succeeded` (81 s); **1112 requests, 0 errors**; 1751 events, 0 lost |
| 7 | The updater is killed **and** the prepared package (from the state disk) is deleted, then started | The run is not left half-done: **it is rolled back automatically from the log** (`rolled_back`, 48 s); **740 requests, 0 errors**; 1121 events, 0 lost |
| 8 | A **115 MiB** package is uploaded over a connection throttled to 2.5 MB per second through the public front door → control-plane → updater | In 47 s (longer than the server's 30 s read limit) **201**, signature and SHA-256 verified |
| 9 | A request with forged `X-Forwarded-For` / `X-Real-IP` / `Forwarded` headers; 300 clients stall leaving the body half-sent | The source address in the audit record is the real connection address (no forged values); front door memory 10 → 39 MiB (in the old behaviour 64 clients ≈ 73 MiB), normal requests are answered in 4 ms, and after the 15 s idle limit all 300 connections are cut |
| 10 | A control-plane-only patch (a Dashboards fix), 10 requests per second in the background | `succeeded` (35 s); **1196 requests, 0 errors**; 2007 events, 0 lost; the mapping tables and the Dashboards summary corrected themselves **without any report being run** |
| 11 | A corrupted package (1 byte in the payload); signed with an untrusted key; a wrong expected SHA-256 | All three are rejected in the UI with a clear Turkish message; no image was loaded, no trace was left in the preparation directory |
| 12 | A clean install with the setup wizard; `docker compose up -d --no-recreate` | All services healthy in ≈24 s, sign-in through the front door 200; after a patch no container is recreated |
| 13 | Which service carries which token? | `control-plane`: `UPDATER_API_TOKEN` + `INTERNAL_API_TOKEN` + `GATEWAY_TLS_TOKEN`; `worker`/`snmp-trap`: only `INTERNAL_API_TOKEN`; `gateway`: `GATEWAY_ADMIN_TOKEN` + `GATEWAY_TLS_TOKEN`; `updater`: `UPDATER_API_TOKEN` + `GATEWAY_ADMIN_TOKEN`. The `worker` on the same network cannot reach the updater at all; the front door's management endpoint gives 401 without a token |

Reading: in the **control-plane, worker and ui** swaps (scenarios 1, 4–7, 10) no request or event was lost. While **the front door itself** was recreated (scenarios 2, 3) connection refusals of about a tenth of a second were seen; this is a known, documented limit (below).

Unit/integration: `make test-patch` — package format/signature/digest attacks, the front door (routing, falling back to the backup, draining, client headers, trusted proxy chain, a half-sent body, connection limit, the front door's own probe so that a pinned replica counts as "healthy"), the engine (the happy path on a simulated Docker, an error at each step → rollback,
**rolling back a retired service**, cancel, restart during a run→continue / no package→rollback / consecutive interruptions→rollback, rejection of a second run, a manual rollback and the "installation changed outside the updater" rejection, a forged image id, a shifted tag, a payload changed during backup, a version mismatch, verification of the front door's routing), the Docker command templates, the environment not being passed on and secret value masking,
the admin API (role, token separation, streaming, a slow upload passing through the real middleware chain, 401 mapping), PostgreSQL advisory locks and concurrent migration (6 instances), the UI contract (the tab only for administrators, the CSRF path, translation coverage).
**Chunked upload (2.0.4):** in the update service open/append/duplicate and overlapping chunk/gap/file head and chunk digest/resume/resume after restart/expiry/idle with release of the lock (including the old single-request upload)/cancel/taking over a request whose connection dropped/rejected package/wrong
expected SHA-256 (`internal/updater/uploads_test.go`); in the control-plane relaying, the user in the session, chunks writing no audit record, a slow chunk that does not hit the 30 s read limit
and a stalled chunk that drops in a minute (`internal/api/patch_uploads_test.go`); in a cluster a slow and a stalled chunk through the relaying node
(`TestPatchUploadChunksRelayedToTheSourceNode`, needs PostgreSQL). For idle (the connection cannot be reached without `Unwrap`), taking over and the limit in the relaying node, the tests were seen to fail when the fix was reverted. Browser: `scripts/patch-e2e/upload-resume-ui.cjs` with the real UI (`next dev`) + the real control-plane patch endpoints +
the real update service upload code (Docker mocked, `TestPatchUploadBrowserHarness`): when going to another page the upload continues and the indicator is visible; on refresh the browser
warns and the same file continues from the offset on the server; a second administrator sees the running upload, is rejected, and cancels. **Not yet tried on real Docker and in the laboratory.**
There is a separate test for `.env` ownership that runs as root (`scripts/patch-e2e/root-env-ownership.sh`: in a Linux container, it rewrites a file belonging to another user). Rolling back a faulty migration was **not tried on real Docker**; it was tested with a simulated Docker (step error → rollback) and on a real PostgreSQL (lock, concurrent migration).

**Independent security review:** the code was reviewed by a separate, read-only agent (without looking at the results of the agent that wrote it). No bypass was found in the signature/digest chain; the functional and hardening defects found — rolling back a retired service was waiting for the wrong replica set, the stop flag was breaking the rollback's own waits, the control-plane upload timeouts could not be extended,
the front door could be exhausted with half-sent bodies, secret value masking missed the stack's own names, `.env` was moving to root ownership, the front door and worker carried the update service's token, untrusted client headers partly passed through, a run left half-done on interruption — were fixed; for each a test that fails first was added (that the test fails when the bug is brought back was also verified separately).

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| "There is no update service in this installation" | The `updater` profile is off: `./install.sh --with-updater`. |
| "Cannot reach the update service" | `docker compose ps updater`, `docker compose logs updater`; is the Docker socket mounted. When the service opens, the UI recovers by itself. |
| "The package is not signed with a trusted key" | Copy the publisher's `.pub` file to the trust directory (above). |
| "Another patch upload is running on this node" | The *Running and interrupted uploads* list shows who started it, when, and the last data time. If data is flowing wait for it to finish; if necessary *Cancel upload*. An upload that receives no data releases the place by itself after 60 s; there is no need to restart the service. |
| The upload was interrupted (the tab was closed, the connection dropped) | Choose the same file again: the upload continues from where it left off on the server. A partial upload is kept for 1 hour, then deleted. |
| "Cannot be applied: … downgrades are rejected" | The patch must be newer than the installed version; the installed version is `.env` → `QUBESIGHT_VERSION` / the update record. |
| Preflight "… is not healthy" | Fix that service first; an update does not start on unhealthy infrastructure. |
| `docker compose up` "pull access denied" | Patch images were loaded locally; they are not pulled from a registry. Verify the image is loaded with `docker image ls qubesight/*`. |
| The run is `failed` ("automatic rollback could not be completed") | See which service is on which image with `docker compose ps`; `docker compose logs updater`; the backups are in `…/qubesight-updater/backups/<run>/` (`env.snapshot`, `metadata.dump`). |
| The updater restarted in the middle of a run | The run continues by itself from the persistent log (at most 3 times). |

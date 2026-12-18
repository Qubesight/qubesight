# QubeSight Installation Guide (from scratch)

This document describes how QubeSight is installed on a clean machine, what the installation **does by itself**, and what it does not do.
Every step has been tried on a real clean install (Docker Desktop, Apple Silicon; for the results see [Verification](#verification-what-was-tried)).

## Which path should I choose?

| Path | When | Command |
|---|---|---|
| **From the browser (recommended)** | Installation with nothing to type in the terminal, step by step with live progress; a single machine (demo, test, single server); image access is available, or an offline package | `npm run setup` / `./install.sh --web` |
| **Offline package** | A server with no internet: unpack the package, one command — the images and the model come from the package ([Offline setup](#offline-setup-a-single-package-a-single-command)) | `./install.sh --web` or `./install.sh` |
| **A. Single command** | Scripted/automated install, CI, a machine without Node.js | `./install.sh` |
| **B. The `qubesight-setup` wizard** | Offline (air-gapped) package; with a Go binary, without Node.js | `qubesight-setup serve` |
| **C. Local development** | Developing UI/Go code | `npm run dev` (README -> Mode 2) |

Browser installation and A use **the same install engine** (`install.sh`): the web wizard only collects the options and drives the script, it does not rewrite the installation itself. B sets up the same stack
(the same `docker-compose.yml`, the same `pipeline/` configurations) with Go; the copy it uses is embedded in the `qubesight-setup` binary, when the files at the root change `make sync-stack`
is run, and `TestStackAssetsMatchRepo` catches any divergence.

## Prerequisites

- **Docker Engine + Docker Compose v2** (`docker compose version` must work; the user must be in the `docker` group or be root).
- ~**6 GB** of free RAM (allocated to Docker) and ~**10 GB** of disk. At idle the whole stack uses ≈ 1.6 GB RAM; ClickHouse's upper limit is 4 GB.
- Free ports: 3000 (UI), 5140 (syslog), 9092 (Kafka), 162/udp (SNMP trap) and, for local access, 8085, 8123, 9002, 8088 (all can be changed with `.env`).
- Internet for building from source (Docker Hub, `docker.redpanda.com`, Go/npm packages). For a server without internet see [Offline setup](#offline-setup-a-single-package-a-single-command).
- For browser installation, also **Node.js ≥ 20** (only to run the wizard; there are no dependencies, `npm install` is not needed). Ubuntu's own `nodejs` package is usually far too old: `curl -fsSL https://deb.nodesource.com/setup_22.x | sudo -E bash - && sudo apt-get install -y nodejs`. If there is no Node.js, `./install.sh` (path A) is used.
- If prerequisites are missing or broken (no npm, an old Node.js, a half-finished package install, Docker not installed/not running/no permission, no Compose v2) `./setup.sh` checks them and on Ubuntu/Debian, with your consent, fixes them and starts the wizard (`--yes`, `--check-only`). It does not require Node.js.
  It writes the messages in English, or in Turkish with `--lang tr` or `QS_INSTALL_LANG=tr` (the server's locale is not used, the same rule as `install.sh --messages`), and gives the same language to the wizard. It recognizes Podman (with `podman-docker`) through `podman info`;
  `--check-only` also reports on Podman whether the boot unit `qubesight-podman-start@.service` (written by `./install.sh` as root) is installed. The other options are passed to the wizard (`./setup.sh --local-only --http`, `./install.sh --web --local-only` are the same).
- **Podman and restarts**: on Docker, `dockerd` itself starts the "restart: unless-stopped" containers at boot; on Podman there is no such process and the distribution's `podman-restart.service` unit
  only starts those whose restart policy is `always` (podman 4.9-5.7; 5.8+ `should-start-on-boot`). QubeSight containers are `unless-stopped`, so **this unit alone is not enough** (on 2.0.140 and earlier
  rootful podman installations the containers stay `Created` after a power cut). `./install.sh` (root, rootful podman) therefore writes the product's own unit:
  `qubesight-podman-start@<project>.service` (the script is `/usr/local/sbin/qubesight-podman-start`; `<project>` = `COMPOSE_PROJECT_NAME`, default `qubesight`). Once the network and the data disk
  are ready at boot (after `podman-restart.service`) the unit starts the `unless-stopped`/`always` containers of **that Compose project only**, retries those that do not start for a few rounds, then (on CNI) re-verifies
  the hairpin rules. Unlike Docker, Podman does not keep the "was stopped by hand" information: services stopped with `docker compose stop` come up again on reboot (for a permanent stop use `docker compose down`
  or `sudo systemctl disable qubesight-podman-start@<project>`). `podman-restart.service` is also enabled (if it is off) and recorded in the `.qs-install-state` file (the virtual IP and vault containers are `always`);
  `./uninstall.sh` disables only what the install enabled and deletes the `qubesight-podman-start`/hairpin units. Running `./install.sh` again rewrites the unit as it was (idempotent).
  Joining a cluster node (the `qubesight-node` project) installs the same unit and leaving the cluster removes it; the vault server uses `--restart=always` containers, so it relies on `podman-restart.service`
  (marker: in the node/vault directory `.qs-podman-restart-enabled`). Rootless podman is not supported: the install prints the commands `systemctl --user enable podman-restart.service` and `loginctl enable-linger`.
  **Existing installations** do not get this unit through a patch (a patch does not touch host files): run `sudo ./install.sh` once on every podman server (data and settings are kept).
- When `npm run setup` starts it checks the Node.js version, Docker Engine (installed, running, access permission) and Compose v2; if anything is missing the wizard does not open and it prints the install command for each missing item (`--skip-engine-check` skips this start-up check; the wizard's own system check still runs).

## Browser install: `npm run setup`

```bash
git clone <REPO_URL> qubesight && cd qubesight
npm run setup            # or: ./install.sh --web   ·   make setup-web
```

The command starts a web server (default **https://localhost:3000**; 3001-3010 if that is taken) and prints the link; if this machine has a desktop browser it **opens by itself**. From here on it is all in the browser:
there are no passwords, questions or options in the terminal.

**HTTPS and the first warning.** The wizard serves HTTPS (a self-signed certificate; the password and the single-use key do not travel in plain text on the network). The browser shows a certificate warning on first open: compare the **SHA-256 fingerprint** shown in the terminal and at the bottom of the page
with the one in the warning and continue. When the install finishes the product uses **the same certificate**, so the warning does not appear again ([details](#https-and-gui-certificate)).

| Step | What is done |
|---|---|
| **0. Type** | **New installation** (the steps below) or **Restore from backup** (brings a lost system back from its backup; see below) |
| **1. System** | Docker + Compose v2, the memory/CPU allocated to Docker, free disk, Python (for the recommendation), the default ports and **the existing installation** are checked; if there is a problem the reason and the way to fix it are written, and you continue with **Check again** |
| **2. Admin** | Username and password: *generate a strong password* (recommended; shown once at the end of the install) or your own password (the rules are marked live). There is no such step on an existing installation: the existing administrator is kept |
| **3. Network** | The server's address (the name Kafka advertises; detected IPs with one click), access (from the network / this machine only), **ports** (a free/in-use check for each, with a "use this port" suggestion) and the time zone |
| **4. Components** | Guardium archive restore (MySQL), the automatic update service, the ClickHouse S3 tier (MinIO); whether the images are built from source |
| **5. Retention** | The number of hot days (ClickHouse), the cold store location (local MinIO / external Object Lock S3 / none), the lock period and bucket; for an external store the address, HTTPS and keys ([details](#hot--cold-data---hot-days---cold-)). **Backup location**: locked store (when the cold store is on; the settings backup lock period) / SFTP (server, port, user, password, directory; the server key is fetched with *Read from the server* and confirmed, and tested with *Test the connection*) / later. **Backup passphrase** (if left empty the default passphrase is `qubesight`) |
| **6. Load** | Optional *expected TPS*: an environment recommendation (worker, Vector, Redpanda, ClickHouse, disk) is calculated [from the same model](PERFORMANCE.md), it says **whether it is enough for this machine**, and the resource limits can be written to `.env` |
| **7. Summary** | The choices, the "what will happen" list, **Start installation** |
| **8. Install** | The stage list (check -> configuration -> [recommendation] -> port -> build -> start -> health -> verification) progresses live; the detailed `docker compose` output streams; there are **cancel** and **retry**; if there is an error a hint is given according to its cause (port in use, disk full, network, memory, ...) |
| **9. Done** | Sign-in details (show/copy the password), the UI / syslog / Kafka / SNMP addresses, next steps, and **Open QubeSight** |

**Restore from backup (disaster recovery).** If *Restore from backup* is chosen in the first step, the wizard installs with `install.sh --restore-from` ([details](DISASTER_RECOVERY.md#recommended-path-2026-10-23-backup-passphrase--backup-location)).
The *Admin* and *Retention* steps are absent; a **Backup** step takes their place: the backup location — **locked store** (address HOST:PORT, bucket — default `qubesight-worm` —, HTTPS, access and secret key) or
**SFTP** (server, port 22, user, absolute folder, the `SHA256:…` server key fingerprint, password) —, the source system's **backup passphrase** (a single field, show/hide; it is not a new passphrase) and the optional
*number of recent days to load into ClickHouse* (empty = the hot days in the restored settings; 7-3650). The Network, Components and Load steps are as in a new install. Users and their passwords, integrations,
hot/cold data and backup settings come from the backup, so they are not asked; a temporary administrator password that is not shown is generated for the first start and the restored database invalidates it: when the install finishes
you sign in with **your account on the backed-up system**. Two more stages appear on the install screen: *Opening the backup* (`restore_keys`) and *Restoring settings, users and keys* (`restore_data`, seconds).
The ClickHouse data does not hold up the install: when the install finishes it returns in the background in the control-plane; during that time the UI shows a progress strip on every page, dashboards and reports may be incomplete, incoming logs wait in Kafka (nothing is lost), and alarms and notifications pause ([details](DISASTER_RECOVERY.md#recommended-path-2026-10-23-backup-passphrase--backup-location)).
If the backup cannot be opened (wrong passphrase, unreachable store, a fingerprint that does not match) the reason is written, and **Fix backup details** takes you back to the fields to try again. The backup passphrase, the store keys and the SFTP
password are given to install.sh only through environment variables (`QUBESIGHT_BACKUP_PASSPHRASE`, `QS_RESTORE_S3_ACCESS_KEY`, `QS_RESTORE_S3_SECRET_KEY`, `QS_RESTORE_SFTP_PASSWORD`): they are not written to the command line, the log,
`.env` or the browser storage.

**Install settings in the backup (2.0.4).** Every successful install and re-run writes this server's install settings (server address, listen address, seven ports,
time zone, components, virtual IP, HTTPS, version; no secrets) to PostgreSQL (`system_settings 'install_profile'`, `control-plane -set-install-profile`, JSON from standard
input); the record goes into the settings backup. *Test the backup* (`-disaster-restore --check --describe`) reads the backup from start to end and reports these, this server's **place in the cluster**
(single server / the first returning node of the cluster / rejoining a cluster that is up) and the version that took the backup:

- **Rejoining the cluster:** the *Network* and *Components* steps are skipped; the values come from its place in the cluster and from the settings in the backup, and in the summary they are shown read-only as "(from its place in the cluster)". The summary says
  the data will come **from the cluster**, not from the backup; the virtual IP is in the cluster's definition, and the install does not touch it. The last page says "rejoined the cluster as node-1; the data was synced from the cluster", shows the log intake addresses and the fingerprint of the cluster's GUI certificate, and links to the **Cluster** tab.
- **Single server / first node:** *Network* and *Components* are filled in with the settings in the backup (once per backup; what you change is kept). When returning to a different machine, if
  the old IP address is not this server's the server address is not written (the DNS name is kept); on a single server the virtual IP is carried too.
- If the backup was taken with **a newer version** than this install package (the backup's schema is newer than this package knows), the test says so before the install: "an install package of at least version X is required"
  ([details](DISASTER_RECOVERY.md#backup-version-and-install-package-2026-10-27)).

The last page shows the product's UI with an `https://` address even if the wizard was opened with `--http` (the UI is HTTPS). The bash version in the system check is read independent of the locale
(on a Turkish locale `bash --version` prints "sürüm" and so appeared empty on Oracle Linux 8). The summary's "What will happen" list says that the ready-made images
will be used if the images will not be built.

**Port 3000 and switching to the UI.** The wizard runs on 3000, and the product's UI is also on 3000 by default. So if the UI port is chosen the same as the wizard's port, `install.sh` starts the front gateway
(`gateway`; the **only** service that holds the UI port on the host) **deferred** with `--defer-gateway`, installs and verifies everything else. When you press **Open QubeSight** the wizard releases the port,
`./install.sh --start-gateway` starts the front gateway and the page redirects **at the same address** to the sign-in screen (a few seconds). If the front gateway does not start, the wizard takes the port back, shows the error and it can be retried.
Because the password is shown only on this page (it is also kept in `.env` as `BOOTSTRAP_ADMIN_PASSWORD`) **save it first**, then open. If the UI port is different this handover is not needed: the front gateway starts immediately and the wizard gives the link.

**Remote server.** In an SSH session or on a headless Linux there is no browser, so the wizard starts **reachable from the network** and you open the link it prints on another computer. The link is **HTTPS** (the certificate covers this server's names and IPs;
if you will connect by a DNS name give `--allow-host name`: the name is both accepted and added to the certificate). Still, use it only on a network you trust, or bind only to `127.0.0.1` with `npm run setup -- --local-only` and use a tunnel:

```bash
ssh -L 3000:localhost:3000 user@server      # in another terminal; then on the server: npm run setup -- --local-only
```

**Security model.**

- The **single-use key** in the link is generated randomly when it starts (256 bits), only its digest is kept in memory, it is valid for **15 minutes** and used once. It is carried in the `#` fragment of the URL:
  it does not go to the server, does not enter logs or the `Referer`; the page supplies it with a request header and deletes it from the address bar. It is never accepted in the query string (`?token=`).
- After the key exchange the session continues with an **HttpOnly + SameSite=Strict** cookie (6 hours) and is **pinned** to the address of the first client; every request that changes things also requires a **CSRF** header; `Host` is accepted only from this machine's names/addresses
  (and `--allow-host`) (DNS rebinding). Wrong key attempts are limited; an unused wizard closes itself (15 min key lifetime, 1 hour of silence after the session).
- **Transport is HTTPS:** the session cookie is `Secure`; plain `http://` requests are redirected from the same port to `https://` (only `/healthz` answers in plain). The certificate is **persistent** in `secrets/tls/` and someone else's (corporate) certificate there is **never overwritten**.
  `--http` can be used only with `--local-only` (automation/test).
- The install output is shown in the browser and at the same time appended to `install.log` in the source directory (masked, readable only by root): even if the browser is closed or the wizard exits, the whole of the error stays on the server.
- The wizard **only runs `install.sh`**; the password is not written to the command line (the environment variable `QUBESIGHT_ADMIN_PASSWORD`), is masked in the log and is not stored in the browser. If you choose your own password it is
  written plainly to `.env` (0600) — the same behavior as the first password `install.sh` generates; so it cannot contain spaces, quotes, `$`, `#`, `\`.

**Options** (`npm run setup -- ...`): `--port N`, `--host ADDRESS`, `--local-only`, `--allow-host NAME`, `--public-host ADDRESS`, `--http` (only with `--local-only`), `--no-open`, `--lang tr|en`, `--repo DIR`.

**Cloud / NAT server.** The server's public address does not appear on the network interface; on AWS, Azure and Google Cloud the wizard reads the public IPv4 address from the instance metadata service (169.254.169.254),
writes the link first with that address and accepts requests arriving at that address. For another name/address (NAT, a DNS name) give `--public-host ADDRESS`. Unknown names still get 421
(DNS rebinding protection). In every case the SSH tunnel option is also printed: `ssh -L 3000:localhost:3000 user@server` and on your own computer `https://localhost:3000/#t=…`.

**Interruption and restart.** If you close the page the install continues; when you reopen it (in the same browser) you follow from where you left off. If you stop the wizard with `Ctrl+C` the running install is stopped;
if the install is complete but the UI was not handed over, the front gateway is started. It can always be re-run: existing secret values and data are not touched. If a running install is found the first step says so,
the admin step is skipped and only the settings you chose are applied.

## Offline setup (a single package, a single command)

Everything to be done on the customer side:

```bash
tar xzf qubesight-<version>-offline.tar.gz      # e.g. under /opt: the install directory is where the package is unpacked
cd qubesight-<version>-offline
./install.sh --web          # from the browser (recommended; Node.js ≥ 20; the same as npm run setup)
# or ./install.sh           # from the terminal, with questions
```

No flags are needed; the install finds or asks for everything else itself:

- **Images**: `images/IMAGES.txt` (image, id, file), `images/SHA256SUMS` and `images/*.tar.gz`. install.sh finds the package itself (the install directory, then the parent
  directory; if elsewhere, `QUBESIGHT_BUNDLE_DIR=/path`), verifies each archive with SHA-256 before loading and loads the ones not on the server with `docker load` / `podman load`.
  On a corrupt or missing archive it names it and stops. The stamp of a package that was loaded once (`.qs-bundle-images`) makes a re-run load only the missing ones; a new
  package replaces an image on the server with the same tag but a different id with the package's. The cluster images are also inside the package (Keeper, etcd, Patroni, keepalived): when
  adding a node the product transfers them from this server to the new node.
- **Build**: if `--build` / `--no-build` is not given, and all the images of this configuration (the product images tagged QUBESIGHT_VERSION and the third-party images) are
  ready on the server, **nothing is built**. If some are missing and the server cannot reach Docker Hub, it stops without trying to build and counts the missing ones ("unpack the offline package and install with the
  ./install.sh inside it"). In the web wizard the *Build the images from source* switch comes **off** when a package is present or the images are ready, and says why; if turned on
  `--build` is sent.
- **Embedded language model**: the package carries no model. If exactly one `models/<anything>.gguf` exists next to `install.sh` (an older bundle, or a file you put there) it is used as if
  `--assistant-model` were given; with several files none is taken. Without a file nothing is provisioned and nothing is downloaded (see *Embedded language model* below).
- **Data disk**: see below.

The offline package is produced in the official release process.

### Data disk (`--data-dir`, `QUBESIGHT_DATA_DIR`)

If the server's root disk is small and there is a separate large disk for data (e.g. `/data`):

- **Detection**: the install finds mounted disks **larger** than the disk of the install directory: a local, writable file system (ext*, xfs, btrfs, zfs, f2fs, jfs); with at least
  20 GiB free and both larger and with more free space than the install disk. Not counted: network file systems, tmpfs/overlay, `/boot`, `/run`, `/var/lib/docker`,
  `/var/lib/containers`, Azure's temporary disk (`DATALOSS_WARNING_README.txt`) and the device where the install directory is (bind mounts included). The same rule is in install.sh
  (`datadisk_candidates`) and in the web wizard (`scripts/installer/lib/datadisk.mjs`).
- **Question**: in the terminal the first install lists the disks with their free space and suggests the largest (`Data directory [/data/qubesight]:`; `.` is the install directory). In the web wizard
  the **Data disk** section of the *Components* step shows the same list; the default is the largest suitable disk. With `--yes` no question is asked and the data stays in the install directory
  (automation such as marketplace first boots does not change); flag: `--data-dir /data/qubesight`.
- **Mechanism (why not a bind mount + fstab)**: `QUBESIGHT_DATA_DIR` is written to `.env`. The `docker-compose.yml` mounts have the form `${QUBESIGHT_DATA_DIR:-.}/clickhouse_data`
  (clickhouse_data, redpanda_data, minio_data, archive_drop; `CLICKHOUSE_COLD_DIR` is also moved into the data directory). Growing named volumes
  are given as `${QUBESIGHT_VOL_VECTOR:-vector_data}`: the Vector disk buffer, PostgreSQL (`metadata_pgdata`), backups (`qubesight_backups`), the language model
  (`qubesight_models`), the Guardium restore MySQL and its temporary directory. When the key is empty a named volume is used; on a new install (while the volume does not exist yet) install.sh sets
  the key to `<data directory>/<volume name>`. The install directory stays where it is: the update service, patches, cluster extra files (`docker-compose.cluster.yml`,
  `COMPOSE_FILE`) and rollback scripts always use `QUBESIGHT_HOST_DIR`, and none of them needs to change. The configuration resolved with the setting absent is exactly the old one:
  existing installs **do not change at all** with a patch or a re-run, and no container is recreated. With a bind mount + fstab, on the other hand, the script's own directory
  would be mounted over during install, named volumes would still stay on the root disk, and rollback would leave traces in two places (fstab, the directory).

- **Restart**: so that the container engine does not start before the data disk is mounted, `RequiresMountsFor=<data directory>` is written for `docker.service` / `podman.service` / `podman-restart.service`
  (`/etc/systemd/system/<unit>.d/50-qubesight-data.conf`; the method of the marketplace first boots; also for `qubesight-podman-start@.service`). If the disk is not mounted at boot the
  services do not start, and nothing is silently written to the empty mount point on the root disk. The disk itself must be in `/etc/fstab`; if not, the install warns.
- **Changing**: the data directory is chosen only at first install. If a different `--data-dir` is given on an install that has data, the install stops (the web wizard refuses too).
  Moving is a maintenance job: stop the services (`docker compose stop`), copy the data directories and volumes to the new place (`cp -a`), write the new paths to the `QUBESIGHT_DATA_DIR` and
  `QUBESIGHT_VOL_*` values in `.env`, `docker compose up -d`; delete the old one after verifying.
- **Removal**: `./uninstall.sh` also deletes the install data in the data directory (only the known subdirectories and the `QUBESIGHT_VOL_*` paths; the directory itself if it is left empty) and
  removes the boot-order settings.
- **Cluster**: a node set up with the install script (the first node) moves to the cluster with this setting (the cluster extra file does not redefine the volumes); on rejoining the cluster the Redpanda and
  PostgreSQL data is cleaned from the data directory. The data of wizard-added nodes is in `/srv/qubesight-node` (independent of this setting).

## Path A: `./install.sh`

```bash
git clone <REPO_URL> qubesight && cd qubesight
./install.sh
```

The script does the following in order (all of it can be re-run; it **does not touch** existing secret values and data):

1. **Pre-check:** Docker/Compose v2, port conflicts, memory and disk.
2. **Generates the secret values:** `.env` (0600) and `secrets/` (0700): the PostgreSQL passwords, the ClickHouse password, the inter-service token (`INTERNAL_API_TOKEN`),
   separate tokens for the update service, the front gateway and GUI certificate management (`UPDATER_API_TOKEN`, `GATEWAY_ADMIN_TOKEN`, `GATEWAY_TLS_TOKEN`), `GUARDIUM_SECRET_KEY`, the restore MySQL password and a random **first administrator password**.
   `secrets/tls/` (0755) is prepared for HTTPS; the certificate names (`GATEWAY_TLS_HOSTS`) are compiled from the public address, the server name and the IP.
3. **Installs the services:** `docker compose build`, then `docker compose up -d`; the order is ensured by `healthcheck` dependencies
   (metadata-db/ClickHouse/Redpanda -> control-plane -> worker -> ui; vector after Redpanda).
4. **Verifies:** waits for all services to be healthy; tries **that HTTPS works** (a TLS handshake), the API `/readyz` (metadata + ClickHouse + worker) and **the administrator sign-in through the UI proxy**.
5. Prints the UI address (`https://…`), the certificate fingerprint, the administrator user and (only on the first install, once) the first password.

Options: `--public-host HOST` (the address Kafka advertises), `--vip ADDRESS[/PREFIX]` / `--no-vip` (the log intake virtual IP, below), `--admin-user NAME`, `--with-restore|--no-restore`,
`--with-minio|--no-minio`, `--with-assistant|--no-assistant` (+ `--assistant-model FILE`; the embedded language model, below), `--hot-days N`, `--cold-years N`, `--cold-mode local|external|off` (+ `--cold-endpoint`, `--cold-secure`, `--cold-bucket`, `--cold-access-key`, `--cold-secret-key`; below), `--expected-tps N` (+ `--ingest-path`, `--sql-profile`, `--no-apply-sizing`), `--no-tls|--with-tls`, `--tls-cert FILE --tls-key FILE`, `--no-build`, `--no-start`, `--timeout SEC`, `--yes`. `./install.sh --help` lists them all.

Options that the web wizard uses and that can also be given by hand: `--set KEY=VALUE` (only the allowed `.env` keys: `*_PORT`, `BIND_PUBLIC`, `BIND_ADMIN`, `COMPOSE_PROJECT_NAME`, `TZ`, `GATEWAY_TLS` (on|off), `GATEWAY_TLS_EXTRA_HOSTS`; repeatable),
`--progress` (machine-readable `##QS ...` progress lines), `--defer-gateway` / `--start-gateway` (defer the front gateway / start only it) and, for the first administrator password, the `QUBESIGHT_ADMIN_PASSWORD`
environment variable (not written to the command line; generated randomly if not given). When run without flags the output is as before. `--web` opens the web wizard with the same command.

### Virtual IP for log intake (`--vip`)

Asked at first install (the Network step in the web wizard; in the terminal a question or `--vip ADDRESS[/PREFIX]`). **It is recommended on a single server too:** Guardium
(the syslog and SNMP trap target), Filebeat and the other sources are pointed at this address from the start. Later, when a cluster is set up (Backup and Disaster
Recovery -> Cluster -> Join cluster) the same address moves with keepalived to the healthy server; the sources do not have to be reconfigured.

- The address must be in the server's subnet and free on the network (checked with `arping`); if no prefix is given the server interface's is used.
- `BIND_PUBLIC` must be `0.0.0.0`: ports bound to a single address do not receive traffic arriving at the virtual IP.
- VRRP does not run on a single server: the `qs-keepalived` container adds the address to the interface, announces it, and takes it back when it stops (no multicast). When a cluster
  is set up the wizard recreates the same container in keepalived mode with a peer list; `install.sh` does not touch a container that has peers.
- The default of the Guardium SNMP target is the virtual IP. To change it: `./install.sh --vip NEW` (single server) or Cluster -> Virtual IP (in a cluster).
  To remove it: `./install.sh --no-vip`. The `.env` keys: `QUBESIGHT_INGEST_VIP`, `QUBESIGHT_INGEST_VIP_PREFIX`, `QUBESIGHT_INGEST_IFACE`.
- At the end of the install it is verified that the address is on the interface and that the log port (5140) can be connected to over the virtual IP.

### Hot / cold data (`--hot-days`, `--cold-*`)

Asked at first install (the **Retention** step in the web wizard, the "Data Retention" section in `qubesight-setup`; questions or flags in the terminal):

- **Hot:** the last N days of activity logs stay in ClickHouse (fast queries). `--hot-days N`, default **365** (1 year), at least 7. Older data stays only in the locked store and is queried from there.
  The mode of the hot boundary is `--hot-mode days|disk` (default **disk**: until the ClickHouse disk reaches `--hot-disk-percent` fullness, default 85%). If `--hot-mode` is not given, the explicitly given limit chooses the mode: only `--hot-days N` -> days mode, only `--hot-disk-percent N` -> disk mode; if both are given without a mode the install stops (2.0.108). Marketplace first boots pass `--hot-days` only if `QS_HOT_DAYS` was given.
- **Cold:** every 10-minute block is written as Parquet to an S3/MinIO bucket locked with **Object Lock (COMPLIANCE)** and kept for M years.
  `--cold-years N`, default **5**, 1-30. **Until the lock period expires nobody, the administrator included, can delete or modify these files; the bucket cannot be deleted,
  the space cannot be freed** — plan the disk/store capacity accordingly. The control-plane creates the bucket (`--cold-bucket`, default `qubesight-worm`) at first start.
- **Location (`--cold-mode`):**
  - `local` (Community, default): the MinIO in this stack (the `minio` profile turns on by itself). The MinIO root user name and password are generated randomly
    (`MINIO_ROOT_USER`/`MINIO_ROOT_PASSWORD`), and the control-plane connects to `minio:9000` with this identity. It protects against the application/database administrator,
    it does not protect against the server's root user (deleting the disk). Because MinIO's official images were removed, the server and `mc` are built at install from the tagged source
    (`deploy/minio/Containerfile`, ~3-4 min, GitHub access required); if you have a ready image give it with `MINIO_IMAGE`/`MINIO_MC_IMAGE`.
  - `external` (Enterprise): an Object Lock-capable S3/MinIO on another server. `--cold-endpoint HOST:PORT` (the name cannot contain underscores; HTTPS if
    given with `https://`), `--cold-secure [true|false]`, `--cold-access-key`, and for the secret key the `QUBESIGHT_COLD_S3_SECRET_KEY` environment variable (recommended;
    the command line is visible with `ps`) or `--cold-secret-key`.
  - `off`: no cold tier (the old behavior).
- Without asking questions: `./install.sh --yes --hot-days 365 --cold-years 5 --cold-mode local` ·
  `QUBESIGHT_COLD_S3_SECRET_KEY=… ./install.sh --yes --cold-mode external --cold-endpoint 10.0.0.9:9100 --cold-secure --cold-access-key qs-writer`
- With `--yes` the default on a new install is `local`; an install from before this feature does not change when re-run without flags (the cold store stays off).
  The choice is kept in `.env` (`QUBESIGHT_HOT_DAYS`, `QUBESIGHT_COLD_*`) and preserved in later runs. The control-plane reads these values **only at first start**;
  on a running install the setting is changed from the UI.

### Embedded language model (`--with-assistant`, `--no-assistant`, `--assistant-model`, `--assistant-memory`)

**QubeSight ships no language model and downloads none.** The product carries the model server (llama.cpp, compose profile `assistant`); you bring a model of your own
as a **GGUF file**. Download a GGUF build of the model you choose from its publisher and **check its licence**: that licence applies between you and the publisher,
not under the QubeSight licence. The model runs on this server and sends no data outside.

What works **without any model:** everything rule-based. Ask a question falls back to the rule-based answer ("Show the rule-based result now"), the Daily summary uses its
template text, Investigate shows its evidence without a written explanation. A model adds better question understanding and written explanations; the assistant chat and the
AI that creates rules/reports need a large model provider (Settings -> Assistant -> providers, Enterprise).

- **New install:** an interactive install asks. With `--yes` and in the browser wizard the **service** is **on** by default if the server is sufficient: the memory Docker sees
  **≥ 11 GiB** and **≥ 4 cores** (base stack ≥ 6 GiB + the assistant service, limit 6 GiB by default; on a 12 GB server Docker sees ~11.6 GiB). Below that it comes off and the install says
  so with a warning; `--with-assistant` still turns it on. `QS_ASSISTANT_AUTO=0` turns off automatic enabling on a non-interactive new install. While no model is loaded the service
  just waits for one.
- **Existing install:** a re-run without flags does not change the choice (on stays on, off stays off). **An upgrade keeps the model it already has** (the older built-in model file keeps working and
  is never deleted or downloaded again). A re-run never touches the model unless you give `--assistant-model`.
- **Three ways to load a model** (the first is the usual one):
  1. **Settings -> Assistant** (admin): *upload* the `.gguf` file from the browser (resumable chunked upload). GGUF files only; the default limit is **16 GiB** (`QUBESIGHT_MODEL_UPLOAD_MAX_BYTES` on the control plane raises or lowers it).
  2. **`./install.sh --assistant-model FILE`** (also on a re-run): the file must start with the GGUF magic bytes; it is copied into the models volume as the active model (`model.gguf`, with `model.json` and a new `.model-generation`); the
     source file is kept. It does not turn the profile on by itself: combine it with `--with-assistant` or the new-install default. The browser wizard has no file field: it explains this and you add the model afterwards.
  3. **The `incoming` directory:** copy a `*.gguf` file into the `incoming/` directory of the models volume (with `--data-dir` it is `<data dir>/qubesight_models/incoming` on the server; otherwise it is inside the `qubesight_models` volume, e.g. `docker compose cp FILE assistant:/var/lib/qubesight/models/incoming/`; the path Settings shows is the one inside the container),
     then activate it in Settings -> Assistant -> **Ready models**. The installer's last lines name the path when it is known.
- **Ready models, one active (2.0.141).** The `incoming/` files and every replaced model are the *ready* models of the node; `model.gguf` is the active one. Activating B while A is active keeps A: it is hard-linked
  into `incoming/` under its own file name first (same filesystem, no extra disk), then B is renamed onto `model.gguf` and the manifest follows (`model.json.next` makes a crash at any point recoverable at the next start: A or B is active, no file is lost).
  A different file with A's name is kept (A becomes `<name>-<8 hex of SHA-256>.gguf`); an identical one is not duplicated. The active model cannot be deleted (`409 model_active_delete`); **Deactivate** (`POST /api/v1/analysis/assistant/model/deactivate`) turns it off and keeps the file in the ready list, where **Delete** removes it. In a cluster the other nodes follow (their model returns to their own ready list).
  The library is per node: only the active model is copied between cluster nodes. `./install.sh --assistant-model` still replaces `model.gguf` in place and does **not** keep the previous model in the list.
- **Fitness check.** After a model is activated (and on demand) a small fixed set of tasks runs on it: a JSON query plan like the one Ask needs, a Turkish and an English task, and a speed
  measurement. The verdict is **ok** (loaded and passed), **weak** (usable, but e.g. it cannot produce a reliable plan, is below ~3 tokens/s, or may not fit the memory limit; the reasons are listed),
  **failed** (loaded but no test request was answered) or **unknown** (no active model on this node, or the check was interrupted). A weak or failed model stays active and nothing waits for the check.
- **Sizing for a bigger model:** the default is a 6 GiB memory limit and 4 threads. Rule of thumb: **memory limit ≥ model file size + about 2 GiB** at the default 4096-token context (a larger context needs more, see *Context size* below). Without editing files by hand:
  `./install.sh --assistant-memory 12G --assistant-cpus 8` (or `--assistant-threads N`); the values are written to `.env` (`ASSISTANT_MEMORY`, `ASSISTANT_CPUS`, `ASSISTANT_THREADS`), validated, and applied on re-run. A server
  with less than the sizing threshold may need a bigger VM.
- **Context size:** Settings -> Assistant -> Local assistant -> **Context** (admin) sets the local model's context to 4096 (default), 8192, 16384 or 32768 tokens for the whole cluster (**Ask AI with tools needs 16384 or more**).
  The control plane writes it to `.assistant-context` in the models volume and the assistant's start script (wrapper 3 or later) restarts the server with it, no compose change. Every choice shows its memory estimate:
  `model file + tokens x cache per token (from the GGUF metadata) + 1 GiB` (calibrated on measured lab runs, kept above them); for a 9B Q4 model (5.15 GiB file) 6.7 GiB at 4096, 8.4 GiB at 16384, 10.7 GiB at 32768.
  A value the memory limit cannot hold is warned about before saving; if the server then cannot start, the script falls back to 4096 and the card says so. From wrapper 4, a server that is killed twice (exit 137) at the same context within 30 minutes is stepped down one level (32768, 16384, 8192, 4096) and stays there until the setting, the model or the memory limit changes (`.assistant-deaths` and `.assistant-stepdown` in the models volume; the state line says `reason=oom`).
  Raise the limit with `./install.sh --assistant-memory 12G` (or `ASSISTANT_MEMORY=12G` in `.env`) and re-create the assistant: `docker compose up -d --no-deps --force-recreate assistant`.
  On a cluster node added with the wizard put `ASSISTANT_MEMORY=12G` in `/opt/qubesight-node/.env` (re-rendering never overwrites it) and run the same command in `/opt/qubesight-node`.
  An assistant service with an older start script (wrapper 1 or 2) keeps running at 4096; `./install.sh --update-assistant` (or Re-render node files on a wizard node) moves it to wrapper 4.
- **Cluster:** the model is uploaded on one node and copied to the others automatically (the control plane keeps them in step by the model manifest); the service on every node restarts on the new model by itself.
- **An error does not stop the install:** if the file you gave is not GGUF or cannot be copied the install ends with a warning ("completed, warning" in the web wizard); load the model later from Settings -> Assistant.
- To turn the service off: `./install.sh --no-assistant` (a model in the volume stays there).

### Models we tried

A short list of models tried by us, **not a recommendation or an endorsement**; the model's own licence applies to you.

| Model | File | Notes |
|---|---|---|
| Gemma 3 4B instruction-tuned | Q4_K_M quantisation, about 2.5 GB | The previous built-in model; works within the default 6 GiB / 4 threads. |

### Expected event rate (TPS) and environment recommendation

In an interactive run the script (after the public address, **once**) asks "How many events per second (TPS) do you expect?"; if you leave it empty you measure later with **System and cluster -> Capacity**. If you give a number it asks the ingest path
(Guardium/syslog -> Vector, or Filebeat/Event Hub/Kinesis/Kafka) and the SQL type (short / long-batch), **prints the environment** calculated from lab measurements (Vector, worker, Redpanda, ClickHouse, disk; minimum and recommended)
and offers to write the resource limits (`WORKER_*`, `CLICKHOUSE_*`, `VECTOR_*`) to `.env`. The same without asking questions: `./install.sh --yes --expected-tps 5000 --ingest-path syslog --sql-profile simple`
(`--no-apply-sizing`: only record the target, do not change the limits).

- The target is written to `.env` as `EXPECTED_TPS`, `EXPECTED_INGEST_PATH`, `EXPECTED_SQL_PROFILE`; System and cluster -> Capacity shows it as the **target** and compares it with the measured rate.
- The CPU limits do not exceed the number of cores Docker sees (otherwise Compose refuses to create the container); if they would be exceeded a warning is given and it says a larger machine is needed.
- If a single worker is not enough for the target, the scaling commands to run by hand after the install (the Kafka partitions and a worker replica) are printed; the product does not do this by itself.
- If `python3` is missing the calculation is skipped (the target is still recorded). The model and details: [BENCHMARK.md](BENCHMARK.md), [PERFORMANCE.md](PERFORMANCE.md).

### Generated files

| File | Content | Note |
|---|---|---|
| `.env` | settings + secret values (0600) | from the `.env.example` template; **does not go into git**; back up `GUARDIUM_SECRET_KEY` |
| `secrets/metadata_db_password`, `…_app_password` | PostgreSQL administrator / working role passwords | directory 0700, files 0644 (so that the postgres user in the container can read them) |
| `secrets/kafka_rpk.env` | the Kafka identity (`qs-admin`) of `rpk` in the Redpanda container | 0600; present only when Kafka SASL is on ([KAFKA_AUTH.md](KAFKA_AUTH.md)) |
| `secrets/tls/server.crt`, `server.key` | the HTTPS first-start **seed** (the wizard's self-signed certificate or `--tls-cert/--tls-key`) | directory 0755, files 0644 (the front gateway reads them with an unprivileged user; the parent directory is 0700). The front gateway imports them only when its own store is empty |
| `clickhouse_data/`, `clickhouse_cold/`, `redpanda_data/`, `archive_drop/` | data directories | `down` does not delete them |
| named volumes | `metadata_pgdata`, `qubesight_backups`, `qubesight_cp_secrets`, `qubesight_gateway_tls` (the GUI certificate and key), `restore_mysql_data`, `restore_scratch` | `down -v` deletes them all |

### Stack and ports

| Service | Role | Access from the host |
|---|---|---|
| `gateway` | **front gateway**: terminates HTTPS; `/api/v1/*` -> control-plane, the rest -> ui; moves traffic between replicas during an update | **0.0.0.0:3000** (UI, HTTPS), 127.0.0.1:8085 (API, HTTPS) |
| `ui` | Next.js UI | none (through the gateway) |
| `control-plane` | REST API, alarm engine, Vector configuration generation | none (through the gateway) |
| `worker` | Kafka consumer, Guardium jobs, archive restore (a second copy can run alongside) | none |
| `snmp-trap` | the Guardium SNMP trap receiver (worker image, `WORKER_ROLE=snmp`) | **0.0.0.0:162/udp** |
| `updater` | Patch Management: verifies and applies signed patches (profile `updater`, on by default; Docker socket) | none (internal network) |
| `vector` | syslog input -> Redpanda | **0.0.0.0:5140** (TCP) |
| `redpanda` | Kafka-compatible buffer; SASL/SCRAM + ACL on all listeners ([KAFKA_AUTH.md](KAFKA_AUTH.md)) | **0.0.0.0:9092** (+ local 9644) |
| `clickhouse` | the log store (hot + cold tier) | 127.0.0.1:8123 (HTTP), 9002 (native) |
| `metadata-db` | PostgreSQL (users, sessions, settings) | **none** (internal network `metadata_private` only) |
| `restore-mysql` | Guardium archive restore (profile `restore`, on by default) | none |
| `minio`, `minio-init` | the optional S3 cold tier (profile `minio`, off by default) | 127.0.0.1:9000 (the web Console is off since 2.0.141) |

Ports open to users/log sources are bound with `BIND_PUBLIC` (default `0.0.0.0`), management/data ports with `BIND_ADMIN` (default `127.0.0.1`).
Only the `control-plane` and `worker` can reach PostgreSQL; the `ui` is not on the internal network.

### First steps

1. `https://<server>:3000` -> compare the fingerprint in the browser's certificate warning and continue; sign in with the administrator user and the first password; change the password in the UI. For your own certificate, Settings -> GUI Certificate.
   On the **first** install into an empty database an **account manager** (`accessmgr`, role `access_manager`) is also created: user and session management is in a role separate from the administrator
   (separation of duties). Its password is generated randomly and read with `docker compose exec control-plane cat /var/lib/qubesight/secrets/accessmgr_password`; **it must be changed at first sign-in**.
   To turn it off set `BOOTSTRAP_ACCESS_MANAGER_USER=none` in `.env`. If the administrator deletes the account a restart does not bring it back (it is created only in an empty database).
2. To send logs: syslog **TCP `<server>:5140`**, Kafka **`<server>:9092`** (Filebeat; the SASL/SCRAM-SHA-256 user `qs-filebeat`, the Filebeat page shows the password to the
   administrator), Guardium SNMP trap **UDP `<server>:162`**.
3. Add the Guardium Central Manager from the **Data Sources -> Guardium -> Integrations** tab.

Quick verification:

```bash
docker compose ps                                       # all running/healthy (data-init: exited 0)
printf '<134>Oct 16 12:00:00 host app: {"time":"2026-10-16 12:00:00","client_ip":"10.0.0.5","dbUser":"admin","sql":"SELECT 1"}\n' | nc -w 3 127.0.0.1 5140
# after ~20-30 s (the worker writes a batch every 30 s):
set -a; . ./.env; set +a
docker compose exec -T clickhouse clickhouse-client --password "$CLICKHOUSE_PASSWORD" --query "SELECT count() FROM global_db_activity_logs"
```

### Kafka authentication (SASL/SCRAM + ACL)

On a new install Redpanda is started **before** the clients; the users (`qs-admin`, `qs-worker`, `qs-ingest`, `qs-filebeat`), topics and ACLs
are written, SASL is turned on; then the whole stack starts with credentials (the passwords are in `.env`: `KAFKA_*_PASSWORD`). For an old system installed without SASL:

```bash
./install.sh --enable-kafka-auth   # topics and data are kept; log intake stops for a few seconds; Filebeat clients now require a user/password
```

Details, the permission table, the cluster steps and verification: [KAFKA_AUTH.md](KAFKA_AUTH.md).

### Update, stop, delete

The way to update a running system **without downtime** is **System and cluster -> Update** (upload a signed `.qspatch`, START): the new version starts next to the old one, traffic is moved over, and the old version retires.
For details, the security model and the limits see [PATCHING.md](PATCHING.md).

If you run from source (and no patch has ever been applied), the classic way:

```bash
git pull && ./install.sh            # rebuilds the images; data and secret values are kept
docker compose stop / start         # the data stays
docker compose down                 # deletes the containers; data directories and volumes stay
docker compose down -v && rm -rf clickhouse_data clickhouse_cold redpanda_data minio_data   # deletes EVERYTHING (log data included)
```

> **On an install updated with a patch** (if `QUBESIGHT_RELEASE` is in `.env`) `./install.sh` **does not build** the images from source and **does not recreate** the running services (forced with `--force-build` / `--recreate`).

> **Fixing the ClickHouse limit on a running node** (health finding "ClickHouse memory is far too low for the server"): put the `install.sh` from the 2.0.140 package in the install directory and run `./install.sh --resize-clickhouse`. Only ClickHouse is recreated (about a minute; data, settings and the other containers stay). The rule is the rule of every run: the template default (4G, 2.0) is recalculated for the machine; a manually set value, `CLICKHOUSE_LIMITS_AUTO=0` and a capacity target stay as they are. If you changed `.env` yourself and the running container differs, the command brings the container to `.env`. **In a cluster run the nodes one at a time:** if the other replica is not active, is read-only or the replication queue is full the command stops without touching anything; after the recreation, when this node's replica has synced, it says "you can move to the next node".
> Reason: a patch creates the containers with the update service's Compose version; if the `docker compose up -d` on the host is a different version it computes the configuration digest differently and needlessly recreates the running services
> (a short outage). For daily operations `docker compose start/stop/restart/logs/ps` are enough; these do not recreate.

In the offline package the same way: unpack the new package's files over the install directory (`.env` and `secrets/` stay) and run `./install.sh`. On an install not managed by patches (no `QUBESIGHT_RELEASE`), if the package is newer the `QUBESIGHT_VERSION` in `.env` moves to the package (2.0.140); an older package does not roll the version back.

**`./uninstall.sh --keep-data`** removes the containers and leaves the data; because `.env` is deleted, the location of the preserved data (project name, data directory, volume paths) is written to the `.qs-install-state`
file and listed at the end of the removal. A later full `./uninstall.sh` reads this record even without `.env`, shows the data directory in the same confirmation list and deletes it, and removes the record.

### I forgot my password: `accessmgr` or `admin` (2.0.141)

`BOOTSTRAP_ADMIN_*` and `secrets/accessmgr_password` only give the **first** account/first password; once the password has been changed at the first sign-in this file is no longer the valid password.
In the UI another account manager (the administrator too, while separation of duties is off) can reset the password under **Assurance Center -> Identity -> Users**; nobody can reset their own password.
If the only account manager (with separation of duties on) or the last administrator forgot the password there is no way through the UI: it is reset **from the server console**.

```sh
cd <install directory>                               # the directory where docker-compose.yml and .env live
./install.sh --reset-password accessmgr              # or: ./install.sh --reset-password admin
./install.sh --reset-password accessmgr --reset-mfa  # if the second-step device is lost too
```

The same thing directly (without install.sh, Docker and Podman): `docker compose exec -T control-plane ./control-plane -reset-password --user accessmgr [--reset-mfa]`.
If there is no `docker` command on Podman, find the container and run it inside: `podman ps --format '{{.Names}}' | grep control-plane`, then `podman exec -i <container-name> /app/control-plane -reset-password --user accessmgr`.
**On a cluster node installed with the wizard** there is no `install.sh`: `cd /opt/qubesight-node && docker compose -p qubesight-node exec -T control-plane ./control-plane -reset-password --user accessmgr`
(in a cluster it is enough to run the command on any node: PostgreSQL is shared; `./install.sh --reset-password` tries this directory automatically).

- The command does **not use** the web UI, an API token or the control-plane's HTTP API; only PostgreSQL must be running (if it is not, it says "could not connect to PostgreSQL", changes nothing, exit 1: `docker compose ps metadata-db`).
- A **temporary password** is generated and **printed once on the screen** (a password cannot be given on the command line; it is not written to the log). The account **must** change the password at the next sign-in.
  Pass the password on over a secure channel and clear the terminal when you are done.
- The account's open sessions are closed, API keys are revoked, and if it is locked the lock is released. `--reset-mfa` also deletes the registered second step (the user enrols again at the next sign-in).
- Every run writes a signed record to Assurance Center -> Audit (`password_reset`, actor `server-console`, `via=server_console` in the details); it is told apart from a reset made in the UI by this actor. If the audit record cannot be written the command stops **without changing anything**.
- **Local** accounts only: an LDAP/SSO account is refused (exit 5). A **disabled** account is not opened (exit 6); another administrator must enable it first. If there is no such account: "account not found" (exit 3).
- Exit codes: 0 ok; 1 error (nothing changed); 2 usage (or the command does not exist in the running version: update to 2.0.141 first); 3 no such account; 4 password reset but the audit record could not be written; 5 not local; 6 disabled; 7 password reset but `--reset-mfa` failed.
- Effect in a cluster: new sign-ins use the new password immediately; a session that stayed open in memory on another node drops in about a minute at the latest. If an IP is blocked on the sign-in screen for 10 minutes (20 failed attempts) wait, or restart the control-plane container.
- Authority: only someone who can run containers on the server (root / docker group) can run the command; that person already has access to PostgreSQL. It does not bypass separation of duties in the UI for someone without server access; when a server administrator uses this path the audit record shows it clearly.

### Do not delete the install directory, and `--no-start` (2.0.140)

**The install directory is the live directory.** `install.sh` (and an install from the offline package) runs the services from the directory where you unpacked the package: `docker-compose.yml`, `.env`,
`secrets/` and the `pipeline/` configuration that is mounted into the containers stay there; the update service and joining a cluster use this path. If the directory is deleted the containers keep
running for a while, but the next restart, update or recreation **cannot bring the node up** (the 2026-12-09 lab incident). For this reason on every install **and** every patch apply a
`README-DO-NOT-DELETE.txt` (Turkish + English; the path of the directory and the right removal command) is written to the directory; for directories installed by an older version it is written when the update service restarts and at the
`commit` step of every patch. `./uninstall.sh` removes it too. Existing installs **stay in place**, the path is not moved. If the directory disappears a **health alarm** is raised (rule `health-install-dir`,
Platform, high; per node; within 2-4 min; Community and Enterprise): see the detail in the internal design note (Section D; this note is not in the source distribution).

**`--no-start`** does not start the services. The post-start stages (the recovery bundle unlocking the server keys, restore from backup with `--restore-from`) are therefore **skipped**:
`install.sh` does not skip this silently; it prints a line `[warning] --no-start SKIPPED: ...` (`[uyarı] --no-start ATLADI: ...` with `--messages tr`) saying what was skipped, the supported way (run again WITHOUT `--no-start`; for the keys use `-open-recovery-bundle` by hand) and writes `skipped=...` in the result line. A bare `--no-start` is silent as before.

*English: the install directory is the live directory; `README-DO-NOT-DELETE.txt` (TR+EN) is written at install and on every patch apply (and by the updater on start for older installs); a vanished directory raises the `health-install-dir` alarm per node. `--no-start` now says what it skipped (recovery bundle keys, restore-from) and the supported way instead of skipping silently.*

### Archive location and the witness (2.0.140)

In the cold store step the first choice is your company's own S3 (managed by your systems team; option 3). The product-managed local MinIO is for installs that have no such S3 and can later be moved to the company's S3. If you set up a cluster the archive moves to the witness node; choose the witness's disk accordingly (with 5-year retention the witness's disk should be about 4 times the activity disk of one data node; measurement: `GET /api/v1/assurance/cluster/archive/estimate`).
*English: the company's own S3 is the first choice; the product-managed MinIO is for installs without one and can move to your S3 later; if you form a cluster the archive moves to the witness, so size its disk accordingly.*

## Path B: the `qubesight-setup` wizard (offline package)

This is the **offline/enterprise** wizard written in Go (`qubesight-setup` under `cmd/control-plane/setup`; `make build-setup` -> `bin/qubesight-setup`). Its UI is embedded in the binary; it uses no external CDN/fonts,
needs no Node.js; it verifies the signed offline package and asks for the topology/ClickHouse plan. For single-machine installs with internet access [`npm run setup`](#browser-install-npm-run-setup) is shorter.

```bash
./bin/qubesight-setup serve --host 127.0.0.1 --port 8090 --bundle-dir ""      # from the repository/source
# from an offline package:  ./qubesight-setup serve --bundle-dir ./<package-directory>
```

**Transport (`--tls auto|on|off`).** The default is `auto`: if the wizard binds to an address **reachable from the network** (`--host 0.0.0.0` or an IP) it serves **HTTPS**; while bound only to `127.0.0.1`/`localhost`/`::1` it stays plain HTTP
(traffic does not leave the machine; for remote use an SSH tunnel). `--tls on` also makes loopback HTTPS; `--tls off` is accepted only with loopback (a plain-text password/token on the network is refused). The certificate is self-signed and **persistent** in `secrets/tls/server.{crt,key}`
(the front gateway imports the SAME files at first start: after the install the fingerprint is the same; browsers that keep the warning per port may ask once more; someone else's certificate there is never overwritten). Compare the `CERT: SHA-256 …` fingerprint in the output with the browser's warning.

1. Read the **token file** in the output (`secrets/setup_bootstrap_token`); go to the address and enter the token in the form. The token is **single use** (must be exchanged within 15 min);
   the **session** it gives is valid for **2 hours** (an install can take longer than 15 minutes). If the session ends stop the wizard, delete the `secrets/setup_bootstrap_token` and
   `secrets/.setup_bootstrap_state.json` files (do not touch other files) and restart: a new token is generated, and an interrupted install continues from the journal.
2. Steps: pre-check -> package verification -> administrator account (the password is stored only as a bcrypt digest) -> topology/ClickHouse -> capacity -> preview (passwords masked) -> apply.
   The **Capacity** step has an optional *Expected load* block: the expected TPS, the ingest path and the SQL type are entered, *Calculate recommended environment* shows the worker/ClickHouse/Vector/Redpanda/disk recommendation, whether it fits this machine
   and (if needed) the scaling commands; *Apply recommendation* fills in the resource fields. The target is written to the plan and `.env` (`EXPECTED_*`); System and cluster -> Capacity shows it as the target.
3. **Single host + "new ClickHouse" (default)**, with *Apply* the wizard does the following on this machine: generates the secret values -> writes the stack to `--stack-dir`
   (default: the parent of the `secrets/` directory) and generates `.env` -> if there is an offline package verifies and loads the images -> `docker compose up -d` ->
   waits for all services to be healthy and the API/UI to respond -> writes the install settings to PostgreSQL (`install_profile`, the same as install.sh) ->
   if SFTP was chosen records the backup location -> writes `qubesight.conf` and **locks the wizard permanently**. When done the UI address is shown on screen.
   If there is an error the services are stopped (the data volumes are kept), no lock is placed, and with *Resume installation* it continues from the step where it stopped.
   **Backup location** (in the Data Retention section, the same choice as `install.sh --backup-location` and the browser wizard): locked store (when the cold store is on) / SFTP / later.
   For SFTP the server, port, user, absolute directory and a password or a passwordless private key are entered; *Check connection* connects to the server and, if the server key is not confirmed,
   shows the `SHA256:…` fingerprint it presents (compare with the `ssh-keygen -lf` output on the server's console and *Trust this key*; no password is sent to an unconfirmed key). The password and
   private key do not enter the preview, the plan summary, `.env` or the browser storage; once the services are healthy they are saved from standard input with `control-plane -set-backup-destination`
   (encrypted in PostgreSQL). If it cannot be saved the install does not stop, a warning is written to the event log. SFTP is asked only in a single-host install.
4. Options: `--stack-dir`, `--image-tag`, `--public-host`, `--no-deploy` (only prepares secret values/configuration, **does not start services**).

What the wizard **does not do**: it does not install Docker (it must be installed beforehand); in the "existing ClickHouse" and "multi-host" plans it does not start services with this stack (see below).

### Offline (air-gapped) package

The product's offline package is produced in the official release process and is installed with `install.sh` / the web wizard: see
[Offline setup](#offline-setup-a-single-package-a-single-command). The `qubesight-setup` package format below is separate:
Placeholder packages for testing (signed but with placeholder image files) are detected by the wizard and refused for a real install.
A real package must carry **all** the images in the `docker compose config --images` output (qubesight/control-plane, worker, ui; clickhouse, postgres, redpanda, vector,
mysql, alpine, …) as `docker save` archives under `images/` and must be signed in the manifest. If an image is missing the wizard reports it by name before the install
and uses `--pull never` in an offline package (it does not go to the registry). A tool that produces/signs this package is not in the repository yet.

## Verification: what was tried

With a real, isolated compose project (Docker Desktop, arm64) from a **clean copy**:

- `./install.sh` -> 9 services healthy, administrator sign-in 200 through the UI proxy; page smoke test **75/75 clean**; the syslog -> Vector -> Redpanda -> worker -> ClickHouse path worked in ~20 s;
  write flows 5/6 passed (the 6th needs a Central Manager); `down` + `up` and re-running `install.sh` preserved the data and the sign-in details.
- The wizard (API and a real browser) -> the whole stack from an empty directory in 20 s, sign-in 200, page smoke test 75/75, the wizard locked (apply -> 423, the token deleted);
  an error caused by a port conflict -> rollback -> completed with `Resume`.
- Go unit tests: stack embedding/sync, `.env` generation (secret values do not change on regeneration), install/error/rollback/offline package paths with a fake docker.
- Expected TPS (18 Oct 2026): `install.sh` in an isolated trial directory (`--no-start`) with flags (recommendation, `--no-apply-sizing`, invalid values, a limit exceeding the core count) and interactively on a real pty (accept/refuse/empty/invalid; not asked on re-run) scenarios;
  the wizard's browser contract (a fake API) and a smoke test with the real embedded server 9/9; every recommendation passes the wizard's own validation. **Not verified:** an Ubuntu/amd64 and a real `docker compose up` install with this new question.

**Could not be verified:** running on Ubuntu/amd64, installing Docker with `.deb`, a real offline package, the SQL Server/Oracle scan connectors.

## Published ports on Podman CNI servers

On Podman's CNI network backend (e.g. Oracle Linux/RHEL 8) the isolation between networks drops a connection from a container to a published port of this server
if the target is on another network. In cluster mode the control-plane, worker and front gateway connect to PostgreSQL (address:5432), the queue
(address:29092) and the virtual IP through this path, so on these servers the install sets up the `qubesight-cni-hairpin` systemd service: it allows only container
traffic that has been forwarded (DNAT) to a published port and applies address translation so that the reply returns the same way; other traffic between
networks stays isolated. The script: `/usr/local/sbin/qubesight-cni-hairpin`. CNI's isolation rule (`CNI-ISOLATION-STAGE-1`) arrives at the **very top** of the FORWARD chain with the first container;
if our rules stay below it they are ineffective (this is what happened when the script ran before the containers at boot: the worker could not reach PostgreSQL). The script therefore checks the order on every run:
if right it touches nothing, if the rule is missing it adds it on top, if it sits below a CNI jump it deletes it and puts it back on top. `qubesight-podman-start` runs it after the containers have started;
in addition the `qubesight-cni-hairpin.timer`, which runs every 5 minutes, repairs later breakages such as a firewall reload. Because the reply of a container on several networks (control-plane, worker,
front gateway, trap receiver, PostgreSQL) returns through its default route's bridge, reverse-path checking is set to loose mode (2): in the container
with `docker-compose.override.yml`, on the server with `/etc/sysctl.d/90-qubesight-podman-cni.conf` (otherwise at a cluster join the other servers
cannot reach Patroni, 5432/8008). It is not needed on Docker or on podman+netavark.

## Podman CNI and name resolution

**Symptom:** after DNS is added to the server (e.g. a public DNS in NetworkManager) the control-plane log shows
`dial tcp: lookup clickhouse on 10.89.2.1:53: no such host`; Guardium health, alarms, dashboard aggregations and the data lifecycle stop.

**Why:** on the CNI backend each podman network has its own dnsmasq (the dnsname plugin, at the network's gateway 10.89.x.1) and it knows **only the containers on its own
network**. For services on several networks (control-plane: `default` + `metadata_private` + `ops_private`; worker and
snmp-trap: `default` + `metadata_private`; front gateway: `default` + `ops_private`) all of these dnsmasqs are listed in `/etc/resolv.conf`.

| The server's DNS | What the "wrong" dnsmasq says for a name on another network | Result (Go resolver, before the fix) |
|---|---|---|
| none | REFUSED | moves to the next server, the name resolves |
| present | asks the outside for the name -> NXDOMAIN | "no such host": the resolver stops there |

If the server has no name server at all, podman adds its own defaults (`8.8.8.8`, `8.8.4.4`) to the container's resolv.conf after the dnsmasqs;
these answer NXDOMAIN for internal names. Resolvers that ask in order (Go, glibc) are not affected because they get an answer from the right dnsmasq first, but
**musl** (the QubeSight images are Alpine) asks all servers at once and accepts the first "no such name" answer: in the lab (Nov 12, no DNS on the server)
`getent hosts clickhouse` in the control-plane failed in 4 of 8 attempts.

So the problem does not appear at install but when DNS is later added to the server. It does not exist on Docker (a single embedded DNS, 127.0.0.11) or on
podman+netavark (aardvark-dns, which knows all networks of the asking container).

**The product's solution (from this version on):** the control-plane, worker, snmp-trap, front gateway and update service ask a name of **all** the
name servers in resolv.conf at the same time and take the answer that contains a record (`internal/dnsfanout`). In an environment with a single name server (Docker) the connection is made directly
as before. To turn it off (troubleshooting only): `QUBESIGHT_DNS_FANOUT=off`. The `pg_dump`/`psql` that the control-plane starts (settings backup and restore) take the name
already resolved with this resolver (`hostaddr` is added to the DSN; `host` is kept for TLS verification). Tools run by hand in the container (e.g. `psql`, `getent`, `curl`) do not benefit from this and may
occasionally fail to resolve the name: use the IP when troubleshooting.

**Detection:**

- Install: on a podman CNI server, if there is DNS it warns in the pre-check; after the services are up it writes the result of `control-plane -dns-check`.
- By hand: `docker compose exec control-plane ./control-plane -dns-check` (or `-dns-check -json`). The answer of each name server for each service name is
  listed. The status is `ok`, `compensated` (there is split DNS, QubeSight is not affected) or `broken` (exit code 1).
- UI: Assurance Center -> Sources -> Platform components; if the status is not `ok` an explanatory strip appears.
- Log: the control-plane, worker and front gateway check ~45 s after start; if there is a problem they explain it with `[dns]` lines.

**The permanent fix: netavark.** On RHEL/Oracle Linux 8 (AppStream, tried on 8.10 + podman 4.9) and 9 the `netavark` + `aardvark-dns` packages
exist. With netavark there is no split DNS (aardvark-dns knows all the networks of the asking container), internal networks stay `internal` and resolve names, and the iptables fix
(`qubesight-cni-hairpin`) for published ports between networks is not needed.

**On a new server the install does this itself.** When `install.sh` sees podman CNI and **there are no containers at all** on the server it installs the `netavark` +
`aardvark-dns` packages, writes `network_backend = "netavark"` to `/etc/containers/containers.conf.d/50-qubesight-netavark.conf`
and restarts the podman API service; images and volumes are preserved (`podman system reset` is not needed; tried on Rocky 8.10 + podman 4.9.4:
musl `getent` 60/60 in a container attached to three networks, internal networks isolated). In cases where it does not switch it writes the reason and continues with the CNI fixes:

| Situation | Why it does not switch |
|---|---|
| there are other containers on the server | switching makes their networks invisible; do the manual switch below in a maintenance window |
| the server has no name server (`/etc/resolv.conf`) | aardvark-dns asks external names of the host's name servers; without them the update channel, cloud sources (Event Hub, Kinesis) and SMTP names do not resolve. On CNI podman used to add `8.8.8.8`. First define a name server on the server |
| the packages could not be installed (no access to the repository) | install the packages (offline: `dnf download netavark aardvark-dns` on another EL8 machine) and re-run the script |
| not root, or `QUBESIGHT_PODMAN_KEEP_CNI=1` | deliberately staying on CNI |

When there are no containers, the `docker-compose.override.yml` that install.sh wrote for CNI (marker `qubesight:podman-cni`) is also removed.

**Manual switch on an installed server (maintenance window).** Containers and networks are recreated; volumes (data) are preserved. If it is a cluster node, first the
node's virtual IP and PostgreSQL leadership move to the other node; if there is a container set up by hand outside Compose (e.g. keepalived) note its settings
first.

```bash
dnf install -y netavark aardvark-dns
```

```bash
docker compose down
```

```bash
printf '[network]\nnetwork_backend = "netavark"\n' > /etc/containers/containers.conf.d/50-netavark.conf
```

Then the old CNI networks are deleted (`podman network ls`; the QubeSight networks are `qubesight_*`), `docker info --format '{{.Host.NetworkBackend}}'`
must say `netavark`; the `docker-compose.override.yml` written by the install is deleted and `./install.sh` is re-run.

**What not to do:** on a CNI server "solving" the problem by removing the server's DNS is not permanent; dnsmasq keeps the old upstream servers until
it is restarted (lab, Nov 12: to undo it, each network's dnsmasq was restarted).

## HTTPS and GUI certificate

### The certificate created at install

The install wizard opens with a self-signed certificate; the front gateway imports the same certificate and **the UI keeps using it**
(it is not changed by itself after the install). It is enough to accept the browser warning once at install. If the certificate changes (e.g. you uploaded your own
certificate) the browser rejects new connections: refresh the page and accept the warning again. The UI says this at the top of the page with the
"Connection to the server is intermittent" strip.

The organization's own certificate: Settings -> GUI Certificate (no restart needed).

**Root certificate (optional):** Settings -> GUI Certificate -> "regenerate" and the HA cluster issue the certificate from the install's root certificate
(CA). The root is kept in PostgreSQL (it comes back with the settings backup) and is downloaded without a session from `https://<server>:3000/api/v1/tls/ca.crt`. If it is added to a
computer as a trusted root, the cluster nodes, the virtual IP and renewals open without a warning. The root is name-constrained: it can issue certificates only for private network
ranges, the server's addresses and the domain names known at install; its key is encrypted with `GUARDIUM_SECRET_KEY`.

**DNS-name-only companion certificate (SNI, 2.0.96).** Some TLS clients cannot evaluate the root's IP name constraint on a server certificate that carries an IP address and
reject the whole chain; even when they connect by a DNS name. Example: the Claude Code CLI running on Bun 1.3 / BoringSSL
(`claude mcp list` -> `UNSUPPORTED_CONSTRAINT_TYPE: unsupported name constraint type`). Node, OpenSSL and browsers are not affected. So
a companion of the certificate issued from the root is also generated: the same key, the same lifetime, the same DNS names, no IP address, from the same root. If the client in its
TLS handshake sends a DNS name (SNI) the front gateway presents the companion; to a client that connects by IP address (no SNI) it presents the full certificate. The root's constraints
do not change. The control-plane generates and installs the companion (on a single server in the sync round, in a cluster kept in the cluster certificate record in PostgreSQL as
`dns_certificate`; all nodes present the same one). No companion is generated for a certificate the organization uploaded.

- Status: `status.dns_leaf` (the companion's fingerprint, names) and `dns_leaf_supported` in the front gateway's `GET /tls` response.
- Manual check: `echo | openssl s_client -connect <virtual IP>:3000 -servername <DNS name> 2>/dev/null | openssl x509 -noout -ext subjectAltName`
  shows only the DNS names; when connecting by IP address without `-servername` the IP addresses show too. With Bun:
  `NODE_EXTRA_CA_CERTS=qubesight-root-ca.crt bun -e 'console.log((await fetch("https://<DNS name>:3000/")).status)'` (it should print an HTTP status code instead of an error).
- Test: `QS_TEST_BUN=<bun path> go test -run TestBunAcceptsDNSCompanion ./internal/tlsmgr` (with a real Bun; `npm i bun@1.3`).
- A Bun client connecting by IP address still rejects: with Bun use the DNS name.

The UI and API are served **over HTTPS** (the default; the install turns it on unless `--no-tls` is given). Scope and behavior:

**What is HTTPS.** The install wizards — `npm run setup` (`--http` only with `--local-only`) and the offline `qubesight-setup serve` (HTTPS on a network-reachable address; plain HTTP by default while bound only to loopback, HTTPS with `--tls on`) —, the two public ports of the front gateway (`gateway`) — **the UI (`UI_PORT`, 3000)** and **the API (`API_PORT`, 8085)** — and all requests from the UI.
**What is not** (deliberately): the log inputs (syslog/TCP 5140, Kafka 9092, SNMP trap 162/udp), the management/data ports (ClickHouse, Redpanda, MinIO; already by default only on `127.0.0.1`) and traffic between services inside Docker's **internal network**
(front gateway -> `ui`/`control-plane`, `worker` <-> `control-plane`, ...). These are separate decisions; certificate management does not cover them.

**How it works.**

- TLS terminates at the front gateway (**TLS 1.2+**, HTTP/1.1). At first start a self-signed server certificate (ECDSA P-256, **397 days**) is generated and stored in the front gateway's **persistent volume** (`qubesight_gateway_tls`); when its remaining life drops below 30 days it is **renewed automatically**.
  A certificate the user uploaded is renewed only by its owner: the front gateway never changes it.
- A request that arrives at the same port with plain `http://` is **redirected** to `https://` (307; not cached). Not redirected: the health probe `/_qs/healthz` (load balancers and the container health check do not speak TLS) and proxies introduced with `GATEWAY_TRUSTED_PROXIES`
  (because they terminate their own TLS and forward plain text). **HSTS is not sent**: with a self-signed certificate it could lock the administrator out.
- The session cookie is now always `Secure` (the front gateway forwards `X-Forwarded-Proto: https`). `ENVIRONMENT=production` can also be used (it refuses a weak administrator password and starting without PostgreSQL).
- When moving from the wizard to the product the browser warning **does not appear again**: the wizard keeps its own certificate in `secrets/tls/` and the front gateway imports **the same files** at first start (only while its own store is empty).

**The browser warning on first connection.** Browsers do not recognize a self-signed certificate. The wizard's terminal output and screen show the certificate's **SHA-256 fingerprint**; if the fingerprint in the browser's warning is the same continue
(if different do not confirm the connection). To remove the warning permanently upload your own (corporate) certificate, or download the certificate from Settings and add it to your computer as trusted.

### Using your own certificate (Settings -> GUI Certificate)

The **Settings -> GUI Certificate** tab visible to the administrator (no restart needed):

| Section | What it does |
|---|---|
| **Certificate in use** | Subject, issuer, validity (days left), the names it covers, key type, **SHA-256 fingerprint** (the same as what is actually presented), the chain sent; **download the certificate (PEM)**. If the address you connected to is not in the certificate it warns and (if self-signed) suggests renewing it to cover that address |
| **Upload your own certificate** | Paste the certificate chain and the private key or pick from a file -> **Check** -> **Activate**. The check counts everything that would lock the administrator out as an **error** and blocks activation: the key does not match the certificate, expired/not yet valid, no SAN (CN only), not `serverAuth`, a weak key/signature, a passphrase-protected key, an unsupported key type. Those that give only a **warning** do not block activation: the name you connected to is not covered, the chain is incomplete/out of order, it expires soon |
| **Certificate request (CSR)** | If you will have your CA sign the certificate, a request is generated here; **the private key is generated on the server and does not leave the server**. When uploading the CA's certificate leave the key field empty (the key in the pending request is used). In an HA cluster the request and its key are kept encrypted in the cluster database: whichever node the signed certificate is uploaded from, the key is found |
| **Previous certificate** | The old certificate is kept at every change; **one click to go back** |
| **Renew the self-signed one** | A self-signed certificate for a new key and the names you want (e.g. a DNS name) |

On activation the certificate changes **atomically**: new connections see the new certificate immediately, open connections are not cut. After the change the front gateway connects to its own port, verifies it presents the new certificate and reports the result.
Every change (who, when, which fingerprint, error codes) is written to the **audit record**; **the key and certificate text are not written**.

To give it during install: `./install.sh --tls-cert chain.pem --tls-key key.pem` (a PEM without a passphrase; the front gateway imports it only while the certificate store is **empty**; later changes are from Settings). For the certificate names: `--set GATEWAY_TLS_EXTRA_HOSTS=qubesight.company.local,10.0.0.20`.

**The path and storage of the key.** Upload: browser -(HTTPS)-> front gateway -> control-plane -(Docker internal network, with the separate `GATEWAY_TLS_TOKEN` token)-> front gateway. The key is stored only in the front gateway's volume (`/tls`, 0600); the control-plane and the audit record do not hold it, it is not written to the log,
it is not placed anywhere but memory in the browser and it is deleted from the page after a successful activation. `GATEWAY_TLS_TOKEN` is a separate token: the update service (`GATEWAY_ADMIN_TOKEN`) cannot touch the certificate.
`secrets/tls/` (if present) is only the first-start **seed**; it can be deleted after the front gateway has imported it (if you delete it, `docker compose down -v` also deletes the certificate).

### If you have your own TLS terminator (nginx, Caddy, a load balancer)

Two ways: (1) give `GATEWAY_TRUSTED_PROXIES=<proxy address>`: plain HTTP from that address is not redirected, `X-Forwarded-For/-Proto` is trusted; for everyone else HTTPS stays on. (2) Turn off the front gateway's TLS: `./install.sh --no-tls --recreate`
(`.env` -> `GATEWAY_TLS=off`); to turn it back on `--with-tls`. While it is off, `ENVIRONMENT=production` works only if the proxy forwards `X-Forwarded-Proto: https`.

### If you can no longer get in

If browsers cannot connect because of the certificate you uploaded (e.g. an untrusted root + a strict policy): on the server
`docker compose stop gateway && docker compose run --rm --no-deps gateway -tls-reset && docker compose up -d gateway`
(it deletes the stored certificates; a self-signed certificate is generated at start; if there is a `secrets/tls` seed it is imported again, delete it first if you do not want that). As a last resort: `.env` -> `GATEWAY_TLS=off` and `docker compose up -d gateway`.

**HSTS warning.** The UI sends `Strict-Transport-Security: max-age=31536000; includeSubDomains; preload` in every response (`ui/next.config.mjs`). Browsers record this header only on an HTTPS connection made with a **valid (trusted) certificate**; on the exception you gave to a self-signed certificate (and on access by IP address) it is ignored, so in the default install the administrator is not locked out.
But if after using a trusted certificate the name is switched to an **untrusted** certificate (e.g. an internal CA your browser does not recognize), that browser will **not let you pass** the warning for a year: use another browser/a private window or delete the browser's HSTS record (Chrome: `chrome://net-internals/#hsts`). So first test the certificate with a chain your browser trusts.

### Existing installs

On an install coming from a version without HTTPS, `./install.sh --recreate` (or recreating the front gateway) turns HTTPS on: `GATEWAY_TLS=on` and `GATEWAY_TLS_TOKEN` are written to `.env`. Old `http://` bookmarks are redirected; but **scripts/monitoring tools bound to plain HTTP**
(`curl http://…:3000/api/...`) get 307: use `https://` (`curl -k` for a self-signed certificate, or `--cacert` with the certificate you downloaded) or, for health only, `/_qs/healthz` (plain HTTP works). `/_qs/ready` (2.0.141, over HTTPS, no login) answers 200 `ready` when the control plane behind the gateway has PostgreSQL metadata and ClickHouse, otherwise 503 `not ready`; the cluster's virtual-IP check uses it. When Patch Management updates the front gateway the certificate volume is preserved.

## Known limitations

- **The MinIO images were removed.** `minio/minio` and `minio/mc` can no longer be pulled from Docker Hub/Quay; the product builds both from tagged source
  (`deploy/minio/Containerfile` -> `qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4`, AGPLv3). The build needs network access (GitHub, Docker Hub base images);
  offline packages must contain this image. ClickHouse's own S3 tier is still kept on the **local disk** by default (`CLICKHOUSE_COLD_DIR`).
- **HTTPS scope:** only the wizard and the front gateway's public UI/API ports (see [HTTPS and GUI certificate](#https-and-gui-certificate)). The syslog/Kafka/SNMP inputs and Docker's internal network are unencrypted; this needs a separate decision.
- **`ENVIRONMENT=production` is not supported on plain HTTP (`GATEWAY_TLS=off`, no terminator):** in production mode the session cookie is `Secure`; the browser rejects the cookie on plain HTTP (other than localhost).
  Since the default install serves HTTPS, `ENVIRONMENT=production` can be set in `.env`.
- **A self-signed certificate** gives a warning in the browser at first connection; the permanent fix is to upload your own certificate. Certificate management is for a single front gateway copy (horizontal scaling is out of scope).
- **The multi-host (distributed) wizard mode** uses the old role-based generator: it does not include Redpanda/Vector, has not been verified with real images, and because the worker connects directly to the metadata PostgreSQL for its persistent jobs
  (PostgreSQL is only on the control-plane host's private network) a worker on another host cannot start; the wizard writes this as a warning.
  Put the worker on the same host as the control-plane or use the single-host install.
- In **existing ClickHouse** mode the wizard only prepares the configuration (the schema with the DBA package; this package does not contain all the application's tables) and does not start services.
- The old `deploy/compose/docker-compose.prod.yml` was removed (it was not in sync, the ClickHouse password was in the repository and it opened the ports to the whole network). `deploy/helm` is not in sync with this stack (e.g. the PostgreSQL DSN for the worker, token variable names, no Redpanda/Vector); not verified.
- Access to the metadata PostgreSQL: the SETUP-06 isolation decision (the worker off the network) did not match the code change (the worker now needs PostgreSQL); in the stack the worker was put on the `metadata_private` network and
  connects only with the `qubesight_app` role that has DML privileges only (no administrator password). `scripts/verify_setup06_bug05.py` was updated according to this decision.

## Troubleshooting

| Symptom | Solution |
|---|---|
| `required variable … is missing a value: run ./install.sh first` | `.env` is missing/incomplete: generate it with `./install.sh --no-start`. |
| `port is already allocated` | Change the relevant `*_PORT` value in `.env` and `docker compose up -d`. |
| `pull access denied for minio/…` | The MinIO profile is on but the image is missing: `./install.sh --no-minio` (local cold tier) or provide your own image. |
| The UI opens but you cannot sign in (production mode) | Plain HTTP + `ENVIRONMENT=production` conflict (`GATEWAY_TLS=off`): turn HTTPS on or empty `ENVIRONMENT`. |
| The browser says "your connection is not private" | A self-signed certificate: compare the fingerprint (install output / wizard / Settings -> GUI Certificate) and confirm, or upload your own certificate. If it is "name mismatch" the name you connected to is not in the certificate: renew it from Settings (type the names). |
| The GUI Certificate tab says "cannot be managed" | `GATEWAY_TLS_TOKEN` must be the same in the control-plane and the gateway: `./install.sh --recreate` (generates it if missing, recreates both). |
| I cannot get into the UI because of the certificate I uploaded | [If you can no longer get in](#if-you-can-no-longer-get-in): `gateway -tls-reset`. |
| `metadata-db` init error: the password file cannot be read | `chmod 644 secrets/metadata_db*password` (the directory stays 0700); then `docker compose down -v` (only on a first install). |
| Which service went down and why? | `docker compose ps -a` and `docker compose logs --tail=80 <service>`. |

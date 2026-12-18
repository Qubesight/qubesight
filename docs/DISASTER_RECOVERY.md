# Disaster Recovery (DR)

The method of bringing QubeSight up on a second server (the DR site) from the primary's backups when the primary server is lost.
The model is **cold/warm standby**: the DR server is installed and ready, and takes the primary's data from the backup. There is no continuous replication.

## Recommended path (2026-10-23): backup passphrase + backup location

Even if all servers are lost, the settings and the data of the last days come back with **only the backup location and the backup passphrase**; there is no need to keep a separate recovery
package.

| Part | Where | What it does |
|---|---|---|
| Backup passphrase | Asked at install (`QUBESIGHT_BACKUP_PASSPHRASE`, web wizard) or Backup and Disaster Recovery → Backup settings | The key of the backups = scrypt(passphrase, salt). **If no passphrase is set the default passphrase `qubesight` is used** (2026-10-27): the backups can be opened even if the server is lost, but whoever gets hold of the file can open it too; the panel shows this as a warning. The server keeps the key encrypted (`backup_keys`) only so that scheduled backups can be taken without asking for the passphrase. When the passphrase changes the old key is retired; old backups are opened with the old passphrase. In a disaster, if the passphrase is left empty, the default passphrase is tried. While there is no passphrase a scheduled backup waits for the first 10 minutes after startup (the installer provides the passphrase when the services are healthy; the first backup should not be taken meanwhile with the default passphrase and seal the server keys with a publicly known passphrase). |
| Backup location | Asked at install (`--backup-location minio\|sftp\|none`, web wizard) or Backup settings → Backup location | **Locked store (MinIO)**: the Object Lock bucket to which the activity data is already written; the settings backup is written under `backups/postgres/` with a COMPLIANCE lock of `pg_lock_days` days, the ClickHouse backup under `backups/clickhouse/` (**excluding** the activity table: its backup is the daily files in the locked store). **SFTP**: any Linux server; the server key is confirmed by fingerprint, the file is written with a temporary name and named when complete. The settings backup (`postgres/`), the ClickHouse tables (`clickhouse/*.qsc`, excluding the activity table, a single encrypted stream) and the daily copies of the activity logs (`logs/d=<day>/…parquet.qsb`) go encrypted with the passphrase's key; log copies are kept for `cold_years`. There is no lock against deletion on SFTP (a modified file is noticed when it is opened). |
| Activity logs (SFTP) | automatic, when the backup location is SFTP | If the locked store is on, every daily file that is sealed (the version the product recorded) is copied (~2 days behind, a round every 10 minutes); if it is off, ClickHouse gives every day that is finalised (end of day + Guardium live finalisation + 2 hours) as Parquet (a round every hour), a day whose count changed in the last 30 days is rewritten and the old one is deleted. Status: the **Activity logs · SFTP copy** card on the Backups tab; **Copy now** (`POST /api/v1/assurance/backup/offsite-logs/run`). |
| Key definition | `keys/<key-id>.json` at the backup location | The salt, scrypt parameters, key id and the server's secret keys (`GUARDIUM_SECRET_KEY`, `QUBESIGHT_MFA_KEY`…) **sealed with the passphrase's key**. In the locked store it is locked too (if it were deleted the salt would be lost). |
| Hot data fill | `-disaster-restore` | With the locked store record in the restored settings, the last N days (rounded to the start of a month) are loaded from the Parquet files into ClickHouse; the hot boundary is moved to that month, and anything older is read from the locked store in reports. |

A single command on the new server:

```bash
QUBESIGHT_BACKUP_PASSPHRASE='…' QS_RESTORE_S3_ACCESS_KEY='…' QS_RESTORE_S3_SECRET_KEY='…' \
  ./install.sh --yes --public-host NEW_ADDRESS --restore-from minio --restore-endpoint 192.0.2.183:9400 --restore-bucket qubesight-worm
# From SFTP: --restore-from sftp --restore-sftp-host H --restore-sftp-user U --restore-sftp-path /srv/qs-backup \
#           --restore-sftp-host-key SHA256:… (with the QS_RESTORE_SFTP_PASSWORD environment variable)
```

From the browser: `npm run setup` → **Restore from backup** in the first step. The wizard asks only what is needed (the backup location: locked store or SFTP; the backup passphrase;
optionally the number of last days to load into ClickHouse; network/ports and components — filled in with the install settings from the backup, never asked when rejoining a cluster:
[see below](#install-settings-from-the-backup-2026-10-27)) and sets up the command above; the administrator, hot/cold data and the new backup
passphrase are not asked (they come from the backup). Secret values are passed with the same environment variables. If the backup cannot be opened, the reason (passphrase, unreachable store, fingerprint) is
shown and the fields are corrected and retried. When the installation is finished, sign in with an account of the backed-up system ([INSTALL.md](INSTALL.md#browser-install-npm-run-setup)).

Order: (1) `control-plane -disaster-restore --print-env` reads the definition with the key id in the header of the latest backup, opens it with the passphrase and
writes the source server's keys to `.env` before the services start; (2) the services start; (3) the worker and SNMP receiver stop, `-disaster-restore
--yes --background` loads the settings backup into PostgreSQL and adapts the installation to a single server: if the source was a cluster, the cluster definition is removed (a summary is in
`cluster_before_restore`), the cluster GUI certificate is installed on this server's front door (the certificate the browsers trust stays the same), and the scheduled backup that was on at the source
stays on (the new server is the primary); (4) the control-plane restarts, the worker and SNMP receiver come up, and the installation
finishes. These steps take seconds.

**The ClickHouse data returns in the background** (the control-plane's job; its status is in PostgreSQL `system_settings` → `disaster_restore`):
- if there is a ClickHouse backup in the locked store (`backups/clickhouse/`) it restores it one to one (the Guardium archive mirror, health history, dashboard summaries;
  in backups before 2026-10-27 the event table too); after each table is copied it is compared with the count in the backup (FINAL on merging engines, after the TTL
  is applied for tables with a TTL); a month that hits ClickHouse's memory limit is re-copied piece by piece in small slices;
- it completes the record of blocks and daily files written to the locked store after the nightly backup from the locked manifests in the store;
- if the backup has the event table, it adds to ClickHouse from the locked store the event days of every block that **arrived** in the locked store only after the ClickHouse backup (the Guardium archive brings
  old events late: the event day can be before the backup); if the backup has no event table (current backups) or
  there is no backup, it loads the last `--hot-days` days from the locked store. A row that is already in ClickHouse is not rewritten.
- if the **backup location is SFTP**, the ClickHouse tables return from the newest `clickhouse/*.qsc` stream backup on SFTP (if the table exists it is emptied and filled,
  if not it is created without replication with the definition in the backup). If the locked store in the restored settings is reachable the activity rows come from there (catalog +
  hot days); if it is unreachable or the locked store is off, **all the daily log copies** on SFTP are loaded into ClickHouse and the hot boundary is
  removed (there is no locked store to read for the old months). If the locked store is gone too, Data and Backup → Retention on the new installation shows a new
  locked store; the cold tier transfers and locks all the days in ClickHouse from the beginning (the lock starts from that date).
  - The ClickHouse phase counts as finished only when the stream backup has been read to its end record and all the tables have returned; an attempt interrupted halfway
    (the connection dropped, the service restarted) continues in the next attempt from the tables that have not returned.
  - Failure to reach the locked store is retried in the first two attempts; only from the 3rd attempt are the logs loaded from the SFTP copies
    (so that a temporary network error does not disable the locked store).
  - A log copy that cannot be opened (a different passphrase, corrupted or modified) or that ClickHouse rejects does not stop the job: it is skipped,
    the other days return; the job becomes "done" but the administrator sees the files that could not be loaded in the strip (`failed`).
  - Large days are not taken into memory: a log copy larger than 64 MB is read by ClickHouse `url()` in ranges from a short-lived internal endpoint of the control-plane
    (first the size with `HEAD`, then a `Range` request for each Parquet row group). The internal endpoint reads from SFTP only the encrypted chunks
    that cover the requested range and returns each chunk after verifying it (QSB1 chunks open independently). Memory is independent of the file size,
    bounded by one row group and write block (measured on 24.3, 1 KB rows: a 495 MB copy 2.2 GB with a body, ~0.8 GB with range
    reads). The endpoint listens only while this load runs and only on the local address of the path to ClickHouse; each file has its own random
    name and a token that opens only that file, which comes in a header (not in the URL, hidden in the ClickHouse query log); the token
    expires in 6 hours and is deleted when the file's load finishes. Small copies, and all copies if ClickHouse cannot reach the internal endpoint, are loaded
    with the HTTP body as before. On unusual networks the address can be given by hand: `QUBESIGHT_CH_FETCH_LISTEN` (listen address) and `QUBESIGHT_CH_FETCH_HOST`
    (the name by which ClickHouse reaches the control-plane). A corrupted or tampered chunk cuts the response or returns a non-retried `400`;
    the file appears among those that could not be loaded, and the job continues with the other days.
  - If a passphrase is entered only that passphrase is tried; the default passphrase is tried only when the field is left empty (so that if someone who can write to the backup location
    left a fake backup marked "default", an administrator who entered their own passphrase would not open it unknowingly). Of the table
    definitions in the SFTP stream only MergeTree tables are created.

While the job waits and runs, the system is in **restore mode**: the worker does not write events (they wait in Kafka, the position does not advance — no loss), the dashboard
summaries, alert evaluation, notification delivery, the sensitive data scan, locked store transfer/verification, the scheduled backup, disk protection
and the Guardium samplings stop (so that they do not produce a false alert, a wrong "differs from the copy" violation or a doubly counted summary from half data).
The UI shows a strip on every page that shows progress (`GET /api/v1/assurance/restore/status`). A job interrupted halfway (a restart) continues
by itself; tables that returned in the previous attempt are not reloaded (if an event table is reloaded the summaries bound to it are reloaded too). A failed
attempt is retried after 30 s, 2, 5, 15 min; after the fifth attempt the job **fails**, the mode closes and the system runs normally (log ingest
continues). The administrator, with **Retry** in the strip (`POST /api/v1/assurance/restore/retry`), has only the tables that have not returned reloaded; the event table into which
live rows were written in the meantime is not emptied, the missing ones are completed from the locked store.

If the connection to the locked store cannot be established (an unanswered connection) the read is retried with a new connection after 10 s. The passphrase and store keys do not appear on any
command line or in `.env`; the background job keeps the store key encrypted and deletes it when the job finishes.

When the backup location is the **locked store**, the ClickHouse backup is also taken into the same store, under `backups/clickhouse/` (no separate S3 target is needed) and
does not include the activity table (2026-10-27): the activity rows are already locked in the store as daily files, a second copy would take up space. In a disaster
the settings, the other tables and the activity rows return from the same store. The cost: the hot days are filled from the Parquet
files instead of a one-to-one ClickHouse restore (slower). The Guardium live rows that are not finalised (~36 hours) are not in the locked store and therefore are not
returned in a disaster; the Guardium archive that arrives the next day brings them back as enriched rows. A manual backup before maintenance or moving: `docker compose exec control-plane
./control-plane -run-backup [--kind postgres|clickhouse|logs|all]`.

**Back up now** (2.0.4): the single button on the Backups tab takes the full backup without waiting for the nightly backup: settings (PostgreSQL) → ClickHouse
("skipped" if its backup is off) → if the backup location is SFTP, the missing daily copies of the activity logs (while copies remain in the queue and decrease, the round
repeats; the background continues the rest). The failure of a phase does not stop the next; the job counts as failed at the end. The job continues on the server
(even if the browser is closed), and its status is in PostgreSQL (`system_settings` → `backup_now_job`): even if the page is refreshed or it is opened from another node in the cluster, the same job, its phases and durations
appear in a single row (`GET /api/v1/assurance/backup/now`, start `POST`, administrator only; audit:
`backup_now_requested`, `backup_now_completed` / `backup_now_failed`). In a cluster only one job runs at a time (the job lock is on the node running the job); while the job
runs, the scheduled backup and restore rehearsal do not start, and the individual backup buttons (under "Take individual backups (advanced)") and
**Copy now** give 409; the job does not start while a scheduled backup or rehearsal is running or while a disaster recovery is running. If the running control-plane stops
(the record is not refreshed for 2 minutes and nobody holds the lock) the job is closed as "interrupted"; the half phase created no backup, and the job is
started again. `-run-backup --kind all` runs the same job on the command line (the same locks; visible on screen).

By hand (on a running installation): `docker compose exec -T -e QUBESIGHT_BACKUP_PASSPHRASE -e QS_RESTORE_S3_ACCESS_KEY -e QS_RESTORE_S3_SECRET_KEY
control-plane ./control-plane -disaster-restore --yes [--background] --source minio --endpoint H:P --bucket B [--backup FILE] [--hot-days N | --hot-days -1]`
(without `--background` the command also runs the ClickHouse part itself and returns when finished).

Limits: settings changes after the source server's last settings backup are lost (RPO = the backup interval; for activity data the RPO is ~12 minutes);
the last ~10 minutes of blocks not yet transferred to the locked store and the not-yet-finalised Guardium live rows that arrived after the last ClickHouse backup
(the finalisation window is 36 hours by default) are not in the locked store and do not come back; the archive Guardium sends the next day brings these rows back. If the local MinIO (on the same server) is lost together with the server this path does not work: the locked store must be on a separate server.

## Old path: recovery package + S3 backups


| Part | Where | What it does |
|---|---|---|
| Backup (primary) | Data and Backup → Backup | Writes the PostgreSQL (`.qsb`, encrypted) + ClickHouse (`BACKUP ... TO S3`) backups to an S3-compatible target. The target can be a MinIO at the DR site or another S3. |
| Recovery package | `control-plane -export-recovery-bundle FILE` | Writes the primary's **active** secret keys (`GUARDIUM_SECRET_KEY`, `QUBESIGHT_MFA_KEY`, `BACKUP_ENCRYPTION_KEY`) to a single file encrypted with a passphrase (scrypt + AES-256-GCM). Without these keys, the DR cannot open the backups and the encrypted values in the database (integration passwords, MFA secrets). |
| DR installation | `./install.sh --recovery-bundle FILE` | A normal install; writes the keys in the package to `.env`. |
| Restore | `control-plane -restore-backup ...` | Loads the latest PostgreSQL and ClickHouse backup from S3 into the DR's databases. |

## Steps

### 1. On the primary (once, and whenever the keys change)

1. Turn on backup; the S3 target should be somewhere the DR site can reach. The ClickHouse scope is `database`, `verify_after_backup` on.
2. Produce the recovery package. The package passphrase is at least 12 characters and is given through an environment variable, not on the command line:

   ```bash
   docker compose exec -T -e QUBESIGHT_RECOVERY_PASSPHRASE control-plane ./control-plane -export-recovery-bundle /tmp/primary.qsrecovery
   ```

   Keep the package and its passphrase in **separate** places. The package = the primary's keys.

### 2. Install the DR server

```bash
QUBESIGHT_RECOVERY_PASSPHRASE='…' ./install.sh --yes --public-host DR_ADDRESS --recovery-bundle /root/primary.qsrecovery
```

The package is opened with the product's own image (`-open-recovery-bundle`); a wrong passphrase or a modified file stops the installation.

### 3. In a disaster: restore

Stop the application services, restore, start:

```bash
docker compose stop control-plane worker snmp-trap
docker compose run --rm --no-deps -T -e QS_RESTORE_S3_ACCESS_KEY -e QS_RESTORE_S3_SECRET_KEY control-plane \
  ./control-plane -restore-backup --yes --s3-endpoint http://S3:9000 --s3-bucket BUCKET --s3-prefix qubesight
docker compose start control-plane worker snmp-trap
```

- `--skip-postgres` / `--skip-clickhouse`: loads only one. `--pg-key`: a specific PostgreSQL backup. `--clickhouse-source-db`: the primary's ClickHouse database (default `default`). `--s3-clickhouse-endpoint`: if the ClickHouse server reaches S3 at another address. `--s3-ca-file`: the CA that signs the certificate of the https address (PEM, public certificate); for the archive on the witness node, the cluster CA. The ClickHouse server must also trust the same CA (it comes with the installation on cluster nodes).
- The output is a single-line JSON report (`ok`, table/row counts, duration, issues); logs go to stderr.

## What returns with the backup, what stays in .env

All the product settings are in PostgreSQL and return with the settings backup (Guardium connections and certificate trust, SNMP/SMTP, ingest policies, cold tier, backup, users, identity settings…). Only these stay in `.env`:

| Type | Example | In a disaster |
|---|---|---|
| Root keys | `GUARDIUM_SECRET_KEY`, `QUBESIGHT_MFA_KEY`, `BACKUP_ENCRYPTION_KEY` | Written to `.env` from the backup's passphrase-sealed key escrow. These open the encrypted values in PostgreSQL, which is why they cannot be kept in PostgreSQL. |
| What is needed to reach PostgreSQL | database passwords, `secrets/` files | The new installation generates its own values. |
| Connections specific to this machine | CPU/memory limits, image versions, tokens between services, Kafka passwords | The new installation generates its own values. |
| Install settings (2.0.4) | ports, listen address, time zone, components, server address, virtual IP, HTTPS | They stay in `.env`, and are also written to PostgreSQL at the end of every installation (`system_settings 'install_profile'`, one entry per server) and enter the settings backup. In a disaster they become the **defaults** of the new installation (see below). |
| Install answers read only at first startup | `QUBESIGHT_COLD_*`, `QUBESIGHT_HOT_*`, `QUBESIGHT_BACKUP_METHOD/LOCK_DAYS`, `EXPECTED_TPS` | Once the setting is saved to PostgreSQL that is in force; in a disaster it comes from PostgreSQL. |

**Guardium certificate trust** is no longer in `.env` (`GUARDIUM_TLS_INSECURE_SKIP_VERIFY` was removed): Guardium → Integrations → **Guardium certificate verification** (full verification / verify with trusted certificates / no verification), PostgreSQL `system_settings 'guardium_tls'`. If an old installation has `true` in `.env` it is moved to this setting once at first startup. Because Guardium certificates do not contain an IP the recommended mode is "verify with trusted certificates": the card fetches the certificates of the CM and known collectors and shows the fingerprint; if the device does not send its CA, the device certificate itself is trusted (pinning).

### Install settings from the backup (2026-10-27)

At the end of every successful installation and re-run, `install.sh` writes this server's install settings: `control-plane -set-install-profile` (JSON from standard
input; contains no secrets, an unknown field is rejected) → `system_settings 'install_profile'` = `{"servers":[{address, hostname, public_host, bind_public, ports{ui, api,
syslog, kafka, snmp, clickhouse_http, clickhouse_native}, timezone, profiles, vip, tls, install_dir, version, updated_at}]}`. Because PostgreSQL is shared in a cluster, one entry is kept per
server; when writing, the entries of servers that are not in the cluster are dropped (on a single server only itself remains). If it cannot be written the installation does not stop, it warns. The command came in 2.0.4:
install.sh first looks up its name in the running binary (an old control-plane would fall back to server mode on an option it does not know), and if it is absent it skips the write; the write is cut at 60 s.
The control-plane no longer opens as a server with an unknown `-sub-command` (exit 2).

When the backup is read in a disaster (`-disaster-restore --check --describe` and `--plan`) this server's entry is chosen (the address of its place in the cluster, the server's own address, the single entry
or the most recently written) and those that **can be applied** to this server are extracted:

| Value | Return to its place in the cluster (first node / rejoin) | Return as a single server |
|---|---|---|
| Ports, time zone, HTTPS, Guardium archive restore component | from the backup | from the backup |
| Listen address (`BIND_PUBLIC`) | from the backup (the address is the same) | only if `0.0.0.0`, `127.0.0.1` or this server's address (the source's IP cannot be bound) |
| Server address (`QUBESIGHT_PUBLIC_HOST`) | from the backup (the address is the same) | only if it is a DNS name or this server's address |
| Virtual IP | not carried: it is in the cluster's definition, the cluster job sets it up | from the backup; `install.sh` checks that it is in this server's subnet and free on the network, and if not warns and skips |
| Local MinIO | not carried (the locked store setting comes from the backup; an empty MinIO on the new server does not take the place of the one at the source) | the same |

- **Web wizard:** when rejoining, the *Network* and *Components* steps are skipped, the values are shown read-only in the summary as "(from its place in the cluster)", and the summary says the data will come from the
  cluster and not from the backup; on a single server / first node these steps are filled in with the values in the backup and the user can change them. When rejoining, if the backup has no install setting for this
  server (an old backup; except a wizard-placed node) the steps are asked. If "Test the backup" could not read the backup (the image has not been built yet), the wizard
  gives `install.sh` only the fields the user changed (and, for the front door handover, the UI port): for the rest the settings in the backup are applied.
- **`install.sh --restore-from`:** the `QS_PROFILE_<KEY>=value` lines in the `--plan` output are written to `.env` for the options the user did not give in this run (`--set UI_PORT=…`,
  `--public-host`, `--vip/--no-vip`, `--with/--no-restore`, `--no-tls/--with-tls/--tls-cert`); if the ports changed, the port conflict is checked
  again. In an interactive installation the server address typed in answer to the question and an empty answer ("none") to the virtual IP question also count as given options.
- In old backups (no record), on returning to its place in the cluster the server address comes from the cluster definition; the other values are the installation's defaults.
- A cluster node installed with the wizard (`/opt/qubesight-node`) has no install-script entry: its values are those of the cluster node template (front door 3000, API 8085,
  syslog 5140, Kafka 9092, SNMP 162/udp) and the server address is its address in the cluster.

The result line of rejoining a cluster (`##QS result … cluster_node=node-1 cluster_mode=rejoin`) carries the log intake addresses and the fingerprint of the cluster's GUI certificate
(`tls_source=cluster`); the wizard's last page does not show the single-server texts ("ClickHouse data is returning in the background", "this server is now the primary", "changes after the last backup
do not come"). On a single server / first node return, the fingerprint of the GUI certificate in the backup is reported only if the front door will really install it
(`--plan`: `QS_GUI_CERT_SERVED=1`; a corporate certificate or a certificate whose root is not in the backup). If the product's certificate returns with its root it is not installed;
what is reported is what the front door really serves (the same as what the browser sees).

## Backup version and install package (2026-10-27)

The manifest of the settings backup carries the PostgreSQL schema at the moment of the backup (the applied migrations) and the version that took the backup (`software_version`, from 2.0.4; in old
backups the source version in the key definition). If the backup was taken with a **newer** schema than this binary knows (the backup on 2.0.5, the install package 2.0.4) the old binary
does not recognise the new tables and columns, and on the first node of a cluster the source version would also stay behind. Therefore if the data will return from the backup (a single server or the first returning node of a cluster)
the restore stops and says **"the install package of at least version X is needed"** (X = the version that took the backup):

- **Wizard:** *Test the backup* says this before installation; it cannot proceed.
- **`install.sh`:** the `-disaster-restore --plan` output carries `QS_SOURCE_VERSION`, `QS_SOURCE_SCHEMA`, `QS_KNOWN_SCHEMA`; if the schema is newer, `QS_PLAN_BLOCKED=schema_newer`,
  `QS_REQUIRED_VERSION=X` and exit 4: the installation stops at the `restore_plan` stage, **before any service starts**.
- **Restore (`--yes`, `-restore-backup`):** as a last defence it is checked when the manifest is read; because what is written is in a single transaction nothing persists.
- **Rejoining a cluster** is not checked: the data comes from the cluster and the node is installed with the version the cluster runs.

## What the restore does

- **PostgreSQL:**
  - The schema is first moved to the DR's version; the backup can be from an older version. Missing NOT NULL columns take a default.
  - The append-only protections (triggers) are turned off, the tables are emptied, the backup is written, the sequence counters are advanced, and the protections are turned back on. All of it is **a single transaction** (2026-10-24): the installation does the restore inside the running control-plane; in separate steps the server was writing its own default to the emptied table and the row in the backup was skipped (lab: the locked store setting stayed `off`).
  - Tables that are not in the DR's product schema (added by hand / test leftovers) are skipped and reported.
  - **The primary's scheduled backup is turned off on the DR** (`backup_paused`). The setting shows the primary's bucket and prefix; if the DR backed up its own (old) data there, the retention policy would prune the primary's backups, and at the next restore the "newest backup" would be the DR's. When the DR becomes the primary, the administrators turn the backup back on with the new target.
- **ClickHouse:**
  - Each table is `RESTORE`d into a temporary table and the common columns are copied **partition by partition**. This way large tables do not hit the memory limit.
  - The counts are verified; on merging engines (Replacing/Summing/Aggregating) the count is made with `FINAL`.
  - The cluster schema (`qs_cluster_schema`) is not restored (`skipped: cluster_schema`): it is derived data. The restore was creating it as a local table by
    dropping the replication part, the first node's publication was writing to the local table, and the joining node never saw the schema (2.0.4). It is rewritten from the node's tables when the cluster
    is set up and before every join.
  - Tables that do not exist on the DR are created; the sources of materialized views are loaded first.

## Incremental log backup

When Settings → Backup → ClickHouse → **Incremental backup** is turned on, the first backup is taken in full. The following backups are **difference backups** based on the last full backup: only the data parts changed since that full backup are uploaded. When the **full backup interval** (default 7 days) elapses a new full backup is taken and a new chain begins.

- **Folder name:** the folder of a difference backup has the form `<time>-inc-<base>`, for example `20261020-153009-inc-20261020-143009`.
- **Chain:** each difference backup is based directly on the full backup, not on each other. So a restore reads at most two backups.
- **Retention:** in incremental mode the retention count counts full-backup chains. A chain is a full backup and the difference backups based on it. A chain is never split; a difference backup whose base was deleted is also deleted, because it cannot be restored alone.
- **Hourly backup:** set the schedule to "interval: 1 hour". Because the difference backups are small the RPO falls from 24 hours to 1 hour.
- **Restore on the DR:** the folder of a difference backup does not have the unchanged files (including the table definitions); they are in the base. `-restore-backup` reads the tables and the base from ClickHouse's content file (`.backup`) and gives the base explicitly with the DR's S3 address and keys.
- **Verification:** even when the scope is "the whole database", after every backup the smallest **non-empty** table is restored into a temporary table. Before 2026-10-20 this verification was silently skipped in this scope.

**Security note:** ClickHouse 24.3 writes the base backup's address **together with the S3 access key and secret key in clear text** into the `.backup` file of a difference backup. This was verified in the laboratory on 2026-10-20. Anyone who can read the file also sees those keys. Therefore for backup:
- use a separate S3 key authorised only for the backup bucket (do not use a root key),
- do not share the bucket with others,
- if the key changes, take a new full backup.

## Laboratory verification (2026-10-20)

- **Primary:** `192.0.2.10`, 2.0.14, Oracle Linux 8 + podman.
- **DR:** `192.0.2.183`, Ubuntu 22.04 + Docker; the DR MinIO is on this server too.

| Metric | Value |
|---|---|
| ClickHouse backup (primary) | 2.67 GB, 48 s |
| PostgreSQL backup (primary) | 55 tables / 10,476 rows |
| Restore rehearsal (primary) | Successful (the audit chain was verified) |
| PostgreSQL restore (DR) | 54 tables / 10,475 rows / 11 sequences, 4.7 s. Skipped table: `setup06_test_data` (a test leftover). |
| ClickHouse restore (DR) | 133 tables / 94.66 million rows, 802 s, 0 errors |
| Event table | DR 37,743,400 rows. The primary has 37,743,413 rows up to the backup moment; the difference is the 13 rows after the backup's snapshot. |
| Application | `/readyz` ready 6 s after the services started |
| Data comparison | Signed in with the primary's administrator credentials. Alert rules 33/33, users 4/4, reports 26/26, ingest policies 2/2 the same as the primary. |
| Live ingest | Test syslog events sent to the DR were written from the worker to ClickHouse |
| Measured RTO | Pure restore about 13.5 min; in total 29 min from stopping to ready. The total time includes the ClickHouse memory error found and fixed in the first attempt and the rebuilding of the image. |
| RPO | As much as the age of the last backup; at most 24 hours with the default daily backup. For a smaller RPO shorten the backup interval. |
| Incremental log backup (primary, 2.0.15) | 10.1 MB / 20.5 s. The full backup of the same data 2.67 GB / 48 s. |
| Full verification (primary, same server) | 133 tables / 94.7 million rows were restored into a temporary database in 30.6 s. The event table is consistent with the backup moment. The temporary database was dropped. |

### How the RTO is shown

The "measured RTO" on the Data and Backup → DR screen shows one of three sources and states its source. Order of priority:

1. **Full recovery:** a restore or failover drill recorded by hand from the Data and Backup → DR → Drills section (the last 400 days). Example: the return to the DR server in the lab, 13.6 min.
2. **Log data, on this server:** the "Verify fully" result of the log backup. It does not include copying and service startup, so it does not count as "at the target"; it appears as a warning.
3. **Metadata only:** the automatic PostgreSQL rehearsal. This does not count as "at the target" either.

## Rotating the server key (GUARDIUM_SECRET_KEY)

Stored passwords and tokens are encrypted with AES-256-GCM using a key derived from this key's SHA-256. The scope is 18 locations:
- The secrets of Guardium, SMTP/SNMP, LDAP, SSO, archive, Kinesis and Event Hub.
- Notification channels and the S3 backup key.
- The audit signing key.
- MFA secrets; these are in scope only if `QUBESIGHT_MFA_KEY` is not defined.

Production mode refuses to start with the publicly known development key in the code. Old installations are migrated with this tool:

```bash
QS_NEW_SECRET_KEY=<new> GUARDIUM_SECRET_KEY=<old or empty> control-plane -rotate-secret-key --dry-run
QS_NEW_SECRET_KEY=<new> GUARDIUM_SECRET_KEY=<old or empty> control-plane -rotate-secret-key
```

- **Scan first:** if even one value cannot be opened with the old or the new key, nothing is written.
- **Write:** PostgreSQL is updated in a single transaction. In ClickHouse each different value is changed with `ALTER … UPDATE`; if there is a cluster, it waits until it completes on all replicas.
- **Re-running:** a value that already opens with the new key is left as it is; if the tool is interrupted halfway it can be run again.
- **Services:** the control-plane and worker must be running the version that carries the new key during the rotation, or be stopped.
  - Some readers, such as the notification channel, return an empty value on a decryption error. If a channel is saved meanwhile its secrets are deleted.
  - Until the rotation finishes the audit record cannot be signed.
- **After:**
  1. Both services are given the same `GUARDIUM_SECRET_KEY`.
  2. A new backup is taken immediately.
  3. The recovery package is exported again.
- **Old backups:** They are encrypted with the old key. To open them that key must be given explicitly with `BACKUP_LEGACY_SECRETS` (comma-separated old values). The right key is chosen from the id in the archive header. The development key is not accepted automatically, because a fake backup could pass verification.

**Laboratory (2026-10-20):**
- 31 values were rotated, there was no value that could not be opened. The lab moved to a custom key with 2.0.18.
- The key is in the file `/root/qs-new-secret-key` on the server (0600). The control-plane reads it from `secrets/control-plane.env`, the worker from `/opt/qubesight-worker/qs-secret.env` (`compose.qs-secret.yml`).
- 2 self-audit records could not be written in the transition window (~1 min) because they could not be signed.
- `GUARDIUM_TLS_INSECURE_SKIP_VERIFY=true` was temporarily given for Guardium; it should be removed when the device CA is added. (2026-10-24: the setting was moved to PostgreSQL, see "What returns with the backup".)

## If the archive is on the witness (2.0.140)

If the archive is in MinIO on the witness node it is a single copy: if the witness's disk is lost, the days that are not in the hot data go too. Protection: an SFTP remote copy (strongly recommended) and hot data. If the witness's server is being reinstalled but its disk is intact, the same directory is mounted and the erasure set is rebuilt and the store inventory is compared with the PostgreSQL record; if the disk is gone too, a new empty locked store is set up and restored into ClickHouse from the SFTP copies (refilling the store from the copies is a 2.0.141 job).
*English: an archive on the witness is a single copy; keep an offsite SFTP copy. If the witness disk survives, re-attach it; if not, start a new empty locked store and rehydrate from the SFTP copies.*

## Known limits and open work

- **An opportunity to speed up DR restore:**
  - In the same version ClickHouse's direct restore takes 30 s. The DR command's copy path that adapts columns across versions takes 802 s.
  - If the table is empty on the DR and the columns are the same, the direct restore can be used.

- **Default key:** If the primary was installed without `GUARDIUM_SECRET_KEY` defined, the product uses the publicly known default key in the code. The package marks this (`default_key`) and gives the DR the same key. So the data opens but the security is no better than the primary's. **The laboratory is in this situation.** The lasting fix is the key rotation tool: a separate job.
- **No UI:** There is no recovery-package download button and "Add DR server" screen yet; the steps are from the command line.
- **No continuous replication:** There is no live stream between the primary and the DR. In a disaster the events after the last backup can be re-ingested if they are still at the source (the Kafka/Event Hub buffer, the Guardium archive).
- **Failing back is manual:** Returning from the DR to the primary is applying the same steps in reverse.
- **The DR's outward-facing jobs:** While the DR runs, the LDAP/SSO/Guardium connections are the same as the primary's. Scheduled jobs other than backup can produce double notifications while the primary is running. Review them together with the takeover decision.

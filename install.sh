#!/usr/bin/env bash
# QubeSight single-host (standalone) installation - one command from a clean machine:
#
#   ./install.sh
#
# What it does (everything can be re-run; it NEVER overwrites existing secrets or data):
#   1. Pre-checks: Docker + Compose v2, port conflicts, memory/disk.
#   2. Generates the secrets: .env (0600) and secrets/ (PostgreSQL passwords). It does not touch an existing value.
#   3. Installs/starts all services with docker compose up -d --build (order: healthcheck dependencies).
#   4. Waits for all services to become healthy; verifies API readiness (/readyz), the administrator login and the UI proxy.
#   Re-run with a NEWER package over an existing installation: only the application moves. Every infrastructure service (ClickHouse, Redpanda,
#   PostgreSQL, Vector, MinIO, helper images) is KEPT on the image it runs now, so old data never meets a new vendor version; the script says so in
#   one line and the infrastructure is moved in Platform -> Settings -> Patch Management -> Update -> Update infrastructure. When it cannot
#   keep them safely it refuses before changing anything. A new installation gets the new versions.
#
# Usage: ./install.sh [options]
#   --public-host HOST   The name/IP by which remote log shippers (Filebeat/Kafka) reach this server (default: the detected IP)
#   --admin-user NAME    First administrator user name (default: admin)
#   --vip ADDRESS[/PREFIX]   Virtual IP for log ingest (e.g. 192.0.2.200/24). Recommended on a single server too: Guardium and the other sources are directed to this
#                        address from the start, and when a cluster is formed later the address moves to the healthy server without changing. It must be a free address in the server's subnet and
#                        on the network; if no prefix is given the server interface's own is used. Asked in the interactive first installation.
#   --no-vip             Removes the virtual IP (a virtual IP managed in a cluster is not touched)
#   --with-restore / --no-restore   MySQL for Guardium archive restore (profile: restore; enabled on first installation)
#   --with-auth / --no-auth         (deprecated, ignored: for enterprise SSO add your own identity provider under Identity & Access -> SSO)
#   --with-updater / --no-updater   Update service (profile: updater; enabled by default): uploads a signed patch from Settings -> Patch Management
#                                   and updates without downtime. It is the only service with access to the Docker socket; when off,
#                                   the UI says "there is no update service" and updates are done by hand (./install.sh).
#   --with-minio / --no-minio       MinIO S3 for the ClickHouse cold tier (profile: minio; disabled by default. Because MinIO's official
#                                   images were removed, MinIO is built from source (deploy/minio); you can supply your own image with
#                                   MINIO_IMAGE/MINIO_MC_IMAGE; when off, the cold tier is kept on the local disk)
#   --with-assistant / --no-assistant   Embedded language model server (profile: assistant; llama.cpp): Ask, the Today's briefing text and a short
#                                   Investigate work without a large model provider too. QubeSight ships NO model: you supply your own GGUF file (see
#                                   --assistant-model, or Settings -> Assistant in the UI). Default on a new installation: on if the server is big enough
#                                   (memory seen by Docker >= 11 GiB and >= 4 cores), off if not (with a warning). On an existing installation
#                                   a run without the flag does not change the choice. While no model is loaded the service just waits for one.
#   --assistant-model FILE         Load your own model from this GGUF file (any model whose licence you accept): the file must start with the GGUF magic bytes; it is
#                                   copied into the models volume as the active model (model.gguf + model.json + a new .model-generation). Nothing is downloaded.
#                                   The file does not enable the profile by itself; use it with --with-assistant or the new installation's default. Without it nothing is
#                                   provisioned: add a model later from Settings -> Assistant, by re-running with --assistant-model, or by dropping a *.gguf file into the
#                                   models volume's incoming/ directory.
#   --assistant-memory SIZE        Memory limit of the assistant service for a bigger model, e.g. 12G or 6144M (.env: ASSISTANT_MEMORY; default 6G). Rule of
#                                   thumb: the model file size + about 2 GiB (more for a context above 4096: Settings -> Assistant shows the estimate). Applied on every run
#                                   it is given; on a patch-managed installation a running assistant takes the new limit when it is re-created:
#                                   docker compose up -d --no-deps --force-recreate assistant
#   --assistant-cpus N             CPU limit of the assistant service (.env: ASSISTANT_CPUS; default 4); also sets the llama-server threads (ASSISTANT_THREADS) to
#                                   the whole number of cores unless --assistant-threads is given.
#   --assistant-threads N          llama-server threads (.env: ASSISTANT_THREADS; default 4)
#   (the profile choice is stored in .env as COMPOSE_PROFILES; it is preserved in later runs)
#   --ingest-allow CIDR[,CIDR]|off   Log ingest source allow list (syslog 5140/6514, SNMP 162). Default on a new installation: the network the server is attached
#                        to (e.g. 192.0.2.0/24); events from addresses not in the list are dropped and counted. off: the list is disabled
#                        (every address is accepted). Read only at first start; afterwards managed from the Assurance -> Ingest Sources screen.
#   Hot / cold data (asked in the interactive first installation; stored in .env as QUBESIGHT_HOT_DAYS, QUBESIGHT_COLD_*):
#   --hot-days N         Days that activity logs are kept in ClickHouse (hot, fast queries) (default 365 = 1 year, minimum 7, maximum 3650)
#                        if --hot-mode is not given, selects the days mode (only if --hot-disk-percent is given, the disk mode)
#   --cold-years N       Cold store lock/retention period, in years (default 5; 1-30). Every 10-minute block is written as Parquet to an Object Lock
#                        (COMPLIANCE) S3/MinIO bucket: until the period ends NOBODY can delete or change it (administrator included).
#   --cold-mode local|vault|external|off   Cold store location. local (default, Community): the MinIO in this stack (the minio profile is enabled, root
#                        credentials are generated randomly; MinIO is built from source: deploy/minio). vault (Enterprise: immutable_vault): the installation sets up a locked MinIO vault on another
#                        server (Ubuntu or Oracle Linux/RHEL; Docker or Podman installed) over SSH; the image is transferred from this
#                        server (no internet needed). external (Enterprise): a ready S3/MinIO with Object Lock support. off: no cold
#                        tier (data only in ClickHouse).
#   --vault-host ADDRESS --vault-host-key SHA256:...  Vault server (vault only) and the approved SSH host key fingerprint
#                        (on the server's console: ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub). If it does not match, no password is sent.
#   --vault-ssh-user U --vault-ssh-port P --vault-port P   (default root, 22, vault S3 port 9400). The SSH password is given not on the command line
#                        but in the QUBESIGHT_VAULT_SSH_PASSWORD environment variable (asked in an interactive installation); it is used once,
#                        the product's SSH key is authorised, and the password is not stored.
#   --cold-endpoint HOST:PORT  External store address (external only; the name cannot contain an underscore). If given with https:// --cold-secure is assumed.
#   --cold-secure [true|false] Connect to the external store over HTTPS (external only; true if no value is given)
#   --cold-bucket NAME   Locked bucket (default qubesight-worm; the control-plane creates the bucket itself with Object Lock)
#   --cold-access-key KEY --cold-secret-key KEY   External store access keys (external only). Instead of the command line, giving the secret key
#                        in the QUBESIGHT_COLD_S3_SECRET_KEY environment variable is recommended (the command line is visible with "ps").
#                        The control-plane reads these settings only at first start; afterwards they are managed from the UI.
#   --cold-auth keys|iam Access to the external store (external only): keys (default; access key) or iam (cloud identity: on AWS the server's
#                        role, IMDSv2; no key is asked for or stored, ClickHouse uses the role too). The AWS Marketplace first start uses iam.
#   --cold-region R      Region of the external store (default us-east-1; on AWS S3 the bucket's region)
#   --cold-lock-mode COMPLIANCE|GOVERNANCE  Object lock mode (default COMPLIANCE; GOVERNANCE only for trials: a privileged identity can delete)
#   --hot-mode days|disk Hot data limit: disk (default; as much data as possible stays hot until the ClickHouse disk reaches --hot-disk-percent usage)
#                        or days (the last --hot-days days; if the disk fills first, the oldest months already transferred to the locked store
#                        are dropped anyway)
#   --hot-disk-percent N usage limit in disk mode (50-95%, default 85)
#   --backup-location minio|sftp|none  Backup location: the settings backup, the ClickHouse backup (except the activity table) and the off-server copy
#                        of the activity logs. minio: the locked store (the cold store must be on; the logs are already there). sftp: any Linux server
#                        (logs are copied encrypted every day). none: later from the Backup settings. Default: minio if the cold store is on.
#                        Asked in the interactive first installation.
#   --backup-sftp-host H --backup-sftp-port P --backup-sftp-user U --backup-sftp-path /PATH --backup-sftp-host-key SHA256:...
#                        SFTP backup location. The password is given in the QUBESIGHT_BACKUP_SFTP_PASSWORD environment variable or the private key with --backup-sftp-key-file
#                        (not written to the command line or .env; stored encrypted in PostgreSQL). If the server key is not approved,
#                        the interactive installation shows the fingerprint and asks for confirmation.
#   --backup-lock-days N Lock period, in days, of every settings backup written to the locked store (default 30; only with --backup-location minio)
#   Backup passphrase: backups are encrypted with a key derived from this passphrase; even if all servers are lost, everything comes back with the backup location + passphrase.
#                        Asked in an interactive installation; in a non-interactive installation given in the QUBESIGHT_BACKUP_PASSPHRASE environment variable
#                        (not written to the command line or .env). If not given, backups are encrypted with the default passphrase (qubesight): even if the server is
#                        lost they can be opened, but whoever gets hold of the file can open them too; change it in the Backup settings.
#   --skip-backup-passphrase  Do not ask for the backup passphrase (set after installation under Backup and Disaster Recovery -> Backup settings)
#   --expected-tps N     Expected event rate (events per second). If given, the target is written to .env (Settings -> Benchmark shows it as the target), the environment
#                        (Vector, worker, Redpanda, ClickHouse, disk) for this rate is calculated and printed, and the resource limits (WORKER_*, CLICKHOUSE_*,
#                        VECTOR_*) are set to the recommended values (it does not exceed this machine's core count). Asked in an interactive run.
#   --ingest-path syslog|kafka   The path events arrive on (default syslog: Guardium/syslog -> Vector; kafka: Filebeat, Event Hub, Kinesis, direct Kafka)
#   --sql-profile simple|heavy   SQL type (default simple; heavy: long ORM queries, bulk INSERT, large IN lists)
#   --no-apply-sizing    Save the target and show the recommendation, but do not change the resource limits (.env)
#   --no-tls / --with-tls   HTTPS of the front gateway (default ON: the UI and API are served with TLS, plain HTTP is redirected to https; the certificate is at first self-signed,
#                           replaced with your own certificate from Settings -> GUI Certificate). --no-tls only if you have your own TLS terminator in front.
#   --tls-cert FILE --tls-key FILE   Use your own certificate (PEM; chain included, key without passphrase) at first start. The front gateway imports it only when the certificate
#                                    store is empty; later changes are from Settings -> GUI Certificate.
#   --no-build           Do not build the images (ready images: must be loaded with the QUBESIGHT_VERSION tag)
#   --build              Build the images from source. Default: if all images of this version (QUBESIGHT_VERSION) are ready on the server (loaded from the offline
#                        bundle or built before) they are not built; if any is missing it is built.
#   --data-dir DIR       Data directory (absolute path, e.g. /data/qubesight): growing data is written here instead of the installation directory - ClickHouse, Redpanda,
#                        the local cold store (MinIO), the archive drop directory and the growing volumes (Vector disk buffer, PostgreSQL, backups, language
#                        model, Guardium restore MySQL). Chosen only at first installation (.env: QUBESIGHT_DATA_DIR); cannot be changed later.
#                        If not given: if there is an attached disk larger than the installation directory the interactive installation suggests it (the web wizard
#                        asks too); with --yes no question is asked and the data stays in the installation directory. "." means the installation directory.
# Offline bundle (qubesight-<version>-offline.tar.gz): when the bundle is extracted and this script is run, images/ (images, IMAGES.txt, SHA256SUMS) is found
#   automatically: the images are verified with SHA-256 and the missing ones are loaded (docker/podman load). No internet is needed. A models/*.gguf file left in
#   an older bundle (or put next to install.sh) is used as if it was given with --assistant-model when there is exactly one. If the bundle is elsewhere: QUBESIGHT_BUNDLE_DIR=/path.
#   --recovery-bundle FILE  Disaster recovery (DR) installation: the keys (GUARDIUM_SECRET_KEY,
#                        QUBESIGHT_MFA_KEY, BACKUP_ENCRYPTION_KEY) in the recovery bundle taken from the primary server are written to .env; this way this server can open the primary's backups.
#                        The bundle passphrase is read from the QUBESIGHT_RECOVERY_PASSPHRASE environment variable, or asked if absent (not written to the command line).
#                        Then: docker compose exec -T control-plane ./control-plane -restore-backup ... (docs/DISASTER_RECOVERY.md)
#   --rejoin-kit FILE    Rebuilds a lost cluster node from the RUNNING cluster (the backup passphrase is not needed): in the cluster, on the Cluster tab,
#                        a "Replacement kit" is generated for the node (single use, 2 hours); the file is copied to this server, the kit passphrase is given in the
#                        QUBESIGHT_REJOIN_PASSPHRASE environment variable. The server must be at the same address. Details: docs/CLUSTER.md.
#   --restore-from minio|sftp  Disaster recovery: brings the new installation back from the latest settings backup at the backup location and from the locked store.
#                        The backup passphrase is read from the QUBESIGHT_BACKUP_PASSPHRASE environment variable, or asked if absent. In order: the key definition
#                        is opened with the passphrase and the server keys are written to .env, the services start, the settings (PostgreSQL) are restored and the last
#                        --restore-hot-days days (default: the hot days in the backup) are filled from the locked store into ClickHouse; older data
#                        is read from the locked store in reports. The installation settings in the backup (ports, listen address, time zone, the Guardium archive
#                        restore component, server address, the virtual IP on a single server) are used for options not given. If the backup was taken from this package
#                        with a newer version (schema), the installation stops before the services start and tells the version of the installation package needed.
#                        minio: --restore-endpoint HOST:PORT [--restore-secure] [--restore-bucket NAME] and the QS_RESTORE_S3_ACCESS_KEY /
#                               QS_RESTORE_S3_SECRET_KEY environment variables
#                        sftp:  --restore-sftp-host H [--restore-sftp-port 22] --restore-sftp-user U --restore-sftp-path /PATH
#                               --restore-sftp-host-key SHA256:... and the QS_RESTORE_SFTP_PASSWORD environment variable
#                        On restore in a cluster (the first node back or rejoining the cluster) the product SSH key in the backup is added to the root account:
#                        the control-plane in the cluster connects to this server as root with it. The key is added only if confirmed: the interactive installation
#                        shows the fingerprint and comment and asks (default no); the web wizard (--progress and QS_CONFIRM_FD=3) asks the same
#                        question on the progress screen and reads the answer from file descriptor 3; in a non-interactive installation the fingerprint is
#                        given beforehand:
#   --trust-backup-ssh-key SHA256:...  Expected fingerprint of the product SSH key in the backup (environment variable: QUBESIGHT_TRUST_BACKUP_SSH_KEY).
#                        The key is added only if the fingerprint equals this; if it differs the installation stops. If not given, in a non-interactive installation the key is
#                        not added: the first node back opens as a single server (the cluster job connects once the key is added), rejoining stops.
#   --cluster-enroll     At the end of the installation the product's cluster SSH key is added to the root account and this server is registered as a cluster node (environment
#                        variable QUBESIGHT_CLUSTER_ENROLL=1). If not given, on a single-server installation the key is NOT added (SEC-05 #4): when moving to a cluster
#                        this server is registered once with the root password using "Add cluster node" in the UI, then "Join cluster" is used.
#   --cluster-ssh-user U At the end of the installation the product's cluster SSH key is added to this account and the server is registered as a cluster node with this user
#                        (implies --cluster-enroll; default root; environment variable QUBESIGHT_CLUSTER_SSH_USER). A non-root account must have passwordless sudo
#                        privilege: cluster jobs run commands with sudo. For cloud images (AWS AMI: SSH as root is closed, ubuntu + sudo).
#   --force-build        Also builds the images from source on an installation updated with Patch Management (default: not built; see below)
#   --recreate           Also applies .env/configuration changes to the running services on an installation updated with Patch Management
#                        (default: running services are not recreated; see below)
#   --stage-infra-images Offline installations: run in the unpacked 2.0.141 offline package on an installation that already runs. Verifies and loads ONLY the infrastructure
#                        images of the package (ClickHouse, Keeper, Redpanda, Vector, etcd, Patroni, MinIO, keepalived, the alpine data-init helper) into the container engine so that "Update infrastructure"
#                        finds them (the signed patch does not carry them). Starts, stops and recreates no container; .env, compose file, secrets and data are untouched.
#                        On a cluster one node is enough (the update copies the images to the other nodes). Idempotent. Same checks as the installation (SHA-256, identity).
#   --update-assistant   On a running installation ONLY brings the assistant service (the local language model server) to the start script in this directory's
#                        docker-compose.yml and recreates only that service (no other container, no data and no setting is touched; about a minute). Needed once on an
#                        installation made with 2.0.140 or earlier and updated with a patch: a patch replaces images, not the compose file, so the assistant keeps its old start
#                        script, which serves the old model file and never loads a model uploaded in Settings -> Assistant (the screen says so and refuses the upload until this is
#                        done). The same command brings a service on the 2.0.141 development script to the final one, which also reads the context size chosen in Settings ->
#                        Assistant (4096, 8192, 16384 or 32768; a service that is not updated keeps working at 4096). Put the 2.0.141 install files (the package) in this directory
#                        first. It does nothing if the assistant already runs the new script.
#                        In a cluster, on the node installed with this script; nodes added with the wizard use Cluster -> Re-render node files.
#   --enable-kafka-auth  Moves the Kafka (Redpanda) of a system installed without SASL (old) to protection with SASL/SCRAM + ACL: generates the passwords,
#                        writes the users (qs-admin, qs-worker, qs-ingest, qs-filebeat), topics and ACLs on the broker, enables SASL, then
#                        recreates Redpanda and the clients (Vector, worker, control-plane) with the new credentials. Topics and data
#                        are preserved; at the moment of the switch log ingest stops for a few seconds (Vector buffers). External Filebeat clients ask for a
#                        user name/password after the switch (Filebeat page). On a new installation this step is done automatically (docs/KAFKA_AUTH.md).
#   --resize-clickhouse  On a running installation ONLY fixes ClickHouse's memory/core limit according to the machine and recreates only ClickHouse
#                        (touches no other container, data or setting; a short restart: Vector buffers, no log is lost). The rule is
#                        install.sh's rule on every run: a limit that is still the template default (CLICKHOUSE_MEMORY=4G, CLICKHOUSE_CPUS=2.0) is recalculated for the
#                        machine; a hand-set value, CLICKHOUSE_LIMITS_AUTO=0 and the capacity target (EXPECTED_TPS) stay as they are
#                        (if you changed .env yourself and the running container differs from it, the command brings it to what is in .env). In a cluster run the nodes
#                        ONE BY ONE: if ClickHouse's replicas (system.replicas) are not active, not read-only, and their queue is not empty the command
#                        stops without touching anything; after recreating it waits until this node's replica is in sync. It is the solution to the update screen's
#                        "ClickHouse memory is much too low for the server" warning. On an installation updated with a patch, put the copy of this script from the 2.0.140 package
#                        into the installation directory (install.sh alone is enough).
#   --reset-password USER [--reset-mfa]
#                        Resets the password of a forgotten LOCAL account (accessmgr, admin ...) from the server console; it also works when nobody can sign in (the web UI,
#                        API token and the control-plane's HTTP API are not needed; only PostgreSQL must be running). It finds the running control-plane container
#                        (this installation directory; if not found, the cluster node /opt/qubesight-node installed with the wizard) and runs `control-plane -reset-password` in it:
#                        it GENERATES a temporary password and prints it once on the screen (no password is taken on the command line), the account has to change the password
#                        at the next sign-in, the account's sessions are closed, API keys are revoked, the lock is released and a record that stands out as "from the server
#                        console" is written to Assurance Center -> Audit. --reset-mfa also resets a lost second-step device. Local accounts only (an LDAP/SSO account is refused);
#                        a disabled account is not opened. Not used together with other options; it does not change the installation or the configuration. Exit codes: 0 ok,
#                        1 error (nothing changed), 2 usage, 3 no such account, 4 reset but the audit record could not be written, 5 not local, 6 disabled,
#                        7 reset but MFA could not be reset (docs/INSTALL.md, "I forgot my password")
#   --no-start           Only generate .env and secrets/; do not start the services
#   --timeout SECONDS    Health wait time (default 900)
#   --yes                Do not ask questions (use the defaults)
#   --web [WIZARD OPTIONS]  Install from the browser instead of the terminal: opens the web wizard (needs Node.js, same as `npm run setup`). The other
#                        options pass to the wizard: --local-only, --http, --port N, --public-host ADDRESS, --allow-host NAME, --lang tr|en, --no-open
#                        (e.g. ./install.sh --web --local-only --http; help: ./install.sh --web --help)
#   -h, --help           This help
#
#   --messages tr|en     Language of this script's own messages (default en; env QS_INSTALL_LANG=tr|en does the same; the server locale is not used).
#                        Not to be confused with --language, which sets the product's default language.
#
# Options used by the web wizard (scripts/installer) that can also be given by hand:
#   --language tr|en     The product's default language (QUBESIGHT_DEFAULT_LANGUAGE): the UI (login page included) if the user has not chosen a language, and the notifications
#                        if the notification language setting has not been saved. If not given on a new installation it is taken from the server's locale
#                        (LC_ALL/LC_MESSAGES/LANG tr* -> tr, others en). The web wizard supplies its own language.
#   --set KEY=VALUE      Writes an allowed .env key (repeatable): *_PORT, BIND_PUBLIC, BIND_ADMIN, COMPOSE_PROJECT_NAME, TZ,
#                        GATEWAY_TLS (on|off), GATEWAY_TLS_EXTRA_HOSTS (additional certificate names, comma-separated),
#                        cloud marketplace: QUBESIGHT_MARKETPLACE (aws | azure), QUBESIGHT_AWS_PRODUCT_SKU, QUBESIGHT_AWS_ENTITLEMENT, QUBESIGHT_AWS_REGION,
#                        QUBESIGHT_AWS_INSTANCE_ID (written by the AWS Marketplace first start; the Enterprise entitlement is checked against AWS License Manager),
#                        cluster log ingest address: QUBESIGHT_INGEST_PROVIDER (aws-nlb: internal NLB instead of a virtual IP), QUBESIGHT_INGEST_ADDRESS (the NLB's DNS name)
#   --progress           Also writes machine-readable progress lines (##QS ...) (environment variable: QS_PROGRESS=1)
#   --defer-gateway      Does not start the front gateway (the only service that holds UI_PORT on the host): stays free if that port is held by another process (the web wizard) at that moment.
#                        When the port is free the front gateway is started with --start-gateway.
#   --start-gateway      Only starts and verifies the front gateway (the last step of an installation done with --defer-gateway)
# First administrator password (optional): the QUBESIGHT_ADMIN_PASSWORD environment variable (not written to the command line; written to .env only at first installation;
# if not given it is generated randomly and shown once).
set -euo pipefail

ORIG_PWD="$PWD"   # --tls-cert/--tls-key relative paths are resolved against the caller's directory, not the script's
cd "$(dirname "${BASH_SOURCE[0]}")"

ENV_FILE=".env"
SECRETS_DIR="secrets"
PUBLIC_HOST=""
PUBLIC_HOST_ANSWERED=0   # the server address was typed into the question in this run (the setting in the backup does not overwrite it)
ADMIN_USER=""
RESTORE_ACTION=""   # add | drop | "" (keep the existing choice)
MINIO_ACTION=""
UPDATER_ACTION=""
ASSISTANT_ACTION=""  # add | drop | "" (on a new installation according to sizing; on an existing one the existing choice)
ASSISTANT_MODEL_PATH=""   # --assistant-model (the customer's GGUF file)
ASSISTANT_MEMORY_OPT=""; ASSISTANT_CPUS_OPT=""; ASSISTANT_THREADS_OPT=""   # --assistant-memory / --assistant-cpus / --assistant-threads
EXPECTED_TPS=""     # expected event rate (events/s); empty = not asked/undefined
INGEST_PATH=""      # syslog | kafka
SQL_PROFILE=""      # simple | heavy
APPLY_SIZING=1
SIZING_ASKED=0      # the target was asked interactively in this run
DO_BUILD=1
BUILD_EXPLICIT=0    # --build / --no-build was given (if not given, images are not built when they are ready)
DATA_DIR_ARG=""     # --data-dir (empty = not given)
DATA_DIR_GIVEN=0
FORCE_BUILD=0
FORCE_RECREATE=0
RESIZE_CH=0
UPDATE_ASSISTANT=0
STAGE_INFRA=0         # --stage-infra-images (loads the infrastructure images of the offline bundle into the engine; changes nothing else)
DO_START=1
ASSUME_YES=0
WAIT_TIMEOUT=900
PROGRESS="${QS_PROGRESS:-0}"   # 1: machine-readable progress lines (##QS ...) - for the web wizard
DEFER_GATEWAY=0
START_GATEWAY=0
SET_PAIRS=""        # --set KEY=VALUE (one per line)
TLS_ACTION=""       # off | on | "" (keep the existing choice)
TLS_CERT_FILE=""    # --tls-cert (the certificate chain to import at first start)
RECOVERY_BUNDLE=""  # --recovery-bundle (DR installation: the primary's keys)
TLS_KEY_FILE=""
VIP_ARG=""          # --vip ADDRESS[/PREFIX]
VIP_ACTION=""       # set | drop | "" (keep the existing choice; asked at first installation)
VIP_DECLINED=0      # the virtual IP question was answered empty in this run ("none"; the virtual IP in the backup is not applied)
INGEST_ALLOW=""     # --ingest-allow CIDR[,CIDR] | off (empty = on a new installation the server's network)
HOT_DAYS=""         # --hot-days (empty = the existing value or the default 365)
COLD_YEARS=""       # --cold-years (empty = the existing value or the default 5)
COLD_MODE=""        # --cold-mode local | external | off (empty = keep the existing choice; asked at first installation)
COLD_ENDPOINT=""
COLD_SECURE=""      # true | false | "" (the existing value)
COLD_BUCKET=""
COLD_ACCESS_KEY=""
COLD_SECRET_KEY="${QUBESIGHT_COLD_S3_SECRET_KEY:-}"   # the web wizard supplies the secret key through an environment variable (so it does not show on the command line)
unset QUBESIGHT_COLD_S3_SECRET_KEY
COLD_EXTERNAL_FLAGS=""   # was a flag specific to external given (endpoint/secure/keys)
COLD_AUTH=""        # --cold-auth keys | iam (empty = the existing value or keys)
COLD_REGION=""      # --cold-region (empty = the existing value or us-east-1)
COLD_LOCK_MODE=""   # --cold-lock-mode COMPLIANCE | GOVERNANCE
VAULT_HOST=""; VAULT_HOST_KEY=""; VAULT_SSH_USER=""; VAULT_SSH_PORT=""; VAULT_PORT=""   # --cold-mode vault
VAULT_SSH_PASSWORD="${QUBESIGHT_VAULT_SSH_PASSWORD:-}"   # first SSH authorisation to the vault server (so it does not show on the command line)
HOT_MODE=""         # --hot-mode days | disk (empty = the existing value or disk)
LANGUAGE_ARG=""     # --language tr|en (empty = the existing value; on a new installation the server's locale: tr* -> tr, others en)
HOT_DISK_PERCENT="" # --hot-disk-percent (empty = the existing value or 85)
BACKUP_LOCK_DAYS="" # --backup-lock-days (empty = the existing value or 30)
BACKUP_LOCATION=""  # --backup-location minio | sftp | none (empty: minio if the cold store is on; asked at the first interactive installation)
BACKUP_SFTP_HOST=""; BACKUP_SFTP_PORT=""; BACKUP_SFTP_USER=""; BACKUP_SFTP_PATH=""; BACKUP_SFTP_HOST_KEY=""; BACKUP_SFTP_KEY_FILE=""
BACKUP_SFTP_PASSWORD="${QUBESIGHT_BACKUP_SFTP_PASSWORD:-}"  # not written to .env or the command line; given to the control-plane through stdin at the end of the installation
unset QUBESIGHT_BACKUP_SFTP_PASSWORD
BACKUP_PASSPHRASE="${QUBESIGHT_BACKUP_PASSPHRASE:-}"  # the web wizard supplies it through an environment variable; not written to .env, given to the control-plane through stdin at the end of the installation
unset QUBESIGHT_BACKUP_PASSPHRASE
SKIP_BACKUP_PASS=0
RESTORE_FROM=""      # --restore-from minio | sftp (disaster recovery)
RESTORE_ARGS=()      # control-plane -disaster-restore flags (contain no secret)
REJOIN_KIT_FILE=""   # --rejoin-kit FILE: kit to rebuild a lost node from the running cluster (RESTORE_FROM=kit)
RESTORE_MOUNT=()     # mounts the kit file read-only into the -disaster-restore container
REJOIN_PASSPHRASE="${QUBESIGHT_REJOIN_PASSPHRASE:-}"  # kit passphrase: environment variable, not written to .env
unset QUBESIGHT_REJOIN_PASSPHRASE
RESTORE_HOT_DAYS=""
TRUST_BACKUP_SSH_KEY="${QUBESIGHT_TRUST_BACKUP_SSH_KEY:-}"  # --trust-backup-ssh-key: the approved fingerprint of the product SSH key in the backup (SEC-02 #12)
CLUSTER_SSH_USER="${QUBESIGHT_CLUSTER_SSH_USER:-root}"  # --cluster-ssh-user: the account the product's cluster SSH key will be added to (non-root: passwordless sudo)
# --cluster-enroll: at the end of the installation the product's SSH key is added and the server is registered as a cluster node. Off by default (SEC-05 #4): the key's
# private half goes into the settings backup and can be opened with the default backup passphrase; on a single server a key that grants unrestricted root login is unnecessary.
CLUSTER_ENROLL="${QUBESIGHT_CLUSTER_ENROLL:-0}"
[ -z "${QUBESIGHT_CLUSTER_SSH_USER:-}" ] || CLUSTER_ENROLL=1
case "$CLUSTER_ENROLL" in 1|true|yes) CLUSTER_ENROLL=1 ;; *) CLUSTER_ENROLL=0 ;; esac
KAFKA_AUTH_ACTION=""  # enable: --enable-kafka-auth (migrate an old installation without SASL)
RESET_PW_USER=""      # --reset-password USER (password recovery; does not install)
RESET_MFA=0           # --reset-mfa (only with --reset-password)
QS_ARGC=$#            # number of command-line arguments: so that --reset-password is not mixed with other options

# Message language: --messages tr|en, else QS_INSTALL_LANG, else English (the server locale does not select Turkish).
# Pre-scanned so that argument-parsing errors already use it. This is NOT --language, which sets the product's default language.
QS_MSG_LANG="${QS_INSTALL_LANG:-en}"
case "$QS_MSG_LANG" in tr|en) ;; *) QS_MSG_LANG=en ;; esac
_qs_prev=""
for _qs_a in "$@"; do
  case "$_qs_prev" in --messages) QS_MSG_LANG="$_qs_a" ;; esac
  case "$_qs_a" in --messages=*) QS_MSG_LANG="${_qs_a#--messages=}" ;; esac
  _qs_prev="$_qs_a"
done
# L TURKISH ENGLISH: prints the text in the selected language (same convention as the Go code's L(tr, en)). Both arguments are expanded,
# so neither may contain a command substitution with side effects.
L() { if [ "$QS_MSG_LANG" = tr ]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }
case "$QS_MSG_LANG" in tr|en) ;; *) printf '[error] Invalid --messages value: %s (use tr or en)\n' "$QS_MSG_LANG" >&2; exit 1 ;; esac
export QS_MSG_LANG   # the generated helper scripts (qubesight-podman-start, qubesight-cni-hairpin) and the units read it

c_red=$'\033[31m'; c_grn=$'\033[32m'; c_ylw=$'\033[33m'; c_dim=$'\033[2m'; c_off=$'\033[0m'
if [ ! -t 1 ]; then c_red=""; c_grn=""; c_ylw=""; c_dim=""; c_off=""; fi
info() { printf '%s[%s]%s %s\n' "$c_grn" "$(L "kurulum" "install")" "$c_off" "$*"; }
warn() { printf '%s[%s]%s %s\n' "$c_ylw" "$(L "uyarı" "warning")" "$c_off" "$*" >&2; }
QS_STAGE=""
# Machine-readable progress for the web wizard: ##QS stage <id> start|ok|skip|fail [message] · ##QS result key=value ...
qs() { if [ "$PROGRESS" = 1 ]; then printf '##QS %s\n' "$*"; fi; return 0; }
qs_stage() { QS_STAGE="$1"; qs "stage $1 ${2:-start}${3:+ $3}"; }
fail() { printf '%s[%s]%s %s\n' "$c_red" "$(L "hata" "error")" "$c_off" "$*" >&2; qs "stage ${QS_STAGE:-install} fail $*"; exit 1; }
# All interactive questions use this; because the first question (data disk, embedded model) is asked early in the script, it is defined here
# (in 2.0.98-2.0.107 its definition was further below: a plain ./install.sh on a new installation exited silently with 'read_or_fail: command not found').
# Yes/no answers are read the same way in every prompt, whatever language the question was asked in: e/evet/y/yes and h/hayır/hayir/n/no, any case.
# answer_is_yes ANSWER / answer_is_no ANSWER: exit 0 when the answer is a yes / a no (anything else, including empty, is neither).
answer_norm() { printf '%s' "$1" | LC_ALL=C tr '[:upper:]' '[:lower:]' | LC_ALL=C tr -d '[:space:]'; }
answer_is_yes() { case "$(answer_norm "$1")" in e|evet|y|yes) return 0 ;; esac; return 1; }
answer_is_no() { case "$(answer_norm "$1")" in h|hayır|hayir|n|no) return 0 ;; esac; return 1; }
read_or_fail() { read -r "$@" || fail "$(L "Yanıt okunamadı (girdi kapandı)." "Could not read the answer (input closed).")"; }

usage() { awk 'NR>1 && /^set -euo/ {exit} NR>1 {sub(/^# ?/, ""); print}' "$0"; }

# --web: the web wizard does the installation; all other options pass to the wizard as they are (--local-only, --http, --port N, --host,
# --allow-host, --public-host, --lang, --no-open ...; 2.0.138 EC2 P3: "./install.sh --web --local-only" was rejected). The wizard checks its own
# options; it names what it does not recognise together with its help (the install.sh options are chosen with the steps in the wizard).
for qs_a in "$@"; do
  if [ "$qs_a" = --web ]; then
    WEB_ARGS=()
    # --messages belongs to install.sh: it is not passed on; the wizard gets the message language through QS_INSTALL_LANG (the wizard's own --lang is separate).
    qs_skip=0
    for qs_b in "$@"; do
      if [ "$qs_skip" = 1 ]; then qs_skip=0; continue; fi
      case "$qs_b" in --web) ;; --messages) qs_skip=1 ;; --messages=*) ;; *) WEB_ARGS+=("$qs_b") ;; esac
    done
    export QS_INSTALL_LANG="$QS_MSG_LANG"
    command -v node >/dev/null 2>&1 || fail "$(L "--web için Node.js (20 ve üstü) gerekir (ön koşulları ./setup.sh denetler). Kurulu değilse terminalden ./install.sh çalıştırabilirsiniz." "--web needs Node.js (20 or later) (./setup.sh checks the prerequisites). If it is not installed you can run ./install.sh from the terminal.")"
    exec node scripts/installer/setup.cjs ${WEB_ARGS[@]+"${WEB_ARGS[@]}"}
  fi
done

while [ $# -gt 0 ]; do
  case "$1" in
    --messages) [ $# -ge 2 ] || fail "$(L "--messages tr ya da en ister" "--messages needs tr or en")"; shift 2 ;;   # already read by the pre-scan above
    --messages=*) shift ;;
    --public-host) [ $# -ge 2 ] || fail "$(L "--public-host bir değer ister" "--public-host needs a value")"; PUBLIC_HOST="$2"; shift 2 ;;
    --admin-user) [ $# -ge 2 ] || fail "$(L "--admin-user bir değer ister" "--admin-user needs a value")"; ADMIN_USER="$2"; shift 2 ;;
    --vip) [ $# -ge 2 ] || fail "$(L "--vip bir adres ister (ör. 192.0.2.200/24)" "--vip needs an address (e.g. 192.0.2.200/24)")"; VIP_ARG="$2"; VIP_ACTION=set; shift 2 ;;
    --no-vip) VIP_ACTION=drop; shift ;;
    --with-restore) RESTORE_ACTION=add; shift ;;
    --no-restore) RESTORE_ACTION=drop; shift ;;
    --with-auth|--no-auth) warn "$(L "$1 artık kullanılmıyor, yok sayıldı (kurumsal SSO için kendi kimlik sağlayıcınızı arayüzden ekleyin)" "$1 is no longer used and was ignored (for enterprise SSO add your own identity provider in the UI)")"; shift ;;
    --with-updater) UPDATER_ACTION=add; shift ;;
    --no-updater) UPDATER_ACTION=drop; shift ;;
    --with-minio) MINIO_ACTION=add; shift ;;
    --no-minio) MINIO_ACTION=drop; shift ;;
    --with-assistant) ASSISTANT_ACTION=add; shift ;;
    --no-assistant) ASSISTANT_ACTION=drop; shift ;;
    --assistant-memory) [ $# -ge 2 ] || fail "$(L "--assistant-memory bir boyut ister (örn. 12G)" "--assistant-memory needs a size (e.g. 12G)")"; ASSISTANT_MEMORY_OPT="$2"; shift 2 ;;
    --assistant-cpus) [ $# -ge 2 ] || fail "$(L "--assistant-cpus bir sayı ister" "--assistant-cpus needs a number")"; ASSISTANT_CPUS_OPT="$2"; shift 2 ;;
    --assistant-threads) [ $# -ge 2 ] || fail "$(L "--assistant-threads bir sayı ister" "--assistant-threads needs a number")"; ASSISTANT_THREADS_OPT="$2"; shift 2 ;;
    --assistant-model) [ $# -ge 2 ] || fail "$(L "--assistant-model bir dosya ister" "--assistant-model needs a file")"; ASSISTANT_MODEL_PATH="$2"; shift 2 ;;
    --hot-days) [ $# -ge 2 ] || fail "$(L "--hot-days bir gün sayısı ister" "--hot-days needs a number of days")"; HOT_DAYS="$2"; shift 2 ;;
    --cold-years) [ $# -ge 2 ] || fail "$(L "--cold-years bir yıl sayısı ister" "--cold-years needs a number of years")"; COLD_YEARS="$2"; shift 2 ;;
    --hot-mode) [ $# -ge 2 ] || fail "$(L "--hot-mode days ya da disk ister" "--hot-mode needs days or disk")"; HOT_MODE="$2"; shift 2 ;;
    --language) [ $# -ge 2 ] || fail "$(L "--language tr ya da en ister" "--language needs tr or en")"; LANGUAGE_ARG="$2"; shift 2 ;;
    --ingest-allow) [ $# -ge 2 ] || fail "$(L "--ingest-allow CIDR[,CIDR] ya da off ister" "--ingest-allow needs CIDR[,CIDR] or off")"; INGEST_ALLOW="$2"; shift 2 ;;
    --hot-disk-percent) [ $# -ge 2 ] || fail "$(L "--hot-disk-percent bir yüzde ister" "--hot-disk-percent needs a percentage")"; HOT_DISK_PERCENT="$2"; shift 2 ;;
    --backup-lock-days) [ $# -ge 2 ] || fail "$(L "--backup-lock-days bir gün sayısı ister" "--backup-lock-days needs a number of days")"; BACKUP_LOCK_DAYS="$2"; shift 2 ;;
    --skip-backup-passphrase) SKIP_BACKUP_PASS=1; shift ;;
    --backup-location) [ $# -ge 2 ] || fail "$(L "--backup-location minio, sftp ya da none ister" "--backup-location needs minio, sftp or none")"; BACKUP_LOCATION="$2"; shift 2 ;;
    --backup-sftp-host) [ $# -ge 2 ] || fail "$(L "--backup-sftp-host bir adres ister" "--backup-sftp-host needs an address")"; BACKUP_SFTP_HOST="$2"; shift 2 ;;
    --backup-sftp-port) [ $# -ge 2 ] || fail "$(L "--backup-sftp-port bir port ister" "--backup-sftp-port needs a port")"; BACKUP_SFTP_PORT="$2"; shift 2 ;;
    --backup-sftp-user) [ $# -ge 2 ] || fail "$(L "--backup-sftp-user bir kullanıcı ister" "--backup-sftp-user needs a user")"; BACKUP_SFTP_USER="$2"; shift 2 ;;
    --backup-sftp-path) [ $# -ge 2 ] || fail "$(L "--backup-sftp-path bir dizin ister" "--backup-sftp-path needs a directory")"; BACKUP_SFTP_PATH="$2"; shift 2 ;;
    --backup-sftp-host-key) [ $# -ge 2 ] || fail "$(L "--backup-sftp-host-key bir parmak izi ister" "--backup-sftp-host-key needs a fingerprint")"; BACKUP_SFTP_HOST_KEY="$2"; shift 2 ;;
    --backup-sftp-key-file) [ $# -ge 2 ] || fail "$(L "--backup-sftp-key-file bir dosya ister" "--backup-sftp-key-file needs a file")"; BACKUP_SFTP_KEY_FILE="$2"; shift 2 ;;
    --restore-from) [ $# -ge 2 ] || fail "$(L "--restore-from minio ya da sftp ister" "--restore-from needs minio or sftp")"; RESTORE_FROM="$2"; shift 2 ;;
    --rejoin-kit) [ $# -ge 2 ] || fail "$(L "--rejoin-kit DOSYA ister (kümede Küme sekmesinden üretilen takım)" "--rejoin-kit needs a FILE (the kit generated from the Cluster tab on the cluster)")"; REJOIN_KIT_FILE="$2"; shift 2 ;;
    --restore-endpoint) [ $# -ge 2 ] || fail "$(L "--restore-endpoint HOST:PORT ister" "--restore-endpoint needs HOST:PORT")"; RESTORE_ARGS+=(--endpoint "$2"); shift 2 ;;
    --restore-bucket) [ $# -ge 2 ] || fail "$(L "--restore-bucket bir ad ister" "--restore-bucket needs a name")"; RESTORE_ARGS+=(--bucket "$2"); shift 2 ;;
    --restore-secure) RESTORE_ARGS+=(--secure); shift ;;
    --restore-sftp-host) [ $# -ge 2 ] || fail "$(L "--restore-sftp-host bir adres ister" "--restore-sftp-host needs an address")"; RESTORE_ARGS+=(--sftp-host "$2"); shift 2 ;;
    --restore-sftp-port) [ $# -ge 2 ] || fail "$(L "--restore-sftp-port bir port ister" "--restore-sftp-port needs a port")"; RESTORE_ARGS+=(--sftp-port "$2"); shift 2 ;;
    --restore-sftp-user) [ $# -ge 2 ] || fail "$(L "--restore-sftp-user bir kullanıcı ister" "--restore-sftp-user needs a user")"; RESTORE_ARGS+=(--sftp-user "$2"); shift 2 ;;
    --restore-sftp-path) [ $# -ge 2 ] || fail "$(L "--restore-sftp-path bir yol ister" "--restore-sftp-path needs a path")"; RESTORE_ARGS+=(--sftp-path "$2"); shift 2 ;;
    --restore-sftp-host-key) [ $# -ge 2 ] || fail "$(L "--restore-sftp-host-key bir parmak izi ister" "--restore-sftp-host-key needs a fingerprint")"; RESTORE_ARGS+=(--sftp-host-key "$2"); shift 2 ;;
    --restore-hot-days) [ $# -ge 2 ] || fail "$(L "--restore-hot-days bir gün sayısı ister" "--restore-hot-days needs a number of days")"; RESTORE_HOT_DAYS="$2"; shift 2 ;;
    --trust-backup-ssh-key) [ $# -ge 2 ] || fail "$(L "--trust-backup-ssh-key bir parmak izi ister (SHA256:...)" "--trust-backup-ssh-key needs a fingerprint (SHA256:...)")"; TRUST_BACKUP_SSH_KEY="$2"; shift 2 ;;
    --cluster-ssh-user) [ $# -ge 2 ] || fail "$(L "--cluster-ssh-user bir kullanıcı adı ister" "--cluster-ssh-user needs a user name")"; CLUSTER_SSH_USER="$2"; CLUSTER_ENROLL=1; shift 2 ;;
    --cluster-enroll) CLUSTER_ENROLL=1; shift ;;
    --cold-mode) [ $# -ge 2 ] || fail "$(L "--cold-mode local, external ya da off ister" "--cold-mode needs local, external or off")"; COLD_MODE="$2"; shift 2 ;;
    --cold-endpoint) [ $# -ge 2 ] || fail "$(L "--cold-endpoint HOST:PORT ister" "--cold-endpoint needs HOST:PORT")"; COLD_ENDPOINT="$2"; COLD_EXTERNAL_FLAGS=1; shift 2 ;;
    --cold-secure)
      COLD_EXTERNAL_FLAGS=1
      case "${2:-}" in
        true|yes|on|1) COLD_SECURE=true; shift 2 ;;
        false|no|off|0) COLD_SECURE=false; shift 2 ;;
        *) COLD_SECURE=true; shift ;;
      esac
      ;;
    --cold-bucket) [ $# -ge 2 ] || fail "$(L "--cold-bucket bir ad ister" "--cold-bucket needs a name")"; COLD_BUCKET="$2"; shift 2 ;;
    --cold-auth) [ $# -ge 2 ] || fail "$(L "--cold-auth keys ya da iam ister" "--cold-auth needs keys or iam")"; COLD_AUTH="$2"; COLD_EXTERNAL_FLAGS=1; shift 2 ;;
    --cold-region) [ $# -ge 2 ] || fail "$(L "--cold-region bir bölge ister" "--cold-region needs a region")"; COLD_REGION="$2"; COLD_EXTERNAL_FLAGS=1; shift 2 ;;
    --cold-lock-mode) [ $# -ge 2 ] || fail "$(L "--cold-lock-mode COMPLIANCE ya da GOVERNANCE ister" "--cold-lock-mode needs COMPLIANCE or GOVERNANCE")"; COLD_LOCK_MODE="$2"; shift 2 ;;
    --cold-access-key) [ $# -ge 2 ] || fail "$(L "--cold-access-key bir değer ister" "--cold-access-key needs a value")"; COLD_ACCESS_KEY="$2"; COLD_EXTERNAL_FLAGS=1; shift 2 ;;
    --cold-secret-key) [ $# -ge 2 ] || fail "$(L "--cold-secret-key bir değer ister" "--cold-secret-key needs a value")"; COLD_SECRET_KEY="$2"; COLD_EXTERNAL_FLAGS=1; shift 2 ;;
    --vault-host) [ $# -ge 2 ] || fail "$(L "--vault-host bir adres ister" "--vault-host needs an address")"; VAULT_HOST="$2"; shift 2 ;;
    --vault-host-key) [ $# -ge 2 ] || fail "$(L "--vault-host-key bir parmak izi ister" "--vault-host-key needs a fingerprint")"; VAULT_HOST_KEY="$2"; shift 2 ;;
    --vault-ssh-user) [ $# -ge 2 ] || fail "$(L "--vault-ssh-user bir kullanıcı ister" "--vault-ssh-user needs a user")"; VAULT_SSH_USER="$2"; shift 2 ;;
    --vault-ssh-port) [ $# -ge 2 ] || fail "$(L "--vault-ssh-port bir port ister" "--vault-ssh-port needs a port")"; VAULT_SSH_PORT="$2"; shift 2 ;;
    --vault-port) [ $# -ge 2 ] || fail "$(L "--vault-port bir port ister" "--vault-port needs a port")"; VAULT_PORT="$2"; shift 2 ;;
    --expected-tps) [ $# -ge 2 ] || fail "$(L "--expected-tps bir değer ister" "--expected-tps needs a value")"; EXPECTED_TPS="$2"; shift 2 ;;
    --ingest-path) [ $# -ge 2 ] || fail "$(L "--ingest-path bir değer ister" "--ingest-path needs a value")"; INGEST_PATH="$2"; shift 2 ;;
    --sql-profile) [ $# -ge 2 ] || fail "$(L "--sql-profile bir değer ister" "--sql-profile needs a value")"; SQL_PROFILE="$2"; shift 2 ;;
    --no-apply-sizing) APPLY_SIZING=0; shift ;;
    --no-build) DO_BUILD=0; BUILD_EXPLICIT=1; shift ;;
    --build) DO_BUILD=1; BUILD_EXPLICIT=1; shift ;;
    --data-dir) [ $# -ge 2 ] || fail "$(L "--data-dir bir dizin ister (ör. /data/qubesight; kurulum dizini için .)" "--data-dir needs a directory (e.g. /data/qubesight; use . for the installation directory)")"; DATA_DIR_ARG="$2"; DATA_DIR_GIVEN=1; shift 2 ;;
    --recovery-bundle) [ $# -ge 2 ] || fail "$(L "--recovery-bundle bir dosya ister" "--recovery-bundle needs a file")"; RECOVERY_BUNDLE="$2"; shift 2 ;;
    --force-build) FORCE_BUILD=1; shift ;;
    --recreate) FORCE_RECREATE=1; shift ;;
    --resize-clickhouse) RESIZE_CH=1; shift ;;
    --update-assistant) UPDATE_ASSISTANT=1; shift ;;
    --stage-infra-images) STAGE_INFRA=1; shift ;;
    --enable-kafka-auth) KAFKA_AUTH_ACTION=enable; shift ;;
    --no-start) DO_START=0; shift ;;
    --timeout) [ $# -ge 2 ] || fail "$(L "--timeout bir değer ister" "--timeout needs a value")"; WAIT_TIMEOUT="$2"; shift 2 ;;
    --no-tls) TLS_ACTION=off; shift ;;
    --with-tls) TLS_ACTION=on; shift ;;
    --tls-cert) [ $# -ge 2 ] || fail "$(L "--tls-cert bir dosya ister" "--tls-cert needs a file")"; TLS_CERT_FILE="$2"; shift 2 ;;
    --tls-key) [ $# -ge 2 ] || fail "$(L "--tls-key bir dosya ister" "--tls-key needs a file")"; TLS_KEY_FILE="$2"; shift 2 ;;
    --set) [ $# -ge 2 ] || fail "$(L "--set KEY=DEĞER ister" "--set needs KEY=VALUE")"; SET_PAIRS="${SET_PAIRS}$2"$'\n'; shift 2 ;;
    --reset-password) [ $# -ge 2 ] || fail "$(L "--reset-password bir kullanıcı adı ister (ör. --reset-password accessmgr)" "--reset-password needs a user name (e.g. --reset-password accessmgr)")"; RESET_PW_USER="$2"; shift 2 ;;
    --reset-mfa) RESET_MFA=1; shift ;;
    --progress) PROGRESS=1; shift ;;
    --defer-gateway) DEFER_GATEWAY=1; shift ;;
    --start-gateway) START_GATEWAY=1; shift ;;
    --yes|-y) ASSUME_YES=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) fail "$(L "Bilinmeyen seçenek: $1 (yardım için --help)" "Unknown option: $1 (use --help for help)")" ;;
  esac
done
case "$WAIT_TIMEOUT" in ''|*[!0-9]*) fail "$(L "--timeout sayı olmalı" "--timeout must be a number")" ;; esac
case "$CLUSTER_SSH_USER" in ''|[!a-z_]*|*[!a-z0-9_-]*) fail "$(L "--cluster-ssh-user küçük harf ya da '_' ile başlamalı; yalnız küçük harf, rakam, '_' ve '-'" "--cluster-ssh-user must start with a lowercase letter or '_'; only lowercase letters, digits, '_' and '-' are allowed")" ;; esac
if [ -n "$PUBLIC_HOST" ]; then
  case "$PUBLIC_HOST" in *[!A-Za-z0-9._:-]*) fail "$(L "--public-host yalnızca harf, rakam, '.', '-', '_' ve ':' içerebilir" "--public-host may contain only letters, digits, '.', '-', '_' and ':'")" ;; esac
fi
# valid_data_dir PATH: the data directory must be an absolute, plain path (it is used unquoted as the compose .env value and the bind source).
valid_data_dir() {
  case "$1" in /|'') return 1 ;; /*) ;; *) return 1 ;; esac
  case "$1" in *[!A-Za-z0-9._/-]*|*//*|*/./*|*/../*|*/.|*/..) return 1 ;; esac
  [ "${#1}" -le 200 ]
}
if [ "$DATA_DIR_GIVEN" = 1 ]; then
  case "$DATA_DIR_ARG" in
    .|./) DATA_DIR_ARG="" ;;
    *) DATA_DIR_ARG="${DATA_DIR_ARG%/}"
       valid_data_dir "$DATA_DIR_ARG" || fail "$(L "--data-dir mutlak bir yol olmalı (ör. /data/qubesight; yalnız harf, rakam, '.', '_', '-' ve '/'; kök dizin olamaz). Kurulum dizini için: --data-dir ." "--data-dir must be an absolute path (e.g. /data/qubesight; only letters, digits, '.', '_', '-' and '/'; it cannot be the root directory). For the installation directory use: --data-dir .")" ;;
  esac
fi
validate_sizing_inputs() {
  if [ -n "$EXPECTED_TPS" ]; then
    case "$EXPECTED_TPS" in ''|*[!0-9]*|0*) fail "$(L "--expected-tps 1 ile 1000000 arasında bir tam sayı olmalı" "--expected-tps must be an integer between 1 and 1000000")" ;; esac
    [ "${#EXPECTED_TPS}" -le 7 ] && [ "$EXPECTED_TPS" -le 1000000 ] || fail "$(L "--expected-tps 1 ile 1000000 arasında bir tam sayı olmalı" "--expected-tps must be an integer between 1 and 1000000")"
  fi
  case "$INGEST_PATH" in ''|syslog|kafka) ;; *) fail "$(L "--ingest-path syslog ya da kafka olmalı" "--ingest-path must be syslog or kafka")" ;; esac
  case "$SQL_PROFILE" in ''|simple|heavy) ;; *) fail "$(L "--sql-profile simple ya da heavy olmalı" "--sql-profile must be simple or heavy")" ;; esac
}
validate_sizing_inputs
validate_tls_inputs() {
  [ -n "$TLS_CERT_FILE$TLS_KEY_FILE" ] || return 0
  [ -n "$TLS_CERT_FILE" ] && [ -n "$TLS_KEY_FILE" ] || fail "$(L "--tls-cert ve --tls-key birlikte verilmeli" "--tls-cert and --tls-key must be given together")"
  [ "$TLS_ACTION" != off ] || fail "$(L "--no-tls ile --tls-cert/--tls-key birlikte kullanılamaz" "--no-tls cannot be used together with --tls-cert/--tls-key")"
  case "$TLS_CERT_FILE" in /*) ;; *) TLS_CERT_FILE="$ORIG_PWD/$TLS_CERT_FILE" ;; esac
  case "$TLS_KEY_FILE" in /*) ;; *) TLS_KEY_FILE="$ORIG_PWD/$TLS_KEY_FILE" ;; esac
  [ -f "$TLS_CERT_FILE" ] && [ -r "$TLS_CERT_FILE" ] || fail "$(L "--tls-cert okunamıyor: $TLS_CERT_FILE" "--tls-cert is not readable: $TLS_CERT_FILE")"
  [ -f "$TLS_KEY_FILE" ] && [ -r "$TLS_KEY_FILE" ] || fail "$(L "--tls-key okunamıyor: $TLS_KEY_FILE" "--tls-key is not readable: $TLS_KEY_FILE")"
  grep -q -- '-----BEGIN CERTIFICATE-----' "$TLS_CERT_FILE" || fail "$(L "--tls-cert PEM biçiminde bir sertifika içermiyor (-----BEGIN CERTIFICATE-----)" "--tls-cert does not contain a PEM certificate (-----BEGIN CERTIFICATE-----)")"
  grep -qE -- '-----BEGIN ([A-Z0-9]+ )?PRIVATE KEY-----' "$TLS_KEY_FILE" || fail "$(L "--tls-key PEM biçiminde parolasız bir özel anahtar içermiyor" "--tls-key does not contain a PEM private key without a passphrase")"
  if grep -qE -- 'ENCRYPTED|Proc-Type: 4,ENCRYPTED' "$TLS_KEY_FILE"; then
    fail "$(L "--tls-key parola korumalı: ön kapı parolalı anahtar okuyamaz. Parolayı kaldırın (openssl pkey -in anahtar.pem -out anahtar-parolasiz.pem)." "--tls-key is passphrase protected: the front gateway cannot read a key with a passphrase. Remove the passphrase (openssl pkey -in key.pem -out key-nopass.pem).")"
  fi
}
validate_tls_inputs

# Hot/cold data values: the rules are the same as the control-plane's own check (internal/coldtier: Validate).
valid_vault_host() { printf '%s' "$1" | grep -Eq '^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$' && ! printf '%s' "$1" | grep -q '_'; }
valid_hot_days() { case "$1" in ''|*[!0-9]*|0*) return 1 ;; esac; [ "${#1}" -le 4 ] && [ "$1" -ge 7 ] && [ "$1" -le 3650 ]; }
valid_cold_years() { case "$1" in ''|*[!0-9]*|0*) return 1 ;; esac; [ "${#1}" -le 2 ] && [ "$1" -ge 1 ] && [ "$1" -le 30 ]; }
valid_hot_mode() { case "$1" in days|disk) return 0 ;; esac; return 1; }
valid_hot_percent() { case "$1" in ''|*[!0-9]*|0*) return 1 ;; esac; [ "${#1}" -le 2 ] && [ "$1" -ge 50 ] && [ "$1" -le 95 ]; }
# SFTP backup directory: absolute, plain (must stay the same as the control-plane's path.Clean): not root, no empty / . / .. segment, no trailing /.
valid_sftp_path() {
  printf '%s' "$1" | grep -Eq '^(/[A-Za-z0-9._-]+)+$' || return 1
  case "/$1/" in */./*|*/../*) return 1 ;; esac
}
valid_port() { printf '%s' "$1" | grep -Eq '^[1-9][0-9]{0,4}$' && [ "$1" -le 65535 ]; }
valid_lock_days() { case "$1" in ''|*[!0-9]*|0*) return 1 ;; esac; [ "${#1}" -le 4 ] && [ "$1" -ge 1 ] && [ "$1" -le 3650 ]; }
# Backup passphrase: the same rule as internal/backupkey (at least 12 characters, no leading/trailing whitespace).
valid_backup_pass() { [ "${#1}" -ge 12 ] && [ "$1" = "$(printf '%s' "$1" | sed -e 's/^[[:space:]]*//' -e 's/[[:space:]]*$//')" ]; }
# host:port - name/IPv4 or [IPv6]; as the S3 address rule requires, the name cannot contain an underscore (like the container name qubesight_minio).
valid_cold_endpoint() {
  local port="${1##*:}"
  printf '%s' "$1" | grep -Eq '^([A-Za-z0-9]([A-Za-z0-9.-]*[A-Za-z0-9])?|\[[0-9A-Fa-f:]+\]):[0-9]{1,5}$' || return 1
  [ "$port" -ge 1 ] && [ "$port" -le 65535 ]
}
valid_cold_bucket() { printf '%s' "$1" | grep -Eq '^[a-z0-9][a-z0-9.-]{1,61}[a-z0-9]$'; }
# Keys are written to .env as plain text: space, quote, $, # and \ break compose/awk (the same set as the administrator password).
valid_cold_key() { # valid_cold_key VALUE MIN
  case "$1" in *[[:space:]\"\'\`\$\#\\]*) return 1 ;; esac
  [ "${#1}" -ge "$2" ] && [ "${#1}" -le 128 ]
}
normalize_cold_endpoint() { # drops the http(s):// prefix and the trailing /; if https:// was given and --cold-secure was not, HTTPS is assumed
  case "$COLD_ENDPOINT" in
    https://*) COLD_ENDPOINT="${COLD_ENDPOINT#https://}"; [ -n "$COLD_SECURE" ] || COLD_SECURE=true ;;
    http://*) COLD_ENDPOINT="${COLD_ENDPOINT#http://}"; [ -n "$COLD_SECURE" ] || COLD_SECURE=false ;;
  esac
  COLD_ENDPOINT="${COLD_ENDPOINT%%/*}"
}
validate_cold_inputs() {
  case "$COLD_MODE" in ''|local|vault|external|off) ;; *) fail "$(L "--cold-mode local, vault, external ya da off olmalı" "--cold-mode must be local, vault, external or off")" ;; esac
  if [ -n "$VAULT_HOST$VAULT_HOST_KEY$VAULT_SSH_USER$VAULT_SSH_PORT$VAULT_PORT" ] && [ "$COLD_MODE" != vault ]; then
    fail "$(L "--vault-* bayrakları yalnızca --cold-mode vault ile kullanılır" "The --vault-* flags are used only with --cold-mode vault")"
  fi
  [ -z "$VAULT_HOST" ] || valid_vault_host "$VAULT_HOST" || fail "$(L "--vault-host: geçerli bir IP adresi ya da ad değil" "--vault-host: not a valid IP address or name")"
  [ -z "$VAULT_HOST_KEY" ] || printf '%s' "$VAULT_HOST_KEY" | grep -Eq '^SHA256:[A-Za-z0-9+/]{43}$' || fail "$(L "--vault-host-key SHA256:... biçiminde olmalı" "--vault-host-key must be in the form SHA256:...")"
  [ -z "$VAULT_SSH_USER" ] || printf '%s' "$VAULT_SSH_USER" | grep -Eq '^[a-z_][a-z0-9_-]{0,31}$' || fail "$(L "--vault-ssh-user geçersiz" "--vault-ssh-user is invalid")"
  for p in "$VAULT_SSH_PORT" "$VAULT_PORT"; do [ -z "$p" ] || { [ "$p" -ge 1 ] 2>/dev/null && [ "$p" -le 65535 ]; } || fail "$(L "--vault-*-port 1-65535 arasında olmalı" "--vault-*-port must be between 1 and 65535")"; done
  [ -z "$HOT_DAYS" ] || valid_hot_days "$HOT_DAYS" || fail "$(L "--hot-days 7 ile 3650 arasında bir tam sayı olmalı (sıcak veri en az 7 gün)" "--hot-days must be an integer between 7 and 3650 (hot data at least 7 days)")"
  [ -z "$COLD_YEARS" ] || valid_cold_years "$COLD_YEARS" || fail "$(L "--cold-years 1 ile 30 arasında bir tam sayı olmalı" "--cold-years must be an integer between 1 and 30")"
  [ -z "$HOT_MODE" ] || valid_hot_mode "$HOT_MODE" || fail "$(L "--hot-mode days ya da disk olmalı" "--hot-mode must be days or disk")"
  case "$LANGUAGE_ARG" in ''|tr|en) ;; *) fail "$(L "--language tr ya da en olmalı" "--language must be tr or en")" ;; esac
  [ -z "$HOT_DISK_PERCENT" ] || valid_hot_percent "$HOT_DISK_PERCENT" || fail "$(L "--hot-disk-percent 50 ile 95 arasında bir tam sayı olmalı" "--hot-disk-percent must be an integer between 50 and 95")"
  # If no mode is given, the explicitly given limit determines the mode (2.0.108): only --hot-days N -> days mode, only --hot-disk-percent N -> disk mode.
  # (Previously --hot-days alone did not change the disk mode; Marketplace first starts also gave only --hot-days.)
  if [ -z "$HOT_MODE" ]; then
    if [ -n "$HOT_DAYS" ] && [ -n "$HOT_DISK_PERCENT" ]; then
      fail "$(L "--hot-days ile --hot-disk-percent birlikte verildi: hangisinin geçerli olacağını --hot-mode days|disk ile belirtin" "--hot-days and --hot-disk-percent were both given: say which one applies with --hot-mode days|disk")"
    elif [ -n "$HOT_DAYS" ]; then HOT_MODE=days
    elif [ -n "$HOT_DISK_PERCENT" ]; then HOT_MODE=disk
    fi
  fi
  [ -z "$BACKUP_LOCK_DAYS" ] || valid_lock_days "$BACKUP_LOCK_DAYS" || fail "$(L "--backup-lock-days 1 ile 3650 arasında bir tam sayı olmalı" "--backup-lock-days must be an integer between 1 and 3650")"
  [ -z "$BACKUP_PASSPHRASE" ] || valid_backup_pass "$BACKUP_PASSPHRASE" || fail "$(L "Yedek parolası en az 12 karakter olmalı ve boşlukla başlayıp bitmemeli" "The backup passphrase must be at least 12 characters and must not start or end with whitespace")"
  case "$BACKUP_LOCATION" in ''|minio|sftp|none) ;; *) fail "$(L "--backup-location minio, sftp ya da none olmalı" "--backup-location must be minio, sftp or none")" ;; esac
  if [ -n "$BACKUP_SFTP_HOST$BACKUP_SFTP_PORT$BACKUP_SFTP_USER$BACKUP_SFTP_PATH$BACKUP_SFTP_HOST_KEY$BACKUP_SFTP_KEY_FILE" ] && [ "$BACKUP_LOCATION" != sftp ]; then
    fail "$(L "--backup-sftp-* bayrakları yalnız --backup-location sftp ile kullanılır" "The --backup-sftp-* flags are used only with --backup-location sftp")"
  fi
  [ -z "$BACKUP_SFTP_HOST" ] || valid_vault_host "$BACKUP_SFTP_HOST" || fail "$(L "--backup-sftp-host: geçerli bir IP adresi ya da ad değil" "--backup-sftp-host: not a valid IP address or name")"
  [ -z "$BACKUP_SFTP_PORT" ] || valid_port "$BACKUP_SFTP_PORT" || fail "$(L "--backup-sftp-port 1-65535 arasında olmalı" "--backup-sftp-port must be between 1 and 65535")"
  [ -z "$BACKUP_SFTP_USER" ] || printf '%s' "$BACKUP_SFTP_USER" | grep -Eq '^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$' || fail "$(L "--backup-sftp-user geçersiz" "--backup-sftp-user is invalid")"
  [ -z "$BACKUP_SFTP_PATH" ] || valid_sftp_path "$BACKUP_SFTP_PATH" || fail "$(L "--backup-sftp-path mutlak bir dizin olmalı (/ ile başlar, kök değil; sonda /, boşluk, tırnak, . ya da .. bölüm içermez)" "--backup-sftp-path must be an absolute directory (starts with /, not the root; no trailing /, no spaces, quotes, or . or .. segments)")"
  [ -z "$BACKUP_SFTP_HOST_KEY" ] || printf '%s' "$BACKUP_SFTP_HOST_KEY" | grep -Eq '^SHA256:[A-Za-z0-9+/]{43}$' || fail "$(L "--backup-sftp-host-key SHA256:... biçiminde olmalı" "--backup-sftp-host-key must be in the form SHA256:...")"
  # A relative path is resolved against the caller's directory (the script changes to its own directory).
  case "$BACKUP_SFTP_KEY_FILE" in ''|/*) ;; *) BACKUP_SFTP_KEY_FILE="$ORIG_PWD/$BACKUP_SFTP_KEY_FILE" ;; esac
  [ -z "$BACKUP_SFTP_KEY_FILE" ] || [ -r "$BACKUP_SFTP_KEY_FILE" ] || fail "$(L "--backup-sftp-key-file okunamıyor: $BACKUP_SFTP_KEY_FILE" "--backup-sftp-key-file is not readable: $BACKUP_SFTP_KEY_FILE")"
  if [ "$BACKUP_LOCATION" = sftp ] && [ "$ASSUME_YES" = 1 ]; then
    [ -n "$BACKUP_SFTP_HOST" ] && [ -n "$BACKUP_SFTP_USER" ] && [ -n "$BACKUP_SFTP_PATH" ] || fail "$(L "--backup-location sftp için --backup-sftp-host, --backup-sftp-user ve --backup-sftp-path gerekir" "--backup-location sftp needs --backup-sftp-host, --backup-sftp-user and --backup-sftp-path")"
    [ -n "$BACKUP_SFTP_PASSWORD$BACKUP_SFTP_KEY_FILE" ] || fail "$(L "SFTP yedek yeri için QUBESIGHT_BACKUP_SFTP_PASSWORD ortam değişkeni ya da --backup-sftp-key-file gerekir" "An SFTP backup location needs the QUBESIGHT_BACKUP_SFTP_PASSWORD environment variable or --backup-sftp-key-file")"
  fi
  case "$RESTORE_FROM" in ''|minio|sftp) ;; *) fail "$(L "--restore-from minio ya da sftp olmalı" "--restore-from must be minio or sftp")" ;; esac
  if [ -n "$REJOIN_KIT_FILE" ]; then
    [ -z "$RESTORE_FROM" ] && [ "${#RESTORE_ARGS[@]}" = 0 ] || fail "$(L "--rejoin-kit, --restore-from/--restore-* ile birlikte kullanılmaz (takım yedek yerine ihtiyaç duymaz)" "--rejoin-kit cannot be used together with --restore-from/--restore-* (the kit does not need a backup location)")"
    case "$REJOIN_KIT_FILE" in /*) ;; *) REJOIN_KIT_FILE="$ORIG_PWD/$REJOIN_KIT_FILE" ;; esac
    [ -r "$REJOIN_KIT_FILE" ] || fail "$(L "--rejoin-kit dosyası okunamıyor: $REJOIN_KIT_FILE" "The --rejoin-kit file is not readable: $REJOIN_KIT_FILE")"
    [ -n "$REJOIN_PASSPHRASE" ] || [ "$ASSUME_YES" = 0 ] || fail "$(L "--rejoin-kit için QUBESIGHT_REJOIN_PASSPHRASE ortam değişkeni gerekir (takımı üretirken ekranda bir kez gösterilen parola)" "--rejoin-kit needs the QUBESIGHT_REJOIN_PASSPHRASE environment variable (the passphrase shown once on screen when the kit was generated)")"
    RESTORE_FROM=kit
    RESTORE_ARGS=(--kit-file /qs/rejoin.kit)
    RESTORE_MOUNT=(-v "$REJOIN_KIT_FILE:/qs/rejoin.kit:ro")
    BACKUP_PASSPHRASE="$REJOIN_PASSPHRASE"
    REJOIN_PASSPHRASE=""
  fi
  [ -n "$RESTORE_FROM" ] || [ "${#RESTORE_ARGS[@]}" = 0 ] || fail "$(L "--restore-* bayrakları yalnız --restore-from ile kullanılır" "The --restore-* flags are used only with --restore-from")"
  [ -z "$RESTORE_HOT_DAYS" ] || valid_hot_days "$RESTORE_HOT_DAYS" || fail "$(L "--restore-hot-days 7 ile 3650 arasında bir tam sayı olmalı" "--restore-hot-days must be an integer between 7 and 3650")"
  if [ -n "$TRUST_BACKUP_SSH_KEY" ]; then
    [ -n "$RESTORE_FROM" ] || fail "$(L "--trust-backup-ssh-key yalnız --restore-from ile kullanılır" "--trust-backup-ssh-key is used only with --restore-from")"
    TRUST_BACKUP_SSH_KEY="${TRUST_BACKUP_SSH_KEY%%=*}"   # ssh-keygen writes without padding; the trailing "=" is dropped
    printf '%s' "$TRUST_BACKUP_SSH_KEY" | grep -Eq '^SHA256:[A-Za-z0-9+/]{43}$' || fail "$(L "--trust-backup-ssh-key SHA256:... biçiminde olmalı (ssh-keygen -lf çıktısındaki parmak izi)" "--trust-backup-ssh-key must be in the form SHA256:... (the fingerprint in the ssh-keygen -lf output)")"
  fi
  case "$COLD_AUTH" in ''|keys|iam) ;; *) fail "$(L "--cold-auth keys ya da iam olmalı" "--cold-auth must be keys or iam")" ;; esac
  case "$COLD_LOCK_MODE" in ''|COMPLIANCE|GOVERNANCE) ;; *) fail "$(L "--cold-lock-mode COMPLIANCE ya da GOVERNANCE olmalı" "--cold-lock-mode must be COMPLIANCE or GOVERNANCE")" ;; esac
  case "$COLD_REGION" in ''|[a-z][a-z]-*[0-9]) ;; *) fail "$(L "--cold-region bir bölge adı olmalı (ör. us-east-1)" "--cold-region must be a region name (e.g. us-east-1)")" ;; esac
  if [ "$COLD_AUTH" = iam ] && [ -n "$COLD_ACCESS_KEY$COLD_SECRET_KEY" ]; then
    fail "$(L "--cold-auth iam ile erişim anahtarı verilmez (sunucunun rolü kullanılır)" "No access key is given with --cold-auth iam (the server's role is used)")"
  fi
  [ -z "$COLD_BUCKET" ] || valid_cold_bucket "$COLD_BUCKET" || fail "$(L "--cold-bucket 3-63 karakter olmalı: küçük harf, rakam, '.', '-' (harf ya da rakamla başlayıp biter)" "--cold-bucket must be 3-63 characters: lowercase letters, digits, '.', '-' (starts and ends with a letter or digit)")"
  if [ -n "$COLD_EXTERNAL_FLAGS" ] && [ "$COLD_MODE" != external ]; then
    fail "$(L "--cold-endpoint, --cold-secure, --cold-auth, --cold-region, --cold-access-key ve --cold-secret-key yalnızca --cold-mode external ile kullanılır" "--cold-endpoint, --cold-secure, --cold-auth, --cold-region, --cold-access-key and --cold-secret-key are used only with --cold-mode external")"
  fi
  normalize_cold_endpoint
  [ -z "$COLD_ENDPOINT" ] || valid_cold_endpoint "$COLD_ENDPOINT" || fail "$(L "--cold-endpoint HOST:PORT biçiminde olmalı (ör. 192.0.2.20:9100); adda alt çizgi olamaz (S3 adres kuralı)" "--cold-endpoint must be in the form HOST:PORT (e.g. 192.0.2.20:9100); the name cannot contain an underscore (S3 address rule)")"
  [ -z "$COLD_ACCESS_KEY" ] || valid_cold_key "$COLD_ACCESS_KEY" 3 || fail "$(L "--cold-access-key 3-128 karakter olmalı; boşluk, tırnak, \$, # ve \\ içeremez" "--cold-access-key must be 3-128 characters; it cannot contain spaces, quotes, \$, # or \\")"
  [ -z "$COLD_SECRET_KEY" ] || valid_cold_key "$COLD_SECRET_KEY" 8 || fail "$(L "Soğuk depo gizli anahtarı 8-128 karakter olmalı; boşluk, tırnak, \$, # ve \\ içeremez" "The cold store secret key must be 8-128 characters; it cannot contain spaces, quotes, \$, # or \\")"
}
validate_cold_inputs
# --assistant-model: a relative path is resolved against the caller's directory; the file must be readable now (verification is done before copying).
case "$ASSISTANT_MODEL_PATH" in ''|/*) ;; *) ASSISTANT_MODEL_PATH="$ORIG_PWD/$ASSISTANT_MODEL_PATH" ;; esac
if [ -n "$ASSISTANT_MODEL_PATH" ]; then
  [ -f "$ASSISTANT_MODEL_PATH" ] && [ -r "$ASSISTANT_MODEL_PATH" ] || fail "$(L "--assistant-model okunamıyor: $ASSISTANT_MODEL_PATH" "--assistant-model is not readable: $ASSISTANT_MODEL_PATH")"
  case "$(basename "$ASSISTANT_MODEL_PATH")" in *"'"*|*'"'*|*'$'*|*'\\'*) fail "$(L "--assistant-model: dosya adında tırnak, \$ ya da \\ olmamalı" "--assistant-model: the file name must not contain a quote, \$ or \\")" ;; esac
  [ "$ASSISTANT_ACTION" != drop ] || warn "$(L "--assistant-model ile --no-assistant birlikte verildi: model kopyalanmayacak." "--assistant-model and --no-assistant were both given: the model will not be copied.")"
fi
# --assistant-memory / --assistant-cpus / --assistant-threads: validated here, written to .env later (applied on every run they are given).
if [ -n "$ASSISTANT_MEMORY_OPT" ]; then
  case "$ASSISTANT_MEMORY_OPT" in
    [1-9]*[MmGg]) case "${ASSISTANT_MEMORY_OPT%?}" in *[!0-9]*) ASSISTANT_MEMORY_OPT="!" ;; esac ;;
    *) ASSISTANT_MEMORY_OPT="!" ;;
  esac
  [ "$ASSISTANT_MEMORY_OPT" != "!" ] || fail "$(L "--assistant-memory bir boyut olmalı: tam sayı ve M ya da G (örn. 12G, 6144M)" "--assistant-memory must be a size: a whole number and M or G (e.g. 12G, 6144M)")"
  ASSISTANT_MEMORY_OPT="$(printf '%s' "$ASSISTANT_MEMORY_OPT" | tr 'mg' 'MG')"
fi
if [ -n "$ASSISTANT_CPUS_OPT" ]; then
  case "$ASSISTANT_CPUS_OPT" in
    [1-9]|[1-9][0-9]|[1-9].[0-9]|[1-9][0-9].[0-9]|0.[5-9]) ;;
    *) fail "$(L "--assistant-cpus 0.5 ile 99 arasında bir sayı olmalı (örn. 8)" "--assistant-cpus must be a number between 0.5 and 99 (e.g. 8)")" ;;
  esac
  [ -n "$ASSISTANT_THREADS_OPT" ] || { ASSISTANT_THREADS_OPT="${ASSISTANT_CPUS_OPT%%.*}"; [ "$ASSISTANT_THREADS_OPT" != 0 ] || ASSISTANT_THREADS_OPT=1; }
fi
if [ -n "$ASSISTANT_THREADS_OPT" ]; then
  case "$ASSISTANT_THREADS_OPT" in [1-9]|[1-9][0-9]|[1-9][0-9][0-9]) ;; *) fail "$(L "--assistant-threads 1 ile 999 arasında bir tam sayı olmalı" "--assistant-threads must be a whole number between 1 and 999")" ;; esac
fi
if [ -n "$ADMIN_USER" ]; then
  case "$ADMIN_USER" in [!A-Za-z_]*|*[!A-Za-z0-9_.-]*) fail "$(L "--admin-user harf/alt çizgi ile başlamalı ve yalnızca harf, rakam, '_', '.', '-' içermeli" "--admin-user must start with a letter or underscore and contain only letters, digits, '_', '.', '-'")" ;; esac
fi

# --set: only the allowed keys and their formats (for the web wizard and manual use; written to .env).
# MINIO_CONSOLE_PORT stays accepted so that older scripts and the web wizard do not fail; it is ignored (the MinIO Console is off since 2.0.141).
SET_ALLOWED=" COMPOSE_PROJECT_NAME UI_PORT API_PORT SYSLOG_PORT KAFKA_PORT SNMP_TRAP_PORT CLICKHOUSE_HTTP_PORT CLICKHOUSE_NATIVE_PORT MINIO_S3_PORT MINIO_CONSOLE_PORT PANDAPROXY_PORT REDPANDA_ADMIN_PORT BIND_PUBLIC BIND_ADMIN TZ GATEWAY_TLS GATEWAY_TLS_EXTRA_HOSTS QUBESIGHT_MARKETPLACE QUBESIGHT_AWS_PRODUCT_SKU QUBESIGHT_AWS_ENTITLEMENT QUBESIGHT_AWS_REGION QUBESIGHT_AWS_INSTANCE_ID QUBESIGHT_INGEST_PROVIDER QUBESIGHT_INGEST_ADDRESS QUBESIGHT_INGEST_KAFKA_PORTS BOOTSTRAP_ADMIN_MUST_CHANGE BOOTSTRAP_ADMIN_CREDENTIALS_IN QUBESIGHT_DEFAULT_LANGUAGE "
validate_set_pairs() {
  local pair key value
  while IFS= read -r pair; do
    [ -n "$pair" ] || continue
    case "$pair" in *=*) ;; *) fail "$(L "--set KEY=DEĞER biçiminde olmalı: $pair" "--set must be in the form KEY=VALUE: $pair")" ;; esac
    key="${pair%%=*}"; value="${pair#*=}"
    case "$SET_ALLOWED" in *" $key "*) ;; *) fail "$(L "--set: $key izin verilen anahtarlar arasında değil" "--set: $key is not among the allowed keys")" ;; esac
    case "$key" in
      *_PORT)
        case "$value" in ''|*[!0-9]*) fail "$(L "--set $key: port bir sayı olmalı" "--set $key: the port must be a number")" ;; esac
        { [ "${#value}" -le 5 ] && [ "$value" -ge 1 ] && [ "$value" -le 65535 ]; } || fail "$(L "--set $key: port 1 ile 65535 arasında olmalı" "--set $key: the port must be between 1 and 65535")"
        ;;
      BIND_PUBLIC|BIND_ADMIN) case "$value" in ''|*[!0-9.]*) fail "$(L "--set $key: IPv4 adresi olmalı (örn. 0.0.0.0, 127.0.0.1)" "--set $key: must be an IPv4 address (e.g. 0.0.0.0, 127.0.0.1)")" ;; esac ;;
      COMPOSE_PROJECT_NAME) case "$value" in ''|[!a-z0-9]*|*[!a-z0-9_-]*) fail "$(L "--set COMPOSE_PROJECT_NAME: küçük harf ya da rakamla başlamalı; yalnızca küçük harf, rakam, '_' ve '-'" "--set COMPOSE_PROJECT_NAME: must start with a lowercase letter or digit; only lowercase letters, digits, '_' and '-'")" ;; esac ;;
      TZ) case "$value" in ''|*[!A-Za-z0-9_/+-]*) fail "$(L "--set TZ: geçersiz saat dilimi" "--set TZ: invalid time zone")" ;; esac ;;
      GATEWAY_TLS) case "$value" in on|off) ;; *) fail "$(L "--set GATEWAY_TLS: on ya da off olmalı" "--set GATEWAY_TLS: must be on or off")" ;; esac ;;
      GATEWAY_TLS_EXTRA_HOSTS) case "$value" in *[!A-Za-z0-9.,:_*-]*) fail "$(L "--set GATEWAY_TLS_EXTRA_HOSTS: virgülle ayrılmış ad/IP listesi olmalı (harf, rakam, '.', '-', '_', ':', '*')" "--set GATEWAY_TLS_EXTRA_HOSTS: must be a comma-separated list of names/IPs (letters, digits, '.', '-', '_', ':', '*')")" ;; esac ;;
      QUBESIGHT_MARKETPLACE) case "$value" in ''|aws|azure) ;; *) fail "$(L "--set QUBESIGHT_MARKETPLACE: boş, aws ya da azure olmalı" "--set QUBESIGHT_MARKETPLACE: must be empty, aws or azure")" ;; esac ;;
      QUBESIGHT_AWS_*) case "$value" in *[!A-Za-z0-9._:/-]*) fail "$(L "--set $key: harf, rakam, '.', '_', ':', '/', '-' dışında karakter olamaz" "--set $key: no characters other than letters, digits, '.', '_', ':', '/', '-' are allowed")" ;; esac ;;
      QUBESIGHT_INGEST_PROVIDER) case "$value" in ''|keepalived|aws-nlb) ;; *) fail "$(L "--set QUBESIGHT_INGEST_PROVIDER: boş, keepalived ya da aws-nlb olmalı" "--set QUBESIGHT_INGEST_PROVIDER: must be empty, keepalived or aws-nlb")" ;; esac ;;
      QUBESIGHT_INGEST_ADDRESS) case "$value" in *[!A-Za-z0-9.-]*) fail "$(L "--set QUBESIGHT_INGEST_ADDRESS: DNS adı ya da IPv4 adresi olmalı" "--set QUBESIGHT_INGEST_ADDRESS: must be a DNS name or an IPv4 address")" ;; esac ;;
      QUBESIGHT_INGEST_KAFKA_PORTS) case "$value" in *[!0-9.=,]*) fail "$(L "--set QUBESIGHT_INGEST_KAFKA_PORTS: 'IP=port,IP=port' biçiminde olmalı" "--set QUBESIGHT_INGEST_KAFKA_PORTS: must be in the form 'IP=port,IP=port'")" ;; esac ;;
      # Marketplace first start: the installation administrator is opened at first installation as "must change the password at first login" (the control-plane, before accepting requests).
      BOOTSTRAP_ADMIN_MUST_CHANGE) case "$value" in ''|true|false) ;; *) fail "$(L "--set BOOTSTRAP_ADMIN_MUST_CHANGE: boş, true ya da false olmalı" "--set BOOTSTRAP_ADMIN_MUST_CHANGE: must be empty, true or false")" ;; esac ;;
      QUBESIGHT_DEFAULT_LANGUAGE) case "$value" in tr|en) ;; *) fail "$(L "--set QUBESIGHT_DEFAULT_LANGUAGE: tr ya da en olmalı" "--set QUBESIGHT_DEFAULT_LANGUAGE: must be tr or en")" ;; esac ;;
      BOOTSTRAP_ADMIN_CREDENTIALS_IN) case "$value" in ''|aws-secrets-manager|azure-key-vault) ;; *) fail "$(L "--set BOOTSTRAP_ADMIN_CREDENTIALS_IN: boş, aws-secrets-manager ya da azure-key-vault olmalı" "--set BOOTSTRAP_ADMIN_CREDENTIALS_IN: must be empty, aws-secrets-manager or azure-key-vault")" ;; esac ;;
    esac
  done <<EOF_SET
$SET_PAIRS
EOF_SET
}
validate_set_pairs

# ---------------------------------------------------------------- helpers
have() { command -v "$1" >/dev/null 2>&1; }
# file_bytes FILE -> byte count (0 if missing). Because the redirection error ("No such file") is written before 2>/dev/null, the file is checked first (2.0.138 EC2 P8).
file_bytes() { local n=0; [ -f "$1" ] && n="$( { wc -c < "$1"; } 2>/dev/null | tr -d '[:space:]')"; printf '%s\n' "${n:-0}"; }

rand_hex() { # rand_hex <byte count> -> 2*N hexadecimal characters
  if have openssl; then openssl rand -hex "$1"; else LC_ALL=C tr -dc 'a-f0-9' </dev/urandom | head -c "$(( $1 * 2 ))"; echo; fi
}

env_get() { # env_get KEY -> the last value in .env (empty if absent)
  [ -f "$ENV_FILE" ] || return 0
  grep -E "^$1=" "$ENV_FILE" | tail -n 1 | cut -d= -f2- || true
}

env_set() { # env_set KEY VALUE -> adds the key if absent, fills it if it has an empty value; does not touch a filled value
  local key="$1" value="$2" current
  current="$(env_get "$key")"
  if [ -n "$current" ]; then return 0; fi
  if grep -qE "^$key=" "$ENV_FILE" 2>/dev/null; then
    # fill the line with an empty value (compatible with macOS/BSD and GNU sed)
    local tmp; tmp="$(mktemp "${ENV_FILE}.XXXXXX")"
    awk -v k="$key" -v v="$value" 'BEGIN{FS=OFS="="} $1==k && !done {print k "=" v; done=1; next} {print}' "$ENV_FILE" >"$tmp"
    mv "$tmp" "$ENV_FILE"
  else
    printf '%s=%s\n' "$key" "$value" >>"$ENV_FILE"
  fi
}

env_force() { # env_force KEY VALUE -> forces the value to be written (user option)
  local key="$1" value="$2" tmp
  if grep -qE "^$key=" "$ENV_FILE" 2>/dev/null; then
    tmp="$(mktemp "${ENV_FILE}.XXXXXX")"
    awk -v k="$key" -v v="$value" 'BEGIN{FS=OFS="="} $1==k && !done {print k "=" v; done=1; next} {print}' "$ENV_FILE" >"$tmp"
    mv "$tmp" "$ENV_FILE"
  else
    printf '%s=%s\n' "$key" "$value" >>"$ENV_FILE"
  fi
}

# The SINGLE rule for ClickHouse limits (same as internal/chlimit: TestShellRuleEqualsGoRule / TestShellCPURuleEqualsGoRule). Used by both the installation's sizing
# step and --resize-clickhouse; it only writes to .env and touches no container.
ch_size_memory() {
  if [ -z "$EXPECTED_TPS" ] && [ -z "$(env_get EXPECTED_TPS)" ] && [ "$(env_get CLICKHOUSE_LIMITS_AUTO)" != 0 ] && [ "$(env_get CLICKHOUSE_MEMORY)" = 4G ]; then
    host_mem="$(docker info --format '{{.MemTotal}}' 2>/dev/null || docker info --format '{{.Host.MemTotal}}' 2>/dev/null || echo 0)"
    case "$host_mem" in ''|*[!0-9]*) host_mem=0 ;; esac
    ch_gib=$((host_mem / 1073741824 / 4))
    [ "$ch_gib" -le 16 ] || ch_gib=16
    if [ "$ch_gib" -gt 4 ]; then
      env_force CLICKHOUSE_MEMORY "${ch_gib}G"
      info "$(L "ClickHouse bellek sınırı makinenin belleğine göre ${ch_gib}G olarak yazıldı (CLICKHOUSE_MEMORY). Sabit bir sınır istiyorsanız CLICKHOUSE_LIMITS_AUTO=0 yazın." "The ClickHouse memory limit was written as ${ch_gib}G based on the machine's memory (CLICKHOUSE_MEMORY). If you want a fixed limit, set CLICKHOUSE_LIMITS_AUTO=0.")"
    fi
  fi
}
ch_size_cpus() {
  if [ "$ENV_CREATED" = 1 ] || { [ -z "$EXPECTED_TPS" ] && [ -z "$(env_get EXPECTED_TPS)" ] && [ "$(env_get CLICKHOUSE_LIMITS_AUTO)" != 0 ] && [ "$(env_get CLICKHOUSE_CPUS)" = 2.0 ]; }; then
    ncpu="$(docker info --format '{{.NCPU}}' 2>/dev/null || docker info --format '{{.Host.CPUs}}' 2>/dev/null || true)"
    case "$ncpu" in ''|*[!0-9]*) ncpu=0 ;; esac
    if [ "$ncpu" -gt 0 ]; then
      ch_cpus=$((ncpu - 2))
      [ "$ch_cpus" -ge 2 ] || ch_cpus=2
      [ "$ch_cpus" -le "$ncpu" ] || ch_cpus="$ncpu"
      cur="$(env_get CLICKHOUSE_CPUS)"
      if awk -v c="${cur:-0}" -v n="$ch_cpus" 'BEGIN { exit !(n + 0 > c + 0) }'; then
        env_force CLICKHOUSE_CPUS "${ch_cpus}.0"
        info "$(L "ClickHouse çekirdek sınırı makinenin çekirdek sayısına göre ${ch_cpus}.0 olarak yazıldı (CLICKHOUSE_CPUS; $ncpu çekirdeğin 2'si alım hattına kalır)." "The ClickHouse CPU limit was written as ${ch_cpus}.0 based on the machine's core count (CLICKHOUSE_CPUS; 2 of the $ncpu cores are left to the ingest path).")"
      fi
    fi
  fi
}

detect_public_host() {
  local ip=""
  if have ip; then
    ip="$(ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src"){print $(i+1); exit}}' || true)"
  fi
  if [ -z "$ip" ] && have hostname; then ip="$(hostname -I 2>/dev/null | awk '{print $1}' || true)"; fi
  if [ -z "$ip" ] && have ipconfig; then ip="$(ipconfig getifaddr en0 2>/dev/null || ipconfig getifaddr en1 2>/dev/null || true)"; fi
  printf '%s' "${ip:-localhost}"
}

port_in_use() { # port_in_use tcp|udp PORT
  local proto="$1" port="$2"
  if have lsof; then
    if [ "$proto" = "udp" ]; then lsof -nP -iUDP:"$port" >/dev/null 2>&1; else lsof -nP -iTCP:"$port" -sTCP:LISTEN >/dev/null 2>&1; fi
    return $?
  fi
  if have ss; then
    if [ "$proto" = "udp" ]; then ss -lunH "sport = :$port" 2>/dev/null | grep -q .; else ss -ltnH "sport = :$port" 2>/dev/null | grep -q .; fi
    return $?
  fi
  return 1
}

# Service status and an HTTP trial from inside the control-plane (used by the installation, the health verification and --start-gateway).
service_state() { # service_state NAME → healthy|unhealthy|starting|running|exited:CODE|missing
  local cid
  cid="$(docker compose ps -aq "$1" 2>/dev/null | head -n 1 || true)"
  [ -n "$cid" ] || { echo missing; return; }
  docker inspect --format '{{.State.Status}}|{{if .State.Health}}{{.State.Health.Status}}{{end}}|{{.State.ExitCode}}' "$cid" 2>/dev/null |
    awk -F'|' '{ if ($1=="exited") print "exited:" $3; else if ($2!="") print $2; else print $1 }'
}

# Verification is done from inside the compose network; this way it is independent of the BIND_ADMIN/BIND_PUBLIC setting.
# -k: the front gateway's certificate may be self-signed and these checks only ask "is it reachable" (internal network; not authentication).
cp_http_code() { # cp_http_code METHOD URL [JSON_BODY] → control-plane konteynerinden HTTP durum kodu
  local method="$1" url="$2" body="${3:-}"
  if [ -n "$body" ]; then
    # The body (the administrator password in a login attempt) is NOT put on the command line: it would be visible to every local user with "ps". It is read from standard input (here-string: no SIGPIPE risk under pipefail).
    docker compose exec -T control-plane curl -sk -o /dev/null -w '%{http_code}' -X "$method" -H 'Content-Type: application/json' --data-binary @- --max-time 20 "$url" 2>/dev/null <<<"$body" || echo 000
  else
    docker compose exec -T control-plane curl -sk -o /dev/null -w '%{http_code}' -X "$method" --max-time 20 "$url" 2>/dev/null || echo 000
  fi
}

# The protocol the front gateway speaks on the published ports: https unless GATEWAY_TLS=off.
gateway_scheme() { if [ "$(env_get GATEWAY_TLS)" = off ]; then echo http; else echo https; fi; }

# The front gateway's certificate status (JSON). The call is made from INSIDE the control-plane container: the token does not appear on the host's command line.
gateway_tls_json() {
  docker compose exec -T control-plane sh -c 'curl -s --max-time 10 -H "X-Internal-Token: $GATEWAY_TLS_TOKEN" "$GATEWAY_TLS_URL/tls"' 2>/dev/null || true
}
json_field() { # json_field FIELD -> the first "FIELD":"value" in a single-line JSON (jq is not needed)
  grep -o "\"$1\":\"[^\"]*\"" | head -n 1 | cut -d'"' -f4 || true
}

wait_healthy() { # wait_healthy SERVICE -> 1 if not healthy within WAIT_TIMEOUT
  local deadline=$(( $(date +%s) + WAIT_TIMEOUT ))
  until [ "$(service_state "$1")" = healthy ]; do
    [ "$(date +%s)" -lt "$deadline" ] || return 1
    sleep 2
  done
}

# Kafka authentication (docs/KAFKA_AUTH.md). The script (pipeline/redpanda/kafka-auth.sh) runs in the Redpanda container; the passwords go through standard input
# as export lines prepended to it (so that they are not visible on the command line with "ps" or in the container's environment list with "docker inspect").
# printf is a shell builtin: the passwords are never the argument of any process.
kafka_auth_run() {
  local input
  input="$(
    printf 'export RPK_USER=qs-admin RPK_SASL_MECHANISM=SCRAM-SHA-256\n'
    printf 'export RPK_PASS=%s\n' "$(env_get KAFKA_ADMIN_PASSWORD)"
    printf 'export QS_KAFKA_WORKER_PASSWORD=%s\n' "$(env_get KAFKA_WORKER_PASSWORD)"
    printf 'export QS_KAFKA_INGEST_PASSWORD=%s\n' "$(env_get KAFKA_INGEST_PASSWORD)"
    printf 'export QS_KAFKA_FILEBEAT_PASSWORD=%s\n' "$(env_get KAFKA_FILEBEAT_PASSWORD)"
    cat pipeline/redpanda/kafka-auth.sh
  )"
  docker compose exec -T redpanda bash -s <<<"$input"
}

# Redpanda 23.2 sends the vendor a daily usage report (cluster property enable_metrics_reporter, default true; cluster id, topic/partition counts, versions, sizes; no
# event data). Installations with SASL get it switched off by kafka-auth.sh on every run. An installation WITHOUT SASL (old) never runs that script, so the one property
# is set here on every run: read first, write only when it is true (no broker restart, nothing else touched). No credentials are needed without SASL. A failure only warns.
broker_usage_report_off() {
  local cur
  cur="$(docker compose exec -T redpanda rpk cluster config get enable_metrics_reporter 2>/dev/null | head -n 1 | tr -d '[:space:]')" || cur=""
  [ "$cur" = true ] || return 0   # false: already off; anything else (property absent on this broker version, broker not answering): nothing to change here
  if docker compose exec -T redpanda rpk cluster config set enable_metrics_reporter false >/dev/null 2>&1; then
    info "$(L "Redpanda: günlük kullanım raporu (satıcıya gider; olay verisi içermez) kapatıldı." "Redpanda: the daily usage report to the vendor (no event data) was switched off.")"
  else
    warn "$(L "Redpanda: günlük kullanım raporu kapatılamadı; elle: docker compose exec redpanda rpk cluster config set enable_metrics_reporter false" "Redpanda: could not switch off the daily usage report; by hand: docker compose exec redpanda rpk cluster config set enable_metrics_reporter false")"
  fi
}

# The credential of rpk in the Redpanda container (compose: redpanda.env_file). It exists only while SASL is on (even an empty RPK_USER makes rpk
# attempt SASL, and a broker without SASL rejects it).
kafka_rpk_env_write() {
  local dir file tmp
  dir="$(env_get QUBESIGHT_SECRETS_DIR)"; dir="${dir:-$SECRETS_DIR}"
  file="$dir/kafka_rpk.env"
  tmp="$(mktemp "$file.XXXXXX")" || return 1
  printf 'RPK_USER=qs-admin\nRPK_PASS=%s\nRPK_SASL_MECHANISM=SCRAM-SHA-256\n' "$(env_get KAFKA_ADMIN_PASSWORD)" >"$tmp"
  chmod 600 "$tmp" && mv "$tmp" "$file"
}

file_sha256() { # file_sha256 FILE -> hexadecimal SHA-256 (sha256sum / shasum / openssl)
  if have sha256sum; then sha256sum "$1" | awk '{print $1}'
  elif have shasum; then shasum -a 256 "$1" | awk '{print $1}'
  elif have openssl; then openssl dgst -sha256 "$1" | awk '{print $NF}'
  else return 1; fi
}

# Internet (Docker Hub) access: building and pulling a missing image depend on it. It is tried once; a proxy server (https_proxy) is passed to curl.
# A 401 response means reachable (the registry asks for credentials). On an offline server the messages say "offline bundle"; it does not fail with a DNS error.
QS_NET=""
registry_reachable() {
  if [ -z "$QS_NET" ]; then
    if [ "${QS_INSTALL_TESTING:-}" = 1 ] && [ -n "${QS_TEST_ONLINE:-}" ]; then QS_NET="$QS_TEST_ONLINE"
    elif have curl && curl -s -o /dev/null --connect-timeout 5 --max-time 10 https://registry-1.docker.io/v2/ 2>/dev/null; then QS_NET=1
    else QS_NET=0; fi
  fi
  [ "$QS_NET" = 1 ]
}

# Is the image on this server: podman can load a "docker save" archive with a docker.io/ or localhost/ prefix; compose uses the short name.
image_present() { docker image inspect "$1" >/dev/null 2>&1 </dev/null; }
image_id() { docker image inspect -f '{{.Id}}' "$1" 2>/dev/null </dev/null | sed 's/^sha256://'; }

# Image identity after `docker load` (offline bundle). IMAGES.txt lists the image ID of each archive: the configuration digest (also the name of the configuration file in
# the archive). Docker on the containerd image store reports the MANIFEST digest as the ID instead, so a plain compare would reject a correct image there; the loaded image is
# then accepted only when its layer list (RootFS.Layers) equals the diff_ids of the archive's configuration. Podman uses the same code (it reports the configuration digest).
# All lower case, without "sha256:".
lc() { printf '%s' "$1" | tr 'A-Z' 'a-z'; }
image_layers() { # the layers of the loaded image as "a,b,c," (empty when unreadable)
  docker image inspect -f '{{range .RootFS.Layers}}{{.}},{{end}}' "$1" 2>/dev/null </dev/null | head -n 1 | tr 'A-Z' 'a-z' | sed 's/sha256://g'
}
archive_member() { # archive_member FILE MEMBER -> the content of one member of a docker/podman save archive (plain or gzipped tar)
  case "$1" in
    *.gz) gzip -dc "$1" 2>/dev/null | tar -xOf - "$2" 2>/dev/null ;;
    *) tar -xOf "$1" "$2" 2>/dev/null ;;
  esac
}
archive_config_member() { # archive_config_member FILE REF -> the name of the configuration file of the image tagged REF (manifest.json; a tag may carry docker.io/ or localhost/)
  archive_member "$1" manifest.json | awk -v ref="$2" '
    { s = s $0 }
    END {
      gsub(/\{"Config"/, "\n&", s); n = split(s, e, "\n")
      for (i = 1; i <= n; i++) {
        if (e[i] !~ /^\{"Config"/) continue
        if (index(e[i], "\"" ref "\"") == 0 && index(e[i], "/" ref "\"") == 0) continue
        if (match(e[i], /"Config":"[^"]*"/)) { print substr(e[i], RSTART + 10, RLENGTH - 11); exit }
      }
    }'
}
archive_layers() { # archive_layers FILE CONFIG-MEMBER -> the diff_ids of that configuration as "a,b,c," (empty when it has none)
  local l
  l="$(archive_member "$1" "$2" | tr -d '\n' | sed -n 's/.*"diff_ids":\[\([^]]*\)\].*/\1/p' | tr -d '" \t' | tr 'A-Z' 'a-z' | sed 's/sha256://g')"
  [ -z "$l" ] || printf '%s,' "$l"
}
# bundle_verify_loaded REF LISTED-ID ARCHIVE: the image under the name REF is the image of the archive. Stops the installation when it is not.
bundle_verify_loaded() {
  local ref="$1" want got cfg cfgid alayers hlayers
  want="$(lc "${2#sha256:}")"; got="$(lc "$(image_id "$ref" || true)")" || got=""
  if [ -z "$want" ]; then
    warn "$(L "Çevrimdışı paket: $ref için IMAGES.txt'te imaj kimliği yok (eski paket); yalnızca arşivin SHA-256 sağlaması doğrulandı." "Offline bundle: IMAGES.txt lists no image ID for $ref (an older bundle); only the SHA-256 of the archive was verified.")"
    return 0
  fi
  [ -n "$got" ] || fail "$(L "Yüklenen imajın kimliği okunamadı: $ref (images/${3##*/}). İmaja güvenilmedi." "The ID of the loaded image could not be read: $ref (images/${3##*/}). The image is not trusted.")"
  [ "$got" != "$want" ] || return 0
  # Another ID: either the runtime reports another kind of ID (containerd image store) or the name points to another image.
  cfg="$(archive_config_member "$3" "$ref")" || cfg=""
  [ -n "$cfg" ] || fail "$(L "images/${3##*/} içinde $ref etiketli imaj okunamadı; yüklenen imaja güvenilmedi (kimlik ${got:0:19}, listelenen ${want:0:19})." "The image tagged $ref could not be read from images/${3##*/}, so the loaded image is not trusted (ID ${got:0:19}, listed ${want:0:19}).")"
  cfgid="$(lc "$(basename "${cfg%.json}")")"
  [ "$cfgid" = "$want" ] || fail "$(L "images/${3##*/} arşivi ${cfgid:0:19} imajını taşıyor; images/IMAGES.txt ise $ref için ${want:0:19} bildiriyor. Paket tutarsız; yeniden indirin." "The archive images/${3##*/} carries image ${cfgid:0:19}, but images/IMAGES.txt declares ${want:0:19} for $ref. The bundle is inconsistent; download it again.")"
  alayers="$(archive_layers "$3" "$cfg")" || alayers=""; hlayers="$(image_layers "$ref")" || hlayers=""
  if [ -n "$alayers" ] && [ "$alayers" = "$hlayers" ]; then
    info "$(L "$ref: çalışma zamanı imaj kimliğini farklı bildiriyor (${got:0:19}); katman listesi arşivle aynı, imaj kabul edildi." "$ref: the runtime reports another image ID (${got:0:19}); its layer list equals the archive's, so the image is accepted.")"
    return 0
  fi
  fail "$(L "'$ref' adıyla duran imaj paketteki imaj değil (kimlik ${got:0:19}, beklenen ${want:0:19}; katman listesi de arşivinkiyle aynı değil). Bu ada güvenilmez: eski bir imaj aynı adla duruyor olabilir. Kaldırın ('docker image rm $ref') ve kurulumu yeniden çalıştırın." "The image under the name '$ref' is not the image of the bundle (ID ${got:0:19}, expected ${want:0:19}; its layer list does not equal the archive's either). The name is not trusted: an older image may be sitting under it. Remove it ('docker image rm $ref') and run the installation again.")"
}

# Offline bundle: the source tree is at the root of the bundle (images/ and models/ are next to install.sh); if the tree was copied to a subdirectory the parent directory is
# also checked. QUBESIGHT_BUNDLE_DIR can point elsewhere.
BUNDLE_DIR=""
for qs_bd in "${QUBESIGHT_BUNDLE_DIR:-}" . ..; do
  [ -n "$qs_bd" ] || continue
  if [ -f "$qs_bd/images/IMAGES.txt" ] || [ -d "$qs_bd/models" ]; then BUNDLE_DIR="$(cd "$qs_bd" && pwd -P)"; break; fi
done
[ -z "${QUBESIGHT_BUNDLE_DIR:-}" ] || [ -n "$BUNDLE_DIR" ] || fail "$(L "QUBESIGHT_BUNDLE_DIR=$QUBESIGHT_BUNDLE_DIR içinde images/ ya da models/ yok." "No images/ or models/ inside QUBESIGHT_BUNDLE_DIR=$QUBESIGHT_BUNDLE_DIR.")"

# Verifies the images in the bundle and loads the missing ones. IMAGES.txt line: "IMAGE ID FILE" (ID: config digest, for information only).
# Stamp (.qs-bundle-images): if this bundle's images were loaded once, on a re-run only the missing ones are loaded; when a new bundle (different
# SHA256SUMS) arrives, an image on the server with the same tag but a different ID is replaced with the bundle's (e.g. a previously built development image).
bundle_load_images() {
  local dir="$BUNDLE_DIR/images" list sums stamp_want stamp_have ref id file flag want got n=0 total loaded=0 have_id
  list="$dir/IMAGES.txt"; sums="$dir/SHA256SUMS"
  [ -f "$sums" ] || fail "$(L "Çevrimdışı paket eksik: images/SHA256SUMS yok ($dir)." "The offline bundle is incomplete: images/SHA256SUMS is missing ($dir).")"
  if [ "${BUNDLE_ONLY_INFRA:-0}" = 1 ]; then # --stage-infra-images: only the lines marked "infra" (4th column of IMAGES.txt)
    total="$(awk '$1 !~ /^#/ && $4 == "infra"' "$list" | grep -c . || true)"
  else
    total="$(grep -cE '^[^#[:space:]]' "$list" || true)"
  fi
  stamp_want="$(file_sha256 "$sums")" || fail "$(L "SHA-256 aracı yok (sha256sum/shasum/openssl): paket doğrulanamaz." "No SHA-256 tool (sha256sum/shasum/openssl): the bundle cannot be verified.")"
  stamp_have="$(cat .qs-bundle-images 2>/dev/null || true)"
  while read -r ref id file flag _; do
    case "$ref" in ''|\#*) continue ;; esac
    if [ "${BUNDLE_ONLY_INFRA:-0}" = 1 ] && [ "$flag" != infra ]; then continue; fi
    n=$((n + 1))
    if image_present "$ref"; then
      [ "$stamp_have" = "$stamp_want" ] && continue
      have_id="$(image_id "$ref")"
      if [ -z "$id" ] || [ "${id#sha256:}" = "$have_id" ]; then continue; fi
    fi
    case "$file" in ''|*/*|.*) fail "$(L "images/IMAGES.txt geçersiz satır: $ref $file" "images/IMAGES.txt has an invalid line: $ref $file")" ;; esac
    [ -f "$dir/$file" ] || fail "$(L "Çevrimdışı paket eksik: images/$file yok ($ref). Paketi yeniden indirip açın." "The offline bundle is incomplete: images/$file is missing ($ref). Download and unpack the bundle again.")"
    want="$(awk -v f="$file" '{ g=$2; sub(/^\*/, "", g); if (g == f) { print $1; exit } }' "$sums")"
    [ -n "$want" ] || fail "$(L "images/SHA256SUMS içinde $file yok: paket eksik ya da değiştirilmiş." "$file is not in images/SHA256SUMS: the bundle is incomplete or was modified.")"
    qs "detail images $n/$total $ref"
    info "$(L "Çevrimdışı paket: imaj doğrulanıyor ve yükleniyor ($n/$total): $ref" "Offline bundle: verifying and loading the image ($n/$total): $ref")"
    got="$(file_sha256 "$dir/$file")"
    [ "$got" = "$want" ] || fail "$(L "images/$file bozuk (SHA-256 uyuşmuyor: beklenen $want). Paketi yeniden indirin." "images/$file is corrupt (SHA-256 does not match: expected $want). Download the bundle again.")"
    case "$file" in
      *.gz) gzip -dc "$dir/$file" | docker load -q >/dev/null ;;
      *) docker load -q -i "$dir/$file" >/dev/null </dev/null ;;
    esac || fail "$(L "İmaj yüklenemedi: $ref (images/$file)." "Could not load the image: $ref (images/$file).")"
    if ! image_present "$ref"; then
      docker tag "docker.io/$ref" "$ref" >/dev/null 2>&1 </dev/null || docker tag "localhost/$ref" "$ref" >/dev/null 2>&1 </dev/null || true
    fi
    image_present "$ref" || fail "$(L "İmaj yüklendi ama '$ref' adıyla bulunamadı (images/$file)." "The image was loaded but not found under the name '$ref' (images/$file).")"
    bundle_verify_loaded "$ref" "$id" "$dir/$file"
    loaded=$((loaded + 1))
  done < "$list"
  # the stamp says "this bundle's images were loaded once": a staging run loads only part of them and leaves it alone
  if [ "${BUNDLE_ONLY_INFRA:-0}" != 1 ]; then printf '%s\n' "$stamp_want" > .qs-bundle-images 2>/dev/null || true; fi
  BUNDLE_LOADED="$loaded"; BUNDLE_TOTAL="$total"
}

# Images that Compose uses in this configuration (with the enabled profiles) and that are not on the server (space-separated list).
compose_missing_images() {
  local img out=""
  for img in $(docker compose config --images 2>/dev/null | sort -u); do
    image_present "$img" || out="$out $img"
  done
  printf '%s' "${out# }"
}

# Online installs fetch the third-party images (PostgreSQL, ClickHouse, Redpanda, Vector, ...) by the digest deploy/images.lock records, not by the floating tag
# (docs/plans/VENDOR_IMAGES_2_0_141.md 6.3): `docker pull <source minus tag>@<digest>`, then `docker tag` to the name the compose file uses. Rules:
#   * only when deploy/images.lock is next to install.sh (a source tree or release checkout; a bundle or cloud image has no lock and its images come loaded);
#   * only for an image that is NOT on this server yet: an image that is already here (a running installation, a loaded bundle) is never re-pointed;
#   * only when the registry is reachable; if the digest pull fails the compose pulls the tag as before (a warning says so), unless
#     QUBESIGHT_REQUIRE_PINNED_IMAGES=1, which stops the installation instead.
# Podman: the pulled reference is fully qualified (the lock's source column) and the tag is the compose name, the same naming `docker load` of the bundle gives.
pull_locked_images() {
  local lock=./deploy/images.lock img row src digest ref
  [ -f "$lock" ] && [ ! -f ./.qs-no-source ] || return 0
  [ -z "$BUNDLE_DIR" ] || return 0
  registry_reachable || return 0
  for img in $(docker compose config --images 2>/dev/null | sort -u); do
    image_present "$img" && continue
    row="$(awk -F'\t' -v r="$img" '$0 !~ /^#/ && $1 == r { print $2 "\t" $3; exit }' "$lock")"
    [ -n "$row" ] || continue   # a product image (built or loaded), not a vendor image
    src="${row%%$'\t'*}"; digest="${row#*$'\t'}"
    case "$digest" in sha256:????????????????????????????????????????????????????????????????) ;; *) continue ;; esac
    ref="${src%:*}@$digest"
    info "$(L "İmaj sabit özetiyle çekiliyor: $ref" "Pulling the image by its pinned digest: $ref")"
    if docker pull "$ref" >/dev/null 2>&1 </dev/null && docker tag "$ref" "$img" 2>/dev/null; then
      continue
    fi
    if [ "${QUBESIGHT_REQUIRE_PINNED_IMAGES:-}" = 1 ]; then
      fail "$(L "İmaj sabit özetiyle çekilemedi: $ref (QUBESIGHT_REQUIRE_PINNED_IMAGES=1: kurulum durduruldu)." "The image could not be pulled by its pinned digest: $ref (QUBESIGHT_REQUIRE_PINNED_IMAGES=1: the installation is stopped).")"
    fi
    warn "$(L "İmaj sabit özetiyle çekilemedi ($ref); etiketiyle çekilecek: $img" "The image could not be pulled by its pinned digest ($ref); it will be pulled by its tag: $img")"
  done
}

# ---------------------------------------------------------------- data disk
# Attached disks larger than the installation directory: "FREE_KB TOTAL_KB MOUNT" lines, from largest to smallest free space. Local, writable file
# systems count (ext*, xfs, btrfs, zfs); network file systems, temporary/virtual disks, Azure's temporary disk (DATALOSS_WARNING_README.txt),
# the container engine's own directories and the device the installation directory is on (bind mounts included) do not count. It must have at least 20 GiB free and be both larger
# than the installation directory's disk and have more free space. The web wizard uses the same rule (scripts/installer/lib/datadisk.mjs).
datadisk_candidates() {
  local inst_total inst_avail inst_mnt inst_dev dev mnt fstype opts total avail tgt
  if [ "${QS_INSTALL_TESTING:-}" = 1 ] && [ -n "${QS_TEST_DATADISKS+x}" ]; then
    printf '%s' "$QS_TEST_DATADISKS" | tr ';' '\n' | grep -E '^[0-9]+ [0-9]+ /' || true
    return 0
  fi
  [ -r /proc/mounts ] || return 0
  read -r inst_total inst_avail inst_mnt <<<"$(df -Pk . 2>/dev/null | awk 'NR==2{print $2, $4, $6}')"
  [ -n "$inst_mnt" ] || return 0
  inst_dev="$(awk -v m="$inst_mnt" '$2 == m {d=$1} END {print d}' /proc/mounts)"
  while read -r dev mnt fstype opts _; do
    case "$mnt" in *\\*|/|/boot|/boot/*|/proc|/proc/*|/sys|/sys/*|/dev|/dev/*|/run|/run/*|/tmp|/tmp/*|/var/tmp|/var/lib/docker|/var/lib/docker/*|/var/lib/containers|/var/lib/containers/*|/var/lib/kubelet/*|/snap/*|/mnt/resource|/mnt/resource/*) continue ;; esac
    case "$fstype" in ext2|ext3|ext4|xfs|btrfs|zfs|f2fs|jfs) ;; *) continue ;; esac
    case ",$opts," in *,ro,*) continue ;; esac
    [ "$mnt" != "$inst_mnt" ] && [ "$dev" != "$inst_dev" ] || continue
    [ ! -e "$mnt/DATALOSS_WARNING_README.txt" ] || continue
    read -r total avail tgt <<<"$(df -Pk "$mnt" 2>/dev/null | awk 'NR==2{print $2, $4, $6}')"
    [ "$tgt" = "$mnt" ] || continue
    case "$total" in ''|*[!0-9]*) continue ;; esac
    case "$avail" in ''|*[!0-9]*) continue ;; esac
    [ "$avail" -ge 20971520 ] && [ "$avail" -gt "${inst_avail:-0}" ] && [ "$total" -gt "${inst_total:-0}" ] || continue
    printf '%s %s %s %s\n' "$avail" "$total" "$mnt" "$dev"
  done < /proc/mounts | awk '!seen[$4]++ {print $1, $2, $3}' | sort -rn -k1,1
}
kb_gib() { awk -v k="$1" 'BEGIN { printf "%.0f", k / 1048576 }'; }
# Data root: QUBESIGHT_DATA_DIR or the installation directory (.). The bind paths in compose have the form ${QUBESIGHT_DATA_DIR:-.}/...
data_root() { local d; d="$(env_get QUBESIGHT_DATA_DIR)"; printf '%s' "${d:-.}"; }
# The growing named volumes and the .env keys that move them to the data directory (compose: ${KEY:-volume}). While the key is empty the volume lives in the engine's
# own directory (Docker: /var/lib/docker, Podman: /var/lib/containers); when set, that path is bound. Written only while the volume does not yet exist.
QS_DATA_VOLUMES="vector_data:QUBESIGHT_VOL_VECTOR metadata_pgdata:QUBESIGHT_VOL_PGDATA qubesight_backups:QUBESIGHT_VOL_BACKUPS qubesight_models:QUBESIGHT_VOL_MODELS restore_mysql_data:QUBESIGHT_VOL_RESTORE_MYSQL restore_scratch:QUBESIGHT_VOL_RESTORE_SCRATCH"

# Start-up order: the container engine must not start before the data disk is mounted (otherwise the services would write to the empty mount point on the root disk). RequiresMountsFor is
# added to the systemd units (the same method as the marketplace first starts); not needed if the data directory is on the root file system.
# SELinux (the RHEL/Rocky/Oracle Linux default is enforcing): if bind-mounted data directories do not get the container_file_t label the containers
# cannot write; data-init's chown also fails silently and Redpanda does not start with "Permission denied", the installation
# hangs at "Starting services" (2.0.107 cloud test, RHEL 9.8 + podman 5.8, data disk /data; it was not seen on the lab Oracle Linux 8 because it is permissive).
# The label is written persistently (semanage fcontext + restorecon; it stays even if the file system is relabelled); chcon if semanage is absent. Source code and
# configuration files are not touched, only the data directories and the pipeline/vector that containers write to/watch. If SELinux is off (or
# absent) nothing is done.
selinux_label_data() {
  have selinuxenabled && selinuxenabled 2>/dev/null || return 0
  local paths="" p d qs_pair cold
  d="$(env_get QUBESIGHT_DATA_DIR)"
  if [ -n "$d" ]; then
    paths="$d"
  else
    for p in clickhouse_data redpanda_data minio_data archive_drop; do paths="$paths $(pwd -P)/$p"; done
  fi
  cold="$(env_get CLICKHOUSE_COLD_DIR)"; cold="${cold:-./clickhouse_cold}"
  case "$cold" in /*) ;; *) cold="$(pwd -P)/${cold#./}" ;; esac
  paths="$paths $cold"
  # Vector configuration: Vector watches the file (inotify; "Permission denied" on usr_t -> Vector does not start), the control-plane writes the policies.
  paths="$paths $(pwd -P)/pipeline/vector"
  for qs_pair in $QS_DATA_VOLUMES; do
    p="$(env_get "${qs_pair#*:}")"
    [ -z "$p" ] || paths="$paths $p"
  done
  local done_list="" failed=0
  for p in $paths; do
    case " $done_list " in *" $p "*) continue ;; esac
    case "$p" in "$d"/*) [ -n "$d" ] && continue ;; esac
    mkdir -p "$p" 2>/dev/null || true
    p="$(cd "$p" 2>/dev/null && pwd -P || printf '%s' "$p")"   # the semanage rule must be written to the real path (a linked path does not match)
    done_list="$done_list $p"
    if have semanage && have restorecon; then
      { semanage fcontext -a -t container_file_t "${p}(/.*)?" >/dev/null 2>&1 || semanage fcontext -m -t container_file_t "${p}(/.*)?" >/dev/null 2>&1; } &&
        restorecon -R "$p" >/dev/null 2>&1 && continue
    fi
    chcon -R -t container_file_t "$p" >/dev/null 2>&1 || failed=1
  done
  if [ "$failed" = 1 ]; then
    warn "$(L "SELinux açık: veri dizinlerine container_file_t etiketi verilemedi ($done_list). Konteynerler yazamayabilir: root olarak 'chcon -R -t container_file_t <dizin>' çalıştırın." "SELinux is enabled: could not label the data directories with container_file_t ($done_list). Containers may not be able to write: run 'chcon -R -t container_file_t <directory>' as root.")"
  else
    info "$(L "SELinux açık: veri dizinleri konteyner erişimi için etiketlendi (container_file_t):$done_list" "SELinux is enabled: the data directories were labelled for container access (container_file_t):$done_list")"
  fi
}

# Directories the server files are written to (only tests change them; the defaults apply in a real installation).
QS_SBIN_DIR="${QS_SBIN_DIR:-/usr/local/sbin}"
QS_UNIT_DIR="${QS_SYSTEMD_DIR:-/etc/systemd/system}"
datadir_boot_order() {
  local d="$1" mnt unit wrote=0
  have systemctl && have findmnt || return 0
  mnt="$(findmnt -no TARGET -T "$d" 2>/dev/null | head -n 1)"
  [ -n "$mnt" ] && [ "$mnt" != / ] || return 0
  if ! findmnt --fstab -n "$mnt" >/dev/null 2>&1; then
    warn "$(L "Veri diski $mnt /etc/fstab'da yok: sunucu yeniden başlayınca kendiliğinden bağlanmaz. fstab'a ekleyin (UUID=... $mnt xfs|ext4 defaults 0 2)." "The data disk $mnt is not in /etc/fstab: it will not mount by itself when the server restarts. Add it to fstab (UUID=... $mnt xfs|ext4 defaults 0 2).")"
  fi
  # 2.0.141: qubesight-podman-start@.service (podman_start_unit_install) carries the same condition: it does not start containers before the data disk is mounted.
  for unit in docker.service podman.service podman-restart.service qubesight-podman-start@.service; do
    systemctl cat "$unit" >/dev/null 2>&1 || continue
    mkdir -p "$QS_UNIT_DIR/$unit.d" 2>/dev/null || continue
    printf "$(L '# qubesight:data-dir — install.sh yazdı: veri dizini (%s) bağlanmadan motor başlamaz.\n[Unit]\nRequiresMountsFor=%s\n' '# qubesight:data-dir — written by install.sh: the engine does not start until the data directory (%s) is mounted.\n[Unit]\nRequiresMountsFor=%s\n')" "$d" "$d" \
      > "$QS_UNIT_DIR/$unit.d/50-qubesight-data.conf" 2>/dev/null && wrote=1
  done
  if [ "$wrote" = 1 ]; then systemctl daemon-reload >/dev/null 2>&1 || true; fi
}

# ---------------------------------------------------------------- 1. pre-check
qs_stage checks
have docker || fail "$(L "Docker bulunamadı. Docker Engine + Compose v2 kurun (https://docs.docker.com/engine/install/)." "Docker not found. Install Docker Engine + Compose v2 (https://docs.docker.com/engine/install/).")"
docker info >/dev/null 2>&1 || fail "$(L "Docker çalışmıyor ya da bu kullanıcının erişimi yok (docker grubu / Docker Desktop açık mı?)." "Docker is not running, or this user has no access to it (docker group / is Docker Desktop open?).")"
docker compose version >/dev/null 2>&1 || fail "$(L "Docker Compose v2 gerekli ('docker compose version' çalışmalı)." "Docker Compose v2 is required ('docker compose version' must work).")"

# ---------------------------------------------------------------- Docker with the containerd image store (2.0.141)
# Docker Engine 29 and later uses the containerd image store on NEW installations of Docker (https://docs.docker.com/engine/storage/containerd/). There `docker image inspect` reports the
# manifest digest as the image ID, not the configuration digest the signed patch names. The 2.0.141 installer and update service (this package) accept an image there by its layer list,
# but the update service of an installation made with 2.0.140 or earlier compares the ID only and rolls the 2.0.141 patch back at "load_images". Said once, before anything is changed.
qs_containerd_store() { docker info --format '{{.DriverStatus}}' 2>/dev/null </dev/null | grep -q 'io.containerd.snapshotter'; }
if [ -f .env ] && [ -f VERSION ] && qs_containerd_store; then
  qs_inst_v="$(env_get QUBESIGHT_VERSION)"; qs_pkg_v="$(tr -d '[:space:]' < VERSION)"
  if [ -n "$qs_inst_v" ] && [ "$qs_inst_v" != latest ] && [ -n "$qs_pkg_v" ] && [ "$qs_inst_v" != "$qs_pkg_v" ] && [ "$(printf '%s\n%s\n' "$qs_inst_v" "$qs_pkg_v" | sort -V | tail -n 1)" = "$qs_pkg_v" ]; then
    # An installation that no patch manages can also move with this package's install.sh run in ITS directory: it does not use the update service, the application moves and every
    # infrastructure service keeps its image (qs_infra_guard). An installation managed by patches is not recreated by a plain re-run, so it needs the update-service procedure.
    if [ -z "$(env_get QUBESIGHT_RELEASE)" ]; then
      qs_cont_tr="Bu kurulum yamalarla yönetilmiyorsa paketi kurulum dizininin ÜZERİNE açıp ./install.sh'ı orada çalıştırabilirsiniz: güncelleme servisini kullanmaz, uygulamayı $qs_pkg_v sürümüne taşır ve her altyapı servisini (ClickHouse, Redpanda, PostgreSQL, Vector, MinIO) şu an çalıştığı sürümde bırakır; altyapıyı sonra arayüzde 'Altyapıyı güncelle' ile taşırsınız. Başka bir dizinde ÇALIŞTIRMAYIN. "
      qs_cont_en="If this installation is not managed by patches you can unpack the package OVER the installation directory and run ./install.sh there: it does not use the update service, it moves the application to $qs_pkg_v and keeps every infrastructure service (ClickHouse, Redpanda, PostgreSQL, Vector, MinIO) on the version it runs now; you move the infrastructure later with 'Update infrastructure' in the web interface. Do NOT run it in another directory. "
    else
      qs_cont_tr="Yamalarla yönetilen bir kurulumda düz ./install.sh uygulamayı taşımaz (çalışan servisleri yeniden oluşturmaz); aşağıdaki yolu izleyin. "
      qs_cont_en="On an installation managed by patches a plain ./install.sh does not move the application (it does not recreate running services); follow the procedure below. "
    fi
    warn "$(L "Docker bu sunucuda containerd imaj deposunu kullanıyor (Docker 29 ile yeni kurulumlarda varsayılan). Kurulu sürüm ($qs_inst_v) imzalı $qs_pkg_v yamasını bu depoda KURAMAZ: eski güncelleme servisi yüklenen imajın kimliğini imzalı bildirimle karşılaştırır, containerd deposunda kimlik başka bildirilir ve yama 'load_images' adımında geri alınır. ${qs_cont_tr}Güncelleme servisi yolu: bu paketi ayrı bir dizinde açın, yalnız güncelleme servisi imajını yükleyin (gunzip -c images/qubesight_updater_$qs_pkg_v.tar.gz | docker load), kurulum dizinindeki .env içine UPDATER_IMAGE=qubesight/updater:$qs_pkg_v yazın, 'docker compose up -d --no-deps updater' çalıştırın ve yamayı arayüzden uygulayın. Ayrıntı: kullanıcı kılavuzu, Yükseltmeler ve yamalar → Containerd imaj deposu." "Docker on this server uses the containerd image store (the default for new installations of Docker 29). The installed version ($qs_inst_v) CANNOT install the signed $qs_pkg_v patch on this store: the old update service compares the ID of the loaded image with the signed manifest, the containerd store reports another ID, and the patch is rolled back at 'load_images'. ${qs_cont_en}The update service way: unpack this package in a separate directory, load only the update service image (gunzip -c images/qubesight_updater_$qs_pkg_v.tar.gz | docker load), write UPDATER_IMAGE=qubesight/updater:$qs_pkg_v into the .env of the install directory, run 'docker compose up -d --no-deps updater' and apply the patch in the web interface. Details: user guide, Upgrades and patches -> The containerd image store.")"
  fi
fi

# ---------------------------------------------------------------- --stage-infra-images (2.0.141)
# An installation WITHOUT internet access moves its infrastructure (ClickHouse, Keeper, Redpanda, Vector, etcd, Patroni, MinIO, keepalived, the alpine data-init helper) with "Update infrastructure". The
# signed patch does not carry those images, so they must be on the container engine first: unpack the 2.0.141 offline package anywhere on the server (or on one node of a cluster:
# the cluster update copies an image from a node that has it to the others) and run
#     ./install.sh --stage-infra-images
# in it. It does ONLY this: every image marked "infra" in images/IMAGES.txt is checked against images/SHA256SUMS, loaded with `docker load` when it is not already here and
# checked by its identity afterwards (the configuration digest, or the layer list of the archive on a Docker host with the containerd image store), exactly as the installation does.
# No container is started, stopped or recreated, .env, the compose file, secrets and data are not read or written, and no product image is touched (the patch carries those).
# A name that already holds another image (the same tag rebuilt) is moved to the package's image; the running container keeps the image it was created from.
if [ "$STAGE_INFRA" = 1 ]; then
  qs_stage images
  [ -n "$BUNDLE_DIR" ] && [ -f "$BUNDLE_DIR/images/IMAGES.txt" ] || fail "$(L "--stage-infra-images çevrimdışı paketin içinden çalıştırılır: images/IMAGES.txt bulunamadı. Paketi (qubesight-<sürüm>-offline.tar.gz) açın ve ./install.sh --stage-infra-images komutunu açılan dizinde çalıştırın (başka yerdeyse QUBESIGHT_BUNDLE_DIR=/yol)." "--stage-infra-images is run from inside the offline package: images/IMAGES.txt was not found. Unpack the package (qubesight-<version>-offline.tar.gz) and run ./install.sh --stage-infra-images in the directory it creates (QUBESIGHT_BUNDLE_DIR=/path if it is elsewhere).")"
  awk '$1 !~ /^#/ && $4 == "infra" { f = 1 } END { exit !f }' "$BUNDLE_DIR/images/IMAGES.txt" || fail "$(L "Bu paketin images/IMAGES.txt dosyasında altyapı imajı işareti yok (2.0.141'den eski paket). 2.0.141 paketini kullanın." "images/IMAGES.txt of this package marks no infrastructure image (a package older than 2.0.141). Use the 2.0.141 package.")"
  BUNDLE_ONLY_INFRA=1; BUNDLE_LOADED=0; BUNDLE_TOTAL=0
  bundle_load_images
  info "$(L "Altyapı imajları hazır: $BUNDLE_TOTAL imajın $BUNDLE_LOADED tanesi yüklendi ve doğrulandı, $((BUNDLE_TOTAL - BUNDLE_LOADED)) tanesi bu sunucuda zaten vardı. Hiçbir konteynere dokunulmadı. Şimdi arayüzde Altyapıyı güncelle'yi çalıştırın." "Infrastructure images are ready: $BUNDLE_LOADED of $BUNDLE_TOTAL images were loaded and verified, $((BUNDLE_TOTAL - BUNDLE_LOADED)) were already on this server. No container was touched. Now run Update infrastructure in the web interface.")"
  qs "result mode=stage_infra_images loaded=$BUNDLE_LOADED total=$BUNDLE_TOTAL"
  exit 0
fi

# ---------------------------------------------------------------- --reset-password (2.0.141)
# Forgotten local account password (when nobody can sign in): `control-plane -reset-password` is run in the running control-plane container. The installation, .env, secrets or
# configuration do not change; only PostgreSQL must be reachable. The password does NOT appear on the command line: the command generates it and prints it once to standard output (docs/INSTALL.md).
# A cluster node installed with the wizard has no install.sh: on that node the command is run by hand (same document); here only this installation's node and (if present) /opt/qubesight-node are found.
if [ -n "$RESET_PW_USER" ] || [ "$RESET_MFA" = 1 ]; then
  [ -n "$RESET_PW_USER" ] || fail "$(L "--reset-mfa yalnız --reset-password KULLANICI ile birlikte kullanılır" "--reset-mfa is used only together with --reset-password USER")"
  [ "$QS_ARGC" -eq $(( 2 + RESET_MFA )) ] || fail "$(L "--reset-password başka seçeneklerle birlikte kullanılmaz (yalnız --reset-mfa eklenebilir): ./install.sh --reset-password KULLANICI [--reset-mfa]" "--reset-password cannot be used with other options (only --reset-mfa may be added): ./install.sh --reset-password USER [--reset-mfa]")"
  printf '%s' "$RESET_PW_USER" | grep -Eq '^[A-Za-z0-9][A-Za-z0-9._@-]{2,63}$' || fail "$(L "--reset-password: geçersiz kullanıcı adı (3-64 karakter: harf, rakam, . _ @ -)" "--reset-password: invalid user name (3-64 characters: letters, digits, . _ @ -)")"
  reset_dir="."; reset_proj=""
  if [ -z "$(docker compose ps -q control-plane 2>/dev/null </dev/null | head -n 1)" ]; then
    node_dir="${QS_NODE_DIR:-/opt/qubesight-node}"
    if [ -f "$node_dir/docker-compose.yml" ] && [ -n "$(cd "$node_dir" && docker compose -p qubesight-node ps -q control-plane 2>/dev/null </dev/null | head -n 1)" ]; then
      reset_dir="$node_dir"; reset_proj="qubesight-node"
    else
      fail "$(L "Çalışan bir control-plane konteyneri bulunamadı (bu kurulum dizininde: $(pwd -P); küme düğümü dizininde: $node_dir). Servisleri başlatın (docker compose up -d) ya da komutu doğrudan çalıştırın: docker compose exec -T control-plane ./control-plane -reset-password --user $RESET_PW_USER" "No running control-plane container was found (in this installation directory: $(pwd -P); in the cluster node directory: $node_dir). Start the services (docker compose up -d) or run the command directly: docker compose exec -T control-plane ./control-plane -reset-password --user $RESET_PW_USER")"
    fi
  fi
  reset_op="${SUDO_USER:-$(id -un 2>/dev/null || echo unknown)}"
  reset_op="$(printf '%s' "$reset_op" | tr -cd 'A-Za-z0-9._@-' | cut -c1-64)"   # goes into the audit record as the "reported operator" (not verified)
  reset_args=(-reset-password --user "$RESET_PW_USER")
  [ "$RESET_MFA" = 0 ] || reset_args+=(--reset-mfa)
  reset_rc=0
  if [ -n "$reset_proj" ]; then
    (cd "$reset_dir" && docker compose -p "$reset_proj" exec -T -e "QS_RECOVERY_OPERATOR=$reset_op" control-plane ./control-plane "${reset_args[@]}" </dev/null) || reset_rc=$?
  else
    docker compose exec -T -e "QS_RECOVERY_OPERATOR=$reset_op" control-plane ./control-plane "${reset_args[@]}" </dev/null || reset_rc=$?
  fi
  case "$reset_rc" in
    0) ;;
    1) printf "$(L '%s[hata]%s Parola sıfırlanamadı (hiçbir şey değişmedi); nedeni yukarıda. PostgreSQL çalışıyor mu: docker compose ps metadata-db\n' '%s[error]%s The password could not be reset (nothing was changed); the reason is above. Is PostgreSQL running: docker compose ps metadata-db\n')" "$c_red" "$c_off" >&2 ;;
    4) printf "$(L '%s[uyarı]%s Parola SIFIRLANDI ama denetim kaydı yazılamadı: işlemi kendiniz not edin ve denetim kaydını gözden geçirin.\n' '%s[warning]%s The password was RESET but the audit record could not be written: note the action yourself and review the audit log.\n')" "$c_ylw" "$c_off" >&2 ;;
    7) printf "$(L '%s[uyarı]%s Parola SIFIRLANDI ama iki adımlı doğrulama sıfırlanamadı; komutu --reset-mfa ile yeniden çalıştırın.\n' '%s[warning]%s The password was RESET but two-step verification could not be reset; run the command again with --reset-mfa.\n')" "$c_ylw" "$c_off" >&2 ;;
  esac
  exit "$reset_rc"
fi

# ---------------------------------------------------------------- infrastructure of an EXISTING installation (2.0.141)
# From 2.0.141 the vendor components under QubeSight (ClickHouse, Redpanda, Vector, PostgreSQL, MinIO, the MySQL restore helper, the init helper) move only through
# "Update infrastructure" (Platform -> Settings -> Patch Management -> Update): it prepares the data, checks, and can roll back. Until 2.0.140 a re-run of a newer package's
# install.sh was a way to move the version; with the compose file of this package it would recreate those containers on the NEW vendor images directly on the OLD data
# (Redpanda 23.2 -> 26.2 does not start on its data, 2.0.141 Docker 29 test, step b2). So a re-run on an existing installation does this, before anything else is changed:
#   * for every infrastructure service whose container exists and runs another image than this package's compose file names, the service KEEPS the image it runs: the
#     compose file's image line (and the build: block of the derived images) is set to the running image, a MinIO image in .env stays, the container is not recreated
#     (the main start only starts it if it is stopped) and .env records what the package would have moved it to (QS_INFRA_KEPT). The application moves as before, so the result is the
#     state a signed patch leaves: application on the new version, infrastructure on the old one, "Update infrastructure" offers the steps;
#   * it refuses, before changing anything, where keeping cannot be done safely: a data directory exists but the container of a core service does not (its running version
#     cannot be read), or the running image is an ID and not a name; and a NEW directory (no .env) on a server that already runs this project's infrastructure.
# A clean installation has no container and is not touched by this; an installation whose infrastructure already runs what the package names changes nothing.
QS_INFRA_SVCS="redpanda clickhouse metadata-db vector minio minio-init restore-mysql data-init"
QS_KEEP_SVCS=""      # services that keep their image in this run (space separated; started, never recreated)
QS_KEEP_MINIO=0      # 1: the MinIO images of .env are kept (the 2.0.141 MinIO build is not applied by this script)
qs_img_norm() { local r="$1"; r="${r#docker.io/library/}"; r="${r#docker.io/}"; r="${r#localhost/}"; printf '%s' "$r"; }
qs_compose_image_of() { # SERVICE [FILE] -> the `image:` value of the service's block in docker-compose.yml (quotes and a trailing comment removed; "" if none)
  awk -v svc="$1" '
    /^services:/ { ins = 1; next }
    /^[^ #]/ { ins = 0 }
    ins && /^  [A-Za-z0-9_.-]+:[ \t]*$/ { cur = $1; sub(/:$/, "", cur); next }
    ins && cur == svc && /^    image:/ { v = $0; sub(/^    image:[ \t]*/, "", v); sub(/[ \t]+#.*$/, "", v); gsub(/\042|\047/, "", v); print v; exit }
  ' "${2:-docker-compose.yml}" 2>/dev/null
}
qs_img_var() { case "$1" in '${'*:-*'}') local n="${1#\$\{}"; printf '%s' "${n%%:-*}" ;; esac; }   # the variable of "${VAR:-default}"
qs_img_default() { case "$1" in '${'*:-*'}') local d="${1#*:-}"; printf '%s' "${d%\}}" ;; *) printf '%s' "$1" ;; esac; }
qs_minio_replaceable() { case "$1" in ''|qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs[0-9]|qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs[0-9][0-9]) return 0 ;; esac; return 1; }
qs_running_image() { # SERVICE -> the image reference the service's container (any state) was created with ("" if there is no container)
  local id; id="$(docker compose ps -aq "$1" 2>/dev/null </dev/null | head -n 1)" || id=""
  [ -n "$id" ] || return 0
  docker inspect -f '{{.Config.Image}}' "$id" 2>/dev/null </dev/null | head -n 1 || true
}
qs_project_containers() { # PROJECT -> "service<TAB>working directory" of every container of that compose project (any state)
  docker ps -a --filter "label=com.docker.compose.project=$1" --format '{{.Label "com.docker.compose.service"}}	{{.Label "com.docker.compose.project.working_dir"}}' 2>/dev/null </dev/null | sort -u || true
}
qs_infra_has_data() { # SERVICE -> 0 when the service's data exists (an unreadable directory counts as data)
  local d
  case "$1" in
    redpanda) d="$(data_root)/redpanda_data" ;;
    clickhouse) d="$(data_root)/clickhouse_data" ;;
    metadata-db) docker volume inspect "${QS_GUARD_PROJ}_metadata_pgdata" >/dev/null 2>&1 </dev/null && return 0
                 d="$(env_get QUBESIGHT_VOL_PGDATA)"; [ -n "$d" ] || return 1 ;;
    *) return 1 ;;
  esac
  [ -d "$d" ] || return 1
  ls -A "$d" >/dev/null 2>&1 || return 0
  [ -n "$(ls -A "$d" 2>/dev/null)" ]
}
qs_compose_pin() { # FILE SERVICE IMAGE -> FILE with the service's image line set and its build: block removed (so that a build can never re-create the image under the old name)
  local out; out="$(mktemp "$1.XXXXXX")" || return 1
  awk -v svc="$2" -v img="$3" '
    /^services:/ { ins = 1; print; next }
    /^[^ #]/ { ins = 0 }
    ins && /^  [A-Za-z0-9_.-]+:[ \t]*$/ { cur = $1; sub(/:$/, "", cur); skip = 0; print; next }
    ins && cur == svc {
      if (skip) { if ($0 ~ /^      / || $0 ~ /^[ \t]*$/) next; skip = 0 }
      if ($0 ~ /^    image:/) { print "    image: " img; next }
      if ($0 ~ /^    build:/) { skip = 1; next }
    }
    { print }
  ' "$1" > "$out" && mv "$out" "$1" || { rm -f "$out"; return 1; }
}
qs_infra_guard() {
  local svc raw cfg run target def var pinned pairs="" knames="" cnt wd installed pkg older=0 kept_env kept_new="" refuse="" names="" tmp changed=0 first
  QS_GUARD_PROJ="$(printf '%s' "$SET_PAIRS" | sed -n 's/^COMPOSE_PROJECT_NAME=//p' | tail -n 1)"; [ -n "$QS_GUARD_PROJ" ] || QS_GUARD_PROJ="$(env_get COMPOSE_PROJECT_NAME)"; QS_GUARD_PROJ="${QS_GUARD_PROJ:-qubesight}"
  [ -f docker-compose.yml ] || return 0
  # (1) A directory that holds no installation (no .env) on a server that already runs one: a new installation here would generate new secrets and recreate the running
  # infrastructure on the new vendor images over the old data (2.0.141 test b2, the literal guide step). It is not a re-run: refuse before anything is written.
  if [ ! -f "$ENV_FILE" ]; then
    [ -z "$RESTORE_FROM" ] || return 0
    cnt="$(qs_project_containers "$QS_GUARD_PROJ" | awk -F'\t' '$1 ~ /^(redpanda|clickhouse|metadata-db|vector|minio)$/ { print; exit }')"
    if [ -n "$cnt" ]; then
      wd="${cnt#*$'\t'}"
      fail "$(L "Bu sunucuda zaten bir QubeSight kurulumu çalışıyor (proje $QS_GUARD_PROJ${wd:+, dizin $wd}), bu dizinde ise kurulum yok (.env yok). Burada kurmak yeni gizli değerler üretir ve çalışan altyapıyı (ClickHouse, Redpanda, PostgreSQL, Vector) eski verinin üzerinde yeni sürümlere taşır; hiçbir şey değiştirilmedi. Mevcut kurulumu güncellemek için: paketi kurulum dizininin ÜZERİNE açıp ./install.sh'ı orada çalıştırın (uygulama yeni sürüme geçer, altyapı olduğu sürümde kalır) ya da imzalı yamayı arayüzden uygulayın. Altyapıyı sonra arayüzde 'Altyapıyı güncelle' ile taşıyın." "This server already runs a QubeSight installation (project $QS_GUARD_PROJ${wd:+, directory $wd}), and this directory holds none (no .env). Installing here would generate new secrets and move the running infrastructure (ClickHouse, Redpanda, PostgreSQL, Vector) to the new vendor versions over the old data; nothing was changed. To update the existing installation: unpack the package OVER the installation directory and run ./install.sh there (the application moves to the new version, the infrastructure stays on its current version), or apply the signed patch in the web interface. Move the infrastructure afterwards with 'Update infrastructure' in the web interface.")"
    fi
    cnt="$(qs_project_containers qubesight-node | awk -F'\t' 'NR == 1 { print }')"
    if [ -n "$cnt" ]; then
      fail "$(L "Bu sunucu sihirbazla kurulmuş bir küme düğümü (ya da tanık): /opt/qubesight-node içinde 'qubesight-node' projesi çalışıyor. Düğümün install.sh'ı yoktur; bu paketin install.sh'ı onu güncellemez ve yanına ikinci bir kurulum açmak çatışma yaratır. Hiçbir şey değiştirilmedi. Düğümler kümeden güncellenir: Platform → Sistem ve küme → Küme." "This server is a cluster node (or witness) installed with the wizard: the 'qubesight-node' project runs in /opt/qubesight-node. A node has no install.sh; this package's install.sh does not update it, and a second installation next to it would conflict. Nothing was changed. Nodes are updated from the cluster: Platform → System and cluster → Cluster.")"
    fi
    return 0
  fi
  # (2) An existing installation: what does each infrastructure container run, and what would this package's compose file make of it.
  installed="$(env_get QUBESIGHT_VERSION)"; pkg=""; [ -f VERSION ] && pkg="$(tr -d '[:space:]' < VERSION)"
  if [ -n "$installed" ] && [ "$installed" != latest ] && [ -n "$pkg" ] && [ "$installed" != "$pkg" ] && [ "$(printf '%s\n%s\n' "$installed" "$pkg" | sort -V | tail -n 1)" = "$pkg" ]; then older=1; fi
  kept_env="$(env_get QS_INFRA_KEPT)"
  for svc in $QS_INFRA_SVCS; do
    # One-shot helpers hold no state, and their container only shows the image of their last run (Update infrastructure does not recreate them): data-init follows the
    # package, minio-init follows the MinIO server (below). Judging them by the old container reverted a finished Update infrastructure on a re-run (2.0.141 AWS proof).
    case "$svc" in data-init|minio-init) continue ;; esac
    raw="$(qs_compose_image_of "$svc")"; [ -n "$raw" ] || continue
    var="$(qs_img_var "$raw")"; def="$(qs_img_default "$raw")"
    run="$(qs_running_image "$svc")"
    if [ -z "$run" ]; then
      # No container: its running version cannot be read. A core service with data that an older installation made is not started on this package's image blindly.
      case "$svc" in redpanda|clickhouse|metadata-db)
        if [ "$older" = 1 ] && qs_infra_has_data "$svc"; then names="$names $svc"; fi ;;
      esac
      continue
    fi
    case "$run" in sha256:*|'') refuse="$refuse $svc(image id)"; continue ;; esac
    if [ -n "$var" ]; then # MinIO: .env names the image; the package's default is what the old script moved a product build to
      cfg="$(env_get "$var")"; cfg="${cfg:-$def}"
      if qs_minio_replaceable "$cfg"; then target="$def"; else target="$cfg"; fi
    else
      cfg="$raw"; target="$raw"
      pinned="$(printf '%s' "$kept_env" | tr ',' '\n' | awk -F'|' -v s="$svc" '$1 == s { print $2; exit }')"
      if [ -n "$pinned" ] && [ "$(qs_img_norm "$cfg")" = "$(qs_img_norm "$run")" ]; then target="$pinned"; fi   # compose is still pinned from an earlier run
    fi
    [ "$(qs_img_norm "$run")" != "$(qs_img_norm "$target")" ] || continue   # already on what the package names: nothing to keep
    pairs="$pairs $svc|$run|$target|$cfg"
    case "$svc" in minio|minio-init) QS_KEEP_MINIO=1 ;; *) kept_new="${kept_new:+$kept_new,}$svc|$target" ;; esac
  done
  for first in $pairs; do # the MinIO client helper is kept together with the MinIO server it talks to
    IFS='|' read -r svc run target cfg <<<"$first"
    if [ "$svc" = minio ] && [ -n "$(qs_compose_image_of minio-init)" ]; then pairs="$pairs minio-init|$run|$target|$(env_get MINIO_MC_IMAGE)"; break; fi
  done
  if [ -n "$names" ] || [ -n "$refuse" ]; then
    fail "$(L "Altyapı sürümü okunamadı, bu yüzden hiçbir şey değiştirilmedi:${names:+ veri var ama$names konteyneri yok (kurulu sürüm $installed, paket $pkg)}${refuse:+; imajı ad değil kimlik olan konteyner:$refuse}. Bu paketin docker-compose.yml dosyasıyla başlatılırsa altyapı yeni sürümle eski verinin üzerinde açılır. Önce kurulumu kurulu sürümün dosyalarıyla (örneğin $installed paketi) ayağa kaldırın, sonra bu komutu yeniden çalıştırın; ya da imzalı yamayı arayüzden uygulayın." "The infrastructure version could not be read, so nothing was changed:${names:+ data exists but there is no$names container (installed version $installed, package $pkg)}${refuse:+; a container whose image is an ID, not a name:$refuse}. Started with this package's docker-compose.yml the infrastructure would open on the new vendor version over the old data. First bring the installation up with the files of the installed version (for example the $installed package), then run this command again; or apply the signed patch in the web interface.")"
  fi
  [ -n "$pairs" ] || { [ -z "$kept_env" ] || env_force QS_INFRA_KEPT ""; return 0; }
  # (3) Keep: pin the compose file (all or nothing), keep the MinIO images of .env, record what the package would have moved to, say so in one line.
  tmp="$(mktemp "docker-compose.yml.XXXXXX")" || fail "$(L "docker-compose.yml için geçici dosya oluşturulamadı; hiçbir şey değiştirilmedi." "Could not create a temporary file for docker-compose.yml; nothing was changed.")"
  cat docker-compose.yml > "$tmp"
  for first in $pairs; do
    IFS='|' read -r svc run target cfg <<<"$first"
    case "$svc" in minio|minio-init) continue ;; esac
    [ "$(qs_img_norm "$cfg")" != "$(qs_img_norm "$run")" ] || continue   # already pinned by an earlier run
    qs_compose_pin "$tmp" "$svc" "$run" && [ "$(qs_compose_image_of "$svc" "$tmp")" = "$run" ] \
      || { rm -f "$tmp"; fail "$(L "$svc için docker-compose.yml'deki imaj satırı bulunamadı ya da değiştirilemedi (dosya bu paketin dosyası değil gibi görünüyor); hiçbir şey değiştirilmedi. İmzalı yamayı arayüzden uygulayın ve altyapıyı 'Altyapıyı güncelle' ile taşıyın." "The image line of $svc in docker-compose.yml was not found or could not be changed (the file does not look like this package's file); nothing was changed. Apply the signed patch in the web interface and move the infrastructure with 'Update infrastructure'.")"; }
    changed=1
  done
  if [ "$changed" = 1 ]; then
    cp -p docker-compose.yml "docker-compose.yml.qs-pkg" 2>/dev/null || true   # the package's own file, for support
    cat "$tmp" > docker-compose.yml
  fi
  rm -f "$tmp"
  for first in $pairs; do
    IFS='|' read -r svc run target cfg <<<"$first"
    case "$svc" in
      minio) env_force MINIO_IMAGE "$run" ;;
      minio-init) env_force MINIO_MC_IMAGE "$run" ;;
    esac
    QS_KEEP_SVCS="$QS_KEEP_SVCS $svc"
    knames="${knames:+$knames, }$svc ($(qs_img_norm "$run"))"
  done
  QS_KEEP_SVCS="${QS_KEEP_SVCS# }"
  [ "$kept_new" = "$kept_env" ] || env_force QS_INFRA_KEPT "$kept_new"
  info "$(L "Altyapı çalıştığı sürümlerde bırakıldı: $knames. Yalnızca uygulama ${pkg:-yeni sürüme} geçer; altyapıyı adım adım Platform → Ayarlar → Yama Yönetimi → Güncelle → Altyapıyı güncelle ekranından taşıyın (denetler, geri alabilir)." "Infrastructure kept on the versions it runs now: $knames. Only the application moves to ${pkg:-the new version}; move the infrastructure step by step in Platform → Settings → Patch Management → Update → Update infrastructure (it checks, and can roll back).")"
  qs "detail infra_kept $QS_KEEP_SVCS"
}
qs_infra_guard

# ---------------------------------------------------------------- --resize-clickhouse (2.0.140)
# The supported way to fix the ClickHouse limit on an existing node: the update service does not touch the infrastructure, the fix is an operator action
# (the "ClickHouse memory is much too low for the server" warning says so). Only ClickHouse is recreated; in a cluster the peers' health is checked first.
RESIZE_BAK=""
resize_restore_env() { [ -z "$RESIZE_BAK" ] || { mv -f "$RESIZE_BAK" "$ENV_FILE"; RESIZE_BAK=""; }; }
resize_fail() { resize_restore_env; fail "$*"; }
# ch_query SQL -> TSV from ClickHouse (with the container's own password; the password does not appear on the command line)
ch_query() { docker compose exec -T clickhouse sh -c 'clickhouse-client --password "$CLICKHOUSE_PASSWORD" --format TSV --query "$1"' sh "$1"; }
# Replica state (system.replicas; replicated tables only): table count, read-only, largest queue, a table with an inactive replica, replica count.
RS_TABLES=0; RS_READONLY=0; RS_QUEUE=0; RS_INACTIVE=0; RS_TOTAL=0
ch_replica_state() {
  local out
  out="$(ch_query "SELECT count(), countIf(is_readonly), max(queue_size), countIf(active_replicas < total_replicas), max(total_replicas) FROM system.replicas")" || return 1
  read -r RS_TABLES RS_READONLY RS_QUEUE RS_INACTIVE RS_TOTAL <<<"$out"
  for v in "$RS_TABLES" "$RS_READONLY" "$RS_QUEUE" "$RS_INACTIVE" "$RS_TOTAL"; do
    case "$v" in ''|*[!0-9]*) return 1 ;; esac
  done
}
# Whether the peer replicas are ACTUALLY responding right now (2.0.140): active_replicas in system.replicas looks at the Keeper session; if a peer stopped seconds ago it
# looks "active" until its session (ClickHouse 24.3 cluster setting: 30 s; the same on a crash/kill) expires. Therefore the peers' inter-replica port is probed directly.
# The peer addresses are read from the replica records in Keeper (the "host" node): remote_servers may not be defined in the cluster (clusterAllReplicas cannot be relied on) and
# the inter-replica port is already open between peers in a working cluster (native 9000 does not have to be open). On the http port a GET /ping response is expected
# (a hung/frozen process only accepts the connection, it does not respond); on https (a TLS cluster) a real TLS GET /ping answer is required too (CH_PEER_PROBE).
RS_PEERS=""; PEER_WHY=""; PEER_DOWN=""
ch_peer_list() {
  local row zp self
  row="$(ch_query "SELECT concat(zookeeper_path, '/replicas'), replica_name FROM system.replicas WHERE total_replicas > 1 LIMIT 1")" || return 1
  zp="${row%%$'\t'*}"; self="${row#*$'\t'}"
  [ -n "$zp" ] && [ -n "$self" ] && [ "$zp$self" != "$row" ] || return 1
  case "$zp$self" in *\'*|*\\*) return 1 ;; esac
  RS_PEERS="$(ch_query "SELECT extract(value, 'host: ([^\\n]+)'), extract(value, '\\nport: ([0-9]+)'), extract(value, 'scheme: ([a-z]+)') FROM system.zookeeper WHERE name = 'host' AND path != '$zp/$self' AND path IN (SELECT concat('$zp/', name) FROM system.zookeeper WHERE path = '$zp')")" || return 1
  [ -n "$RS_PEERS" ]
}
# Probe script run inside the container as: bash -c "$CH_PEER_PROBE" HOST PORT SCHEME. Exit 0 only if the peer produces an HTTP response (any status):
# http uses a raw GET /ping over /dev/tcp; https uses curl (or wget) so the TLS handshake AND an HTTP answer are required (a frozen process still accepts the TCP
# connection and completes nothing else). Neither tool available on https -> not alive (refuse rather than guess).
CH_PEER_PROBE='if [ "$2" = https ]; then
  if command -v curl >/dev/null 2>&1; then c="$(curl -sk -m 3 -o /dev/null -w "%{http_code}" "https://$0:$1/ping")" || exit 1; [ "$c" != 000 ] && [ -n "$c" ] && exit 0; exit 1
  elif command -v wget >/dev/null 2>&1; then wget -S -O /dev/null -T 3 -t 1 --no-check-certificate "https://$0:$1/ping" 2>&1 | grep -q "HTTP/" && exit 0; exit 1
  fi
  exit 1
fi
exec 3<>"/dev/tcp/$0/$1" || exit 1; printf "GET /ping HTTP/1.0\r\n\r\n" >&3 && read -r l <&3 && case "$l" in HTTP/*) exit 0 ;; esac; exit 1'
ch_peer_alive() { # HOST PORT SCHEME
  docker compose exec -T clickhouse timeout 4 bash -c "$CH_PEER_PROBE" "$1" "$2" "${3:-http}" >/dev/null 2>&1
}
# 0 if at least one OTHER replica is responding right now. Otherwise 1; PEER_WHY=unreadable (addresses could not be read: cannot be verified) | down (none responds, the PEER_DOWN list).
ch_peers_answer() {
  local h p sch alive=0
  PEER_WHY=""; PEER_DOWN=""
  ch_peer_list || { PEER_WHY=unreadable; return 1; }
  while IFS=$'\t ' read -r h p sch; do
    [ -n "$h$p" ] || continue
    case "$p" in ''|*[!0-9]*) PEER_WHY=unreadable; return 1 ;; esac
    if ch_peer_alive "$h" "$p" "$sch"; then alive=$((alive + 1)); else PEER_DOWN="$PEER_DOWN $h:$p"; fi
  done <<<"$RS_PEERS"
  [ "$alive" -ge 1 ] && return 0
  PEER_WHY=down; return 1
}
ch_replicas_healthy() { [ "$RS_READONLY" = 0 ] && [ "$RS_QUEUE" = 0 ] && [ "$RS_INACTIVE" = 0 ]; }
ch_is_cluster() { [ "$RS_TABLES" -gt 0 ] && [ "$RS_TOTAL" -gt 1 ]; }
# Has the 2.0.140 package been extracted into this directory: the compose file uses the wrapper and the file is in place
ch_wrapper_files() { [ -f docker-compose.yml ] && grep -q 'qs-clickhouse-start.sh' docker-compose.yml && [ -f pipeline/clickhouse/qs-start.sh ]; }
# Memory value (4G, 4096M) -> bytes; empty if not understood
mem_to_bytes() {
  local n="${1%[GgMm]}"
  case "$n" in ''|*[!0-9]*) return 0 ;; esac
  case "$1" in *[Gg]) echo $((n * 1073741824)) ;; *[Mm]) echo $((n * 1048576)) ;; esac
}
resize_clickhouse() {
  local cid lim want_mem want_cpu want_bytes want_nano have_mem have_cpu need=0 wrapper_new=0 why waited=0 step="${QS_RESIZE_STEP:-5}" limit_wait="${QS_RESIZE_PEER_WAIT:-60}"   # the last two are for tests only
  [ -f "$ENV_FILE" ] || fail "$(L "--resize-clickhouse çalışan bir kurulum içindir: .env yok. Yeni kurulum için ./install.sh çalıştırın." "--resize-clickhouse is for a running installation: .env is missing. For a new installation run ./install.sh.")"
  [ -z "$EXPECTED_TPS" ] || fail "$(L "--resize-clickhouse ile --expected-tps birlikte kullanılamaz (kapasite hedefi boyutlandırmayı kurulum adımında belirler)." "--resize-clickhouse cannot be used together with --expected-tps (the capacity target sets the sizing during the installation step).")"
  ENV_CREATED=0
  cid="$(docker compose ps -q clickhouse 2>/dev/null || true)"
  [ -n "$cid" ] || fail "$(L "ClickHouse konteyneri bu kurulumda çalışmıyor (docker compose ps clickhouse boş): önce servisleri başlatın. Dış ClickHouse kullanan kurulumda sınır sizin sunucunuzdadır." "The ClickHouse container is not running in this installation (docker compose ps clickhouse is empty): start the services first. With an installation that uses an external ClickHouse the limit is on your own server.")"
  have_mem="$(env_get CLICKHOUSE_MEMORY)"; have_cpu="$(env_get CLICKHOUSE_CPUS)"
  RESIZE_BAK="$ENV_FILE.qs-resize-bak"
  cp -p "$ENV_FILE" "$RESIZE_BAK"
  ch_size_memory
  ch_size_cpus
  want_mem="$(env_get CLICKHOUSE_MEMORY)"; want_cpu="$(env_get CLICKHOUSE_CPUS)"
  [ "$want_mem" = "$have_mem" ] && [ "$want_cpu" = "$have_cpu" ] || need=1
  # If the running container's limit differs from the one in .env (e.g. .env was changed by hand, the container was not recreated) bring it to the one in .env.
  lim="$(docker inspect --format '{{.HostConfig.Memory}} {{.HostConfig.NanoCpus}}' "$cid" 2>/dev/null || true)"
  want_bytes="$(mem_to_bytes "${want_mem:-4G}")"
  want_nano="$(awk -v c="${want_cpu:-2.0}" 'BEGIN { printf "%d", c * 1000000000 }')"
  if [ -n "$lim" ] && [ -n "$want_bytes" ]; then
    case "$lim" in "$want_bytes $want_nano") ;; *[!0-9\ ]*) ;; *) need=1 ;; esac
  fi
  # Start wrapper (2.0.140, pipeline/clickhouse/qs-start.sh): ClickHouse 24.3 cannot see the container limit on Docker 29 / cgroup v2; the wrapper
  # writes an explicit memory ceiling from the limit. If the package has been extracted (the compose + wrapper file exist) but the running container was installed without it, it is recreated.
  if ch_wrapper_files; then
    case "$(docker inspect --format '{{json .Config.Entrypoint}}' "$cid" 2>/dev/null || true)" in
      *qs-clickhouse-start.sh*) ;;
      *) need=1; wrapper_new=1 ;;
    esac
  else
    warn "$(L "Bu dizinde 2.0.140 compose dosyası ya da pipeline/clickhouse/qs-start.sh yok: ClickHouse'un bellek tavanı konteyner sınırına bağlanamaz. 2.0.140 paketini bu kurulum dizinine açıp komutu yeniden çalıştırın." "This directory has no 2.0.140 compose file or pipeline/clickhouse/qs-start.sh: ClickHouse's memory ceiling cannot be tied to the container limit. Unpack the 2.0.140 package into this installation directory and run the command again.")"
  fi
  if [ "$need" = 0 ]; then
    if [ "$(env_get CLICKHOUSE_LIMITS_AUTO)" = 0 ]; then why="$(L "CLICKHOUSE_LIMITS_AUTO=0 ile sabitlenmiş" "pinned with CLICKHOUSE_LIMITS_AUTO=0")"
    elif [ -n "$(env_get EXPECTED_TPS)" ]; then why="$(L "kapasite hedefi (EXPECTED_TPS) var: sınırları boyutlandırma belirledi" "there is a capacity target (EXPECTED_TPS): the sizing set the limits")"
    elif [ "${want_mem:-4G}" = "$(ch_rule_memory)" ] && [ "${want_cpu:-2.0}" = "$(ch_rule_cpus)" ]; then why="$(L "kuralın bu makine için verdiği değer: zaten doğru, yapılacak bir şey yok" "the value the rule gives for this machine: already correct, nothing to do")"
    elif ! chlimit_is_default "$want_mem" "$want_cpu"; then why="$(L "elle ayarlanmış değer" "manually set value")"
    else why="$(L "makineye göre zaten uygun" "already suitable for the machine")"; fi
    resize_restore_env
    info "$(L "ClickHouse sınırı değişmedi (CLICKHOUSE_MEMORY=${want_mem:-4G}, CLICKHOUSE_CPUS=${want_cpu:-2.0}; $why). Hiçbir konteyner yeniden oluşturulmadı." "The ClickHouse limit did not change (CLICKHOUSE_MEMORY=${want_mem:-4G}, CLICKHOUSE_CPUS=${want_cpu:-2.0}; $why). No container was recreated.")"
    info "$(L "Başka bir değer isterseniz .env'de CLICKHOUSE_MEMORY / CLICKHOUSE_CPUS'u değiştirip bu komutu yeniden çalıştırın." "If you want a different value, change CLICKHOUSE_MEMORY / CLICKHOUSE_CPUS in .env and run this command again.")"
    qs "result mode=resize_clickhouse changed=0"
    exit 0
  fi
  # Safety: stopping this node's ClickHouse while another replica in the cluster is not healthy endangers replication. The queue may fill and drain briefly: wait.
  ch_replica_state || resize_fail "$(L "ClickHouse'tan kopya durumu okunamadı (system.replicas): ClickHouse yanıt vermiyor ya da parola uyuşmuyor. Hiçbir şey değiştirilmedi." "Could not read the replica state from ClickHouse (system.replicas): ClickHouse is not answering or the password does not match. Nothing was changed.")"
  if ch_is_cluster; then
    info "$(L "Küme algılandı ($RS_TOTAL kopya, $RS_TABLES çoğaltılan tablo): bu komutu düğümlerde BİRER BİRER çalıştırın; sonrakine bu düğümün kopyası eşitlendikten sonra geçin." "Cluster detected ($RS_TOTAL replicas, $RS_TABLES replicated tables): run this command on the nodes ONE BY ONE; move on to the next only after this node's replica has caught up.")"
    while ! ch_replicas_healthy && [ "$waited" -lt "$limit_wait" ]; do
      sleep "$step"; waited=$((waited + step))
      ch_replica_state || break
    done
    ch_replicas_healthy || resize_fail "$(L "Diğer kopya sağlıklı değil, ClickHouse yeniden oluşturulmadı ve .env eski haline getirildi: etkin olmayan kopyası olan tablo $RS_INACTIVE, salt okunur $RS_READONLY, replikasyon kuyruğu $RS_QUEUE. Diğer düğümün ClickHouse'unu düzeltin (Sistem ve Küme → Durum), kuyruk boşalınca yeniden çalıştırın." "The other replica is not healthy, ClickHouse was not recreated and .env was restored: tables with an inactive replica $RS_INACTIVE, read-only $RS_READONLY, replication queue $RS_QUEUE. Fix the other node's ClickHouse (System and Cluster → Status) and run again once the queue has drained.")"
    ch_peers_answer || {
      if [ "$PEER_WHY" = unreadable ]; then
        resize_fail "$(L "Eş kopyaların adresi okunamadı (Keeper'daki kopya kayıtları), bu yüzden başka bir kopyanın şu an çalıştığı doğrulanamadı: ClickHouse yeniden oluşturulmadı ve .env eski haline getirildi. Diğer düğümün ClickHouse'unun çalıştığını Sistem ve Küme → Durum'dan görüp Keeper'ın yanıt verdiğini denetleyin, yeniden çalıştırın. / Could not read the peer replicas' addresses from Keeper, so it could not be verified that another replica is running right now: ClickHouse was not recreated and .env was restored. Check that the other node's ClickHouse is up and Keeper answers, then run again." "Could not read the peer replicas' addresses from Keeper, so it could not be verified that another replica is running right now: ClickHouse was not recreated and .env was restored. Check that the other node's ClickHouse is up and Keeper answers, then run again.")"
      fi
      resize_fail "$(L "Çalışan başka kopya yok: eş(ler)${PEER_DOWN} yanıt vermiyor (Keeper henüz 'etkin' diyor olabilir: oturumu birkaç on saniye sonra düşer). Bu düğümün ClickHouse'unu şimdi yeniden oluşturmak kümede ClickHouse'u tümden kapatırdı; ClickHouse yeniden oluşturulmadı ve .env eski haline getirildi. Diğer düğümün ClickHouse'unu başlatın, yanıt verdiğinde yeniden çalıştırın. / No other replica is answering: peer(s)${PEER_DOWN} did not respond (Keeper may still list it as active until its session times out). Recreating this node's ClickHouse now would take ClickHouse down cluster-wide, so nothing was recreated and .env was restored. Start the other node's ClickHouse and run again once it answers." "No other replica is answering: peer(s)${PEER_DOWN} did not respond (Keeper may still list it as active until its session times out). Recreating this node's ClickHouse now would take ClickHouse down cluster-wide, so nothing was recreated and .env was restored. Start the other node's ClickHouse and run again once it answers.")"
    }
  fi
  [ "$wrapper_new" = 0 ] || info "$(L "ClickHouse başlatma sarmalayıcısı (bellek tavanı konteyner sınırından yazılır) bu konteynerde yok: yeni compose dosyasıyla yeniden oluşturulacak." "The ClickHouse start wrapper (the memory ceiling is written from the container limit) is not in this container: it will be recreated with the new compose file.")"
  info "$(L "ClickHouse sınırı: CLICKHOUSE_MEMORY ${have_mem:-4G} → ${want_mem:-4G}, CLICKHOUSE_CPUS ${have_cpu:-2.0} → ${want_cpu:-2.0}. Yalnız ClickHouse yeniden oluşturuluyor (yaklaşık bir dakika; Vector tamponlar, veri dizini korunur)." "ClickHouse limit: CLICKHOUSE_MEMORY ${have_mem:-4G} → ${want_mem:-4G}, CLICKHOUSE_CPUS ${have_cpu:-2.0} → ${want_cpu:-2.0}. Only ClickHouse is being recreated (about a minute; Vector buffers, the data directory is kept).")"
  if ! docker compose up -d --no-deps --force-recreate clickhouse; then
    resize_fail "$(L "ClickHouse yeniden oluşturulamadı (docker compose up). .env eski haline getirildi; çalışan konteyner değişmediyse sınır da değişmedi: docker compose ps clickhouse" "Could not recreate ClickHouse (docker compose up). .env was restored; if the running container did not change, the limit did not change either: docker compose ps clickhouse")"
  fi
  waited=0
  until ch_query "SELECT 1" >/dev/null 2>&1; do
    sleep "$step"; waited=$((waited + step))
    [ "$waited" -lt 240 ] || fail "$(L "ClickHouse yeniden oluşturuldu ama 4 dakikada yanıt vermedi. Bakın: docker compose logs --tail=80 clickhouse. .env yeni değerlerde kaldı (CLICKHOUSE_MEMORY=$want_mem)." "ClickHouse was recreated but did not answer within 4 minutes. See: docker compose logs --tail=80 clickhouse. .env stays at the new values (CLICKHOUSE_MEMORY=$want_mem).")"
  done
  RESIZE_BAK=""; rm -f "$ENV_FILE.qs-resize-bak"
  info "$(L "ClickHouse yeni sınırla çalışıyor (CLICKHOUSE_MEMORY=$want_mem, CLICKHOUSE_CPUS=$want_cpu)." "ClickHouse is running with the new limit (CLICKHOUSE_MEMORY=$want_mem, CLICKHOUSE_CPUS=$want_cpu).")"
  # Wait for this node's replica to sync: only after that does it move on to the next node.
  if ch_replica_state && ch_is_cluster; then
    waited=0
    while ! ch_replicas_healthy && [ "$waited" -lt "$WAIT_TIMEOUT" ]; do
      sleep "$step"; waited=$((waited + step)); ch_replica_state || true
    done
    ch_replicas_healthy || fail "$(L "ClickHouse yeniden oluşturuldu ama kopya henüz eşitlenmedi (etkin olmayan $RS_INACTIVE, salt okunur $RS_READONLY, kuyruk $RS_QUEUE). SONRAKİ DÜĞÜME GEÇMEYİN: kuyruk boşalana kadar bekleyin (Sistem ve Küme → Durum)." "ClickHouse was recreated but the replica has not caught up yet (inactive $RS_INACTIVE, read-only $RS_READONLY, queue $RS_QUEUE). DO NOT MOVE TO THE NEXT NODE: wait until the queue has drained (System and Cluster → Status).")"
    info "$(L "Kopya eşitlendi (kuyruk 0). Sıradaki düğüme geçebilirsiniz." "The replica caught up (queue 0). You can move on to the next node.")"
  fi
  qs "result mode=resize_clickhouse changed=1"
  exit 0
}
# ch_rule_memory / ch_rule_cpus: what the rule gives for THIS host, printed (nothing is written). Same arithmetic as ch_size_memory / ch_size_cpus;
# used to tell "already at the rule's value" (done) from a really hand-tuned value. cpus prints nothing when the core count cannot be read.
ch_rule_memory() {
  local hm gib
  hm="$(docker info --format '{{.MemTotal}}' 2>/dev/null || docker info --format '{{.Host.MemTotal}}' 2>/dev/null || echo 0)"
  case "$hm" in ''|*[!0-9]*) hm=0 ;; esac
  gib=$((hm / 1073741824 / 4))
  [ "$gib" -le 16 ] || gib=16
  if [ "$gib" -gt 4 ]; then echo "${gib}G"; else echo 4G; fi
}
ch_rule_cpus() {
  local n c
  n="$(docker info --format '{{.NCPU}}' 2>/dev/null || docker info --format '{{.Host.CPUs}}' 2>/dev/null || true)"
  case "$n" in ''|*[!0-9]*) return 0 ;; esac
  [ "$n" -gt 0 ] || return 0
  c=$((n - 2)); [ "$c" -ge 2 ] || c=2; [ "$c" -le "$n" ] || c="$n"
  echo "${c}.0"
}
# chlimit_is_default MEM CPU: are both the template default (only to state the "unchanged" reason)
chlimit_is_default() { [ "${1:-4G}" = 4G ] && [ "${2:-2.0}" = 2.0 ]; }
if [ "$RESIZE_CH" = 1 ]; then resize_clickhouse; fi

# ---------------------------------------------------------------- --update-assistant (2.0.141)
# The assistant service's start script lives in the compose file on the host. A patch replaces images only and, on a patch-managed installation, this script does not recreate
# running services, so an installation made with 2.0.140 or earlier keeps the OLD script: llama-server on the legacy model file, no model.gguf, no watching of .model-generation.
# A model uploaded in Settings -> Assistant would be stored and never loaded; the screen refuses it and names this command. Only the assistant is recreated here, from the
# compose file in this directory (the 2.0.141 package's); the new script reads the same volume, key and .env limits, so the earlier model keeps answering (adopted as model.gguf).
# Start script generations: 1 = 2.0.140, 2 = model.gguf + .model-generation, 3 = also the context size (.assistant-context) and the memory limit in the state line, 4 = also the death record and the step-down of the applied context after repeated kills (.assistant-deaths). A service on generation 2 or 3
# works (model handling, 4096 context) but is brought to 4 here as well, so the context size set in Settings -> Assistant takes effect and an out-of-memory kill steps the context down.
assistant_script_current() { # CONTAINER -> does the running container's start script have the death record (generation 4)
  case "$(docker inspect --format '{{json .Config.Cmd}}' "$1" 2>/dev/null || true)" in *.assistant-deaths*) return 0 ;; esac
  return 1
}
update_assistant() {
  local cid st="" waited=0 step="${QS_UPDATE_ASSISTANT_STEP:-3}" limit="${QS_UPDATE_ASSISTANT_WAIT:-120}"   # the last two are for tests only
  [ -f "$ENV_FILE" ] || fail "$(L "--update-assistant çalışan bir kurulum içindir: .env yok. Yeni kurulum için ./install.sh çalıştırın." "--update-assistant is for a running installation: .env is missing. For a new installation run ./install.sh.")"
  [ -f docker-compose.yml ] && grep -q "\.assistant-deaths" docker-compose.yml || fail "$(L "Bu dizindeki docker-compose.yml 2.0.141'in asistan başlatma betiğini içermiyor. Önce 2.0.141 kurulum dosyalarını (paketi) bu dizine koyun (veri ve ayarlar kalır), sonra komutu yeniden çalıştırın." "The docker-compose.yml in this directory does not have the 2.0.141 assistant start script. Put the 2.0.141 install files (the package) in this directory first (data and settings stay), then run the command again.")"
  case ",$(env_get COMPOSE_PROFILES)," in *,assistant,*) ;; *) fail "$(L "Asistan bu kurulumda açık değil (COMPOSE_PROFILES içinde assistant yok). Açmak için: ./install.sh --with-assistant" "The assistant is not turned on in this installation (assistant is not in COMPOSE_PROFILES). To turn it on: ./install.sh --with-assistant")" ;; esac
  ENV_CREATED=0
  cid="$(docker compose ps -q assistant 2>/dev/null || true)"
  if [ -n "$cid" ] && assistant_script_current "$cid"; then
    info "$(L "Asistan zaten yeni başlatma betiğiyle çalışıyor; hiçbir konteyner yeniden oluşturulmadı." "The assistant already runs the new start script; no container was recreated.")"
    qs "result mode=update_assistant changed=0"
    exit 0
  fi
  info "$(L "Yalnız asistan servisi yeni başlatma betiğiyle yeniden oluşturuluyor (yaklaşık bir dakika; veri, ayarlar ve diğer konteynerler değişmez, önceki model aynen yanıt vermeyi sürdürür)." "Only the assistant service is being recreated with the new start script (about a minute; data, settings and the other containers do not change, the earlier model keeps answering).")"
  docker compose up -d --no-deps --force-recreate assistant || fail "$(L "Asistan yeniden oluşturulamadı (docker compose up). Hiçbir başka servise dokunulmadı: docker compose ps assistant" "Could not recreate the assistant (docker compose up). No other service was touched: docker compose ps assistant")"
  # The new script writes "wrapper=4" into the state file as soon as it starts (before the model loads); that is what the control plane reads.
  while [ "$waited" -lt "$limit" ]; do
    st="$(docker compose exec -T assistant cat /var/lib/qubesight/models/.assistant-node 2>/dev/null || true)"
    case "$st" in *wrapper=4*) break ;; esac
    sleep "$step"; waited=$((waited + (step > 0 ? step : 1)))
  done
  case "$st" in *wrapper=4*) ;; *) fail "$(L "Asistan yeniden oluşturuldu ama yeni betiğin durum satırı $limit sn içinde görünmedi. Bakın: docker compose logs --tail=80 assistant" "The assistant was recreated but the new script's state line did not appear within $limit s. See: docker compose logs --tail=80 assistant")" ;; esac
  info "$(L "Asistan yeni başlatma betiğiyle çalışıyor. Ayarlar → Asistan'dan modeli yükleyebilirsiniz (model yükleme artık açık)." "The assistant runs the new start script. You can now load a model from Settings → Assistant (model upload is available).")"
  qs "result mode=update_assistant changed=1"
  exit 0
}
if [ "$UPDATE_ASSISTANT" = 1 ]; then update_assistant; fi

# Podman CNI -> netavark (new server): the podman of Oracle Linux/RHEL 8 comes with the CNI network stack. CNI has no name resolution on internal networks
# (the override networks below stop being "internal"), name resolution is split in a container on several networks (each network's dnsmasq knows only its own
# network; musl/glibc tools accept the first "no such name") and an iptables fix is needed for a published port across networks. netavark +
# aardvark-dns needs none of these. If there is no container on the server the switch is free: the packages are installed, network_backend = "netavark"
# is written to containers.conf.d; images and volumes are preserved ("podman system reset" is not needed). Lab, 12 November: on Rocky 8.10 + podman
# 4.9.4 after the switch without a reset, musl getent 60/60 in a container on three networks, internal networks isolated. Cases that do not switch (the CNI path continues):
# another container exists (their networks would be lost), not root, the package could not be installed, the server has no name server (aardvark-dns asks the host's
# name servers for external names; without one the update channel, cloud sources and SMTP names would not resolve - on CNI podman added 8.8.8.8)
# or QUBESIGHT_PODMAN_KEEP_CNI=1.
PODMAN_NETAVARK_DROPIN=/etc/containers/containers.conf.d/50-qubesight-netavark.conf
podman_switch_netavark() {
  [ "$(docker info --format '{{.Host.NetworkBackend}}' 2>/dev/null || true)" = cni ] || return 0
  have podman || return 0
  local why="" pm=""
  if [ "${QUBESIGHT_PODMAN_KEEP_CNI:-0}" = 1 ]; then why="QUBESIGHT_PODMAN_KEEP_CNI=1"
  elif [ "$(id -u)" != 0 ]; then why="$(L "root değil" "not root")"
  elif [ -n "$(podman ps -aq 2>/dev/null)" ]; then why="$(L "sunucuda konteyner var (geçiş onların ağlarını bozar; bakım penceresinde elle: docs/INSTALL.md)" "there are containers on the server (the switch would break their networks; do it by hand in a maintenance window: docs/INSTALL.md)")"
  elif ! grep -q '^[[:space:]]*nameserver' /etc/resolv.conf 2>/dev/null; then why="$(L "sunucuda ad sunucusu yok (/etc/resolv.conf); netavark'ta konteynerler dış adları ana makinenin ad sunucularına sorar" "the server has no name server (/etc/resolv.conf); with netavark the containers ask the host's name servers for external names")"
  fi
  if [ -n "$why" ]; then
    warn "$(L "Podman CNI ağ altyapısı netavark'a geçirilmedi: $why. Kurulum CNI düzeltmeleriyle sürer." "The Podman CNI network backend was not switched to netavark: $why. The installation continues with the CNI fixes.")"
    return 0
  fi
  if ! { [ -x /usr/libexec/podman/netavark ] || [ -x /usr/lib/podman/netavark ] || have netavark; }; then
    if have dnf; then pm="dnf -y -q install netavark aardvark-dns"
    elif have yum; then pm="yum -y -q install netavark aardvark-dns"
    elif have apt-get; then pm="apt-get install -y -qq netavark aardvark-dns"
    fi
    info "$(L "Podman CNI algılandı; yeni sunucu: netavark + aardvark-dns kuruluyor…" "Podman CNI detected; new server: installing netavark + aardvark-dns…")"
    # shellcheck disable=SC2086
    if [ -z "$pm" ] || ! $pm >/dev/null 2>&1; then
      warn "$(L "Podman CNI ağ altyapısı netavark'a geçirilmedi: netavark/aardvark-dns paketleri kurulamadı (paket deposuna erişim?). Kurulum CNI düzeltmeleriyle sürer; paketleri kurup bu betiği yeniden çalıştırın." "The Podman CNI network backend was not switched to netavark: the netavark/aardvark-dns packages could not be installed (can the package repository be reached?). The installation continues with the CNI fixes; install the packages and run this script again.")"
      return 0
    fi
  fi
  mkdir -p "$(dirname "$PODMAN_NETAVARK_DROPIN")" &&
    printf "$(L '# qubesight:netavark — install.sh yazdı (yeni sunucu, CNI yerine netavark). Ayrıntı: docs/INSTALL.md, "Podman CNI and name resolution".\n[network]\nnetwork_backend = "netavark"\n' '# qubesight:netavark — written by install.sh (new server, netavark instead of CNI). Details: docs/INSTALL.md, "Podman CNI and name resolution".\n[network]\nnetwork_backend = "netavark"\n')" \
      > "$PODMAN_NETAVARK_DROPIN" || { warn "$(L "Podman: $PODMAN_NETAVARK_DROPIN yazılamadı; CNI ile sürülüyor." "Podman: could not write $PODMAN_NETAVARK_DROPIN; continuing with CNI.")"; return 0; }
  # Compose connects to podman's API service (podman.socket); the service reads the setting at start-up.
  if have systemctl; then systemctl try-restart podman.service >/dev/null 2>&1 || true; fi
  if [ "$(docker info --format '{{.Host.NetworkBackend}}' 2>/dev/null || true)" = netavark ]; then
    info "$(L "Podman ağ altyapısı netavark'a geçirildi (iç ağlar yalıtık, servis adları her ağda tutarlı çözülür)." "The Podman network backend was switched to netavark (internal networks are isolated, service names resolve consistently on every network).")"
  else
    rm -f "$PODMAN_NETAVARK_DROPIN"
    if have systemctl; then systemctl try-restart podman.service >/dev/null 2>&1 || true; fi
    warn "$(L "Podman netavark'a geçmedi (podman info hâlâ CNI diyor); ayar geri alındı, kurulum CNI düzeltmeleriyle sürer." "Podman did not switch to netavark (podman info still says CNI); the setting was rolled back, the installation continues with the CNI fixes.")"
  fi
}
podman_switch_netavark

# Installation state file (.qs-install-state): a small record that remains even if .env is deleted (uninstall.sh --keep-data). install.sh writes here that it enabled the boot service
# itself, uninstall.sh --keep-data writes the location of the preserved data; a full removal reads both and deletes the file.
QS_STATE_FILE=".qs-install-state"
state_get() { [ -f "$QS_STATE_FILE" ] && grep -E "^$1=" "$QS_STATE_FILE" | tail -1 | cut -d= -f2- || true; }
state_set() { # state_set KEY VALUE (replaced if present)
  local tmp="$QS_STATE_FILE.tmp.$$"
  { [ -f "$QS_STATE_FILE" ] && grep -vE "^$1=" "$QS_STATE_FILE" || true; printf '%s=%s\n' "$1" "$2"; } > "$tmp" && chmod 600 "$tmp" && mv "$tmp" "$QS_STATE_FILE"
}

# Restart at boot on Podman (2.0.138 EC2 P1): on Docker, dockerd starts "restart: unless-stopped" containers itself at boot;
# on Podman there is no daemon, podman-restart.service does the same job and it comes disabled in distributions. If disabled, after the server restarts
# QubeSight stays down. Mode: root (rootful) podman - the mode the installation supports (data directory, SELinux labels, systemd settings need root):
# the system service is enabled and this is written to the state file the installation makes (uninstall.sh leaves the service as it finds it: it only turns off what the installation
# turned on). Rootless podman is not supported: what to do for the user service and linger is written. On Docker nothing is done.
engine_is_podman() {
  [ -n "$(docker info --format '{{.Host.NetworkBackend}}' 2>/dev/null || true)" ] && return 0
  docker --version 2>/dev/null | grep -qi podman
}
PODMAN_BOOT_STATE=""   # for the summary: enabled-now | already | rootless | no-systemd | no-unit | failed | "" (Docker)
podman_boot_autostart() {
  engine_is_podman || return 0
  if [ "$(docker info --format '{{.Host.Security.Rootless}}' 2>/dev/null || true)" = true ]; then
    PODMAN_BOOT_STATE=rootless
    warn "$(L "Podman rootless (root olmayan kullanıcı) kipinde: kurulum açılış servisini etkinleştirmez. Sunucu yeniden başlayınca QubeSight'ın kendiliğinden açılması için bu kullanıcıyla: systemctl --user enable podman-restart.service && sudo loginctl enable-linger $(id -un). Desteklenen kip root (sudo ./install.sh)." "Podman is in rootless (non-root user) mode: the installation does not enable the boot service. So that QubeSight starts by itself when the server restarts, run this as that user: systemctl --user enable podman-restart.service && sudo loginctl enable-linger $(id -un). The supported mode is root (sudo ./install.sh).")"
    return 0
  fi
  if ! have systemctl; then
    PODMAN_BOOT_STATE=no-systemd
    warn "$(L "Podman: systemd yok; sunucu yeniden başlayınca konteynerler kendiliğinden açılmaz (açılışta 'podman start --all --filter restart-policy=unless-stopped' çalıştırın)." "Podman: no systemd; containers do not start by themselves when the server restarts (run 'podman start --all --filter restart-policy=unless-stopped' at boot).")"
    return 0
  fi
  if ! systemctl cat podman-restart.service >/dev/null 2>&1; then
    PODMAN_BOOT_STATE=no-unit
    warn "$(L "Podman: podman-restart.service yok (podman sürümü eski?); sanal IP ve kasa gibi 'always' konteynerler sunucu yeniden başlayınca kendiliğinden açılmaz (podman'ı güncelleyin). Ürün konteynerlerini qubesight-podman-start birimi başlatır (aşağıya bakın)." "Podman: podman-restart.service is missing (old podman version?); 'always' containers such as the virtual IP and the vault do not start by themselves when the server restarts (update podman). The product containers are started by the qubesight-podman-start unit (see below).")"
    return 0
  fi
  if systemctl is-enabled --quiet podman-restart.service 2>/dev/null; then
    PODMAN_BOOT_STATE=already
    info "$(L "Podman: podman-restart.service zaten etkin; sunucu yeniden başlayınca QubeSight kendiliğinden açılır." "Podman: podman-restart.service is already enabled; QubeSight starts by itself when the server restarts.")"
    return 0
  fi
  if systemctl enable podman-restart.service >/dev/null 2>&1; then
    PODMAN_BOOT_STATE=enabled-now
    state_set QS_PODMAN_RESTART_ENABLED_BY_INSTALLER 1
    info "$(L "Podman: podman-restart.service etkinleştirildi; sunucu yeniden başlayınca QubeSight kendiliğinden açılır (uninstall.sh bunu geri alır)." "Podman: podman-restart.service was enabled; QubeSight starts by itself when the server restarts (uninstall.sh reverses this).")"
  else
    PODMAN_BOOT_STATE=failed
    warn "$(L "Podman: podman-restart.service etkinleştirilemedi (root değil?); sunucu yeniden başlayınca QubeSight kapalı kalır. Elle: sudo systemctl enable podman-restart.service" "Podman: could not enable podman-restart.service (not root?); QubeSight stays down when the server restarts. By hand: sudo systemctl enable podman-restart.service")"
  fi
}
podman_boot_autostart

# Starting the product containers at boot on Podman (2.0.141). The distribution's podman-restart.service only starts those whose restart policy is "always"
# (podman 5.8+: should-start-on-boot); the product containers are "restart: unless-stopped", so after a power cut 14 containers
# stayed "Created" (lab, 14 December). This function writes the product's own systemd template unit (qubesight-podman-start@<compose-project>.service): at boot
# it starts that project's "unless-stopped"/"always" containers (other projects are not touched), then, if present, puts the CNI hairpin rules ABOVE the containers'
# rules again. podman-restart.service is still enabled (the virtual IP and vault containers are "always"); the two units may start the same container
# ('podman start' is harmless on a running container) and this unit is ordered AFTER it. Note: the "a manually stopped container stays stopped
# at boot" knowledge of Docker's "unless-stopped" is not kept in Podman; services stopped with 'docker compose stop' come up again on reboot (permanent stop: 'docker compose down'
# or 'systemctl disable qubesight-podman-start@<project>'). Nothing is done on Docker, on rootless podman or on a server without systemd.
PODMAN_START_STATE=""   # for the summary: ok | failed | "" (Docker, rootless, no systemd)
PODMAN_START_PROJECT=""
podman_start_unit_install() {
  engine_is_podman || return 0
  [ "$(docker info --format '{{.Host.Security.Rootless}}' 2>/dev/null || true)" != true ] || return 0   # rootless: podman_boot_autostart warned
  have systemctl || return 0
  local proj
  proj="$(printf '%s' "$SET_PAIRS" | sed -n 's/^COMPOSE_PROJECT_NAME=//p' | tail -n 1)"; [ -n "$proj" ] || proj="$(env_get COMPOSE_PROJECT_NAME)"; proj="${proj:-qubesight}"
  PODMAN_START_PROJECT="$proj"
  mkdir -p "$QS_SBIN_DIR" "$QS_UNIT_DIR" 2>/dev/null || true
  cat > "$QS_SBIN_DIR/qubesight-podman-start" <<'QSSTART' || { PODMAN_START_STATE=failed; warn "$(L "Podman: $QS_SBIN_DIR/qubesight-podman-start yazılamadı (root gerekir); sunucu yeniden başlayınca ürün konteynerleri kendiliğinden açılmaz." "Podman: could not write $QS_SBIN_DIR/qubesight-podman-start (root is required); the product containers do not start by themselves when the server restarts.")"; return 0; }
#!/bin/sh
# qubesight:podman-start - written by install.sh (run by qubesight-podman-start@<project>.service). When the server restarts, of this installation's
# (Compose project's) containers it starts those whose restart policy is "unless-stopped" or "always"; it does not touch one-shot
# jobs whose policy is "no" or the containers of other projects. The distribution's podman-restart.service only starts "always" (podman 5.8+: should-start-on-boot);
# QubeSight containers are "unless-stopped", so they stayed down after boot (lab, 14 December). Usage: qubesight-podman-start <project>
# The dependencies of a started container may not be ready (Compose's depends_on wait is not here): the services retry on their own,
# and those that do not start are retried for a few rounds. The CNI hairpin script (if present) runs AFTER the containers: CNI's isolation rule arrives with the first container.
QS_MSG_LANG="${QS_MSG_LANG:-en}"   # message language (tr|en): systemd-started runs log in English; install.sh exports its own language when it runs the script itself
L() { if [ "$QS_MSG_LANG" = tr ]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }
proj="$1"
[ -n "$proj" ] || { echo "$(L "kullanım: $0 <compose-proje-adı>" "usage: $0 <compose-project-name>")" >&2; exit 2; }
PODMAN="${QS_PODMAN:-podman}"
tries="${QS_START_TRIES:-6}"
pause="${QS_START_PAUSE:-5}"
pending() {
  ids="$({ "$PODMAN" ps -a -q --no-trunc --filter "label=com.docker.compose.project=$proj" 2>/dev/null
           "$PODMAN" ps -a -q --no-trunc --filter "label=io.podman.compose.project=$proj" 2>/dev/null; } | sort -u)"
  [ -n "$ids" ] || return 0
  # shellcheck disable=SC2086
  "$PODMAN" container inspect --format '{{.Id}} {{.HostConfig.RestartPolicy.Name}} {{.State.Running}}' $ids 2>/dev/null |
    while read -r id policy running; do
      case "$policy" in unless-stopped|always) [ "$running" = true ] || echo "$id" ;; esac
    done
}
hairpin="$(dirname "$0")/qubesight-cni-hairpin"
n=0
while [ "$n" -lt "$tries" ]; do
  todo="$(pending)"
  [ -n "$todo" ] || break
  n=$((n + 1))
  echo "$(L "qubesight-podman-start: tur $n: $(printf '%s\n' "$todo" | wc -l | tr -d ' ') konteyner başlatılıyor ($proj)" "qubesight-podman-start: round $n: starting $(printf '%s\n' "$todo" | wc -l | tr -d ' ') containers ($proj)")"
  # shellcheck disable=SC2086
  "$PODMAN" start $todo >/dev/null || true
  # The hairpin rules are moved to the top after every round (not only at the end): CNI's isolation jump arrives with the first container and from then on
  # the services cannot reach each other's published ports; if the order is right the script touches nothing.
  [ ! -x "$hairpin" ] || "$hairpin" || echo "$(L "qubesight-podman-start: hairpin kuralları uygulanamadı" "qubesight-podman-start: could not apply the hairpin rules")" >&2
  sleep "$pause"
done
left="$(pending)"
[ ! -x "$hairpin" ] || "$hairpin" || echo "$(L "qubesight-podman-start: hairpin kuralları uygulanamadı" "qubesight-podman-start: could not apply the hairpin rules")" >&2
if [ -n "$left" ]; then
  echo "$(L "qubesight-podman-start: $(printf '%s\n' "$left" | wc -l | tr -d ' ') konteyner $tries turdan sonra hâlâ çalışmıyor ($proj)" "qubesight-podman-start: $(printf '%s\n' "$left" | wc -l | tr -d ' ') containers are still not running after $tries rounds ($proj)")" >&2
  exit 1
fi
exit 0
QSSTART
  chmod 0755 "$QS_SBIN_DIR/qubesight-podman-start"
  cat > "$QS_UNIT_DIR/qubesight-podman-start@.service" <<UNIT || { PODMAN_START_STATE=failed; warn "$(L "Podman: qubesight-podman-start@.service yazılamadı." "Podman: could not write qubesight-podman-start@.service.")"; return 0; }
[Unit]
Description=QubeSight: start the containers of compose project %i after boot (install.sh)
Wants=network-online.target
After=network-online.target local-fs.target podman-restart.service

[Service]
Type=oneshot
RemainAfterExit=yes
TimeoutStartSec=20min
# The monitor process (conmon) of the started containers stays in this unit's control group; if the unit is stopped/restarted by hand
# the default KillMode would kill them. "process": when the unit stops no container is touched.
KillMode=process
ExecStart=$QS_SBIN_DIR/qubesight-podman-start %i

[Install]
WantedBy=multi-user.target
UNIT
  systemctl daemon-reload >/dev/null 2>&1 || true
  if systemctl enable "qubesight-podman-start@$proj.service" >/dev/null 2>&1; then
    PODMAN_START_STATE=ok
    info "$(L "Podman: qubesight-podman-start@$proj.service etkinleştirildi; sunucu yeniden başlayınca '$proj' konteynerleri kendiliğinden açılır (uninstall.sh bunu geri alır)." "Podman: qubesight-podman-start@$proj.service was enabled; the '$proj' containers start by themselves when the server restarts (uninstall.sh reverses this).")"
  else
    PODMAN_START_STATE=failed
    warn "$(L "Podman: qubesight-podman-start@$proj.service etkinleştirilemedi (root değil?); sunucu yeniden başlayınca ürün konteynerleri kapalı kalır. Elle: sudo systemctl enable qubesight-podman-start@$proj.service" "Podman: could not enable qubesight-podman-start@$proj.service (not root?); the product containers stay down when the server restarts. By hand: sudo systemctl enable qubesight-podman-start@$proj.service")"
  fi
}
podman_start_unit_install

# Podman + CNI network stack (e.g. Oracle Linux/RHEL 8): CNI's DNS plugin does not work with internal ("internal") networks; the metadata-db, gateway and updater
# names cannot be resolved, the control-plane cannot reach PostgreSQL and the update service cannot find the front gateway. A docker-compose.override.yml that sets up the two internal networks
# without "internal" is written on this host (Compose and the update service read it automatically). Not needed on Docker and podman+netavark.
# Every non-"internal" network gives a container one more default route: on services on several networks (control-plane, worker, snmp-trap,
# gateway, metadata-db) the reply to an outside connection can arrive on an interface other than the one the kernel chose for that address, and strict reverse path checking
# (rp_filter=1) drops it. Lab, 25 October: the worker's connections to the Guardium CM stayed in SYN-SENT, health rounds
# timed out at 40 s. On these services the check is set to loose mode (2); on CNI there is no option to turn off the network's default route (no_default_route).
# While the file carries this marker it is rewritten on every installation (old installations get the fix); the user's own file is not touched.
PODMAN_CNI_MARK="qubesight:podman-cni"
PODMAN_CNI=0
if [ "$(docker info --format '{{.Host.NetworkBackend}}' 2>/dev/null || true)" = cni ]; then
  PODMAN_CNI=1
  if [ ! -f docker-compose.override.yml ] || grep -q "$PODMAN_CNI_MARK" docker-compose.override.yml; then
    cat > docker-compose.override.yml <<'OVERRIDE'
# qubesight:podman-cni - written by install.sh. Podman's CNI network stack offers no name resolution on internal ("internal") networks; therefore these two networks
# are not "internal". No port is still opened to the host, but containers on these networks can make outbound connections. For full isolation switch podman
# to netavark (/etc/containers/containers.conf: network_backend = "netavark", then podman system reset) and delete this file.
# On services on several networks every network gives a default route; because the reply can arrive on the other interface, reverse path checking is loose (2).
networks:
  metadata_private:
    internal: false
  ops_private:
    internal: false
services:
  control-plane:
    sysctls:
      net.ipv4.conf.all.rp_filter: 2
  worker:
    sysctls:
      net.ipv4.conf.all.rp_filter: 2
  snmp-trap:
    sysctls:
      net.ipv4.conf.all.rp_filter: 2
  gateway:
    sysctls:
      net.ipv4.conf.all.rp_filter: 2
  metadata-db:
    sysctls:
      net.ipv4.conf.all.rp_filter: 2
OVERRIDE
    warn "$(L "Podman CNI ağ altyapısı algılandı: iç ağlarda ad çözümü olmadığından docker-compose.override.yml yazıldı (metadata ve yönetim ağları 'internal' değil). Tam yalıtım için podman'i netavark'a geçirin." "Podman CNI network backend detected: docker-compose.override.yml was written because the internal networks have no name resolution (the metadata and management networks are not 'internal'). For full isolation switch podman to netavark.")"
  elif ! grep -q "$PODMAN_CNI_MARK" docker-compose.override.yml; then
    warn "$(L "Podman CNI ağ altyapısı algılandı ve kendi docker-compose.override.yml dosyanız var: metadata_private ve ops_private ağları için 'internal: false' ekleyin, yoksa servisler birbirini bulamaz." "Podman CNI network backend detected and you have your own docker-compose.override.yml: add 'internal: false' for the metadata_private and ops_private networks, otherwise the services cannot find each other.")"
  fi
  # Podman CNI + a DNS server on the host: "split DNS". Each network's dnsmasq (dnsname plugin) knows only the containers on its own network;
  # in the resolv.conf of a container on several networks (control-plane, worker, snmp-trap, gateway) all of them are listed. If the host has DNS the
  # "wrong" dnsmasq asks outside for a name on another network (clickhouse, metadata-db), gets NXDOMAIN and the resolver stops there. Lab, 12 November: when
  # external DNS was added to .10 the control-plane gave "lookup clickhouse on 10.89.2.1:53: no such host". While the host has no DNS the "wrong" dnsmasq
  # returns REFUSED and the resolver moves on to the next; therefore the problem shows up when DNS is added later. QubeSight services ask all name
  # servers for names (internal/dnsfanout) and are not affected; at the end of the installation control-plane -dns-check verifies the state.
  if grep -q '^[[:space:]]*nameserver' /etc/resolv.conf 2>/dev/null; then
    warn "$(L "Podman CNI + bu sunucuda DNS sunucusu: her podman ağının dnsmasq'ı başka ağdaki servis adlarına 'böyle bir ad yok' der (bölünmüş DNS). QubeSight servisleri bütün ad sunucularına sorduğu için etkilenmez; konteynerlerdeki başka araçlar etkilenebilir. Kalıcı çözüm: podman'i netavark'a geçirin (docs/INSTALL.md, \"Podman CNI and name resolution\")." "Podman CNI + a DNS server on this server: each podman network's dnsmasq says 'no such name' for service names on another network (split DNS). QubeSight services are not affected because they ask all name servers; other tools in the containers may be. Permanent fix: switch podman to netavark (docs/INSTALL.md, \"Podman CNI and name resolution\").")"
  fi
elif [ -f docker-compose.override.yml ] && grep -q "$PODMAN_CNI_MARK" docker-compose.override.yml; then
  # The override left over from CNI and written by install.sh (internal networks not "internal"): CNI is gone now, let the internal networks be isolated again. It is not
  # deleted while containers exist: when the networks' settings change Compose wants to recreate the networks (and the attached containers); this is a maintenance window job.
  if [ -z "$(docker ps -aq 2>/dev/null)" ]; then
    rm -f docker-compose.override.yml
    info "$(L "Podman CNI artık kullanılmıyor: install.sh'in CNI için yazdığı docker-compose.override.yml kaldırıldı (iç ağlar yalıtık kurulur)." "Podman CNI is no longer used: the docker-compose.override.yml that install.sh wrote for CNI was removed (internal networks are installed isolated).")"
  else
    warn "$(L "Podman CNI artık kullanılmıyor ama install.sh'in CNI için yazdığı docker-compose.override.yml duruyor (iç ağlar yalıtık değil). Bakım penceresinde silip './install.sh' çalıştırın." "Podman CNI is no longer used but the docker-compose.override.yml that install.sh wrote for CNI is still there (internal networks are not isolated). Delete it in a maintenance window and run './install.sh'.")"
  fi
fi

# After the installation: do the control-plane container's name servers resolve service names consistently (split DNS; see above). An old
# control-plane image does not recognise -dns-check and tries to start the server: the time limit and the output starting with "dns:" tell these apart.
dns_check_report() {
  local out rc=0 to=""
  have timeout && to="timeout 45"
  # shellcheck disable=SC2086
  out="$($to docker compose exec -T control-plane ./control-plane -dns-check 2>/dev/null)" || rc=$?
  case "$out" in dns:*) ;; *) return 0 ;; esac
  case "$(printf '%s' "$out" | head -n 1)" in
    "dns: ok"*) info "$(L "Ad çözümü: servis adları bütün ad sunucularında tutarlı." "Name resolution: service names are consistent on all name servers.")" ;;
    "dns: compensated"*) info "$(L "Ad çözümü: bölünmüş DNS var (Podman CNI + sunucuda DNS); QubeSight servisleri bütün ad sunucularına sorduğu için etkilenmiyor:" "Name resolution: there is split DNS (Podman CNI + DNS on the server); QubeSight services are not affected because they ask all name servers:")"
      printf '%s\n' "$out" | sed 's/^/    /' ;;
    *) warn "$(L "Ad çözümü: control-plane bazı servis adlarını çözemiyor (çıkış $rc). Ayrıntı:" "Name resolution: the control-plane cannot resolve some service names (exit $rc). Details:")"
      printf '%s\n' "$out" | sed 's/^/    /' >&2 ;;
  esac
  return 0
}

# On Podman CNI, isolation between networks (firewall plugin, ingressPolicy: same-bridge) drops traffic going from one network to a container on another network.
# When a container connects to a published port of this server (address:5432 Patroni, :29092 Redpanda, virtual IP:5140) the destination is redirected (DNAT) to a
# container on another network and the packet is dropped; services on several networks (control-plane, worker, front gateway) cannot reach PostgreSQL and the
# queue in cluster mode. Lab, 26 October: the first node job failed with "applications did not start healthy", the front gateway intermittently gave 503. Only
# container traffic redirected (DNAT) to a published port is allowed and address translation is done so that the reply returns on the same path; other
# traffic between networks stays isolated. A systemd service applies the rules at boot so they are not lost on restart.
cni_hairpin_install() {
  have systemctl || { warn "$(L "Podman CNI: systemd yok; konteynerler arası yayınlanmış port kuralları kalıcı kurulamadı." "Podman CNI: no systemd; the published-port rules between containers could not be made permanent.")"; return 0; }
  have iptables || { warn "$(L "Podman CNI: iptables yok; konteynerler arası yayınlanmış port kuralları kurulamadı." "Podman CNI: no iptables; the published-port rules between containers could not be set up.")"; return 0; }
  cat > "$QS_SBIN_DIR/qubesight-cni-hairpin" <<'HAIRPIN' || { warn "$(L "Podman CNI: $QS_SBIN_DIR yazılamadı (root gerekir)." "Podman CNI: could not write to $QS_SBIN_DIR (root is required).")"; return 0; }
#!/bin/sh
# qubesight:cni-hairpin - written by install.sh. Allows traffic (DNAT) from Podman CNI networks to this server's published ports and returns
# the reply on the same path. Details: install.sh (cni_hairpin_install), docs/INSTALL.md.
# 2.0.141: the rules must sit ABOVE CNI's jumps (CNI-FORWARD, CNI-ISOLATION-STAGE-1) in the FORWARD chain. CNI puts these jumps at the very TOP with the first
# container or when the firewall is reloaded; if at boot this script runs before the containers the rules stay below them
# and the isolation rule drops traffic to a published port whose target is on another network (lab, 14 December: worker -> PostgreSQL). On every run the script
# checks the order: if right it touches nothing; if the rule is missing it adds it on top; if it sits BELOW a CNI jump (it is ineffective anyway) it deletes it and puts it back on top.
QS_MSG_LANG="${QS_MSG_LANG:-en}"   # message language (tr|en): systemd-started runs log in English; install.sh exports its own language when it runs the script itself
L() { if [ "$QS_MSG_LANG" = tr ]; then printf '%s' "$1"; else printf '%s' "$2"; fi; }
lock="${QS_LOCK:-/run/qubesight-cni-hairpin.lock}"
if command -v flock >/dev/null 2>&1 && [ -d "$(dirname "$lock")" ] && [ -w "$(dirname "$lock")" ]; then
  exec 9>"$lock" && flock 9
fi
nets="$(podman network inspect $(podman network ls -q 2>/dev/null) --format '{{range .Subnets}}{{.Subnet}} {{end}}' 2>/dev/null | tr -s ' \n' ' ')"
[ -n "${nets# }" ] || nets="10.88.0.0/15"
fwd="$(iptables -S FORWARD 2>/dev/null)"
cni_first="$(printf '%s\n' "$fwd" | awk '/^-A FORWARD .*-j CNI-/ {print NR; exit}')"
# rule_pos <-s|-d> <network> <ORIGINAL|REPLY> -> the rule's position in the FORWARD output (empty if absent)
rule_pos() {
  printf '%s\n' "$fwd" | awk -v p="-A FORWARD $1 $2 " -v d="$3" 'index($0, p) == 1 && index($0, "--ctstate DNAT") && index($0, "--ctdir " d) { print NR; exit }'
}
# ensure_top <-s|-d> <network> <ORIGINAL|REPLY>
ensure_top() {
  rule="$1 $2 -m conntrack --ctstate DNAT --ctdir $3"
  pos="$(rule_pos "$1" "$2" "$3")"
  if [ -z "$pos" ]; then
    # shellcheck disable=SC2086
    iptables -C FORWARD $rule -j ACCEPT 2>/dev/null || iptables -I FORWARD 1 $rule -j ACCEPT
  elif [ -n "$cni_first" ] && [ "$pos" -gt "$cni_first" ]; then
    # shellcheck disable=SC2086
    while iptables -D FORWARD $rule -j ACCEPT 2>/dev/null; do :; done
    # shellcheck disable=SC2086
    iptables -I FORWARD 1 $rule -j ACCEPT
    echo "$(L "qubesight-cni-hairpin: FORWARD kuralı CNI atlamasının üstüne taşındı: $rule" "qubesight-cni-hairpin: the FORWARD rule was moved above the CNI jump: $rule")"
  fi
}
for n in $nets; do
  case "$n" in *:*) continue ;; esac
  iptables -t nat -C POSTROUTING -s "$n" -m conntrack --ctstate DNAT -j MASQUERADE 2>/dev/null ||
    iptables -t nat -I POSTROUTING 1 -s "$n" -m conntrack --ctstate DNAT -j MASQUERADE
  # Only the connection initiated by the container (ORIGINAL, source container) and its reply (REPLY, destination container). Connections coming from outside (LAN, VPN)
  # are not touched: the server's own rules handle them (e.g. Tailscale's marking and address translation).
  ensure_top -s "$n" ORIGINAL
  ensure_top -d "$n" REPLY
  # The previous version's direction-less rules also caught connections coming from outside: removed.
  for dir in -s -d; do
    while iptables -C FORWARD "$dir" "$n" -m conntrack --ctstate DNAT -j ACCEPT 2>/dev/null; do
      iptables -D FORWARD "$dir" "$n" -m conntrack --ctstate DNAT -j ACCEPT 2>/dev/null || break
    done
  done
done
HAIRPIN
  chmod 0755 "$QS_SBIN_DIR/qubesight-cni-hairpin"
  # Once at boot (possibly before the containers: the real fix is done by qubesight-podman-start after the containers) and every 5 minutes it
  # re-verifies the order (it repairs later order breakages such as a firewall reload within 5 minutes at the latest; if right it does nothing).
  cat > "$QS_UNIT_DIR/qubesight-cni-hairpin.service" <<UNIT
[Unit]
Description=QubeSight: podman CNI hairpin rules for published ports (install.sh)
After=network-online.target
Wants=network-online.target

[Service]
Type=oneshot
ExecStart=$QS_SBIN_DIR/qubesight-cni-hairpin

[Install]
WantedBy=multi-user.target
UNIT
  cat > "$QS_UNIT_DIR/qubesight-cni-hairpin.timer" <<'UNIT'
[Unit]
Description=QubeSight: re-check podman CNI hairpin rule order (install.sh)

[Timer]
OnBootSec=3min
OnUnitActiveSec=5min
AccuracySec=30s

[Install]
WantedBy=timers.target
UNIT
  systemctl daemon-reload >/dev/null 2>&1 || true
  systemctl enable qubesight-cni-hairpin.service >/dev/null 2>&1 || warn "$(L "Podman CNI: qubesight-cni-hairpin servisi etkinleştirilemedi." "Podman CNI: could not enable the qubesight-cni-hairpin service.")"
  # The previous version's service stays "active (exited)" because of RemainAfterExit=yes; the timer does not re-trigger an active service (lab, 14 December:
  # "Trigger: n/a", it never ran). The service is stopped (there is no ExecStop: the rules stay in place) and the timer is restarted.
  systemctl stop qubesight-cni-hairpin.service >/dev/null 2>&1 || true
  { systemctl enable qubesight-cni-hairpin.timer && systemctl restart qubesight-cni-hairpin.timer; } >/dev/null 2>&1 || warn "$(L "Podman CNI: qubesight-cni-hairpin zamanlayıcısı etkinleştirilemedi (kurallar yine açılışta ve kurulumda uygulanır)." "Podman CNI: could not enable the qubesight-cni-hairpin timer (the rules are still applied at boot and during installation).")"
  "$QS_SBIN_DIR/qubesight-cni-hairpin" || warn "$(L "Podman CNI: konteynerler arası yayınlanmış port kuralları uygulanamadı." "Podman CNI: could not apply the published-port rules between containers.")"
  # The reply of a container on several networks returns from the bridge of its default route, not the bridge the request came from; the server's strict reverse path
  # check (rp_filter=1) drops it. Lab, 26 October: when node-2 joined the cluster it could not reach 192.0.2.10:5432 (Patroni), the SYN-ACK
  # came from cni-podman2 and was dropped. Loose mode (2) requires that the source be routable from any interface (the setting Kubernetes network
  # plugins also need); packets whose source is not routable at all are still dropped.
  if printf "$(L '# qubesight:podman-cni — install.sh yazdı (docs/INSTALL.md "Published ports on Podman CNI servers").\nnet.ipv4.conf.all.rp_filter = 2\n' '# qubesight:podman-cni — written by install.sh (docs/INSTALL.md "Published ports on Podman CNI servers").\nnet.ipv4.conf.all.rp_filter = 2\n')" > /etc/sysctl.d/90-qubesight-podman-cni.conf 2>/dev/null; then
    sysctl -q -w net.ipv4.conf.all.rp_filter=2 >/dev/null 2>&1 || warn "$(L "Podman CNI: ters yol denetimi gevşek kipe alınamadı." "Podman CNI: could not set reverse path filtering to loose mode.")"
  else
    warn "$(L "Podman CNI: /etc/sysctl.d yazılamadı; ters yol denetimi ayarlanmadı." "Podman CNI: could not write /etc/sysctl.d; reverse path filtering was not set.")"
  fi
}

# --start-gateway: the last step of an installation done with --defer-gateway. The front gateway holds UI_PORT on the host; only it is started after this port is free.
if [ "$START_GATEWAY" = 1 ]; then
  [ -f "$ENV_FILE" ] || fail "$(L ".env bulunamadı: önce kurulumu çalıştırın (./install.sh)." ".env not found: run the installation first (./install.sh).")"
  qs stage checks ok
  qs_stage gateway
  info "$(L "Ön kapı (gateway) başlatılıyor..." "Starting the front gateway...")"
  if [ "$(env_get QUBESIGHT_NODE_LAYOUT)" = wizard ]; then
    # A node that returned from a backup and joins in place in the cluster with the wizard layout: the front gateway is in the cluster node directory.
    (cd /opt/qubesight-node && docker compose -p qubesight-node up -d --no-deps gateway) || fail "$(L "Ön kapı başlatılamadı (/opt/qubesight-node)." "Could not start the front gateway (/opt/qubesight-node).")"
    for _ in $(seq 1 60); do
      [ "$(docker inspect -f '{{if .State.Health}}{{.State.Health.Status}}{{else}}{{.State.Status}}{{end}}' "$(cd /opt/qubesight-node && docker compose -p qubesight-node ps -q gateway | head -1)" 2>/dev/null)" = healthy ] && break
      sleep 2
    done
    qs stage gateway ok
    qs "result ui_url=https://$(env_get QUBESIGHT_PUBLIC_HOST):3000 tls=on"
    info "$(L "Ön kapı hazır (küme düğümü)." "The front gateway is ready (cluster node).")"
    exit 0
  fi
  docker compose up -d gateway || fail "$(L "Ön kapı başlatılamadı (UI_PORT ana makinede boş mu?). 'docker compose logs gateway' çıktısına bakın." "Could not start the front gateway (is UI_PORT free on the host?). See the output of 'docker compose logs gateway'.")"
  gw_deadline=$(( $(date +%s) + WAIT_TIMEOUT ))
  while [ "$(service_state gateway)" != "healthy" ]; do
    [ "$(date +%s)" -lt "$gw_deadline" ] || fail "$(L "Ön kapı sağlıklı olmadı (docker compose logs gateway)." "The front gateway did not become healthy (docker compose logs gateway).")"
    sleep 2
  done
  gw_scheme="$(gateway_scheme)"
  gw_code="$(cp_http_code GET "${gw_scheme}://gateway:8080/")"
  case "$gw_code" in 2*|3*) ;; *) fail "$(L "Ön kapı arayüze ulaşamıyor (HTTP $gw_code). 'docker compose logs gateway ui' çıktısına bakın." "The front gateway cannot reach the UI (HTTP $gw_code). See the output of 'docker compose logs gateway ui'.")" ;; esac
  gw_tls_result=""
  if [ "$gw_scheme" = https ]; then
    [ "$(cp_http_code GET "https://gateway:8080/_qs/healthz")" = "200" ] || fail "$(L "Ön kapı HTTPS yanıt vermiyor ('docker compose logs gateway' çıktısına bakın)." "The front gateway does not answer over HTTPS (see the output of 'docker compose logs gateway').")"
    gw_tls_json="$(gateway_tls_json)"
    gw_tls_source="$(printf '%s' "$gw_tls_json" | json_field source)"
    gw_tls_fp="$(printf '%s' "$gw_tls_json" | json_field fingerprint_sha256)"
    gw_tls_result=" tls=on tls_source=${gw_tls_source:-unknown} tls_fingerprint=${gw_tls_fp:-unknown}"
    gw_tls_src_disp="${gw_tls_source:-$(L "bilinmiyor" "unknown")}"
    info "$(L "HTTPS doğrulandı (sertifika: ${gw_tls_src_disp}${gw_tls_fp:+, SHA-256 $gw_tls_fp})." "HTTPS verified (certificate: ${gw_tls_src_disp}${gw_tls_fp:+, SHA-256 $gw_tls_fp}).")"
  else
    gw_tls_result=" tls=off"
  fi
  qs stage gateway ok
  gw_host="$(env_get QUBESIGHT_PUBLIC_HOST)"; gw_port="$(env_get UI_PORT)"
  qs "result ui_url=${gw_scheme}://${gw_host:-localhost}:${gw_port:-3000}${gw_tls_result}"
  info "$(L "Ön kapı hazır: ${gw_scheme}://${gw_host:-localhost}:${gw_port:-3000}" "The front gateway is ready: ${gw_scheme}://${gw_host:-localhost}:${gw_port:-3000}")"
  exit 0
fi

if [ "$DO_START" = 1 ]; then
  # in podman's docker compatibility layer memory is under {{.Host.MemTotal}}.
  mem_bytes="$(docker info --format '{{.MemTotal}}' 2>/dev/null || docker info --format '{{.Host.MemTotal}}' 2>/dev/null || echo 0)"
  case "$mem_bytes" in ''|*[!0-9]*) mem_bytes=0 ;; esac
  if [ "$mem_bytes" -gt 0 ] && [ "$mem_bytes" -lt 6000000000 ]; then
    warn "$(L "Docker'a $((mem_bytes / 1024 / 1024)) MiB bellek ayrılmış; önerilen en az 6 GiB. ClickHouse/Redpanda yavaşlayabilir veya OOM ile durabilir." "Docker has $((mem_bytes / 1024 / 1024)) MiB of memory allocated; at least 6 GiB is recommended. ClickHouse/Redpanda may slow down or stop with OOM.")"
  fi
  free_kb="$(df -Pk . 2>/dev/null | awk 'NR==2{print $4}' || echo 0)"
  case "$free_kb" in ''|*[!0-9]*) free_kb=0 ;; esac
  if [ "$free_kb" -gt 0 ] && [ "$free_kb" -lt 10485760 ]; then
    warn "$(L "Bu dizinde $((free_kb / 1024)) MiB boş alan var; imajlar ve veri için en az ~10 GiB önerilir." "This directory has $((free_kb / 1024)) MiB of free space; at least ~10 GiB is recommended for the images and data.")"
  fi
fi
qs stage checks ok

# ---------------------------------------------------------------- 2. secrets
qs_stage config
umask 077
ENV_CREATED=0   # created for the first time in this run: new installation (on existing installations new questions are not filled with defaults)
# New installation marker: written together with .env, deleted at the end of the installation. If the first run is left half done (no Docker, port in use, script error ...)
# a re-run must not treat the installation as "existing" just because .env exists: defaults specific to a new installation (log ingest allow list, embedded model and
# backup questions, ClickHouse cores ...) are still applied. If data has been created (install_has_data) the marker is ignored. (2.0.107 cloud test.)
NEW_INSTALL_MARK=".qs-new-install"
[ -f "$ENV_FILE" ] || { cp .env.example "$ENV_FILE"; ENV_CREATED=1; : > "$NEW_INSTALL_MARK"; info "$(L ".env şablondan oluşturuldu (0600)." ".env was created from the template (0600).")"; }
chmod 600 "$ENV_FILE"

mkdir -p "$SECRETS_DIR"
chmod 700 "$SECRETS_DIR"
for name in metadata_db_password metadata_db_app_password; do
  if [ ! -s "$SECRETS_DIR/$name" ]; then
    rand_hex 32 >"$SECRETS_DIR/$name"
    info "$(L "secrets/$name üretildi." "secrets/$name was generated.")"
  fi
  # The postgres user (uid 70) inside the container must be able to read the bind-mounted file; because the directory is 0700,
  # other users on the host cannot access the file.
  chmod 644 "$SECRETS_DIR/$name"
done

# HTTPS: the certificate the front gateway imports at first start (optional: --tls-cert/--tls-key or generated by the web wizard). The directory is 0755 and the files
# 0644: the front gateway runs unprivileged (uid 65534) and reads them from a read-only mount point; because the parent directory (secrets/) is 0700, other users on
# the host cannot reach here. The front gateway looks at these files only while its own certificate store is empty.
mkdir -p "$SECRETS_DIR/tls"
chmod 755 "$SECRETS_DIR/tls"
if [ -n "$TLS_CERT_FILE" ]; then
  cp "$TLS_CERT_FILE" "$SECRETS_DIR/tls/server.crt"
  cp "$TLS_KEY_FILE" "$SECRETS_DIR/tls/server.key"
  info "$(L "Verdiğiniz sertifika secrets/tls/ içine kopyalandı (ön kapı ilk açılışta içe aktarır)." "The certificate you provided was copied into secrets/tls/ (the front gateway imports it on first start).")"
fi
for tls_file in server.crt server.key; do
  [ ! -f "$SECRETS_DIR/tls/$tls_file" ] || chmod 644 "$SECRETS_DIR/tls/$tls_file"
done

# ---------------------------------------------------------------- data directory (QUBESIGHT_DATA_DIR)
# Why a setting (not a bind mount + fstab): the installation directory stays where it is (the update service, patches, cluster extra files and recovery
# scripts always use QUBESIGHT_HOST_DIR); only the growing data paths change. The compose bind mounts have the form ${QUBESIGHT_DATA_DIR:-.}/... and
# ${QUBESIGHT_VOL_*:-volume}: while the setting is absent (existing installations) the resolved configuration is exactly the same, no container is
# recreated. The setting is written only at first installation and does not change afterwards (data does not move; moving is a maintenance job: docs/INSTALL.md "Data disk").
qs_proj="$(printf '%s' "$SET_PAIRS" | sed -n 's/^COMPOSE_PROJECT_NAME=//p' | tail -n 1)"; [ -n "$qs_proj" ] || qs_proj="$(env_get COMPOSE_PROJECT_NAME)"; qs_proj="${qs_proj:-qubesight}"
install_has_data() { # does this installation have data (data directories in the installation directory or the PostgreSQL volume)
  local d
  for d in clickhouse_data redpanda_data minio_data; do
    [ -d "$d" ] || continue
    ls -A "$d" >/dev/null 2>&1 || return 0
    [ -z "$(ls -A "$d" 2>/dev/null)" ] || return 0
  done
  docker volume inspect "${qs_proj}_metadata_pgdata" >/dev/null 2>&1 </dev/null
}
if [ "$ENV_CREATED" = 0 ] && [ -f "$NEW_INSTALL_MARK" ]; then
  if install_has_data; then rm -f "$NEW_INSTALL_MARK"
  else ENV_CREATED=1; info "$(L "Önceki ilk kurulum tamamlanmamış: yeni kurulum olarak sürdürülüyor (.env ve gizli değerler korunur)." "The previous first installation was not completed: continuing as a new installation (.env and secrets are kept).")"
  fi
fi
cur_data="$(env_get QUBESIGHT_DATA_DIR)"
want_data="$cur_data"
if [ "$DATA_DIR_GIVEN" = 1 ]; then
  if [ "$DATA_DIR_ARG" != "$cur_data" ]; then
    if [ -n "$cur_data" ] || { [ "$ENV_CREATED" = 0 ] && install_has_data; }; then
      qs_cur_disp="${cur_data:-$(L "kurulum dizini" "the installation directory") $(pwd -P)}"
      fail "$(L "Veri dizini kurulumdan sonra değiştirilemez (şu an: $qs_cur_disp). Veriyi taşımak bir bakım işidir: docs/INSTALL.md, \"Data disk\"." "The data directory cannot be changed after installation (currently: $qs_cur_disp). Moving the data is a maintenance task: docs/INSTALL.md, \"Data disk\".")"
    fi
    want_data="$DATA_DIR_ARG"
  fi
elif [ -z "$cur_data" ] && [ "$ENV_CREATED" = 1 ] && ! install_has_data; then
  qs_disks="$(datadisk_candidates)"
  if [ -n "$qs_disks" ]; then
    read -r qs_best_avail _ qs_best_mnt <<<"$(printf '%s\n' "$qs_disks" | head -n 1)"
    qs_rec="${qs_best_mnt%/}/qubesight"
    qs_inst_avail="$(df -Pk . 2>/dev/null | awk 'NR==2{print $4}')"
    if [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; then
      echo
      echo "$(L "Veri diski: kurulum dizininin diski ($(pwd -P)) $(kb_gib "${qs_inst_avail:-0}") GiB boş; daha büyük disk(ler) bulundu:" "Data disk: the installation directory's disk ($(pwd -P)) has $(kb_gib "${qs_inst_avail:-0}") GiB free; larger disk(s) were found:")"
      printf '%s\n' "$qs_disks" | while read -r a t m; do printf "$(L '    %-28s %6s GiB boş / %s GiB\n' '    %-28s %6s GiB free / %s GiB\n')" "$m" "$(kb_gib "$a")" "$(kb_gib "$t")"; done
      echo "$(L "ClickHouse, Redpanda, Vector tamponu, PostgreSQL, yedekler ve dil modeli veri dizinine yazılır (kurulum dizini olduğu yerde kalır)." "ClickHouse, Redpanda, the Vector buffer, PostgreSQL, backups and the language model are written to the data directory (the installation directory stays where it is).")"
      echo "$(L "Bu seçim sonradan değiştirilemez. Kurulum dizininde kalsın derseniz '.' yazın." "This choice cannot be changed later. If you want it to stay in the installation directory, type '.'.")"
      printf "$(L 'Veri dizini [%s]: ' 'Data directory [%s]: ')" "$qs_rec"
      read -r qs_answer || fail "$(L "Yanıt okunamadı (girdi kapandı)." "Could not read the answer (input closed).")"
      qs_answer="${qs_answer:-$qs_rec}"; qs_answer="${qs_answer%/}"
      case "$qs_answer" in
        .|'') want_data="" ;;
        *) valid_data_dir "$qs_answer" || fail "$(L "Geçersiz veri dizini: $qs_answer (mutlak yol; harf, rakam, '.', '_', '-', '/')" "Invalid data directory: $qs_answer (absolute path; letters, digits, '.', '_', '-', '/')")"; want_data="$qs_answer" ;;
      esac
    else
      info "$(L "Daha büyük bir disk var: $qs_best_mnt ($(kb_gib "$qs_best_avail") GiB boş). Veri kurulum dizininde kalıyor; büyük diske koymak için ilk kurulumda: ./install.sh --data-dir $qs_rec" "There is a larger disk: $qs_best_mnt ($(kb_gib "$qs_best_avail") GiB free). The data stays in the installation directory; to put it on the larger disk, on the first installation use: ./install.sh --data-dir $qs_rec")"
    fi
  fi
fi
if [ -n "$want_data" ]; then
  qs_stage datadir
  [ -n "$cur_data" ] || [ -d "$want_data" ] || mkdir -p "$want_data" || fail "$(L "Veri dizini oluşturulamadı: $want_data" "Could not create the data directory: $want_data")"
  ( : > "$want_data/.qs-write-test" && rm -f "$want_data/.qs-write-test" ) 2>/dev/null || fail "$(L "Veri dizinine yazılamıyor: $want_data (root gerekir)" "Cannot write to the data directory: $want_data (root is required)")"
  if [ -z "$cur_data" ]; then
    for d in clickhouse_data redpanda_data metadata_pgdata; do
      if [ -n "$(ls -A "$want_data/$d" 2>/dev/null)" ]; then
        warn "$(L "Veri dizininde önceki bir kurulumdan kalan veri var: $want_data/$d. Yeni gizli değerlerle açılmayabilir; temiz kurulum için o dizini silin (./uninstall.sh)." "The data directory has data left from a previous installation: $want_data/$d. It may not start with the new secrets; for a clean installation delete that directory (./uninstall.sh).")"
      fi
    done
    env_force QUBESIGHT_DATA_DIR "$want_data"
    [ "$(env_get CLICKHOUSE_COLD_DIR)" != "./clickhouse_cold" ] && [ -n "$(env_get CLICKHOUSE_COLD_DIR)" ] || env_force CLICKHOUSE_COLD_DIR "$want_data/clickhouse_cold"
  fi
  for qs_pair in $QS_DATA_VOLUMES; do
    qs_vol="${qs_pair%%:*}"; qs_key="${qs_pair#*:}"
    [ -z "$(env_get "$qs_key")" ] || continue
    if docker volume inspect "${qs_proj}_$qs_vol" >/dev/null 2>&1 </dev/null; then
      warn "$(L "Birim ${qs_proj}_$qs_vol zaten var: verisi taşınmadan olduğu yerde kalıyor (konteyner motorunun dizini)." "Volume ${qs_proj}_$qs_vol already exists: its data is not moved and stays where it is (the container engine's directory).")"
      continue
    fi
    env_force "$qs_key" "$want_data/$qs_vol"
  done
  for d in clickhouse_data redpanda_data archive_drop; do mkdir -p "$want_data/$d"; done
  for qs_pair in $QS_DATA_VOLUMES; do
    qs_key="${qs_pair#*:}"; qs_path="$(env_get "$qs_key")"
    [ -z "$qs_path" ] || mkdir -p "$qs_path"
  done
  datadir_boot_order "$want_data"
  info "$(L "Veri dizini: $want_data ($(kb_gib "$(df -Pk "$want_data" 2>/dev/null | awk 'NR==2{print $4}')") GiB boş) — ClickHouse, Redpanda, Vector tamponu, PostgreSQL, yedekler, dil modeli." "Data directory: $want_data ($(kb_gib "$(df -Pk "$want_data" 2>/dev/null | awk 'NR==2{print $4}')") GiB free) — ClickHouse, Redpanda, Vector buffer, PostgreSQL, backups, language model.")"
  qs stage datadir ok
  qs "detail datadir $want_data"
fi

generated_admin_password=""
# The setup wizard writes only the bcrypt hash (BOOTSTRAP_ADMIN_PASSWORD_HASH_B64) and the control-plane prefers the hash:
# the administrator was chosen in the wizard, generating a second plain password would be misleading.
admin_from_wizard=0
[ -z "$(env_get BOOTSTRAP_ADMIN_PASSWORD_HASH_B64)" ] || admin_from_wizard=1
# The first administrator password can be given with an environment variable (web wizard; it is not an argument so that it does not show on the command line). Valid only at first installation.
if [ -n "${QUBESIGHT_ADMIN_PASSWORD:-}" ] && [ "$admin_from_wizard" = 0 ] && [ -z "$(env_get BOOTSTRAP_ADMIN_PASSWORD)" ]; then
  case "$QUBESIGHT_ADMIN_PASSWORD" in
    *[[:space:]\"\'\`\$\#\\]*) fail "$(L "QUBESIGHT_ADMIN_PASSWORD boşluk, tırnak, \$, # ve \\ içeremez (.env düz değerdir)." "QUBESIGHT_ADMIN_PASSWORD cannot contain spaces, quotes, \$, # or \\ (.env values are plain).")" ;;
  esac
  [ "${#QUBESIGHT_ADMIN_PASSWORD}" -ge 12 ] || fail "$(L "QUBESIGHT_ADMIN_PASSWORD en az 12 karakter olmalı." "QUBESIGHT_ADMIN_PASSWORD must be at least 12 characters.")"
  env_set BOOTSTRAP_ADMIN_PASSWORD "$QUBESIGHT_ADMIN_PASSWORD"
  info "$(L "İlk yönetici parolası QUBESIGHT_ADMIN_PASSWORD'den alındı." "The first administrator password was taken from QUBESIGHT_ADMIN_PASSWORD.")"
fi
unset QUBESIGHT_ADMIN_PASSWORD
if [ "$admin_from_wizard" = 0 ] && [ -z "$(env_get BOOTSTRAP_ADMIN_PASSWORD)" ]; then
  generated_admin_password="Qs-$(rand_hex 6)-$(rand_hex 6 | tr 'a-f' 'A-F')"
  env_set BOOTSTRAP_ADMIN_PASSWORD "$generated_admin_password"
fi
[ -z "$ADMIN_USER" ] || env_force BOOTSTRAP_ADMIN_USER "$ADMIN_USER"
env_set BOOTSTRAP_ADMIN_USER "admin"
env_set CLICKHOUSE_PASSWORD "$(rand_hex 16)"
# The MinIO root credentials are generated randomly (not the old fixed "qubesight"/"minioadmin"). If there is a full minio_data that was previously started with the compose default ("qubesight")
# the user name is pinned to it: if the root identity changes MinIO cannot read its own configuration.
minio_has_data() { [ -d "$(data_root)/minio_data" ] && [ -n "$(ls -A "$(data_root)/minio_data" 2>/dev/null || true)" ]; }
if [ -z "$(env_get MINIO_ROOT_USER)" ] && minio_has_data; then env_set MINIO_ROOT_USER "qubesight"; fi
env_set MINIO_ROOT_USER "qsminio$(rand_hex 6)"
env_set MINIO_ROOT_PASSWORD "$(rand_hex 16)"
env_set INTERNAL_API_TOKEN "$(rand_hex 32)"
env_set UPDATER_API_TOKEN "$(rand_hex 32)"
env_set GATEWAY_ADMIN_TOKEN "$(rand_hex 32)"
env_set GATEWAY_TLS_TOKEN "$(rand_hex 32)"
env_set GUARDIUM_SECRET_KEY "$(rand_hex 32)"
env_set RESTORE_MYSQL_ROOT_PASSWORD "$(rand_hex 16)"
# Kafka (Redpanda) authentication (SASL/SCRAM + ACL; docs/KAFKA_AUTH.md). Enabled on a new installation (redpanda_data empty); an old installation without SASL
# moves with --enable-kafka-auth. The passwords are in .env (48 hexadecimal characters, URL-safe). KAFKA_SASL_ENABLED=true is written only AFTER the users,
# ACLs and SASL have been written on the broker: clients get the credentials only then (see "Kafka authentication").
# If redpanda_data cannot be read (owner uid 101) it counts as full: an existing installation is not silently migrated.
redpanda_has_data() {
  local d; d="$(data_root)/redpanda_data"
  [ -d "$d" ] || return 1
  ls -A "$d" >/dev/null 2>&1 || return 0
  [ -n "$(ls -A "$d" 2>/dev/null)" ]
}
KAFKA_AUTH_PENDING=0
if [ "$(env_get KAFKA_SASL_ENABLED)" != true ] && { [ "$KAFKA_AUTH_ACTION" = enable ] || ! redpanda_has_data; }; then
  KAFKA_AUTH_PENDING=1
fi
if [ "$KAFKA_AUTH_PENDING" = 1 ] || [ "$(env_get KAFKA_SASL_ENABLED)" = true ]; then
  for kafka_user in ADMIN WORKER INGEST FILEBEAT; do env_set "KAFKA_${kafka_user}_PASSWORD" "$(rand_hex 24)"; done
fi
# HTTPS is on by default (on an existing installation too: to go back to plain HTTP use --no-tls); if GATEWAY_TLS is not in .env, on is written.
env_set GATEWAY_TLS "on"
case "$TLS_ACTION" in off) env_force GATEWAY_TLS "off" ;; on) env_force GATEWAY_TLS "on" ;; esac
# Time zone (2.0.108): on a new installation, if --set TZ was not given, the server's time zone is written (before, the template's Europe/Istanbul remained;
# on a UTC server in us-east-1 the product's screen times were Istanbul). The product's screen time zone default is this value.
host_tz() {
  local z=""
  if [ "${QS_INSTALL_TESTING:-}" = 1 ] && [ -n "${QS_TEST_HOST_TZ+x}" ]; then z="$QS_TEST_HOST_TZ"
  else
    have timedatectl && z="$(timedatectl show -p Timezone --value 2>/dev/null || true)"
    [ -n "$z" ] || { [ -r /etc/timezone ] && z="$(head -n 1 /etc/timezone 2>/dev/null | tr -d '[:space:]')"; }
    if [ -z "$z" ] && [ -L /etc/localtime ]; then z="$(readlink /etc/localtime 2>/dev/null || true)"; case "$z" in *zoneinfo/*) z="${z##*zoneinfo/}" ;; *) z="" ;; esac; fi
  fi
  case "$z" in ''|*[!A-Za-z0-9_/+-]*|/*|*..*) z=UTC ;; esac
  printf '%s' "$z"
}
# The product's default language (2.0.108): after an English wizard the login page opened in Turkish. --language (or the wizard's --set) is written;
# on a new installation, if not given, it is chosen from the server's locale. On an existing installation it is not written if there is no value (behaviour does not change).
host_lang() {
  local l="${LC_ALL:-${LC_MESSAGES:-${LANG:-}}}"
  case "$l" in tr|tr_*|tr.*|tr-*) printf tr ;; *) printf en ;; esac
}
if [ -n "$LANGUAGE_ARG" ]; then env_force QUBESIGHT_DEFAULT_LANGUAGE "$LANGUAGE_ARG"
elif [ "$ENV_CREATED" = 1 ] && ! printf '%s' "$SET_PAIRS" | grep -q '^QUBESIGHT_DEFAULT_LANGUAGE='; then
  env_force QUBESIGHT_DEFAULT_LANGUAGE "$(host_lang)"
  info "$(L "Ürün dili: $(env_get QUBESIGHT_DEFAULT_LANGUAGE) (sunucunun yerel ayarından; değiştirmek için --language tr|en)." "Product language: $(env_get QUBESIGHT_DEFAULT_LANGUAGE) (from the server's locale; to change it use --language tr|en).")"
fi
if [ "$ENV_CREATED" = 1 ] && ! printf '%s' "$SET_PAIRS" | grep -q '^TZ='; then
  env_force TZ "$(host_tz)"
  info "$(L "Saat dilimi: $(env_get TZ) (sunucunun saat dilimi; değiştirmek için --set TZ=Bölge/Şehir)." "Time zone: $(env_get TZ) (the server's time zone; to change it use --set TZ=Region/City).")"
fi
# Settings given with --set (in the allow list) are the user's choice: they overwrite an existing value.
while IFS= read -r set_pair; do
  [ -n "$set_pair" ] || continue
  env_force "${set_pair%%=*}" "${set_pair#*=}"
done <<EOF_SET_APPLY
$SET_PAIRS
EOF_SET_APPLY

# ---------------------------------------------------------------- embedded language model server (profile: assistant)
# QubeSight ships NO model and downloads none: the customer supplies a GGUF file (--assistant-model FILE here, an upload in Settings -> Assistant, or a file dropped
# into the models volume's incoming/ directory). A model left in an older offline bundle (models/*.gguf) or placed next to this script (models/<name>.gguf) is
# used as if --assistant-model was given when there is exactly one; several files are ambiguous and ignored (with a note).
if [ -z "$ASSISTANT_MODEL_PATH" ]; then
  qs_found=""; qs_n=0
  for qs_dir in ${BUNDLE_DIR:+"$BUNDLE_DIR/models"} "$(pwd -P)/models"; do
    [ -d "$qs_dir" ] || continue
    for qs_f in "$qs_dir"/*.gguf; do
      [ -f "$qs_f" ] || continue
      case "$qs_found" in *"|$qs_f|"*) continue ;; esac
      qs_found="$qs_found|$qs_f|"; qs_n=$((qs_n + 1)); QS_ONE_MODEL="$qs_f"
    done
  done
  if [ "$qs_n" = 1 ]; then
    case "$(basename "$QS_ONE_MODEL")" in
      *"'"*|*'"'*|*'$'*|*'\\'*) warn "$(L "models/ içindeki model dosyasının adında tırnak, \$ ya da \\ var: kullanılmadı." "The model file in models/ has a quote, \$ or \\ in its name: not used.")" ;;
      *) ASSISTANT_MODEL_PATH="$QS_ONE_MODEL"
         info "$(L "models/ içinde tek bir model dosyası bulundu; kullanılacak: $ASSISTANT_MODEL_PATH" "Found a single model file in models/; it will be used: $ASSISTANT_MODEL_PATH")" ;;
    esac
  elif [ "$qs_n" -gt 1 ]; then
    warn "$(L "models/ içinde birden çok .gguf var: hangisinin kullanılacağı belli değil, hiçbiri alınmadı. Birini seçin: ./install.sh --assistant-model DOSYA" "There is more than one .gguf in models/: it is not clear which to use, none was taken. Pick one: ./install.sh --assistant-model FILE")"
  fi
fi
# The default-on threshold: the base stack needs at least 6 GiB (the memory warning above); the assistant service's memory limit is 6G
# (ASSISTANT_MEMORY), it uses ~4 GB while the model is loaded -> a ~12 GB server. The memory Docker sees is slightly below the named value
# (a 16 GB VM ~15.6 GiB, a 12 GB one ~11.6 GiB): the threshold is 11 GiB. Cores: llama-server runs with 4 threads (ASSISTANT_THREADS).
# The same threshold: the web wizard (scripts/installer/lib/preflight.mjs) and the marketplace first starts (deploy/*/firstboot).
QS_ASSISTANT_MIN_MEM=11811160064
QS_ASSISTANT_MIN_CPUS=4
qs_host_mem="$(docker info --format '{{.MemTotal}}' 2>/dev/null || docker info --format '{{.Host.MemTotal}}' 2>/dev/null || echo 0)"
case "$qs_host_mem" in ''|*[!0-9]*) qs_host_mem=0 ;; esac
qs_host_cpus="$(docker info --format '{{.NCPU}}' 2>/dev/null || docker info --format '{{.Host.CPUs}}' 2>/dev/null || echo 0)"
case "$qs_host_cpus" in ''|*[!0-9]*) qs_host_cpus=0 ;; esac
ASSISTANT_FITS=0
if [ "$qs_host_mem" -ge "$QS_ASSISTANT_MIN_MEM" ] && [ "$qs_host_cpus" -ge "$QS_ASSISTANT_MIN_CPUS" ]; then ASSISTANT_FITS=1; fi
assistant_res="$(L "Docker'a ayrılan: $(awk -v b="$qs_host_mem" 'BEGIN { printf "%.1f", b / 1073741824 }') GiB bellek, $qs_host_cpus çekirdek; önerilen en az 11 GiB ve $QS_ASSISTANT_MIN_CPUS çekirdek" "Allocated to Docker: $(awk -v b="$qs_host_mem" 'BEGIN { printf "%.1f", b / 1073741824 }') GiB of memory, $qs_host_cpus cores; at least 11 GiB and $QS_ASSISTANT_MIN_CPUS cores are recommended")"
ask_assistant() {
  local answer def
  echo
  echo "$(L "Gömülü dil modeli sunucusu (bu sunucuda çalışır; veri dışarı çıkmaz): Soru sor, Günün özeti metni ve kısa İncele açıklamaları" "Embedded language model server (runs on this server; no data leaves it): Ask, the Today's briefing text and short Investigate")"
  echo "$(L "büyük model sağlayıcısı (OpenAI, Anthropic …) tanımlanmadan da çalışır. QubeSight model GÖNDERMEZ ve indirmez: kendi GGUF modelinizi siz verirsiniz" "explanations work without a large model provider (OpenAI, Anthropic …) being defined. QubeSight ships and downloads NO model: you bring your own GGUF model")"
  echo "$(L "(kurulum sonrası Ayarlar → Asistan'dan yükleyin ya da ./install.sh --assistant-model DOSYA). Modelin kendi lisansı size aittir. Model yüklenene kadar servis bekler." "(add it after installation from Settings → Assistant, or ./install.sh --assistant-model FILE). The model's own licence applies to you. The service waits until a model is loaded.")"
  echo "($assistant_res)"
  if [ "$ASSISTANT_FITS" = 1 ]; then def=E; printf "$(L 'Gömülü dil modeli kurulsun mu? [E/h]: ' 'Install the embedded language model? [Y/n]: ')"
  else def=H; warn "$(L "Bu sunucu gömülü model için önerilenin altında: açılırsa sorgular ve alım yavaşlayabilir." "This server is below the recommended size for the embedded model: if it is turned on, queries and ingest may slow down.")"; printf "$(L 'Gömülü dil modeli kurulsun mu? [e/H]: ' 'Install the embedded language model? [y/N]: ')"; fi
  read_or_fail answer
  answer="${answer:-$def}"
  if answer_is_yes "$answer"; then ASSISTANT_ACTION=add; else ASSISTANT_ACTION=drop; fi
}
# New installation: the question (interactive) or the sizing default. On an existing installation a run without the flag does not change the choice (the profile stays as it is).
# QS_ASSISTANT_AUTO=0: on a non-interactive new installation do not turn it on automatically even if resources suffice (for automation).
if [ -z "$ASSISTANT_ACTION" ] && [ "$ENV_CREATED" = 1 ]; then
  if [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; then
    ask_assistant
  elif [ "$ASSISTANT_FITS" = 1 ] && [ "${QS_ASSISTANT_AUTO:-1}" != 0 ]; then
    ASSISTANT_ACTION=add
    info "$(L "Gömülü dil modeli açık (sunucu yetiyor: $assistant_res). Kapatmak için: ./install.sh --no-assistant" "The embedded language model is on (the server is big enough: $assistant_res). To turn it off: ./install.sh --no-assistant")"
  else
    ASSISTANT_ACTION=drop
    if [ "$ASSISTANT_FITS" = 0 ]; then
      warn "$(L "Gömülü dil modeli kurulmadı: sunucu önerilenin altında ($assistant_res). İsterseniz: ./install.sh --with-assistant" "The embedded language model was not installed: the server is below the recommended size ($assistant_res). If you want it: ./install.sh --with-assistant")"
    else
      info "$(L "Gömülü dil modeli kurulmadı (QS_ASSISTANT_AUTO=0). İsterseniz: ./install.sh --with-assistant" "The embedded language model was not installed (QS_ASSISTANT_AUTO=0). If you want it: ./install.sh --with-assistant")"
    fi
  fi
fi
if [ "$ASSISTANT_ACTION" = add ] && [ "$ASSISTANT_FITS" = 0 ]; then
  warn "$(L "Gömülü dil modeli açılıyor ama sunucu önerilenin altında ($assistant_res); gerekirse ./install.sh --no-assistant ile kapatın." "The embedded language model is being turned on but the server is below the recommended size ($assistant_res); turn it off with ./install.sh --no-assistant if needed.")"
fi

# Profiles: keep the existing choice; apply only the changes requested with a flag.
profiles="$(env_get COMPOSE_PROFILES)"
[ -n "$profiles" ] || [ -n "$(grep -E '^COMPOSE_PROFILES=' "$ENV_FILE" || true)" ] || profiles="restore,updater"
has_profile() { case ",$profiles," in *",$1,"*) return 0 ;; *) return 1 ;; esac; }
add_profile() { has_profile "$1" || profiles="${profiles:+$profiles,}$1"; }
drop_profile() { profiles="$(printf '%s' "$profiles" | tr ',' '\n' | grep -vx "$1" | paste -sd, - || true)"; }
# An installation that previously used the MinIO cold tier (full minio_data) must not be silently switched to the local disk:
# ClickHouse tables refer to parts on the S3 disk; if the configuration is lost the tables do not open.
# (If the cold store is on the local MinIO, minio_data is its locked archive, not ClickHouse's: this rule is not applied; the cold store section enables the profile.)
if [ -z "$MINIO_ACTION" ] && ! has_profile minio && minio_has_data && [ "${COLD_MODE:-$(env_get QUBESIGHT_COLD_MODE)}" != local ]; then
  warn "$(L "Dolu minio_data bulundu: bu kurulum MinIO soğuk katmanını kullanmış. MinIO profili ve S3 depolama yapılandırması korunuyor." "A non-empty minio_data was found: this installation used the MinIO cold tier. The MinIO profile and S3 storage configuration are kept.")"
  MINIO_ACTION=add
fi
case "$RESTORE_ACTION" in add) add_profile restore ;; drop) drop_profile restore ;; esac
drop_profile auth   # a profile left over from old installations, no longer shipped with the product
case "$UPDATER_ACTION" in add) add_profile updater ;; drop) drop_profile updater ;; esac
case "$ASSISTANT_ACTION" in add) add_profile assistant ;; drop) drop_profile assistant ;; esac
# Sizing for a bigger model (--assistant-memory/-cpus/-threads): written to .env, applied on every run it is given (the compose file reads them).
[ -z "$ASSISTANT_MEMORY_OPT" ] || env_force ASSISTANT_MEMORY "$ASSISTANT_MEMORY_OPT"
[ -z "$ASSISTANT_CPUS_OPT" ] || env_force ASSISTANT_CPUS "$ASSISTANT_CPUS_OPT"
[ -z "$ASSISTANT_THREADS_OPT" ] || env_force ASSISTANT_THREADS "$ASSISTANT_THREADS_OPT"
# An existing installation (from before the update service) gets this on the first re-run; a deliberate disable is done with --no-updater.
if [ -z "$UPDATER_ACTION" ] && [ -z "$(env_get UPDATER_PROFILE_DECIDED)" ]; then add_profile updater; fi
env_set UPDATER_PROFILE_DECIDED "1"
case "$MINIO_ACTION" in
  add)
    add_profile minio
    env_force CLICKHOUSE_STORAGE_CONFIG "./pipeline/clickhouse/storage.xml"
    ;;
  drop)
    drop_profile minio
    env_force CLICKHOUSE_STORAGE_CONFIG "./pipeline/clickhouse/storage.local.xml"
    ;;
esac
env_set CLICKHOUSE_STORAGE_CONFIG "./pipeline/clickhouse/storage.local.xml"
env_force COMPOSE_PROFILES "$profiles"

# MinIO image names left from the old template (minio/minio, minio/mc:latest) can no longer be pulled: if they are not on this machine it switches to the product's own image
# (server and mc client in the same image; in the offline bundle and the AMI). An old image that sits locally continues to be used.
QS_MINIO_IMAGE_DEFAULT="qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4"
for qs_minio_key in MINIO_IMAGE MINIO_MC_IMAGE; do
  qs_minio_val="$(env_get "$qs_minio_key")"
  # An existing installation whose MinIO runs an older build of the 2025-10-15 release keeps it (qs_infra_guard): the -qs4 build is applied by "Update infrastructure" (with its
  # inventory gate), not by a re-run of this script. The 2024-03-30 and unpublished names below are older than any 2.0.140 installation and keep their own move.
  if [ "$QS_KEEP_MINIO" = 1 ]; then
    case "$qs_minio_val" in qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs[0-9]*) continue ;; esac
  fi
  case "$qs_minio_val" in
    minio/minio:RELEASE.2024-03-30T09-41-56Z|minio/mc:latest|minio/mc)
      if ! docker image inspect "$qs_minio_val" >/dev/null 2>&1; then
        env_force "$qs_minio_key" "$QS_MINIO_IMAGE_DEFAULT"
        info "$(L "$qs_minio_key: $qs_minio_val artık yayımlanmıyor → $QS_MINIO_IMAGE_DEFAULT" "$qs_minio_key: $qs_minio_val is no longer published → $QS_MINIO_IMAGE_DEFAULT")"
      fi
      ;;
    # The product's previous MinIO image (RELEASE.2024-03-30): carries the unauthenticated write vulnerabilities (CVE-2026-41145, CVE-2026-40344); on a re-run it
    # moves to the patched version. The new MinIO writes the data directory in the new format at first start (the old version cannot open that directory again):
    # for rollback .minio.sys is copied once (docs/IMMUTABLE_ARCHIVE.md, "MinIO version and upgrade").
    qubesight/minio:RELEASE.2024-03-30T09-41-56Z)
      qs_md="$(data_root)/minio_data"
      if [ "$qs_minio_key" = MINIO_IMAGE ] && [ -d "$qs_md/.minio.sys" ] && [ ! -d "$qs_md.minio-sys-before-2025-10-15" ]; then
        cp -a "$qs_md/.minio.sys" "$qs_md.minio-sys-before-2025-10-15" || fail "$(L "MinIO sistem dizini kopyalanamadı ($qs_md/.minio.sys)" "Could not copy the MinIO system directory ($qs_md/.minio.sys)")"
        info "$(L "MinIO yükseltmesi öncesi .minio.sys kopyası: $qs_md.minio-sys-before-2025-10-15" ".minio.sys copy before the MinIO upgrade: $qs_md.minio-sys-before-2025-10-15")"
      fi
      env_force "$qs_minio_key" "$QS_MINIO_IMAGE_DEFAULT"
      info "$(L "$qs_minio_key: $qs_minio_val → $QS_MINIO_IMAGE_DEFAULT (güvenlik yamalı MinIO)" "$qs_minio_key: $qs_minio_val → $QS_MINIO_IMAGE_DEFAULT (security-patched MinIO)")"
      ;;
    # The product's MinIO of 2.0.96-2.0.140 (-qs1) and the interim 2.0.141 builds (-qs2, -qs3): they lack the fixes of CVE-2026-34204 (qs1), SN-2026-015, SN-2026-016 and SN-2026-020
    # (qs1 and qs2: bulk delete with names outside the bucket, in-place overwrite of locked versions, retention authorization), the internal-bucket copy source (-qs3 carries
    # patches 4-7 and newer dependencies) and the request date check of unsigned-trailer uploads, SN-2026-023 (-qs4, patch 8). The data directory format is the same (no patch touches
    # the xl.meta layout or the lock code that reads it): same directory, new image; the old image stays on disk, so a rollback is the old tag in .env.
    qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs1|qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs2|qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs3)
      env_force "$qs_minio_key" "$QS_MINIO_IMAGE_DEFAULT"
      info "$(L "$qs_minio_key: $qs_minio_val → $QS_MINIO_IMAGE_DEFAULT (MinIO güvenlik yamaları: CVE-2026-34204, SN-2026-015/016/020/023)" "$qs_minio_key: $qs_minio_val → $QS_MINIO_IMAGE_DEFAULT (MinIO security patches: CVE-2026-34204, SN-2026-015/016/020/023)")"
      ;;
  esac
done

# The paths the version and the update service need. Because the project path is portable it is refreshed on every run.
# A new installation (.env just created from the template) always uses this directory's version (VERSION): if the value in the template was left old, the new installation
# started with old images (lab, 27 October: a 2.0.2 installation came up with 2.0.0 images and also pulled the cluster definition back to the old version). On an existing installation
# the update service manages the version (a patch writes it to .env): filled only if empty.
current_version="$(env_get QUBESIGHT_VERSION)"
if [ "$ENV_CREATED" = 1 ] && [ -f VERSION ]; then
  env_force QUBESIGHT_VERSION "$(tr -d '[:space:]' < VERSION)"
else
  case "$current_version" in ''|latest) [ -f VERSION ] && env_force QUBESIGHT_VERSION "$(tr -d '[:space:]' < VERSION)" ;; esac
  # If the install.sh of a NEWER package is run on an installation not managed by patches (no QUBESIGHT_RELEASE) the version moves to the package: otherwise
  # the offline bundle's new images would be loaded but the components would stay with the old tag (2.0.140 clean installation test, scenario F: 2.0.139 -> 2.0.140).
  # An older or equal package version changes nothing (no rollback); the update service manages the version of a patched installation.
  if [ -z "$(env_get QUBESIGHT_RELEASE)" ] && [ -f VERSION ] && [ -n "$current_version" ] && [ "$current_version" != latest ]; then
    pkg_version="$(tr -d '[:space:]' < VERSION)"
    if [ -n "$pkg_version" ] && [ "$pkg_version" != "$current_version" ] && [ "$(printf '%s\n%s\n' "$current_version" "$pkg_version" | sort -V | tail -n 1)" = "$pkg_version" ]; then
      info "$(L "Paket sürümü ($pkg_version) kurulu sürümden ($current_version) yeni ve kurulum yama ile yönetilmiyor: sürüm $pkg_version olarak güncelleniyor." "The package version ($pkg_version) is newer than the installed version ($current_version) and the installation is not managed by patches: updating to version $pkg_version.")"
      env_force QUBESIGHT_VERSION "$pkg_version"
    fi
  fi
fi
host_dir="$(pwd -P)"
env_force QUBESIGHT_HOST_DIR "$host_dir"
[ -n "$(env_get QUBESIGHT_SECRETS_DIR)" ] || env_force QUBESIGHT_SECRETS_DIR "$host_dir/$SECRETS_DIR"
if has_profile updater; then env_force UPDATER_URL "http://updater:9090"; else env_force UPDATER_URL ""; fi

write_optional_nodes() {
  local optional_nodes=""
  has_profile restore || optional_nodes="${optional_nodes:+$optional_nodes,}restore-mysql"
  has_profile minio || optional_nodes="${optional_nodes:+$optional_nodes,}minio-s3"
  env_force TOPOLOGY_OPTIONAL_NODES "$optional_nodes"
}
write_optional_nodes

if [ -n "$PUBLIC_HOST" ]; then
  env_force QUBESIGHT_PUBLIC_HOST "$PUBLIC_HOST"
elif [ "$(env_get QUBESIGHT_PUBLIC_HOST)" = "localhost" ] || [ -z "$(env_get QUBESIGHT_PUBLIC_HOST)" ]; then
  detected="$(detect_public_host)"
  if [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; then
    # An answer written on restore from a backup counts as a given option (the address in the backup does not overwrite it); with an empty answer the address in the backup is used, or if none the detected one.
    printf "$(L 'Uzaktaki log göndericilerin (Filebeat/Kafka) bu sunucuya eriştiği ad/IP [%s]: ' 'The name/IP by which remote log shippers (Filebeat/Kafka) reach this server [%s]: ')" "$([ -n "$RESTORE_FROM" ] && printf "$(L 'yedekteki ayar, yoksa %s' 'the setting in the backup, otherwise %s')" "$detected" || printf '%s' "$detected")"
    read -r answer || answer=""
    [ -z "$answer" ] || PUBLIC_HOST_ANSWERED=1
    detected="${answer:-$detected}"
  fi
  env_force QUBESIGHT_PUBLIC_HOST "$detected"
fi
# HTTPS: the names the self-signed certificate will cover; so that the browser does not show a second "name mismatch" warning the server name and its IP are also added.
# The existing list is kept, new ones are added (the front gateway discards invalid entries itself).
if [ "$(env_get GATEWAY_TLS)" != off ]; then
  tls_names="$(env_get GATEWAY_TLS_HOSTS),$(env_get QUBESIGHT_PUBLIC_HOST),$(env_get GATEWAY_TLS_EXTRA_HOSTS),$(hostname 2>/dev/null || true),$(detect_public_host)"
  env_force GATEWAY_TLS_HOSTS "$(printf '%s' "$tls_names" | tr -cd 'A-Za-z0-9.,:_*-' | tr ',' '\n' | awk 'NF && !seen[$0]++' | paste -sd, -)"
fi
# ---------------------------------------------------------------- virtual IP for log ingest
# Sources (Guardium syslog/SNMP, Filebeat...) are directed to the virtual IP from the start; on a single server the address is added directly to the interface (no VRRP),
# when a cluster is formed the Join cluster wizard moves the same address between nodes with keepalived (docs/CLUSTER.md). The address is stored in .env.
VIP_IMAGE="qubesight/keepalived:3"
ensure_vip_image() { docker image inspect "$VIP_IMAGE" >/dev/null 2>&1 || docker build -q -t "$VIP_IMAGE" -f deploy/cluster/keepalived/Containerfile deploy/cluster/keepalived >/dev/null; }
ipv4_int() { local IFS=.; set -- $1; echo $(( ($1 << 24) + ($2 << 16) + ($3 << 8) + $4 )); }
valid_ipv4() { printf '%s' "$1" | grep -Eq '^((25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])\.){3}(25[0-5]|2[0-4][0-9]|1[0-9][0-9]|[1-9]?[0-9])$'; }
host_ipv4() { # the server address the virtual IP will bind to: QUBESIGHT_PUBLIC_HOST if it is IPv4, otherwise the detected one
  local h; h="$(env_get QUBESIGHT_PUBLIC_HOST)"
  if valid_ipv4 "$h"; then echo "$h"; else detect_public_host; fi
}
# To find the place in the cluster on restore from a backup: the server's IPv4 addresses and SSH host key fingerprints (the product verifies the new key with these).
host_addrs() { ip -o -4 addr show 2>/dev/null | awk '{split($4,a,"/"); if (a[1] !~ /^127\./) print a[1]}' | tr '\n' ' '; }
host_key_fps() { for f in /etc/ssh/ssh_host_*_key.pub; do [ -f "$f" ] && ssh-keygen -lf "$f" 2>/dev/null | awk '{print $2}'; done | tr '\n' ' '; }
# The product's cluster SSH key (comes from the backup): the control-plane in the cluster connects to this server only with it. Not added if it already exists.
# Only a single-line, strictly formatted OpenSSH public key is accepted (SEC-02 #12): an option prefix (command=, from=...), a second line or a
# key that ssh-keygen cannot read is not written to the root account; the fingerprint of the added key is written to the log.
# authorize_product_key PUB [ACCOUNT] - the account defaults to root; for a non-root account (cloud image, --cluster-ssh-user) .ssh belongs to that account.
authorize_product_key() {
  local pub="$1" acct="${2:-root}" home fp; [ -n "$pub" ] || return 0
  case "$pub" in *$'\n'*|*$'\r'*) warn "$(L "Ürünün SSH anahtarı tek satır değil; eklenmedi." "The product's SSH key is not a single line; it was not added.")"; return 0 ;; esac
  if ! printf '%s\n' "$pub" | LC_ALL=C grep -Eq '^(ssh-ed25519|ssh-rsa|ecdsa-sha2-nistp(256|384|521)) [A-Za-z0-9+/]+={0,3}( [^[:cntrl:]]*)?$'; then
    warn "$(L "Ürünün SSH anahtarı tanınmadı (tek bir OpenSSH açık anahtarı değil); eklenmedi." "The product's SSH key was not recognised (not a single OpenSSH public key); it was not added.")"; return 0
  fi
  fp="$(printf '%s\n' "$pub" | ssh-keygen -lf - 2>/dev/null)" && [ -n "$fp" ] || { warn "$(L "Ürünün SSH anahtarı ssh-keygen ile okunamadı; eklenmedi." "The product's SSH key could not be read with ssh-keygen; it was not added.")"; return 0; }
  fp="$(printf '%s\n' "$fp" | awk '{print $2, $NF}')"
  home="$(getent passwd "$acct" | cut -d: -f6)"
  if [ -z "$home" ]; then [ "$acct" = root ] && home=/root || { warn "$(L "Hesap bulunamadı: $acct" "Account not found: $acct")"; return 1; }; fi
  ( umask 077; mkdir -p "$home/.ssh" && touch "$home/.ssh/authorized_keys" ) || return 1
  if [ "$acct" != root ]; then chown "$acct:" "$home/.ssh" "$home/.ssh/authorized_keys" && chmod 700 "$home/.ssh" && chmod 600 "$home/.ssh/authorized_keys" || return 1; fi
  if grep -qxF "$pub" "$home/.ssh/authorized_keys"; then
    info "$(L "Ürünün SSH anahtarı $acct hesabında zaten var: $fp" "The product's SSH key is already in the $acct account: $fp")"
  else
    printf '%s\n' "$pub" >> "$home/.ssh/authorized_keys" || return 1
    info "$(L "Ürünün SSH anahtarı $acct hesabına eklendi: $fp" "The product's SSH key was added to the $acct account: $fp")"
  fi
}
# Can a question be asked: no --yes, input and output are a terminal.
can_ask() { [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; }
# Can the web wizard ask the question itself: --progress and QS_CONFIRM_FD=3 (the wizard opened the answer channel as file descriptor 3).
# The wizard reads the question from the "##QS confirm" line and shows it on the progress screen; it writes the operator's answer to this channel.
wizard_can_ask() { [ "$PROGRESS" = 1 ] && [ "${QS_CONFIRM_FD:-}" = 3 ] && { true <&3; } 2>/dev/null; }
# The product SSH key from the backup (return in place in a cluster) is added to the root account only with the operator's confirmation (SEC-02 #12). If the backup is encrypted with the default
# passphrase (qubesight), someone who can write to the backup location (SFTP/MinIO) could plant a fake backup carrying their own key; that key would
# give root SSH on this server. The fingerprint (ssh-keygen -lf) and the comment are shown. If --trust-backup-ssh-key was given the key is added only if the fingerprint
# equals it (if different the installation stops); if not given, the interactive installation asks for an explicit "yes" (default no). If the web wizard
# could not read the backup before the installation (on an online installation the image is not there yet) the question is asked on the wizard's progress screen: the key is added only if the wizard
# writes exactly this fingerprint to the channel (no answer, "no" or any other value: not added; if no answer arrives within 30 minutes it is not added). In other
# non-interactive installations the key is not added. Return: 0 added (or already there), 1 not added (no confirmation or the key could not be read).
confirm_product_key() {
  local pub="$1" line fp comment answer
  case "$pub" in *[[:cntrl:]]*) warn "$(L "Yedekteki ürün SSH anahtarı tek satır değil ya da denetim karakteri içeriyor; eklenmedi." "The product SSH key in the backup is not a single line or contains a control character; it was not added.")"; return 1 ;; esac
  case "$pub" in ssh-ed25519\ *|ssh-rsa\ *|ecdsa-sha2-nistp*\ *) ;; *) warn "$(L "Yedekteki ürün SSH anahtarı tanınmadı (tek bir OpenSSH açık anahtarı değil); eklenmedi." "The product SSH key in the backup was not recognised (not a single OpenSSH public key); it was not added.")"; return 1 ;; esac
  line="$(printf '%s\n' "$pub" | ssh-keygen -lf - 2>/dev/null | head -n 1 || true)"
  fp="$(printf '%s\n' "$line" | awk '{print $2}')"
  case "$fp" in SHA256:?*) ;; *) warn "$(L "Yedekteki ürün SSH anahtarı ssh-keygen ile okunamadı; eklenmedi." "The product SSH key in the backup could not be read with ssh-keygen; it was not added.")"; return 1 ;; esac
  comment="$(printf '%s\n' "$line" | awk '{s=""; for (i = 3; i < NF; i++) s = s (s == "" ? "" : " ") $i; print s}')"
  if [ -n "$TRUST_BACKUP_SSH_KEY" ]; then
    [ "$fp" = "$TRUST_BACKUP_SSH_KEY" ] || fail "$(L "Yedekteki ürün SSH anahtarının parmak izi ($fp) --trust-backup-ssh-key ile onaylanandan ($TRUST_BACKUP_SSH_KEY) farklı: anahtar root hesabına eklenmedi, kurulum durdu. Yedek, sınandıktan sonra değişmiş ya da başka biri tarafından yazılmış olabilir; yedek yerini denetleyin." "The fingerprint of the product SSH key in the backup ($fp) differs from the approved one ($TRUST_BACKUP_SSH_KEY): the key was not added to the root account and the installation stopped. The backup may have been changed after it was tested or written by someone else; check the backup location.")"
    info "$(L "Yedekteki ürün SSH anahtarı onaylanan parmak iziyle aynı: $fp" "The product SSH key in the backup is the same as the approved fingerprint: $fp")"
    authorize_product_key "$pub" || fail "$(L "Ürünün SSH anahtarı eklenemedi (root gerekir)." "Could not add the product's SSH key (root is required).")"
    return 0
  fi
  if wizard_can_ask; then
    info "$(L "Yedekteki küme ürün SSH anahtarı ($fp) kurulum sihirbazında onay bekliyor..." "The cluster product SSH key in the backup ($fp) is waiting for approval in the installation wizard...")"
    qs "confirm product_key ${CLUSTER_MODE:-first} $fp ${comment}"
    answer=""
    read -r -t 1800 answer <&3 || answer=""
    if [ "$answer" = "$fp" ]; then
      info "$(L "Yedekteki ürün SSH anahtarı kurulum sihirbazında onaylandı: $fp" "The product SSH key in the backup was approved in the installation wizard: $fp")"
      authorize_product_key "$pub" || fail "$(L "Ürünün SSH anahtarı eklenemedi (root gerekir)." "Could not add the product's SSH key (root is required).")"
      return 0
    fi
    warn "$(L "Kurulum sihirbazında onaylanmadı: yedekteki ürün SSH anahtarı ($fp) root hesabına eklenmedi." "Not approved in the installation wizard: the product SSH key in the backup ($fp) was not added to the root account.")"
  elif can_ask; then
    echo
    echo "$(L "Yedekteki küme ürün SSH anahtarı:" "The cluster product SSH key in the backup:")"
    echo "$(L "  Parmak izi: $fp" "  Fingerprint: $fp")"
    qs_cmt="${comment:-$(L "(yok)" "(none)")}"; echo "$(L "  Yorum:      $qs_cmt" "  Comment:    $qs_cmt")"
    echo "$(L "Bu, kümenin yedekte kayıtlı ürün anahtarıdır. root hesabına eklenirse kümedeki düğümlerin control-plane'i bu sunucuya root olarak SSH" "This is the cluster's product key recorded in the backup. If it is added to the root account, the control-plane of the cluster nodes connects to this server over SSH as root")"
    echo "$(L "ile bağlanır (küme düğümü yönetimi). Yedek yerine yazabilen biri sahte bir yedekle kendi anahtarını koymuş olabilir: parmak izini" "(cluster node management). Someone who can write to the backup location may have planted their own key with a fake backup: verify the fingerprint")"
    echo "$(L "kümedeki ayakta bir düğümün arayüzünde (Küme sekmesi, ürün kimliği) ya da o düğümde 'ssh-keygen -lf /root/.ssh/authorized_keys' ile karşılaştırın." "in the interface of a running node of the cluster (Cluster tab, product identity) or on that node with 'ssh-keygen -lf /root/.ssh/authorized_keys'.")"
    printf "$(L 'Bu anahtar root hesabına eklensin mi? [e/H]: ' 'Add this key to the root account? [y/N]: ')"
    read -r answer || answer=""
    if answer_is_yes "$answer"; then authorize_product_key "$pub" || fail "$(L "Ürünün SSH anahtarı eklenemedi (root gerekir)." "Could not add the product's SSH key (root is required).")"; return 0; fi
    warn "$(L "Onaylanmadı: yedekteki ürün SSH anahtarı root hesabına eklenmedi." "Not approved: the product SSH key in the backup was not added to the root account.")"
  else
    warn "$(L "Yedekteki ürün SSH anahtarı ($fp) root hesabına eklenmedi: etkileşimsiz kurulumda parmak izi --trust-backup-ssh-key ile onaylanmalı." "The product SSH key in the backup ($fp) was not added to the root account: in a non-interactive installation the fingerprint must be approved with --trust-backup-ssh-key.")"
  fi
  warn "$(L "Sonra eklemek için parmak izini doğrulayıp şu satırı root hesabının ~/.ssh/authorized_keys dosyasına ekleyin: $pub" "To add it later, verify the fingerprint and add this line to the root account's ~/.ssh/authorized_keys: $pub")"
  return 1
}
# Podman's docker-compose provider closes its own info line with an ANSI colour code (ESC[0m); the code sticks to the start of the next line and
# control-plane outputs read with "^KEY=" do not match (clean installation test 2026-10-28: the product key could not be read). The outputs are cleaned with this.
strip_ansi() { sed "s/$(printf '\033')\[[0-9;]*[A-Za-z]//g"; }
# Cluster: the installation's own server is registered as a cluster node (docs/CLUSTER.md). The product's SSH public key is added to this server's root account
# and the control-plane connects to the server with that key (the host key must be one of those in this server's own files) and registers the node. This way
# when another server is added with "Join cluster" this server becomes the cluster's first node without asking for a password. A failure does not stop the installation.
cluster_self_enroll() {
  local addr fps out pub dir
  addr="$(host_ipv4 2>/dev/null || true)"; valid_ipv4 "$addr" || { warn "$(L "Küme: sunucunun IPv4 adresi bulunamadı; bu sunucu küme düğümü olarak kaydedilmedi." "Cluster: the server's IPv4 address was not found; this server was not registered as a cluster node.")"; return 0; }
  fps="$(host_key_fps 2>/dev/null || true)"; [ -n "${fps// /}" ] || { warn "$(L "Küme: SSH host anahtarı bulunamadı (sshd kurulu mu?); bu sunucu küme düğümü olarak kaydedilmedi." "Cluster: the SSH host key was not found (is sshd installed?); this server was not registered as a cluster node.")"; return 0; }
  dir="$(env_get QUBESIGHT_HOST_DIR || true)"; [ -n "$dir" ] || dir="$(pwd -P)"
  out="$(docker compose run --rm --no-deps -T control-plane ./control-plane -cluster-ssh-pubkey 2>&1)" || { warn "$(L "Küme: ürünün SSH anahtarı hazırlanamadı; bu sunucu küme düğümü olarak kaydedilmedi." "Cluster: the product's SSH key could not be prepared; this server was not registered as a cluster node.")"; return 0; }
  pub="$(printf '%s\n' "$out" | strip_ansi | sed -n 's/^QS_PUBKEY_B64=//p' | base64 -d 2>/dev/null || true)"
  [ -n "$pub" ] || { warn "$(L "Küme: ürünün SSH anahtarı okunamadı; bu sunucu küme düğümü olarak kaydedilmedi." "Cluster: the product's SSH key could not be read; this server was not registered as a cluster node.")"; return 0; }
  authorize_product_key "$pub" "$CLUSTER_SSH_USER" || { warn "$(L "Küme: ürünün SSH anahtarı $CLUSTER_SSH_USER hesabına eklenemedi; bu sunucu küme düğümü olarak kaydedilmedi." "Cluster: the product's SSH key could not be added to the $CLUSTER_SSH_USER account; this server was not registered as a cluster node.")"; return 0; }
  local user_args=()
  [ "$CLUSTER_SSH_USER" = root ] || user_args=(--ssh-user "$CLUSTER_SSH_USER")
  if out="$(docker compose run --rm --no-deps -T control-plane ./control-plane -cluster-self-enroll --address "$addr" --host-key-fps "$fps" --install-dir "$dir" "${user_args[@]}" 2>&1)"; then
    out="$(printf '%s\n' "$out" | strip_ansi)"
    info "$(L "Küme: ${out##*$'\n'}" "Cluster: ${out##*$'\n'}")"
  else
    local hint=""
    # A single-server installation is not affected; it is needed only when later moving to a cluster. If SSH as root is closed (PermitRootLogin no; cloud images)
    # the connection is refused: --cluster-ssh-user must be given with an account that has passwordless sudo.
    if [ "$CLUSTER_SSH_USER" = root ] && printf '%s' "$out" | grep -qi 'ssh'; then
      hint="$(L " — root ile SSH kapalı olabilir (PermitRootLogin no): parolasız sudo'lu bir hesapla ./install.sh --cluster-ssh-user <hesap> çalıştırın" " — SSH as root may be disabled (PermitRootLogin no): run ./install.sh --cluster-ssh-user <account> with an account that has passwordless sudo")"
    fi
    warn "$(L "Küme: bu sunucu küme düğümü olarak kaydedilemedi; tek sunucu çalışmasını etkilemez, yalnız sonradan kümeye geçmek için gerekir (Kümeye kat'tan önce \"Küme düğümü ekle\" ile kaydedilebilir): ${out##*$'\n'}${hint}" "Cluster: this server could not be registered as a cluster node; this does not affect single-server operation, it is only needed to move to a cluster later (it can be registered with \"Add cluster node\" before Join cluster): ${out##*$'\n'}${hint}")"
  fi
}
iface_of() { ip -o -4 addr show 2>/dev/null | awk -v ip="$1" '{split($4,a,"/"); if (a[1]==ip) {print $2" "a[2]; exit}}'; }
vip_container_peers() { docker inspect -f '{{range .Config.Env}}{{println .}}{{end}}' qs-keepalived 2>/dev/null | sed -n 's/^QS_PEERS=//p'; }
check_vip() { # check_vip ADDRESS[/PREFIX] -> VIP_ADDR, VIP_PREFIX, VIP_IFACE; exits if not suitable
  local addr="${1%%/*}" prefix="" hip ifl n h m
  case "$1" in */*) prefix="${1#*/}" ;; esac
  valid_ipv4 "$addr" || fail "$(L "--vip: geçerli bir IPv4 adresi değil: $addr" "--vip: not a valid IPv4 address: $addr")"
  have ip || fail "$(L "--vip için 'ip' komutu gerekir (iproute2)" "--vip needs the 'ip' command (iproute2)")"
  hip="$(host_ipv4)"; valid_ipv4 "$hip" || fail "$(L "--vip: sunucunun IPv4 adresi bulunamadı (--public-host ile verin)" "--vip: the server's IPv4 address was not found (give it with --public-host)")"
  ifl="$(iface_of "$hip")"; [ -n "$ifl" ] || fail "$(L "--vip: $hip adresini taşıyan arayüz bulunamadı" "--vip: no interface carrying the address $hip was found")"
  VIP_IFACE="${ifl% *}"; [ -n "$prefix" ] || prefix="${ifl#* }"
  case "$prefix" in ''|*[!0-9]*) fail "$(L "--vip: ön ek bir sayı olmalı" "--vip: the prefix must be a number")" ;; esac
  { [ "$prefix" -ge 8 ] && [ "$prefix" -le 30 ]; } || fail "$(L "--vip: ön ek 8 ile 30 arasında olmalı" "--vip: the prefix must be between 8 and 30")"
  [ "$addr" != "$hip" ] || fail "$(L "--vip: sanal IP sunucunun kendi adresi olamaz ($hip)" "--vip: the virtual IP cannot be the server's own address ($hip)")"
  m=$(( (0xFFFFFFFF << (32 - prefix)) & 0xFFFFFFFF )); n=$(( $(ipv4_int "$addr") & m )); h=$(( $(ipv4_int "$hip") & m ))
  [ "$n" = "$h" ] || fail "$(L "--vip: $addr/$prefix sunucunun alt ağında değil ($hip, $VIP_IFACE)" "--vip: $addr/$prefix is not in the server's subnet ($hip, $VIP_IFACE)")"
  [ "$(ipv4_int "$addr")" != "$n" ] && [ "$(( $(ipv4_int "$addr") | (~m & 0xFFFFFFFF) ))" != "$(ipv4_int "$addr")" ] || fail "$(L "--vip: ağ ya da yayın adresi sanal IP olamaz" "--vip: the network or broadcast address cannot be the virtual IP")"
  if [ -n "$(iface_of "$addr")" ]; then
    : # the address is on this server (from a previous installation): the free-on-network check is unnecessary
  else
    # Duplicate address check: arping -D gives 0 if no reply comes, 1 if one does. If there is no arping on the server, the busybox arping in the keepalived image.
    local rc=0
    if have arping; then
      arping -D -c 2 -w 3 -I "$VIP_IFACE" "$addr" >/dev/null 2>&1 || rc=$?
    elif ensure_vip_image; then
      docker run --rm --network host --cap-add NET_RAW --entrypoint arping "$VIP_IMAGE" -D -c 2 -w 3 -I "$VIP_IFACE" "$addr" >/dev/null 2>&1 || rc=$?
    else
      rc=127
    fi
    case "$rc" in
      0) ;;
      1) fail "$(L "--vip: $addr ağda başka bir cihazda kullanımda (arping yanıt aldı)" "--vip: $addr is in use by another device on the network (arping got a reply)")" ;;
      *) warn "$(L "$addr adresinin ağda boş olduğu denetlenemedi (arping çıkış kodu $rc)" "Could not check that the address $addr is free on the network (arping exit code $rc)")" ;;
    esac
  fi
  bp="$(env_get BIND_PUBLIC)"; [ -z "$bp" ] || [ "$bp" = 0.0.0.0 ] || fail "$(L "--vip: BIND_PUBLIC=$bp iken sanal IP'ye gelen loglar içeri yönlendirilmez; sanal IP için 0.0.0.0 olmalı" "--vip: with BIND_PUBLIC=$bp, logs arriving at the virtual IP are not forwarded inside; it must be 0.0.0.0 for a virtual IP")"
  VIP_ADDR="$addr"; VIP_PREFIX="$prefix"
}
VIP_ADDR=""; VIP_PREFIX=""; VIP_IFACE=""
if [ -z "$VIP_ACTION" ] && ! grep -qE '^QUBESIGHT_INGEST_VIP=' "$ENV_FILE" && [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; then
  printf "$(L 'Log girişi için sanal IP (önerilir; kaynaklar bu adrese gönderir, küme kurulunca sağlıklı sunucuya geçer). Boş: yok [ör. 192.168.1.200/24]: ' 'Virtual IP for log ingest (recommended; sources send to this address, and when a cluster is formed it moves to the healthy server). Empty: none [e.g. a free address in the server subnet with its prefix, such as /24]: ')"
  read -r answer || answer=""
  # An empty answer means "none": on restore from a backup the virtual IP in the backup is not applied either.
  if [ -n "$answer" ]; then VIP_ARG="$answer"; VIP_ACTION=set; else env_force QUBESIGHT_INGEST_VIP ""; VIP_DECLINED=1; fi
fi
# If no virtual IP was chosen without being asked (wizard, --yes, no terminal) "none" is recorded: an ./install.sh run later from a terminal does not
# ask this decision again (2.0.108 package tests: after a wizard installation the question came again). The virtual IP of a restore from a backup
# (VIP_DECLINED=0, below) is not affected.
if [ -z "$VIP_ACTION" ] && ! grep -qE '^QUBESIGHT_INGEST_VIP=' "$ENV_FILE"; then env_force QUBESIGHT_INGEST_VIP ""; fi
case "$VIP_ACTION" in
  set)
    check_vip "$VIP_ARG"
    env_force QUBESIGHT_INGEST_VIP "$VIP_ADDR"; env_force QUBESIGHT_INGEST_VIP_PREFIX "$VIP_PREFIX"; env_force QUBESIGHT_INGEST_IFACE "$VIP_IFACE"
    info "$(L "Sanal IP: $VIP_ADDR/$VIP_PREFIX ($VIP_IFACE). Log kaynaklarını (Guardium syslog ve SNMP hedefi dahil) bu adrese yönlendirin." "Virtual IP: $VIP_ADDR/$VIP_PREFIX ($VIP_IFACE). Point the log sources (including the Guardium syslog and SNMP target) to this address.")"
    ;;
  drop) env_force QUBESIGHT_INGEST_VIP ""; env_force QUBESIGHT_INGEST_VIP_PREFIX ""; env_force QUBESIGHT_INGEST_IFACE "" ;;
esac
if [ -z "$VIP_ACTION" ] && [ -n "$(env_get QUBESIGHT_INGEST_VIP)" ]; then
  VIP_ADDR="$(env_get QUBESIGHT_INGEST_VIP)"; VIP_PREFIX="$(env_get QUBESIGHT_INGEST_VIP_PREFIX)"; VIP_IFACE="$(env_get QUBESIGHT_INGEST_IFACE)"
fi
# The UI is also opened from the virtual IP (https://<virtual IP>:3000): the self-signed certificate must cover that address too, otherwise the browser rejects the name.
if [ -n "$VIP_ADDR" ] && [ "$(env_get GATEWAY_TLS)" != off ]; then
  case ",$(env_get GATEWAY_TLS_HOSTS)," in *",$VIP_ADDR,"*) ;; *) env_force GATEWAY_TLS_HOSTS "$(env_get GATEWAY_TLS_HOSTS),$VIP_ADDR" ;; esac
fi

# ---------------------------------------------------------------- hot / cold data
# Hot: the last HOT_DAYS days in ClickHouse (fast queries). Cold: every 10-minute block is written as Parquet to an Object Lock (COMPLIANCE) S3/MinIO
# bucket and stays locked for COLD_YEARS years. The control-plane creates the bucket; the installation only writes the choice to .env
# (QUBESIGHT_HOT_DAYS, QUBESIGHT_COLD_*). The control-plane reads these only at first start (when the setting has never been saved); afterwards it is from the UI.
# The vault (a locked store on another server) is an Enterprise feature (immutable_vault). The installation sets up the vault without a licence too (it does not stop the installation);
# managing or changing it later (Backup -> Cold store) needs an Enterprise licence. A locked store on the same server (local) is Community.
vault_licence_note() {
  warn "$(L "Kasa (başka sunucudaki kilitli depo) Enterprise özelliğidir: kurulum kasayı lisanssız da kurar, ancak kasayı sonradan yönetmek ya da değiştirmek Enterprise lisansı ister. Bu sunucudaki kilitli depo (local) Community'dir." "The vault (a locked store on another server) is an Enterprise feature: the installation sets up the vault without a licence, but managing or changing it afterwards needs an Enterprise licence. The locked store on this server (local) is Community.")"
}
# SSH host key fingerprints of the vault server (shown for confirmation; compare with ssh-keygen -lf on the server's console).
vault_scan_keys() { ssh-keyscan -T 8 -p "${2:-22}" "$1" 2>/dev/null | ssh-keygen -lf - 2>/dev/null; }
ask_number() { # ask_number VARIABLE PROMPT DEFAULT VALIDATOR WARNING
  local answer
  while :; do
    printf '%s [%s]: ' "$2" "$3"
    read_or_fail answer
    answer="${answer:-$3}"
    if "$4" "$answer"; then printf -v "$1" '%s' "$answer"; return 0; fi
    warn "$5"
  done
}
ask_cold_tier() {
  local answer def
  echo
  echo "$(L "Veri saklama: sıcak veri ClickHouse'ta hızlı sorgulanır; soğuk depoda her 10 dakikalık blok değiştirilemez (Object Lock) bir dosya olarak saklanır." "Data retention: hot data is queried fast in ClickHouse; in the cold store every 10-minute block is kept as an immutable (Object Lock) file.")"
  if [ -z "$HOT_MODE" ]; then
    # Default disk usage (product decision: as much data as the disk allows stays hot); on a re-run the existing choice is kept.
    def=2; [ "$(env_get QUBESIGHT_HOT_MODE)" = days ] && def=1
    while :; do
      printf "$(L 'Sıcak veri sınırı: [1] Gün sayısı (son N gün)  [2] Disk doluluğu (disk %%85-90 dolana kadar mümkün olduğunca çok veri)  [%s]: ' 'Hot data limit: [1] Number of days (last N days)  [2] Disk usage (as much data as possible until the disk is 85-90%% full)  [%s]: ')" "$def"
      read_or_fail answer
      [ -n "$answer" ] || answer="$def"
      case "$answer" in 1) HOT_MODE=days ;; 2) HOT_MODE=disk ;; *) warn "$(L "1 ya da 2 girin." "Enter 1 or 2.")"; continue ;; esac
      break
    done
  fi
  if [ "$HOT_MODE" = disk ]; then
    if [ -z "$HOT_DISK_PERCENT" ]; then
      def="$(env_get QUBESIGHT_HOT_DISK_PERCENT)"; valid_hot_percent "$def" || def=85
      ask_number HOT_DISK_PERCENT "$(L "Sıcak veri: ClickHouse diski yüzde kaç dolana kadar tutulsun? (50-95; dolunca en eski aylar sıcaktan düşer, kilitli depoda kalır)" "Hot data: at what disk percentage should the ClickHouse disk be kept? (50-95; when it fills the oldest months leave hot and stay in the locked store)")" "$def" valid_hot_percent "$(L "50 ile 95 arasında bir yüzde girin." "Enter a percentage between 50 and 95.")"
    fi
  elif [ -z "$HOT_DAYS" ]; then
    def="$(env_get QUBESIGHT_HOT_DAYS)"; valid_hot_days "$def" || def=365
    ask_number HOT_DAYS "$(L "Sıcak veri: son kaç gün ClickHouse'ta tutulsun? (en az 7; 365 = 1 yıl; disk önce dolarsa en eski aylar yine sıcaktan düşer)" "Hot data: how many days should be kept in ClickHouse? (at least 7; 365 = 1 year; if the disk fills first the oldest months still leave hot)")" "$def" valid_hot_days "$(L "7 ile 3650 arasında bir gün sayısı girin." "Enter a number of days between 7 and 3650.")"
  fi
  info "$(L "Öneri: şirketinizin kendi S3'ü (sistem ekibiniz yönetir) arşiv için ilk tercihtir (seçenek 3). Ürün yönetimli yerel MinIO, böyle bir S3'ü olmayan kurulumlar içindir; sonradan şirketin S3'üne taşıyabilirsiniz. Küme kurarsanız arşiv tanık düğüme taşınır; tanığın diskini buna göre seçin." "Recommendation: your company's own S3 (managed by your systems team) is the first choice for the archive (option 3). The product-managed local MinIO is for installations that have no such S3; you can move to the company S3 later. If you set up a cluster the archive moves to the witness node; choose the witness disk accordingly.")"
  [ "$QS_MSG_LANG" != tr ] || info "Recommended: your company's own S3 (managed by your systems team) is the first choice for the archive (option 3). The product-managed local MinIO is for installs without such an S3, and you can move it to your company S3 later. If you form a cluster, the archive moves to the witness node; size the witness disk accordingly."
  while :; do
    printf "$(L 'Soğuk depo nerede olsun? [1] Bu sunucuda yerel MinIO (Community)  [2] Başka sunucuya MinIO kasası kur (Enterprise)  [3] Hazır harici S3/MinIO (Enterprise)  [4] Soğuk depo yok  [1]: ' 'Where should the cold store be? [1] Local MinIO on this server (Community)  [2] Set up a MinIO vault on another server (Enterprise)  [3] Ready external S3/MinIO (Enterprise)  [4] No cold store  [1]: ')"
    read_or_fail answer
    case "$answer" in ''|1) COLD_MODE=local ;; 2) COLD_MODE=vault ;; 3) COLD_MODE=external ;; 4) COLD_MODE=off ;; *) warn "$(L "1, 2, 3 ya da 4 girin." "Enter 1, 2, 3 or 4.")"; continue ;; esac
    [ "$COLD_MODE" != off ] || return 0
    def="$(env_get QUBESIGHT_COLD_YEARS)"; valid_cold_years "$def" || def=5
    [ -n "$COLD_YEARS" ] && def="$COLD_YEARS"
    ask_number COLD_YEARS "$(L "Soğuk veri kaç yıl kilitli saklansın? (1-30)" "For how many years should cold data be kept locked? (1-30)")" "$def" valid_cold_years "$(L "1 ile 30 arasında bir yıl sayısı girin." "Enter a number of years between 1 and 30.")"
    if [ "$COLD_MODE" = vault ]; then
      vault_licence_note
      while :; do
        printf "$(L 'Kasa sunucusunun adresi (IP ya da ad): ' 'Vault server address (IP or name): ')"
        read_or_fail VAULT_HOST
        valid_vault_host "$VAULT_HOST" && break
        warn "$(L "Geçerli bir IP adresi ya da ad girin." "Enter a valid IP address or name.")"
      done
      printf "$(L 'SSH kullanıcısı [root]: ' 'SSH user [root]: ')"; read_or_fail answer; VAULT_SSH_USER="${answer:-root}"
      printf "$(L 'SSH portu [22]: ' 'SSH port [22]: ')"; read_or_fail answer; VAULT_SSH_PORT="${answer:-22}"
      keys="$(vault_scan_keys "$VAULT_HOST" "$VAULT_SSH_PORT" || true)"
      [ -n "$keys" ] || { warn "$(L "$VAULT_HOST:$VAULT_SSH_PORT SSH host anahtarı okunamadı (sunucu açık ve SSH erişilebilir mi?)." "Could not read the SSH host key of $VAULT_HOST:$VAULT_SSH_PORT (is the server up and SSH reachable?).")"; continue; }
      echo "$(L "Sunucunun SSH host anahtarları (sunucunun konsolunda 'ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub' ile karşılaştırın):" "The server's SSH host keys (compare with 'ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub' on the server's console):")"
      printf '  %s\n' "$keys" | sed 's/^  */  /'
      VAULT_HOST_KEY="$(printf '%s\n' "$keys" | awk '/ED25519/{print $2; exit}')"
      [ -n "$VAULT_HOST_KEY" ] || VAULT_HOST_KEY="$(printf '%s\n' "$keys" | awk 'NR==1{print $2}')"
      printf "$(L 'Parmak izi %s doğru mu? [e/H]: ' 'Is the fingerprint %s correct? [y/N]: ')" "$VAULT_HOST_KEY"; read_or_fail answer
      answer_is_yes "$answer" || { warn "$(L "Onaylanmadı." "Not approved.")"; continue; }
      printf "$(L '%s@%s parolası (bir kez kullanılır, saklanmaz; ekranda görünmez): ' 'Password of %s@%s (used once, not stored; not shown on screen): ')" "$VAULT_SSH_USER" "$VAULT_HOST"
      IFS= read -rs VAULT_SSH_PASSWORD || fail "$(L "Yanıt okunamadı (girdi kapandı)." "Could not read the answer (input closed).")"
      echo
    fi
    if [ "$COLD_MODE" = external ]; then
      while :; do
        printf "$(L 'Harici depo adresi (HOST:PORT, ör. 192.0.2.20:9100): ' 'External store address (HOST:PORT, e.g. 192.0.2.20:9100): ')"
        read_or_fail COLD_ENDPOINT
        COLD_SECURE=""; normalize_cold_endpoint
        valid_cold_endpoint "$COLD_ENDPOINT" && break
        warn "$(L "HOST:PORT biçiminde girin; adda alt çizgi olamaz (S3 adres kuralı: IP ya da geçerli bir DNS adı)." "Enter it as HOST:PORT; the name cannot contain an underscore (S3 address rule: an IP or a valid DNS name).")"
      done
      if [ -z "$COLD_SECURE" ]; then
        printf "$(L 'HTTPS ile bağlanılsın mı? [e/H]: ' 'Connect over HTTPS? [y/N]: ')"
        read_or_fail answer
        if answer_is_yes "$answer"; then COLD_SECURE=true; else COLD_SECURE=false; fi
      fi
      while :; do
        def="${COLD_BUCKET:-qubesight-worm}"
        printf "$(L 'Bucket adı (Object Lock ile control-plane oluşturur) [%s]: ' 'Bucket name (the control-plane creates it with Object Lock) [%s]: ')" "$def"
        read_or_fail answer
        answer="${answer:-$def}"
        valid_cold_bucket "$answer" && { COLD_BUCKET="$answer"; break; }
        warn "$(L "3-63 karakter: küçük harf, rakam, '.', '-' (harf ya da rakamla başlayıp biter)." "3-63 characters: lowercase letters, digits, '.', '-' (starts and ends with a letter or digit).")"
      done
      while :; do
        printf "$(L 'Erişim anahtarı (access key): ' 'Access key: ')"
        read_or_fail COLD_ACCESS_KEY
        valid_cold_key "$COLD_ACCESS_KEY" 3 && break
        warn "$(L "3-128 karakter; boşluk, tırnak, \$, # ve \\ içeremez." "3-128 characters; it cannot contain spaces, quotes, \$, # or \\.")"
      done
      while :; do
        printf "$(L 'Gizli anahtar (secret key; ekranda görünmez): ' 'Secret key (not shown on screen): ')"
        IFS= read -rs COLD_SECRET_KEY || fail "$(L "Yanıt okunamadı (girdi kapandı)." "Could not read the answer (input closed).")"
        echo
        valid_cold_key "$COLD_SECRET_KEY" 8 && break
        warn "$(L "8-128 karakter; boşluk, tırnak, \$, # ve \\ içeremez." "8-128 characters; it cannot contain spaces, quotes, \$, # or \\.")"
      done
    fi
    warn "$(L "Soğuk depodaki dosyalar ${COLD_YEARS} yıl KİLİTLİ kalır (Object Lock, COMPLIANCE): süre dolmadan yönetici dahil kimse silemez ya da değiştiremez, bucket silinemez ve bu alan boşaltılamaz. Disk kapasitesini buna göre planlayın." "Files in the cold store stay LOCKED for ${COLD_YEARS} years (Object Lock, COMPLIANCE): until the period ends nobody, administrator included, can delete or change them, the bucket cannot be deleted and this space cannot be freed. Plan the disk capacity accordingly.")"
    [ "$COLD_MODE" != local ] || warn "$(L "Yerel MinIO bu sunucudadır: uygulama ve veritabanı yöneticisine karşı korur, sunucunun root kullanıcısına (diski silmeye) karşı korumaz. Tam koruma için harici depo (Enterprise)." "The local MinIO is on this server: it protects against the application and database administrator, not against the server's root user (wiping the disk). For full protection use an external store (Enterprise).")"
    printf "$(L 'Bu seçimi onaylıyor musunuz? [E/h]: ' 'Do you confirm this choice? [Y/n]: ')"
    read_or_fail answer
    if answer_is_no "$answer"; then COLD_YEARS=""; COLD_BUCKET=""; continue; fi
    return 0
  done
}

cold_existing_mode="$(env_get QUBESIGHT_COLD_MODE)"
if [ -z "$COLD_MODE" ] && [ -z "$cold_existing_mode" ]; then
  if [ -n "$RESTORE_FROM" ]; then
    # Disaster recovery: the cold store (vault) setting comes from PostgreSQL with the backup; a new local MinIO is not started.
    COLD_MODE=off
    info "$(L "Soğuk depo: ayarı yedekten gelir (kilitli depo); bu kurulumda yerel MinIO açılmaz." "Cold store: the setting comes from the backup (locked store); the local MinIO is not started in this installation.")"
  elif [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; then
    ask_cold_tier
  elif [ "$ENV_CREATED" = 1 ]; then
    COLD_MODE=local
    info "$(L "Soğuk depo: yerel MinIO (varsayılan; başka bir seçim için --cold-mode external|off)." "Cold store: local MinIO (default; for another choice use --cold-mode external|off).")"
  else
    [ -z "$HOT_DAYS$HOT_DISK_PERCENT$COLD_YEARS$COLD_BUCKET" ] || warn "$(L "--hot-days/--hot-disk-percent/--cold-years/--cold-bucket yok sayıldı: bu kurulumda soğuk depo seçilmemiş; --cold-mode local|external|off ile birlikte verin." "--hot-days/--hot-disk-percent/--cold-years/--cold-bucket were ignored: no cold store is selected in this installation; give them together with --cold-mode local|external|off.")"
    info "$(L "Bu kurulumda soğuk depo ayarı yok (veri yalnız ClickHouse'ta). Açmak için: ./install.sh --cold-mode local (ya da external)." "This installation has no cold store setting (data only in ClickHouse). To turn it on: ./install.sh --cold-mode local (or external).")"
  fi
fi
if [ -n "$COLD_MODE" ] && [ -n "$cold_existing_mode" ] && [ "$COLD_MODE" != "$cold_existing_mode" ]; then
  warn "$(L "Soğuk depo seçimi $cold_existing_mode → $COLD_MODE olarak .env'ye yazılıyor. control-plane bu değerleri yalnızca ilk açılışta okur: çalışan bir kurulumda ayarı arayüzden değiştirin. Kilitli dosyalar eski depoda süreleri dolana kadar kalır." "The cold store choice is being written to .env as $cold_existing_mode → $COLD_MODE. The control-plane reads these values only at first start: on a running installation change the setting from the UI. Locked files stay in the old store until their periods end.")"
fi
COLD_MODE_FINAL="${COLD_MODE:-$cold_existing_mode}"
if [ -n "$COLD_MODE_FINAL" ]; then
  env_force QUBESIGHT_COLD_MODE "$COLD_MODE_FINAL"
  if [ -n "$HOT_DAYS" ]; then env_force QUBESIGHT_HOT_DAYS "$HOT_DAYS"; else env_set QUBESIGHT_HOT_DAYS "365"; fi
  if [ -n "$COLD_YEARS" ]; then env_force QUBESIGHT_COLD_YEARS "$COLD_YEARS"; else env_set QUBESIGHT_COLD_YEARS "5"; fi
  if [ -n "$HOT_MODE" ]; then env_force QUBESIGHT_HOT_MODE "$HOT_MODE"; else env_set QUBESIGHT_HOT_MODE "disk"; fi
  if [ -n "$HOT_DISK_PERCENT" ]; then env_force QUBESIGHT_HOT_DISK_PERCENT "$HOT_DISK_PERCENT"; else env_set QUBESIGHT_HOT_DISK_PERCENT "85"; fi
  if [ "$COLD_MODE_FINAL" != off ] && { [ -z "$BACKUP_LOCATION" ] || [ "$BACKUP_LOCATION" = minio ]; }; then
    # The backup location is the vault (the control-plane reads it only at first start, when the backup setting has never been saved).
    env_set QUBESIGHT_BACKUP_METHOD "minio"
    if [ -n "$BACKUP_LOCK_DAYS" ]; then env_force QUBESIGHT_BACKUP_LOCK_DAYS "$BACKUP_LOCK_DAYS"; else env_set QUBESIGHT_BACKUP_LOCK_DAYS "30"; fi
  fi
  if [ -n "$COLD_BUCKET" ]; then env_force QUBESIGHT_COLD_S3_BUCKET "$COLD_BUCKET"; else env_set QUBESIGHT_COLD_S3_BUCKET "qubesight-worm"; fi
  [ -z "$COLD_LOCK_MODE" ] || env_force QUBESIGHT_COLD_LOCK_MODE "$COLD_LOCK_MODE"
  case "$COLD_MODE_FINAL" in
    local)
      # If MinIO has never been started (minio_data empty) the old fixed/weak root credentials are replaced with new ones.
      if ! minio_has_data; then
        case "$(env_get MINIO_ROOT_USER)" in qubesight|minioadmin) env_force MINIO_ROOT_USER "qsminio$(rand_hex 6)" ;; esac
        minio_pw="$(env_get MINIO_ROOT_PASSWORD)"
        if [ "${#minio_pw}" -lt 16 ] || [ "$minio_pw" = minioadmin ]; then env_force MINIO_ROOT_PASSWORD "$(rand_hex 16)"; fi
        unset minio_pw
      fi
      # The control-plane connects to MinIO by the compose service name (the container name qubesight_minio contains an underscore: it cannot be an S3 address).
      env_force QUBESIGHT_COLD_S3_ENDPOINT "minio:9000"
      env_force QUBESIGHT_COLD_S3_SECURE "false"
      env_force QUBESIGHT_COLD_S3_ACCESS_KEY "$(env_get MINIO_ROOT_USER)"
      env_force QUBESIGHT_COLD_S3_SECRET_KEY "$(env_get MINIO_ROOT_PASSWORD)"
      if ! has_profile minio; then
        add_profile minio
        env_force COMPOSE_PROFILES "$profiles"
        write_optional_nodes
        [ "$MINIO_ACTION" != drop ] || info "$(L "MinIO soğuk depo için açık kalıyor (--no-minio yalnızca ClickHouse'un S3 katmanını kapattı)." "MinIO stays on for the cold store (--no-minio only turned off ClickHouse's S3 tier).")"
      fi
      ;;
    vault)
      # The vault installation is done after the services are up and writes the setting to PostgreSQL; .env holds only the server (not a secret).
      [ -z "$VAULT_HOST" ] || env_force QUBESIGHT_VAULT_HOST "$VAULT_HOST"
      [ -z "$VAULT_HOST_KEY" ] || env_force QUBESIGHT_VAULT_HOST_KEY "$VAULT_HOST_KEY"
      [ -z "$VAULT_SSH_USER" ] || env_force QUBESIGHT_VAULT_SSH_USER "$VAULT_SSH_USER"
      [ -z "$VAULT_SSH_PORT" ] || env_force QUBESIGHT_VAULT_SSH_PORT "$VAULT_SSH_PORT"
      [ -z "$VAULT_PORT" ] || env_force QUBESIGHT_VAULT_PORT "$VAULT_PORT"
      { [ -n "$(env_get QUBESIGHT_VAULT_HOST)" ] && [ -n "$(env_get QUBESIGHT_VAULT_HOST_KEY)" ]; } \
        || fail "$(L "--cold-mode vault için --vault-host ve onaylanmış --vault-host-key gerekir" "--cold-mode vault needs --vault-host and an approved --vault-host-key")"
      ;;
    external)
      [ -z "$COLD_AUTH" ] || env_force QUBESIGHT_COLD_S3_AUTH "$([ "$COLD_AUTH" = iam ] && echo iam || true)"
      [ -z "$COLD_REGION" ] || env_force QUBESIGHT_COLD_S3_REGION "$COLD_REGION"
      if [ "$(env_get QUBESIGHT_COLD_S3_AUTH)" = iam ]; then
        # Cloud identity (AWS instance role): no key; ClickHouse s3() uses the role too (use_environment_credentials).
        if [ "$cold_existing_mode" != external ] && [ -z "$COLD_ENDPOINT" ]; then
          fail "$(L "--cold-mode external --cold-auth iam için --cold-endpoint gerekir (ör. s3.us-east-1.amazonaws.com:443)" "--cold-mode external --cold-auth iam needs --cold-endpoint (e.g. s3.us-east-1.amazonaws.com:443)")"
        fi
        [ -z "$COLD_ENDPOINT" ] || env_force QUBESIGHT_COLD_S3_ENDPOINT "$COLD_ENDPOINT"
        [ -z "$COLD_SECURE" ] || env_force QUBESIGHT_COLD_S3_SECURE "$COLD_SECURE"
        env_set QUBESIGHT_COLD_S3_SECURE "true"
        env_force QUBESIGHT_COLD_S3_ACCESS_KEY ""
        env_force QUBESIGHT_COLD_S3_SECRET_KEY ""
        env_force CLICKHOUSE_S3_AUTH_CONFIG "./pipeline/clickhouse/s3-auth.instance-role.xml"
        valid_cold_endpoint "$(env_get QUBESIGHT_COLD_S3_ENDPOINT)" || fail "$(L ".env'deki harici soğuk depo adresi geçersiz: --cold-endpoint yeniden verin" "The external cold store address in .env is invalid: give --cold-endpoint again")"
      else
        if [ "$cold_existing_mode" != external ] && { [ -z "$COLD_ENDPOINT" ] || [ -z "$COLD_ACCESS_KEY" ] || [ -z "$COLD_SECRET_KEY" ]; }; then
          fail "$(L "--cold-mode external için --cold-endpoint, --cold-access-key ve gizli anahtar (QUBESIGHT_COLD_S3_SECRET_KEY ortam değişkeni ya da --cold-secret-key) gerekir" "--cold-mode external needs --cold-endpoint, --cold-access-key and the secret key (the QUBESIGHT_COLD_S3_SECRET_KEY environment variable or --cold-secret-key)")"
        fi
        [ -z "$COLD_ENDPOINT" ] || env_force QUBESIGHT_COLD_S3_ENDPOINT "$COLD_ENDPOINT"
        [ -z "$COLD_SECURE" ] || env_force QUBESIGHT_COLD_S3_SECURE "$COLD_SECURE"
        env_set QUBESIGHT_COLD_S3_SECURE "false"
        [ -z "$COLD_ACCESS_KEY" ] || env_force QUBESIGHT_COLD_S3_ACCESS_KEY "$COLD_ACCESS_KEY"
        [ -z "$COLD_SECRET_KEY" ] || env_force QUBESIGHT_COLD_S3_SECRET_KEY "$COLD_SECRET_KEY"
        valid_cold_endpoint "$(env_get QUBESIGHT_COLD_S3_ENDPOINT)" && [ -n "$(env_get QUBESIGHT_COLD_S3_ACCESS_KEY)" ] && [ -n "$(env_get QUBESIGHT_COLD_S3_SECRET_KEY)" ] \
          || fail "$(L ".env'deki harici soğuk depo ayarı eksik: --cold-endpoint, --cold-access-key ve gizli anahtarı yeniden verin" "The external cold store setting in .env is incomplete: give --cold-endpoint, --cold-access-key and the secret key again")"
      fi
      ;;
  esac
fi
COLD_SECRET_KEY=""

# ---------------------------------------------------------------- backup location
# The settings backup, the ClickHouse backup (except the activity table) and the off-server copy of the activity logs. In the locked store the logs are already there;
# on SFTP they are copied encrypted every day. SFTP secrets are not written to .env: when the services are healthy they are given to the control-plane through standard input
# (-set-backup-destination) and stored encrypted in PostgreSQL.
ask_backup_sftp() {
  local answer keys
  while :; do
    printf "$(L 'SFTP sunucusu (IP ya da ad): ' 'SFTP server (IP or name): ')"
    read_or_fail BACKUP_SFTP_HOST
    valid_vault_host "$BACKUP_SFTP_HOST" || { warn "$(L "Geçerli bir IP adresi ya da ad girin." "Enter a valid IP address or name.")"; continue; }
    printf "$(L 'SSH portu [22]: ' 'SSH port [22]: ')"; read_or_fail answer; BACKUP_SFTP_PORT="${answer:-22}"
    valid_port "$BACKUP_SFTP_PORT" || { warn "$(L "1-65535 arasında bir port girin." "Enter a port between 1 and 65535.")"; continue; }
    printf "$(L 'Kullanıcı: ' 'User: ')"; read_or_fail BACKUP_SFTP_USER
    printf '%s' "$BACKUP_SFTP_USER" | grep -Eq '^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$' || { warn "$(L "Geçerli bir kullanıcı adı girin." "Enter a valid user name.")"; continue; }
    printf "$(L 'Yedek dizini [/srv/qubesight-yedek]: ' 'Backup directory [/srv/qubesight-yedek]: ')"; read_or_fail answer; BACKUP_SFTP_PATH="${answer:-/srv/qubesight-yedek}"
    valid_sftp_path "$BACKUP_SFTP_PATH" || { warn "$(L "Mutlak bir dizin girin (/ ile başlar, kök değil; sonda /, boşluk, tırnak, . ya da .. bölüm içermez)." "Enter an absolute directory (starts with /, not the root; no trailing /, no spaces, quotes, or . or .. segments).")"; continue; }
    keys="$(vault_scan_keys "$BACKUP_SFTP_HOST" "$BACKUP_SFTP_PORT" || true)"
    [ -n "$keys" ] || { warn "$(L "$BACKUP_SFTP_HOST:$BACKUP_SFTP_PORT SSH host anahtarı okunamadı (sunucu açık ve SSH erişilebilir mi?)." "Could not read the SSH host key of $BACKUP_SFTP_HOST:$BACKUP_SFTP_PORT (is the server up and SSH reachable?).")"; continue; }
    echo "$(L "Sunucunun SSH host anahtarları (sunucunun konsolunda 'ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub' ile karşılaştırın):" "The server's SSH host keys (compare with 'ssh-keygen -lf /etc/ssh/ssh_host_ed25519_key.pub' on the server's console):")"
    printf '  %s\n' "$keys" | sed 's/^  */  /'
    BACKUP_SFTP_HOST_KEY="$(printf '%s\n' "$keys" | awk '/ED25519/{print $2; exit}')"
    [ -n "$BACKUP_SFTP_HOST_KEY" ] || BACKUP_SFTP_HOST_KEY="$(printf '%s\n' "$keys" | awk 'NR==1{print $2}')"
    printf "$(L 'Parmak izi %s doğru mu? [e/H]: ' 'Is the fingerprint %s correct? [y/N]: ')" "$BACKUP_SFTP_HOST_KEY"; read_or_fail answer
    answer_is_yes "$answer" || { warn "$(L "Onaylanmadı." "Not approved.")"; BACKUP_SFTP_HOST_KEY=""; continue; }
    printf "$(L '%s@%s parolası (boş bırakırsanız özel anahtar dosyası sorulur; ekranda görünmez): ' 'Password of %s@%s (if left empty, the private key file is asked; not shown on screen): ')" "$BACKUP_SFTP_USER" "$BACKUP_SFTP_HOST"
    IFS= read -rs BACKUP_SFTP_PASSWORD || fail "$(L "Yanıt okunamadı (girdi kapandı)." "Could not read the answer (input closed).")"
    echo
    if [ -z "$BACKUP_SFTP_PASSWORD" ]; then
      printf "$(L 'Özel anahtar dosyası (parolasız, ör. /root/.ssh/id_ed25519): ' 'Private key file (without a passphrase, e.g. /root/.ssh/id_ed25519): ')"
      read_or_fail BACKUP_SFTP_KEY_FILE
      [ -r "$BACKUP_SFTP_KEY_FILE" ] || { warn "$(L "Dosya okunamıyor: $BACKUP_SFTP_KEY_FILE" "The file is not readable: $BACKUP_SFTP_KEY_FILE")"; BACKUP_SFTP_KEY_FILE=""; continue; }
    fi
    return 0
  done
}
ask_backup_location() {
  local answer def
  echo
  echo "$(L "Yedek yeri: ayar yedeği, ClickHouse yedeği ve aktivite loglarının sunucu dışındaki kopyası buraya gider (hepsi yedek parolasıyla şifreli)." "Backup location: the settings backup, the ClickHouse backup and the off-server copy of the activity logs go here (all encrypted with the backup passphrase).")"
  while :; do
    if [ "${COLD_MODE_FINAL:-off}" != off ]; then
      printf "$(L 'Yedek yeri: [1] Kilitli depo (soğuk depo; loglar zaten orada)  [2] SFTP (herhangi bir Linux sunucusu)  [3] Sonra seçeceğim  [1]: ' 'Backup location: [1] Locked store (cold store; the logs are already there)  [2] SFTP (any Linux server)  [3] I will choose later  [1]: ')"
      read_or_fail answer
      case "$answer" in ''|1) BACKUP_LOCATION=minio ;; 2) BACKUP_LOCATION=sftp ;; 3) BACKUP_LOCATION=none ;; *) warn "$(L "1, 2 ya da 3 girin." "Enter 1, 2 or 3.")"; continue ;; esac
    else
      printf "$(L 'Yedek yeri: [1] SFTP (herhangi bir Linux sunucusu; loglar her gün şifreli kopyalanır)  [2] Sonra seçeceğim  [1]: ' 'Backup location: [1] SFTP (any Linux server; the logs are copied encrypted every day)  [2] I will choose later  [1]: ')"
      read_or_fail answer
      case "$answer" in ''|1) BACKUP_LOCATION=sftp ;; 2) BACKUP_LOCATION=none ;; *) warn "$(L "1 ya da 2 girin." "Enter 1 or 2.")"; continue ;; esac
    fi
    break
  done
  case "$BACKUP_LOCATION" in
    minio)
      if [ -z "$BACKUP_LOCK_DAYS" ]; then
        def="$(env_get QUBESIGHT_BACKUP_LOCK_DAYS)"; valid_lock_days "$def" || def=30
        ask_number BACKUP_LOCK_DAYS "$(L "Her ayar yedeği kilitli depoda kaç gün kilitli kalsın? (1-3650)" "How many days should each settings backup stay locked in the locked store? (1-3650)")" "$def" valid_lock_days "$(L "1 ile 3650 arasında bir gün sayısı girin." "Enter a number of days between 1 and 3650.")"
      fi
      ;;
    sftp) ask_backup_sftp ;;
    none) warn "$(L "Yedek yeri seçilmedi: yedekler yalnız bu sunucunun diskinde kalır. Yedekleme ve Felaket Kurtarma → Yedek ayarı'ndan seçin." "No backup location was chosen: the backups stay only on this server's disk. Choose one in Backup and Disaster Recovery → Backup settings.")" ;;
  esac
}
if [ -z "$BACKUP_LOCATION" ] && [ -z "$RESTORE_FROM" ] && [ "$ENV_CREATED" = 1 ] && [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; then
  ask_backup_location
fi
if [ "$BACKUP_LOCATION" = sftp ] && [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ] && { [ -z "$BACKUP_SFTP_HOST" ] || [ -z "$BACKUP_SFTP_USER" ] || [ -z "$BACKUP_SFTP_PATH" ] || [ -z "$BACKUP_SFTP_HOST_KEY" ] || [ -z "$BACKUP_SFTP_PASSWORD$BACKUP_SFTP_KEY_FILE" ]; }; then
  ask_backup_sftp   # bayraklarla eksik verilen SFTP bilgileri sorulur
fi
if [ "$BACKUP_LOCATION" = minio ] && [ "${COLD_MODE_FINAL:-off}" = off ]; then
  fail "$(L "--backup-location minio için soğuk depo (kilitli depo) açık olmalı: --cold-mode local|vault|external ya da --backup-location sftp" "--backup-location minio needs the cold store (locked store) to be on: --cold-mode local|vault|external or --backup-location sftp")"
fi
if [ "$BACKUP_LOCATION" = sftp ] && { [ -z "$BACKUP_SFTP_HOST" ] || [ -z "$BACKUP_SFTP_USER" ] || [ -z "$BACKUP_SFTP_PATH" ]; }; then
  fail "$(L "--backup-location sftp için --backup-sftp-host, --backup-sftp-user ve --backup-sftp-path gerekir" "--backup-location sftp needs --backup-sftp-host, --backup-sftp-user and --backup-sftp-path")"
fi
if [ "$BACKUP_LOCATION" = minio ]; then
  env_force QUBESIGHT_BACKUP_METHOD "minio"
  if [ -n "$BACKUP_LOCK_DAYS" ]; then env_force QUBESIGHT_BACKUP_LOCK_DAYS "$BACKUP_LOCK_DAYS"; else env_set QUBESIGHT_BACKUP_LOCK_DAYS "30"; fi
elif [ "$BACKUP_LOCATION" = sftp ] || [ "$BACKUP_LOCATION" = none ]; then
  # So that the control-plane does not make the locked store the backup location at first start (SFTP is registered at the end of the installation). Not empty but "none": a later
  # run (env_set) would fill an empty value with minio again; the control-plane counts a value other than minio/sftp as "not chosen".
  env_force QUBESIGHT_BACKUP_METHOD "none"
fi

# ---------------------------------------------------------------- backup passphrase
# The passphrase is not written to .env or the command line: when the services are healthy it is given to the control-plane through standard input (-set-backup-passphrase).
ask_backup_passphrase() {
  local p1 p2
  echo
  echo "$(L "Yedek parolası: ayar yedekleri bu paroladan türetilen anahtarla şifrelenir. Bütün sunucular kaybolsa da yedek yeri + bu parola ile" "Backup passphrase: the settings backups are encrypted with a key derived from this passphrase. Even if all servers are lost, the settings and the encrypted values come back with the backup location + this passphrase.")"
  echo "$(L "ayarlar ve şifreli değerler geri gelir. QubeSight parolayı göstermez ve sıfırlayamaz: güvenli bir yerde saklayın." "QubeSight does not show the passphrase and cannot reset it: keep it in a safe place.")"
  while :; do
    printf "$(L 'Yedek parolası (en az 12 karakter; boş bırakırsanız varsayılan parola "qubesight" kullanılır): ' 'Backup passphrase (at least 12 characters; if left empty the default passphrase "qubesight" is used): ')"
    IFS= read -rs p1 || fail "$(L "Yanıt okunamadı (girdi kapandı)." "Could not read the answer (input closed).")"
    echo
    if [ -z "$p1" ]; then
      warn "$(L "Yedek parolası atlandı: yedekler varsayılan parolayla (qubesight) şifrelenir; sunucu kaybolsa da açılır ama dosyayı ele geçiren de açabilir. Yedekleme ve Felaket Kurtarma → Yedek ayarı'ndan kendi parolanızı belirleyin." "The backup passphrase was skipped: the backups are encrypted with the default passphrase (qubesight); they can be opened even if the server is lost, but anyone who gets the file can open them too. Set your own passphrase in Backup and Disaster Recovery → Backup settings.")"
      return 0
    fi
    valid_backup_pass "$p1" || { warn "$(L "En az 12 karakter olmalı ve boşlukla başlayıp bitmemeli." "It must be at least 12 characters and must not start or end with whitespace.")"; continue; }
    printf "$(L 'Yedek parolası (tekrar): ' 'Backup passphrase (again): ')"
    IFS= read -rs p2 || fail "$(L "Yanıt okunamadı (girdi kapandı)." "Could not read the answer (input closed).")"
    echo
    [ "$p1" = "$p2" ] || { warn "$(L "Parolalar aynı değil." "The passphrases do not match.")"; continue; }
    BACKUP_PASSPHRASE="$p1"
    return 0
  done
}
if [ -n "$RESTORE_FROM" ]; then
  # Disaster recovery: the passphrase is for opening the backup (no new passphrase is set; the restored settings carry the backup's passphrase).
  # If no passphrase is given (or it is left empty) the default passphrase is tried: backups taken without a passphrase being set are encrypted with it.
  if [ -z "$BACKUP_PASSPHRASE" ] && [ "$ASSUME_YES" = 0 ] && { : < /dev/tty; } 2>/dev/null; then
    printf '%s' "$([ "$RESTORE_FROM" = kit ] && echo "$(L 'Takımın parolası: ' 'Kit passphrase: ')" || echo "$(L 'Yedeğin parolası (boş: varsayılan parola): ' 'Backup passphrase (empty: the default passphrase): ')")" > /dev/tty
    IFS= read -rs BACKUP_PASSPHRASE < /dev/tty || true
    printf '\n' > /dev/tty
  fi
elif [ -z "$BACKUP_PASSPHRASE" ] && [ "$SKIP_BACKUP_PASS" = 0 ] && [ "$ENV_CREATED" = 1 ] && [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; then
  ask_backup_passphrase
fi

# ---------------------------------------------------------------- expected load (TPS) and environment recommendation
# It asks how many events per second are expected (or it is given with --expected-tps); the environment for this rate is calculated with coefficients measured in the lab
# (scripts/loadtest/sizing.py: the SAME model as the setup wizard and Settings -> Benchmark) and the resource limits are set accordingly.
# After the installation Settings -> Benchmark measures this machine's real rate and compares it with the target.
SIZING_PY="scripts/loadtest/sizing.py"
SCALE_REPLICAS=""
SCALE_PARTITIONS=""

ask_sizing() {
  local answer
  printf "$(L 'Saniyede kaç olay (TPS) bekliyorsunuz? Ortamı buna göre önerelim (boş bırakın: sonra Ayarlar → Benchmark ile ölçersiniz): ' 'How many events per second (TPS) do you expect? We will suggest the environment accordingly (leave empty: you can measure later with Settings → Benchmark): ')"
  read -r answer || answer=""
  [ -n "$answer" ] || return 0
  case "$answer" in
    *[!0-9]*|0*) warn "$(L "Geçersiz değer ($answer): beklenen hız atlandı. Sonra Ayarlar → Benchmark'tan girebilirsiniz." "Invalid value ($answer): the expected rate was skipped. You can enter it later in Settings → Benchmark.")"; return 0 ;;
  esac
  if [ "${#answer}" -gt 7 ] || [ "$answer" -gt 1000000 ]; then
    warn "$(L "Beklenen hız 1 ile 1000000 arasında olmalı ($answer): atlandı. Sonra Ayarlar → Benchmark'tan girebilirsiniz." "The expected rate must be between 1 and 1000000 ($answer): skipped. You can enter it later in Settings → Benchmark.")"
    return 0
  fi
  EXPECTED_TPS="$answer"
  printf "$(L 'Olaylar hangi yoldan gelecek? [1] Guardium/syslog (Vector ayrıştırır)  [2] Filebeat / Event Hub / Kinesis / doğrudan Kafka  [1]: ' 'Which path will events arrive on? [1] Guardium/syslog (parsed by Vector)  [2] Filebeat / Event Hub / Kinesis / direct Kafka  [1]: ')"
  read -r answer || answer=""
  case "$answer" in 2) INGEST_PATH=kafka ;; *) INGEST_PATH=syslog ;; esac
  printf "$(L 'SQL türü? [1] Kısa SQL (tipik)  [2] Uzun/toplu SQL (ORM, toplu INSERT, büyük IN listeleri)  [1]: ' 'SQL type? [1] Short SQL (typical)  [2] Long/bulk SQL (ORM, bulk INSERT, large IN lists)  [1]: ')"
  read -r answer || answer=""
  case "$answer" in 2) SQL_PROFILE=heavy ;; *) SQL_PROFILE=simple ;; esac
  SIZING_ASKED=1
}

# cap_cpu VALUE NCPU -> lowers the compose CPU value to the machine's core count: Docker refuses to create a container whose limit exceeds the core count.
cap_cpu() { awk -v v="$1" -v n="${2:-0}" 'BEGIN { if (n + 0 > 0 && v + 0 > n + 0) printf "%d.0\n", n; else print v }'; }

sizing_recommend() {
  local path="${INGEST_PATH:-syslog}" mix="${SQL_PROFILE:-simple}" env_lines scale ncpu k v capped apply=1 answer written=""
  if ! have python3 || [ ! -f "$SIZING_PY" ]; then
    warn "$(L "python3 ya da $SIZING_PY bulunamadı: ortam önerisi hesaplanamadı. Hedef .env'ye yazıldı; kurulumdan sonra Ayarlar → Benchmark'tan öneri alın." "python3 or $SIZING_PY was not found: the environment suggestion could not be calculated. The target was written to .env; get a suggestion in Settings → Benchmark after the installation.")"
    return 0
  fi
  info "$(L "Beklenen yük (${EXPECTED_TPS} olay/sn) için önerilen ortam:" "Suggested environment for the expected load (${EXPECTED_TPS} events/s):")"
  echo
  if ! python3 "$SIZING_PY" --eps "$EXPECTED_TPS" --path "$path" --sql-mix "$mix"; then
    warn "$(L "Ortam önerisi hesaplanamadı (sizing.py hata verdi). Hedef .env'ye yazıldı; kurulumdan sonra Ayarlar → Benchmark'tan öneri alın." "The environment suggestion could not be calculated (sizing.py reported an error). The target was written to .env; get a suggestion in Settings → Benchmark after the installation.")"
    return 0
  fi
  echo
  scale="$(python3 "$SIZING_PY" --eps "$EXPECTED_TPS" --path "$path" --sql-mix "$mix" --json 2>/dev/null |
    python3 -c 'import json,sys; w=json.load(sys.stdin)["plan"]["worker"]; print(w["replicas"], w["partitions"])' 2>/dev/null || true)"
  case "$scale" in
    [0-9]*" "[0-9]*) SCALE_REPLICAS="${scale%% *}"; SCALE_PARTITIONS="${scale##* }" ;;
  esac
  if [ -n "$SCALE_REPLICAS" ] && [ "$SCALE_REPLICAS" -gt 1 ] 2>/dev/null; then
    warn "$(L "Tek worker bu hızı karşılamaz: $SCALE_REPLICAS worker kopyası ve $SCALE_PARTITIONS Kafka bölümü gerekir. Kurulumdan sonra elle (ayrıntı: docs/PERFORMANCE.md):" "A single worker cannot handle this rate: $SCALE_REPLICAS worker replicas and $SCALE_PARTITIONS Kafka partitions are needed. Set them by hand after the installation (details: docs/PERFORMANCE.md):")"
    printf '    docker compose exec redpanda rpk topic add-partitions raw-db-logs -n %s\n    docker compose up -d --scale worker=%s worker\n' "$((SCALE_PARTITIONS - 1))" "$SCALE_REPLICAS" >&2
  fi
  env_lines="$(python3 "$SIZING_PY" --eps "$EXPECTED_TPS" --path "$path" --sql-mix "$mix" --env 2>/dev/null || true)"
  [ -n "$env_lines" ] || return 0

  if [ "$APPLY_SIZING" = 0 ]; then
    apply=0
  elif [ "$SIZING_ASKED" = 1 ]; then
    printf "$(L 'Önerilen kaynak sınırları .env dosyasına yazılsın mı? [E/h]: ' 'Write the suggested resource limits to the .env file? [Y/n]: ')"
    read -r answer || answer=""
    if answer_is_no "$answer"; then apply=0; fi
  fi
  if [ "$apply" = 0 ]; then
    info "$(L "Kaynak sınırları değiştirilmedi. İstediğinizde .env dosyasına şunları yazın: $(printf '%s' "$env_lines" | tr '\n' ' ')" "The resource limits were not changed. When you want, write these to the .env file: $(printf '%s' "$env_lines" | tr '\n' ' ')")"
    return 0
  fi
  ncpu="$(docker info --format '{{.NCPU}}' 2>/dev/null || docker info --format '{{.Host.CPUs}}' 2>/dev/null || true)"
  case "$ncpu" in ''|*[!0-9]*) ncpu=0 ;; esac
  while IFS='=' read -r k v; do
    case "$k" in WORKER_CPUS|WORKER_MEMORY|CLICKHOUSE_CPUS|CLICKHOUSE_MEMORY|VECTOR_CPUS|VECTOR_MEMORY) ;; *) continue ;; esac
    case "$v" in ''|*[!A-Za-z0-9.]*) continue ;; esac
    case "$k" in
      *_CPUS)
        capped="$(cap_cpu "$v" "$ncpu")"
        if [ "$capped" != "$v" ]; then
          warn "$(L "$k için önerilen $v CPU bu makinede yok (Docker $ncpu CPU görüyor): $capped olarak yazıldı. Hedef hız için daha büyük bir makine gerekir." "The suggested $v CPUs for $k are not available on this machine (Docker sees $ncpu CPUs): written as $capped. A larger machine is needed for the target rate.")"
          v="$capped"
        fi
        ;;
    esac
    env_force "$k" "$v"
    written="${written:+$written }$k=$v"
  done <<EOF_SIZING
$env_lines
EOF_SIZING
  info "$(L "Önerilen kaynak sınırları .env dosyasına yazıldı: $written" "The suggested resource limits were written to the .env file: $written")"
}

if [ -z "$EXPECTED_TPS" ] && [ -z "$(env_get EXPECTED_TPS)" ] && [ -z "$(env_get SIZING_DECIDED)" ] && [ "$ASSUME_YES" = 0 ] && [ -t 0 ] && [ -t 1 ]; then
  ask_sizing
  env_force SIZING_DECIDED "1"
fi
[ -n "$EXPECTED_TPS" ] || qs stage sizing skip
if [ -n "$EXPECTED_TPS" ]; then
  qs_stage sizing
  env_force EXPECTED_TPS "$EXPECTED_TPS"
  env_force EXPECTED_INGEST_PATH "${INGEST_PATH:-syslog}"
  env_force EXPECTED_SQL_PROFILE "${SQL_PROFILE:-simple}"
  env_force SIZING_DECIDED "1"
  sizing_recommend
  qs stage sizing ok
elif [ -n "$INGEST_PATH$SQL_PROFILE" ]; then
  warn "$(L "--ingest-path / --sql-profile yalnızca --expected-tps ile birlikte anlamlıdır: yok sayıldı." "--ingest-path / --sql-profile only make sense together with --expected-tps: ignored.")"
fi
# If the capacity question was passed without being asked (wizard "skip", --yes, no terminal) the decision also counts as made: the next terminal run
# does not ask the "How many events per second" question again (2.0.108 package tests observation 2).
if [ -z "$(env_get EXPECTED_TPS)" ] && [ -z "$(env_get SIZING_DECIDED)" ]; then env_force SIZING_DECIDED "1"; fi
# An installation with no capacity target (e.g. restore from a backup): the template's 4G squeezed ClickHouse to 2.4 GB on a large-memory server
# (the memory error of a restore from a backup in the lab). The limit becomes a quarter of the machine's memory (at least 4G, at most 16G); if a target was given it is not touched.
# 2.0.140: the rule applies not only on a new installation but on every run. If the limit is still the template's default 4G (nobody has set it: by hand
# or a 4G written back from an old record, a machine enlarged later) it is recalculated for the machine; a value other than 4G (set) and
# CLICKHOUSE_LIMITS_AUTO=0 (pinned) stay as they are. The same rule: internal/chlimit (Go) - TestShellRuleEqualsGoRule.
ch_size_memory

# Log ingest source allow list (SEC-03): on a new installation the default is the network the server is attached to. The setting is read only at first start, when it has never been saved:
# the list of existing installations (if disabled, disabled) does not change.
host_cidr() { # the server address's network (e.g. 192.0.2.10/24 -> 192.0.2.0/24); empty if not found
  local a p n m; a="$(host_ipv4 2>/dev/null || true)"; valid_ipv4 "$a" || return 0
  p="$(ip -o -4 addr show 2>/dev/null | awk -v a="$a" '{split($4,x,"/"); if (x[1]==a) {print x[2]; exit}}')"
  case "$p" in ''|*[!0-9]*) return 0 ;; esac
  [ "$p" -ge 8 ] && [ "$p" -le 32 ] || return 0
  n="$(ipv4_int "$a")"; m=$(( (0xFFFFFFFF << (32 - p)) & 0xFFFFFFFF ))
  n=$(( n & m ))
  printf '%d.%d.%d.%d/%d\n' $(( (n >> 24) & 255 )) $(( (n >> 16) & 255 )) $(( (n >> 8) & 255 )) $(( n & 255 )) "$p"
}
if [ -n "$INGEST_ALLOW" ]; then
  if [ "$INGEST_ALLOW" != off ]; then
    for c in $(printf '%s' "$INGEST_ALLOW" | tr ',' ' '); do
      printf '%s' "$c" | grep -Eq '^[0-9]{1,3}(\.[0-9]{1,3}){3}(/[0-9]{1,2})?$' || fail "$(L "--ingest-allow: geçersiz adres/ağ: $c" "--ingest-allow: invalid address/network: $c")"
    done
  fi
  [ "$ENV_CREATED" = 1 ] || warn "$(L "--ingest-allow yalnız ilk açılışta okunur; çalışan kurulumda listeyi Güvence → Alım Kaynakları ekranından değiştirin." "--ingest-allow is read only at first start; on a running installation change the list in the Assurance → Ingest Sources screen.")"
  env_force QUBESIGHT_INGEST_ALLOWLIST "$INGEST_ALLOW"
elif [ "$ENV_CREATED" = 1 ]; then
  ingest_cidr="$(host_cidr)"
  if [ -n "$ingest_cidr" ]; then
    env_set QUBESIGHT_INGEST_ALLOWLIST "$ingest_cidr"
    info "$(L "Log alım kaynağı izin listesi: yalnız $ingest_cidr ağından gelen loglar kabul edilir (başka ağlar: --ingest-allow ya da Güvence → Alım Kaynakları)." "Log ingest source allow list: only logs coming from the $ingest_cidr network are accepted (other networks: --ingest-allow or Assurance → Ingest Sources).")"
  else
    warn "$(L "Sunucunun ağı bulunamadı: log alım kaynağı izin listesi kapalı başlıyor (her adres kabul edilir). Güvence → Alım Kaynakları ekranından açın." "The server's network was not found: the log ingest source allow list starts disabled (every address is accepted). Turn it on in the Assurance → Ingest Sources screen.")"
  fi
fi

# ClickHouse cores by machine on a new installation: the fixed 2.0 in the template left ClickHouse on 2 cores on an 8-core lab server
# (with the machine 93% idle, question-answer 44 s; with 6 cores 17 s). Two cores are left to the ingest pipeline and the control plane, at least 2; if sizing
# wrote a larger value it stays. The limits are ceilings, not reserved cores. The operator's value in .env is not touched.
# 2.0.140: the same rule as the memory limit applies on an existing installation too: if the value is still the template's 2.0 (lab node 1: the 2.0 written back by hand
# on reinstall, on an 8-core machine) it is recalculated for the machine; another value, CLICKHOUSE_LIMITS_AUTO=0 and a capacity target stay as they are.
ch_size_cpus

public_host="$(env_get QUBESIGHT_PUBLIC_HOST)"
project="$(env_get COMPOSE_PROJECT_NAME)"; project="${project:-qubesight}"
ui_port="$(env_get UI_PORT)"; ui_port="${ui_port:-3000}"
api_port="$(env_get API_PORT)"; api_port="${api_port:-8085}"
syslog_port="$(env_get SYSLOG_PORT)"; syslog_port="${syslog_port:-5140}"
kafka_port="$(env_get KAFKA_PORT)"; kafka_port="${kafka_port:-9092}"
snmp_port="$(env_get SNMP_TRAP_PORT)"; snmp_port="${snmp_port:-162}"

cold_dir="$(env_get CLICKHOUSE_COLD_DIR)"; cold_dir="${cold_dir:-./clickhouse_cold}"
qs_dr="$(data_root)"
mkdir -p "$qs_dr/archive_drop" "$qs_dr/redpanda_data" "$qs_dr/clickhouse_data" "$cold_dir"
if has_profile minio; then mkdir -p "$qs_dr/minio_data"; fi

config_err="$(mktemp)"
if ! docker compose config -q 2>"$config_err"; then
  cat "$config_err" >&2; rm -f "$config_err"
  fail "$(L "docker compose yapılandırması geçersiz (yukarıdaki hataya bakın)." "The docker compose configuration is invalid (see the error above).")"
fi
rm -f "$config_err"
info "$(L ".env ve secrets/ hazır (var olan değerler korundu)." ".env and secrets/ are ready (existing values were kept).")"
qs stage config ok

# 2.0.140: a "DO NOT DELETE" marker in the live installation directory. The directory name may look like an installation package (qubesight-2.0.107-offline) and like an old leftover;
# a lab node's directory was deleted this way. It is written on every run (existing installations included); the update service writes the same text too
# (cmd/control-plane/internal/updater/install_readme.go; a test checks that the two are equal). A failure does not stop the installation.
write_install_readme() {
  local dir text cur
  dir="$(pwd -P)"
  # QS_README_BEGIN
  text="$(cat <<'QS_README_EOF'
QubeSight - BU DİZİN SİLİNMEMELİ / DO NOT DELETE THIS DIRECTORY

[TR] Bu dizin ({{DIR}}) QubeSight kurulumunun CANLI kurulum dizinidir.
     Konteynerlerin tamamı derleme dosyalarını (docker-compose*.yml), .env ve secrets/ dizinini, küme sertifikalarını
     (cluster/), etcd ve Keeper verisini ve boru hattı yapılandırmasını (pipeline/) buradan bağlar.
     Dizinin adı bir kurulum paketine benzese de eski bir artık DEĞİLDİR. Silerseniz çalışan servisler bir süre sonra
     (yeniden başlatmada ya da ilk yapılandırma okumasında) durur ve sunucu yeniden kurulmak zorunda kalır.
     Doğru kaldırma:  cd {{DIR}} && ./uninstall.sh   (--keep-data: veriyi korur; --keep-config: .env ve secrets/ korunur)
     Sunucuyu taşımak ya da yeniden kurmak için önce Yedekleme ve Felaket Kurtarma bölümüne bakın (docs/INSTALL.md).

[EN] This directory ({{DIR}}) is the LIVE install directory of QubeSight.
     Every container mounts its compose files (docker-compose*.yml), .env and secrets/, the cluster certificates (cluster/),
     the etcd and Keeper data and the pipeline configuration (pipeline/) from here. Although the name may look like an
     install bundle, it is NOT an old leftover. If you delete it, the running services fail at the next restart or the
     first configuration read, and the server has to be reinstalled.
     To remove QubeSight properly:  cd {{DIR}} && ./uninstall.sh   (--keep-data keeps the data; --keep-config keeps .env and secrets/)
     To move or rebuild the server, read Backup and Disaster Recovery first (docs/INSTALL.md).
QS_README_EOF
)"
  # QS_README_END
  # The {{DIR}} placeholder is replaced with a loop (the behaviour of "&" and quotes differs between bash versions).
  local out="" mark='{{DIR}}'
  while [ "${text#*"$mark"}" != "$text" ]; do out="$out${text%%"$mark"*}$dir"; text="${text#*"$mark"}"; done
  text="$out$text"
  cur="$(cat README-DO-NOT-DELETE.txt 2>/dev/null || true)"
  [ "$cur" = "$text" ] || printf '%s\n' "$text" > README-DO-NOT-DELETE.txt 2>/dev/null || warn "$(L "README-DO-NOT-DELETE.txt yazılamadı (kurulum sürüyor)." "README-DO-NOT-DELETE.txt could not be written (the installation continues).")"
}
write_install_readme

if [ "$DO_START" = 0 ]; then
  selinux_label_data
  info "$(L "--no-start: servisler başlatılmadı. Başlatmak için: docker compose up -d --build" "--no-start: the services were not started. To start them: docker compose up -d --build")"
  # 2.0.140: the key stages (recovery bundle, restore from a backup, cluster rejoin) run after the images are loaded; they do not run with --no-start.
  # It is not left silent: what was skipped and the supported path are written explicitly (lab: the server key was moved by hand).
  no_start_skipped=""
  [ -z "$RECOVERY_BUNDLE" ] || no_start_skipped="$no_start_skipped recovery_bundle"
  [ -z "$RESTORE_FROM" ] || no_start_skipped="$no_start_skipped restore_from"
  if [ -n "$no_start_skipped" ]; then
    warn "$(L "--no-start ATLADI: $(printf '%s' "${no_start_skipped# }" | tr ' _' ',-'): sunucu anahtarları (GUARDIUM_SECRET_KEY, QUBESIGHT_MFA_KEY, BACKUP_ENCRYPTION_KEY) .env'ye YAZILMADI; yedekten dönüş / kümeye geri katılım adımları da çalışmadı." "--no-start SKIPPED: $(printf '%s' "${no_start_skipped# }" | tr ' _' ',-'): the server keys (GUARDIUM_SECRET_KEY, QUBESIGHT_MFA_KEY, BACKUP_ENCRYPTION_KEY) were NOT written to .env; the restore-from-backup / rejoin-cluster steps did not run either.")"
    info "$(L "  Desteklenen yol: aynı komutu --no-start OLMADAN yeniden çalıştırın (anahtar aşamaları imajlar yüklendikten sonra çalışır; var olan .env ve secrets/ korunur)." "  Supported way: run the same command again WITHOUT --no-start (the key steps run after the images are loaded; the existing .env and secrets/ are kept).")"
    if [ -n "$RECOVERY_BUNDLE" ]; then
      info "$(L "  Anahtarları elle taşımak gerekirse (imajlar yüklüyken): docker compose run --rm --no-deps -T -e QUBESIGHT_RECOVERY_PASSPHRASE -v \"$RECOVERY_BUNDLE:/qs/recovery.bundle:ro\" control-plane ./control-plane -open-recovery-bundle /qs/recovery.bundle   (çıktıdaki GUARDIUM_SECRET_KEY=, QUBESIGHT_MFA_KEY=, BACKUP_ENCRYPTION_KEY= satırlarını .env'ye ekleyin; ekranda göstermeyin)" "  If you need to move the keys by hand (with the images loaded): docker compose run --rm --no-deps -T -e QUBESIGHT_RECOVERY_PASSPHRASE -v \"$RECOVERY_BUNDLE:/qs/recovery.bundle:ro\" control-plane ./control-plane -open-recovery-bundle /qs/recovery.bundle   (add the GUARDIUM_SECRET_KEY=, QUBESIGHT_MFA_KEY=, BACKUP_ENCRYPTION_KEY= lines in the output to .env; do not show them on screen)")"
    fi
  fi
  qs "result mode=no_start${no_start_skipped:+ skipped=$(printf '%s' "${no_start_skipped# }" | tr ' ' ',')}"
  rm -f "$NEW_INSTALL_MARK"   # configuration done: the next run is an existing installation
  exit 0
fi

# ---------------------------------------------------------------- port conflict (first installation only)
check_port_conflicts() { # stops if a port in .env is held by another process (also when the installation settings are applied on restore from a backup)
  local conflicts="" entry proto rest port name
  for entry in "tcp:$ui_port:UI_PORT" "tcp:$api_port:API_PORT" "tcp:$syslog_port:SYSLOG_PORT" "tcp:$kafka_port:KAFKA_PORT" "udp:$snmp_port:SNMP_TRAP_PORT" \
               "tcp:$(env_get CLICKHOUSE_HTTP_PORT):CLICKHOUSE_HTTP_PORT" "tcp:$(env_get CLICKHOUSE_NATIVE_PORT):CLICKHOUSE_NATIVE_PORT"; do
    proto="${entry%%:*}"; rest="${entry#*:}"; port="${rest%%:*}"; name="${rest#*:}"
    [ -n "$port" ] || continue
    # --defer-gateway: the setup wizard holds UI_PORT at this moment (the front gateway is started when the port is free); it does not count as a conflict.
    if [ "$DEFER_GATEWAY" = 1 ] && [ "$name" = "UI_PORT" ]; then continue; fi
    if port_in_use "$proto" "$port"; then conflicts="$conflicts $name($port/$proto)"; fi
  done
  if has_profile minio; then
    for entry in "tcp:$(env_get MINIO_S3_PORT):MINIO_S3_PORT"; do
      rest="${entry#*:}"; port="${rest%%:*}"; name="${rest#*:}"
      [ -n "$port" ] && port_in_use tcp "$port" && conflicts="$conflicts $name($port/tcp)"
    done
  fi
  if [ -n "$conflicts" ]; then
    fail "$(L "Şu portlar başka bir süreç tarafından kullanılıyor:$conflicts. .env içinde ilgili *_PORT değerlerini değiştirip yeniden çalıştırın." "These ports are in use by another process:$conflicts. Change the relevant *_PORT values in .env and run again.")"
  fi
}
if [ -z "$(docker compose ps -q 2>/dev/null || true)" ]; then
  qs_stage ports
  check_port_conflicts
  qs stage ports ok
else
  qs stage ports skip
fi

# ---------------------------------------------------------------- images of the offline bundle
if [ -n "$BUNDLE_DIR" ] && [ -f "$BUNDLE_DIR/images/IMAGES.txt" ]; then
  qs_stage images
  BUNDLE_LOADED=0; BUNDLE_TOTAL=0
  bundle_load_images
  if [ "$BUNDLE_LOADED" -ge "$BUNDLE_TOTAL" ] && [ "$BUNDLE_LOADED" -gt 0 ]; then info "$(L "Çevrimdışı paket: $BUNDLE_TOTAL imajın hepsi doğrulandı ve yüklendi." "Offline bundle: all $BUNDLE_TOTAL images were verified and loaded.")"
  elif [ "$BUNDLE_LOADED" -gt 0 ]; then info "$(L "Çevrimdışı paket: $BUNDLE_TOTAL imajdan $BUNDLE_LOADED tanesi doğrulandı ve yüklendi, $((BUNDLE_TOTAL - BUNDLE_LOADED)) tanesi bu sunucuda zaten vardı." "Offline bundle: of $BUNDLE_TOTAL images, $BUNDLE_LOADED were verified and loaded, $((BUNDLE_TOTAL - BUNDLE_LOADED)) were already on this server.")"
  else info "$(L "Çevrimdışı paket: $BUNDLE_TOTAL imajın hepsi bu sunucuda zaten var." "Offline bundle: all $BUNDLE_TOTAL images are already on this server.")"; fi
  qs stage images ok
else
  qs stage images skip
fi

# ---------------------------------------------------------------- 3. installation
offline_hint() { # what to do for a missing image on an offline server
  printf "$(L 'Bu sunucu internete (Docker Hub) çıkamıyor: imajlar derlenemez ve çekilemez. Çevrimdışı paketi (qubesight-<sürüm>-offline.tar.gz) açıp içindeki ./install.sh ile kurun; paket images/ klasöründeki imajları kendisi yükler.' 'This server cannot reach the internet (Docker Hub): the images cannot be built or pulled. Unpack the offline bundle (qubesight-<version>-offline.tar.gz) and install with the ./install.sh inside it; the bundle loads the images in its images/ folder itself.')"
}
build_failed() {
  if ! registry_reachable; then fail "$(L "docker compose build başarısız: $(offline_hint)" "docker compose build failed: $(offline_hint)")"; fi
  fail "$(L "docker compose build başarısız (yukarıdaki derleme çıktısına bakın). Derleme için ağ erişimi gerekir: golang/node/alpine temel imajları Docker Hub'dan çekilir; hazır imajlarınız varsa --no-build kullanın." "docker compose build failed (see the build output above). Network access is needed for the build: the golang/node/alpine base images are pulled from Docker Hub; if you already have the images, use --no-build.")"
}
up_failed() {
  if has_profile minio; then
    if [ "$(env_get QUBESIGHT_COLD_MODE)" = local ]; then
      warn "$(L "MinIO profili açık (soğuk depo: yerel MinIO). MinIO kaynaktan derlenir (deploy/minio; GitHub ve Docker Hub erişimi gerekir). Derlenemediyse MINIO_IMAGE/MINIO_MC_IMAGE ile hazır bir imaj verin ya da soğuk depoyu --cold-mode external (başka sunucudaki S3/MinIO) veya --cold-mode off ile değiştirin." "The MinIO profile is on (cold store: local MinIO). MinIO is built from source (deploy/minio; GitHub and Docker Hub access is needed). If it cannot be built, give a ready image with MINIO_IMAGE/MINIO_MC_IMAGE or change the cold store with --cold-mode external (S3/MinIO on another server) or --cold-mode off.")"
    else
      warn "$(L "MinIO profili açık: MinIO kaynaktan derlenir (deploy/minio; GitHub ve Docker Hub erişimi gerekir). Derlenemediyse MINIO_IMAGE/MINIO_MC_IMAGE ile hazır bir imaj verin ya da ./install.sh --no-minio ile yerel soğuk katmana geçin." "The MinIO profile is on: MinIO is built from source (deploy/minio; GitHub and Docker Hub access is needed). If it cannot be built, give a ready image with MINIO_IMAGE/MINIO_MC_IMAGE or switch to the local cold tier with ./install.sh --no-minio.")"
    fi
  fi
  qs_up_missing="$(compose_missing_images)"
  if [ -n "$qs_up_missing" ] && ! registry_reachable; then
    fail "$(L "docker compose up başarısız: şu imajlar sunucuda yok: $qs_up_missing. $(offline_hint)" "docker compose up failed: these images are not on the server: $qs_up_missing. $(offline_hint)")"
  fi
  fail "$(L "docker compose up başarısız. Ayrıntı için: docker compose logs --tail=80" "docker compose up failed. For details: docker compose logs --tail=80")"
}
# On an installation updated with Patch Management the images are pinned to the *_IMAGE values in .env and the source tree on disk may be old:
# building would regenerate OLD code with a "new version" tag. Therefore by default it does not build.
if [ "$DO_BUILD" = 1 ] && [ "$FORCE_BUILD" = 0 ] && [ -n "$(env_get QUBESIGHT_RELEASE)" ]; then
  DO_BUILD=0
  info "$(L "Bu kurulum Yama Yönetimi ile $(env_get QUBESIGHT_RELEASE) sürümüne güncellenmiş: imajlar kaynaktan yeniden derlenmiyor (zorlamak için --force-build)." "This installation was updated to version $(env_get QUBESIGHT_RELEASE) with Patch Management: the images are not rebuilt from source (use --force-build to force it).")"
fi
# Patch Management creates the containers with the update service's Docker Compose version; if the host's Compose is a different version it computes the configuration
# digest differently and "docker compose up -d" would needlessly recreate the running, zero-downtime-updated services. Therefore on patch-managed
# installations by default nothing that is running is recreated (the missing ones are started).
UP_FLAGS=""
if [ -n "$(env_get QUBESIGHT_RELEASE)" ] && [ "$FORCE_RECREATE" = 0 ]; then
  UP_FLAGS="--no-recreate"
  info "$(L "Yama ile yönetilen kurulum: çalışan servisler yeniden oluşturulmayacak (yapılandırma değişikliklerini uygulamak için --recreate)." "Patch-managed installation: the running services will not be recreated (use --recreate to apply configuration changes).")"
fi
pull_locked_images
# Build default: if --build / --no-build was not given and all images of this configuration (the QUBESIGHT_VERSION-tagged product images and
# third-party images) are ready on the server, it does not build - an offline bundle and preloaded images do not expect the user to know "--no-build".
# If something is missing and the server cannot reach the internet, it stops with the missing ones counted, without trying to build.
if [ "$DO_BUILD" = 1 ] && [ "$BUILD_EXPLICIT" = 0 ] && [ "$FORCE_BUILD" = 0 ]; then
  qs_missing="$(compose_missing_images)"
  if [ -z "$qs_missing" ]; then
    DO_BUILD=0
    qs_bsfx=""; [ -z "$BUNDLE_DIR" ] || qs_bsfx="$(L " (çevrimdışı paket)" " (offline bundle)")"; info "$(L "Bu sürümün ($(env_get QUBESIGHT_VERSION)) bütün imajları hazır${qs_bsfx}: kaynaktan derlenmiyor (derlemek için --build)." "All images of this version ($(env_get QUBESIGHT_VERSION)) are ready${qs_bsfx}: not building from source (use --build to build).")"
  elif ! registry_reachable; then
    fail "$(L "Şu imajlar sunucuda yok: $qs_missing. $(offline_hint)" "These images are not on the server: $qs_missing. $(offline_hint)")"
  fi
fi
# 2.0.140 (OSS phase B, plan B14): a tree that contains no product source code (offline bundle, cloud image) carries .qs-no-source in the root directory: the images come
# ready and are NEVER built from source. If an image is missing no build is tried, it stops saying what to do; --build / --force-build is not accepted.
if [ -f ./.qs-no-source ] && [ "$DO_BUILD" = 1 ]; then
  if [ "$BUILD_EXPLICIT" = 1 ] || [ "$FORCE_BUILD" = 1 ]; then
    fail "$(L "Bu kurulum dizini ürün kaynak kodu içermez (.qs-no-source): imajlar hazır gelir (images/), kaynaktan derlenemez. --build / --force-build kullanmayın." "This installation directory does not contain the product source code (.qs-no-source): the images come ready (images/) and cannot be built from source. Do not use --build / --force-build.")"
  fi
  qs_missing="$(compose_missing_images)"
  [ -z "$qs_missing" ] || fail "$(L "Şu imajlar sunucuda yok: $qs_missing. Bu kurulum dizini ürün kaynak kodu içermez, imajlar derlenemez: paketin images/ klasörünün yerinde olduğundan emin olun ya da çevrimdışı paketi yeniden açın. $(offline_hint)" "These images are not on the server: $qs_missing. This installation directory does not contain the product source code, so the images cannot be built: make sure the bundle's images/ folder is in place or unpack the offline bundle again. $(offline_hint)")"
  DO_BUILD=0
fi
# --defer-gateway: the front gateway (the only service that holds UI_PORT on the host) has 0 copies for now; --start-gateway starts it when the port is free.
GATEWAY_FLAGS=""
[ "$DEFER_GATEWAY" = 0 ] || GATEWAY_FLAGS="--scale gateway=0"
if [ "$DO_BUILD" = 1 ]; then
  qs_stage build
  info "$(L "İmajlar derleniyor (ilk kurulum birkaç dakika sürebilir)..." "Building the images (the first installation may take a few minutes)...")"
  build_log="$(mktemp)"
  if docker compose build 2>&1 | tee "$build_log"; then
    rm -f "$build_log"
    qs stage build ok
  else
    # On a server that cannot reach the internet (e.g. with broken DNS) the base images cannot be pulled. If all images of this version are already loaded
    # (built on another machine and transferred) the installation continues with them; if the build error comes from the code it does NOT continue with the old image.
    if grep -Eqi 'dial tcp|no such host|temporary failure in name resolution|i/o timeout|TLS handshake timeout|pinging container registry|failed to fetch anonymous token' "$build_log"; then
      missing=""
      for img in $(docker compose config --images 2>/dev/null); do
        docker image inspect "$img" >/dev/null 2>&1 || missing="$missing $img"
      done
      rm -f "$build_log"
      if [ -n "$missing" ]; then
        warn "$(L "Ağ hatası nedeniyle derlenemedi; şu imajlar da bu sunucuda yok:$missing" "Could not build because of a network error; these images are also not on this server:$missing")"
        build_failed
      fi
      warn "$(L "İmaj kayıt defterine ulaşılamadığı için derlenemedi; bu sürümün imajları sunucuda hazır olduğundan onlarla devam ediliyor." "Could not build because the image registry is unreachable; continuing with this version's images that are ready on the server.")"
      qs stage build skip
    else
      rm -f "$build_log"
      build_failed
    fi
  fi
else
  qs stage build skip
fi
# DR installation: the keys in the recovery bundle are written to .env before the services start (the product's own image opens it; the passphrase does not enter the command line).
if [ -n "$RECOVERY_BUNDLE" ]; then
  [ -f "$RECOVERY_BUNDLE" ] || fail "$(L "Kurtarma paketi bulunamadı: $RECOVERY_BUNDLE" "Recovery bundle not found: $RECOVERY_BUNDLE")"
  bundle_abs="$(cd "$(dirname "$RECOVERY_BUNDLE")" && pwd -P)/$(basename "$RECOVERY_BUNDLE")"
  if [ -z "${QUBESIGHT_RECOVERY_PASSPHRASE:-}" ]; then
    { : < /dev/tty; } 2>/dev/null || fail "$(L "Kurtarma paketi parolası gerekli: QUBESIGHT_RECOVERY_PASSPHRASE ortam değişkenini verin." "The recovery bundle passphrase is required: provide the QUBESIGHT_RECOVERY_PASSPHRASE environment variable.")"
    printf "$(L 'Kurtarma paketi parolası: ' 'Recovery bundle passphrase: ')" > /dev/tty
    IFS= read -rs QUBESIGHT_RECOVERY_PASSPHRASE < /dev/tty || true
    printf '\n' > /dev/tty
  fi
  export QUBESIGHT_RECOVERY_PASSPHRASE
  info "$(L "Kurtarma paketi açılıyor (birincil sunucunun anahtarları)..." "Opening the recovery bundle (the primary server's keys)...")"
  bundle_env="$(docker compose run --rm --no-deps -T -e QUBESIGHT_RECOVERY_PASSPHRASE -v "$bundle_abs:/qs/recovery.bundle:ro" control-plane ./control-plane -open-recovery-bundle /qs/recovery.bundle)" \
    || fail "$(L "Kurtarma paketi açılamadı (parola yanlış ya da dosya bozuk)." "Could not open the recovery bundle (wrong passphrase or corrupt file).")"
  while IFS= read -r line; do
    case "$line" in
      GUARDIUM_SECRET_KEY=*|QUBESIGHT_MFA_KEY=*|BACKUP_ENCRYPTION_KEY=*) env_force "${line%%=*}" "${line#*=}" ;;
    esac
  done <<<"$bundle_env"
  unset bundle_env QUBESIGHT_RECOVERY_PASSPHRASE
  info "$(L "Birincil sunucunun anahtarları .env'ye yazıldı (DR kurulumu)." "The primary server's keys were written to .env (DR installation).")"
fi
# If disaster recovery has been completed once (QUBESIGHT_RESTORED_AT in .env) a re-run (in the wizard "retry", e.g. if a later step
# failed) does not load the settings from the backup a SECOND time: it would restart the ClickHouse job running in the background and
# delete changes made after the restore. The restore steps are skipped, the rest of the installation proceeds.
# The services (restore, cluster join or normal start) start here for the first time: the SELinux labels come before that.
selinux_label_data
RESTORE_DONE=0
if [ -n "$RESTORE_FROM" ] && [ -n "$(env_get QUBESIGHT_RESTORED_AT)" ]; then
  RESTORE_DONE=1
  info "$(L "Bu kurulum yedekten zaten döndü ($(env_get QUBESIGHT_RESTORED_AT)): ayarlar yeniden yüklenmez, kurulumun kalanı sürüyor." "This installation has already returned from the backup ($(env_get QUBESIGHT_RESTORED_AT)): the settings are not reloaded, the rest of the installation continues.")"
  qs stage restore_keys skip
  qs stage restore_plan skip
  qs stage cluster_rejoin skip
fi
# Disaster recovery (1/2): the backup's key definition is opened with the passphrase, the source server's keys are written to .env before the services start.
if [ -n "$RESTORE_FROM" ] && [ "$RESTORE_DONE" = 0 ]; then
  qs_stage restore_keys
  info "$(L "Yedek yeri açılıyor ($RESTORE_FROM): anahtar tanımı yedek parolasıyla çözülüyor..." "Opening the backup location ($RESTORE_FROM): decrypting the key record with the backup passphrase...")"
  export QUBESIGHT_BACKUP_PASSPHRASE="$BACKUP_PASSPHRASE" QS_RESTORE_S3_ACCESS_KEY="${QS_RESTORE_S3_ACCESS_KEY:-}" QS_RESTORE_S3_SECRET_KEY="${QS_RESTORE_S3_SECRET_KEY:-}" QS_RESTORE_SFTP_PASSWORD="${QS_RESTORE_SFTP_PASSWORD:-}"
  restore_env="$(docker compose run --rm --no-deps -T ${RESTORE_MOUNT[@]+"${RESTORE_MOUNT[@]}"} -e QUBESIGHT_BACKUP_PASSPHRASE -e QS_RESTORE_S3_ACCESS_KEY -e QS_RESTORE_S3_SECRET_KEY -e QS_RESTORE_SFTP_PASSWORD \
    control-plane ./control-plane -disaster-restore --print-env --source "$RESTORE_FROM" ${RESTORE_ARGS[@]+"${RESTORE_ARGS[@]}"})" \
    || fail "$(L "Yedek açılamadı: parola yanlış, yedek yerine ulaşılamıyor ya da (SFTP) sunucu anahtarı onaylanmamış. Çıktıya bakın." "Could not open the backup: the passphrase is wrong, the backup location is unreachable, or (SFTP) the server key was not approved. See the output.")"
  restore_env="$(printf '%s\n' "$restore_env" | strip_ansi)"
  while IFS= read -r line; do
    case "$line" in
      GUARDIUM_SECRET_KEY=*|QUBESIGHT_MFA_KEY=*|BACKUP_ENCRYPTION_KEY=*) env_force "${line%%=*}" "${line#*=}" ;;
    esac
  done <<<"$restore_env"
  unset restore_env
  info "$(L "Kaynak sunucunun anahtarları .env'ye yazıldı." "The source server's keys were written to .env.")"
  qs stage restore_keys ok
fi
# Disaster recovery and the cluster (docs/CLUSTER.md "First node and restore from a backup"): if this server's address is in the cluster definition in the backup the server
# returns to its own place there. If the cluster is up, data comes from the cluster, not the backup: the services are not started here, a "return in my place" request is left to the cluster
# and the control-plane in the cluster sets this server up. If the cluster is not up, data returns from the backup and the server reopens the cluster in its own place.
CLUSTER_MODE=""; CLUSTER_NODE=""; CLUSTER_LAYOUT=""; REJOINED=0; GUI_FINGERPRINT=""; GUI_CERT_SERVED=0
# The installation settings in the backup (install_profile, the QS_PROFILE_* lines of -disaster-restore --plan): written to .env for options the user did not give
# in this run. A server returning to its place in the cluster is at the same address as the source; in a single-server return to another machine the control-plane does not
# send the old IP address or the cluster's virtual IP. If the virtual IP is not in this server's subnet or is in use on the network a warning is given and it is skipped.
plan_val() { printf '%s\n' "$plan_out" | sed -n "s/^$1=//p" | head -n 1; }
set_given() { printf '%s' "$SET_PAIRS" | grep -q "^$1="; }
apply_restore_profile() {
  local k v applied="" ports_changed=0
  for k in UI_PORT API_PORT SYSLOG_PORT KAFKA_PORT SNMP_TRAP_PORT CLICKHOUSE_HTTP_PORT CLICKHOUSE_NATIVE_PORT BIND_PUBLIC TZ; do
    v="$(plan_val "QS_PROFILE_$k")"
    { [ -n "$v" ] && ! set_given "$k" && [ "$(env_get "$k")" != "$v" ]; } || continue
    case "$k" in
      *_PORT) valid_port "$v" || continue; ports_changed=1 ;;
      BIND_PUBLIC)
        valid_ipv4 "$v" || continue
        # A listen address bound to the source's own IP cannot be used on another machine ("cannot assign requested address"): only 0.0.0.0,
        # 127.0.0.1, one of this server's addresses or a return in place in the cluster (the same address) is applied (the control-plane makes the same check).
        case "$v" in
          0.0.0.0|127.0.0.1) ;;
          *) case "$CLUSTER_MODE" in first|rejoin) ;; *)
               case " $(host_addrs) " in *" $v "*) ;; *) warn "$(L "Yedekteki dinleme adresi (BIND_PUBLIC=$v) bu sunucunun adreslerinden biri değil; uygulanmadı." "The listen address in the backup (BIND_PUBLIC=$v) is not one of this server's addresses; it was not applied.")"; continue ;; esac ;;
             esac ;;
        esac ;;
      TZ) case "$v" in *[!A-Za-z0-9_/+-]*) continue ;; esac ;;
    esac
    env_force "$k" "$v"; applied="$applied $k=$v"
  done
  # The server address given in this run (--public-host or the answer typed into the question), the virtual IP answer ("none") and the TLS choice (--no-tls /
  # --with-tls / --tls-cert / --set GATEWAY_TLS) take precedence over the backup's.
  v="$(plan_val QS_PROFILE_QUBESIGHT_PUBLIC_HOST)"
  case "$v" in ''|*[!A-Za-z0-9._:-]*) v="" ;; esac
  if [ -n "$v" ] && [ -z "$PUBLIC_HOST" ] && [ "$PUBLIC_HOST_ANSWERED" = 0 ] && [ "$(env_get QUBESIGHT_PUBLIC_HOST)" != "$v" ]; then
    env_force QUBESIGHT_PUBLIC_HOST "$v"; applied="$applied QUBESIGHT_PUBLIC_HOST=$v"
  fi
  v="$(plan_val QS_PROFILE_GATEWAY_TLS)"
  if { [ "$v" = on ] || [ "$v" = off ]; } && [ -z "$TLS_ACTION" ] && [ -z "$TLS_CERT_FILE" ] && ! set_given GATEWAY_TLS && [ "$(env_get GATEWAY_TLS)" != "$v" ]; then
    env_force GATEWAY_TLS "$v"; applied="$applied GATEWAY_TLS=$v"
  fi
  v="$(plan_val QS_PROFILE_RESTORE)"
  if [ -z "$RESTORE_ACTION" ]; then
    case "$v" in
      on) has_profile restore || { add_profile restore; applied="$applied +restore"; } ;;
      off) ! has_profile restore || { drop_profile restore; applied="$applied -restore"; } ;;
    esac
    env_force COMPOSE_PROFILES "$profiles"; write_optional_nodes
  fi
  v="$(plan_val QS_PROFILE_QUBESIGHT_INGEST_VIP)"
  if [ -n "$v" ] && [ -z "$VIP_ACTION" ] && [ "$VIP_DECLINED" = 0 ] && [ -z "$(env_get QUBESIGHT_INGEST_VIP)" ]; then
    # The check is first tried in a subshell (without messages): if it does not fit the installation does not stop, the virtual IP is not applied.
    if ( PROGRESS=0; check_vip "$v" ) >/dev/null 2>&1; then
      check_vip "$v"
      env_force QUBESIGHT_INGEST_VIP "$VIP_ADDR"; env_force QUBESIGHT_INGEST_VIP_PREFIX "$VIP_PREFIX"; env_force QUBESIGHT_INGEST_IFACE "$VIP_IFACE"
      applied="$applied QUBESIGHT_INGEST_VIP=$VIP_ADDR/$VIP_PREFIX"
    else
      warn "$(L "Yedekteki sanal IP ($v) bu sunucuda uygulanamıyor (alt ağ dışında ya da ağda kullanımda); uygulanmadı. Gerekirse --vip ile verin." "The virtual IP in the backup ($v) cannot be applied on this server (outside the subnet or in use on the network); it was not applied. If needed, give it with --vip.")"
    fi
  fi
  [ -z "$applied" ] || info "$(L "Yedekteki kurulum ayarları uygulandı (verilmeyen seçenekler):$applied" "The installation settings in the backup were applied (options that were not given):$applied")"
  public_host="$(env_get QUBESIGHT_PUBLIC_HOST)"
  ui_port="$(env_get UI_PORT)"; ui_port="${ui_port:-3000}"
  api_port="$(env_get API_PORT)"; api_port="${api_port:-8085}"
  syslog_port="$(env_get SYSLOG_PORT)"; syslog_port="${syslog_port:-5140}"
  kafka_port="$(env_get KAFKA_PORT)"; kafka_port="${kafka_port:-9092}"
  snmp_port="$(env_get SNMP_TRAP_PORT)"; snmp_port="${snmp_port:-162}"
  if [ "$(env_get GATEWAY_TLS)" != off ]; then
    for v in "$public_host" "$VIP_ADDR"; do
      [ -n "$v" ] || continue
      case ",$(env_get GATEWAY_TLS_HOSTS)," in *",$v,"*) ;; *) env_force GATEWAY_TLS_HOSTS "$(env_get GATEWAY_TLS_HOSTS),$v" ;; esac
    done
  fi
  if [ "$ports_changed" = 1 ] && [ -z "$(docker compose ps -q 2>/dev/null || true)" ]; then check_port_conflicts; fi
}
if [ -n "$RESTORE_FROM" ] && [ "$RESTORE_DONE" = 0 ]; then
  qs_stage restore_plan
  plan_rc=0
  plan_out="$(docker compose run --rm --no-deps -T ${RESTORE_MOUNT[@]+"${RESTORE_MOUNT[@]}"} -e QUBESIGHT_BACKUP_PASSPHRASE -e QS_RESTORE_S3_ACCESS_KEY -e QS_RESTORE_S3_SECRET_KEY -e QS_RESTORE_SFTP_PASSWORD \
    control-plane ./control-plane -disaster-restore --plan --source "$RESTORE_FROM" ${RESTORE_ARGS[@]+"${RESTORE_ARGS[@]}"} --host-addrs "$(host_addrs)")" || plan_rc=$?
  plan_out="$(printf '%s\n' "$plan_out" | strip_ansi)"
  # If the backup was taken with a newer version than this package (the backup's schema is newer than this binary knows) it stops before the services start: the old binary does not recognise the new
  # schema's tables/columns, and on the first cluster node the source version would also be left behind (docs/DISASTER_RECOVERY.md).
  if [ "$(plan_val QS_PLAN_BLOCKED)" = schema_newer ]; then
    req="$(plan_val QS_REQUIRED_VERSION)"; if [ -n "$req" ]; then qs_req_txt="$(L "en az $req sürümünün" "version $req or newer")"; else qs_req_txt="$(L "yedeği alan sürümün (ya da daha yeni bir sürümün)" "the version that took the backup (or a newer one)")"; fi
    fail "$(L "Yedek bu kurulum paketinden daha yeni bir sürümle alınmış (yedeğin şema sürümü $(plan_val QS_SOURCE_SCHEMA), bu paketin bildiği en yeni şema $(plan_val QS_KNOWN_SCHEMA)): $qs_req_txt kurulum paketi gerekir. O paketle kurulumu yeniden başlatın; hiçbir servis başlatılmadı." "The backup was taken with a newer version than this installation package (the backup's schema version is $(plan_val QS_SOURCE_SCHEMA), the newest schema this package knows is $(plan_val QS_KNOWN_SCHEMA)): an installation package of $qs_req_txt is needed. Restart the installation with that package; no service was started.")"
  fi
  if [ "$RESTORE_FROM" = kit ]; then
    [ "$plan_rc" = 0 ] || fail "$(L "Takım bu sunucu için kullanılamıyor (süresi dolmuş, başka adresteki sunucu ya da bozuk). Kümede Küme sekmesinden yeni takım üretin. Çıktıya bakın." "The kit cannot be used for this server (expired, a server at another address, or corrupt). Generate a new kit from the Cluster tab on the cluster. See the output.")"
    [ "$(plan_val QS_PLAN_MODE)" = rejoin ] || fail "$(L "Takım bu sunucuyu kümeye geri katacak bir plan çıkarmadı. Hiçbir servis başlatılmadı." "The kit did not produce a plan to rejoin this server to the cluster. No service was started.")"
  fi
  [ "$plan_rc" = 0 ] || fail "$(L "Yedekteki küme kaydı okunamadı. Çıktıya bakın." "The cluster record in the backup could not be read. See the output.")"
  CLUSTER_MODE="$(plan_val QS_PLAN_MODE)"
  CLUSTER_NODE="$(plan_val QS_PLAN_NODE)"
  CLUSTER_LAYOUT="$(plan_val QS_PLAN_LAYOUT)"
  GUI_FINGERPRINT="$(plan_val QS_GUI_FINGERPRINT | tr -cd 'A-Fa-f0-9:')"
  # After the restore does the front gateway serve the certificate in the backup (always on cluster rejoin; on a single server / first node only if it will be installed).
  if [ "$CLUSTER_MODE" = rejoin ] || [ "$(plan_val QS_GUI_CERT_SERVED)" = 1 ]; then GUI_CERT_SERVED=1; fi
  [ -z "$(plan_val QS_SOURCE_VERSION)" ] || info "$(L "Yedeği alan sürüm: $(plan_val QS_SOURCE_VERSION) (şema $(plan_val QS_SOURCE_SCHEMA); bu paket $(plan_val QS_KNOWN_SCHEMA))." "Version that took the backup: $(plan_val QS_SOURCE_VERSION) (schema $(plan_val QS_SOURCE_SCHEMA); this package $(plan_val QS_KNOWN_SCHEMA)).")"
  apply_restore_profile
  case "$CLUSTER_MODE" in
    first|rejoin)
      # The product's SSH key is added only if confirmed (confirm_product_key, SEC-02 #12). A cluster rejoin cannot proceed without it (the control-plane
      # in the cluster connects to this server with it): it stops. The first node back opens as a single server; the cluster job connects once the key is added.
      plan_pub="$(printf '%s\n' "$plan_out" | sed -n 's/^QS_PLAN_PUBKEY_B64=//p' | base64 -d 2>/dev/null || true)"
      if [ -n "$plan_pub" ] && ! confirm_product_key "$plan_pub"; then
        [ "$CLUSTER_MODE" != rejoin ] || fail "$(L "Kümeye geri katılım için yedekteki ürün SSH anahtarının root hesabına eklenmesi gerekir (kümedeki control-plane bu sunucuya onunla bağlanır). Parmak izini doğrulayıp kurulumu yeniden başlatın: etkileşimli kurulumda soruya 'e' yanıtı verin, kurulum sihirbazında parmak izini onaylayın ya da --trust-backup-ssh-key SHA256:... ile verin. Hiçbir servis kümeye katılmadı." "To rejoin the cluster, the product SSH key in the backup must be added to the root account (the control-plane in the cluster connects to this server with it). Verify the fingerprint and restart the installation: in an interactive installation answer 'y' to the question, approve the fingerprint in the installation wizard, or give it with --trust-backup-ssh-key SHA256:... No service rejoined the cluster.")"
        warn "$(L "Bu sunucu kümede $CLUSTER_NODE olarak döner, ancak kümedeki işler (ilk düğümün kurulumu dahil) bu sunucuya anahtar eklenene kadar bağlanamaz." "This server returns to the cluster as $CLUSTER_NODE, but jobs in the cluster (including the first node's installation) cannot connect to this server until the key is added.")"
      fi
      unset plan_pub
      [ "$CLUSTER_MODE" = first ] && info "$(L "Bu sunucu kümede $CLUSTER_NODE: veri yedekten döner, küme bu sunucuyla yeniden açılır; diğer düğümler yerini korur." "This server is $CLUSTER_NODE in the cluster: the data returns from the backup and the cluster is reopened with this server; the other nodes keep their place.")" \
        || info "$(L "Bu sunucu kümede $CLUSTER_NODE ve küme ayakta: veri kümeden gelecek, sunucu kendi yerine katılacak." "This server is $CLUSTER_NODE in the cluster and the cluster is up: the data will come from the cluster and the server will rejoin its own place.")"
      ;;
    *) info "$(L "Yedekte bu sunucuya ait bir küme yeri yok: tek sunucu olarak dönülüyor." "The backup has no cluster place for this server: returning as a single server.")" ;;
  esac
  unset plan_out
  qs stage restore_plan ok
fi
if [ "$CLUSTER_MODE" = rejoin ]; then
  qs_stage cluster_rejoin
  info "$(L "Kümeye \"$CLUSTER_NODE olarak yerime dön\" isteği bırakılıyor; kümedeki iş adımları aşağıda..." "A \"return to my place as $CLUSTER_NODE\" request is being left for the cluster; the job steps in the cluster are below...")"
  # Podman CNI: the services are started by the job in the cluster, this installation's "start" step never runs. The rules and the reverse path setting for containers to reach
  # this server's published ports (PostgreSQL, Kafka, Patroni) are set up before the job (the project networks were created in earlier steps); when the job
  # finishes they are applied again for networks opened later.
  [ "$PODMAN_CNI" = 0 ] || cni_hairpin_install
  set +e
  docker compose run --rm --no-deps -T ${RESTORE_MOUNT[@]+"${RESTORE_MOUNT[@]}"} -e QUBESIGHT_BACKUP_PASSPHRASE -e QS_RESTORE_S3_ACCESS_KEY -e QS_RESTORE_S3_SECRET_KEY -e QS_RESTORE_SFTP_PASSWORD \
    control-plane ./control-plane -disaster-restore --rejoin --source "$RESTORE_FROM" ${RESTORE_ARGS[@]+"${RESTORE_ARGS[@]}"} \
    --install-dir "$(env_get QUBESIGHT_HOST_DIR)" --host-addrs "$(host_addrs)" --host-key-fps "$(host_key_fps)" | while IFS= read -r line; do info "$line"; line="${line#\[küme\] }"; qs "detail cluster_rejoin ${line#\[cluster\] }"; done
  rc="${PIPESTATUS[0]}"
  set -e
  [ "$rc" = 0 ] || fail "$(L "Kümeye dönüş tamamlanamadı (yukarıdaki [küme] satırlarına bakın). Kümedeki Küme sekmesinde işin ayrıntısı görünür; kurulumu yeniden çalıştırabilirsiniz." "Returning to the cluster did not complete (see the cluster output lines above). The details of the job are visible on the Cluster tab in the cluster; you can run the installation again.")"
  unset QUBESIGHT_BACKUP_PASSPHRASE QS_RESTORE_S3_ACCESS_KEY QS_RESTORE_S3_SECRET_KEY QS_RESTORE_SFTP_PASSWORD
  BACKUP_PASSPHRASE=""
  env_force QUBESIGHT_RESTORED_AT "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  env_force QUBESIGHT_NODE_LAYOUT "$CLUSTER_LAYOUT"
  [ "$PODMAN_CNI" = 0 ] || cni_hairpin_install
  REJOINED=1
  qs stage cluster_rejoin ok
fi
[ -z "$RESTORE_FROM" ] || [ "$CLUSTER_MODE" = rejoin ] || [ "$RESTORE_DONE" = 1 ] || qs stage cluster_rejoin skip
if [ "$REJOINED" = 1 ]; then
  # The server is running in its own place in the cluster (the job in the cluster set it up): this installation's single-server steps are not applied.
  for st in start health restore_data verify; do qs stage "$st" skip; done
  # The front gateway is HTTPS in the cluster and uses the cluster's GUI certificate (the fingerprint from the cluster record in the backup). The log ingest addresses are this server's;
  # if the cluster has a virtual IP, sources send to the virtual IP.
  qs "result ui_url=https://${public_host}:${ui_port} tls=on${GUI_FINGERPRINT:+ tls_source=cluster tls_fingerprint=$GUI_FINGERPRINT} admin_login=skipped syslog=${public_host}:${syslog_port} kafka=${public_host}:${kafka_port} snmp=${public_host}:${snmp_port}/udp gateway=$([ "$DEFER_GATEWAY" = 1 ] && echo deferred || echo running) cluster_node=$CLUSTER_NODE cluster_mode=rejoin"
  cat <<EOF

${c_grn}$(L "Sunucu yedekten döndü ve kümede ${CLUSTER_NODE} olarak kendi yerine katıldı." "The server returned from the backup and rejoined its own place in the cluster as ${CLUSTER_NODE}.")${c_off}

  $(L "Veri kümeden eşitlendi (ayarlar, kullanıcılar, loglar); lider değişmedi, hiçbir veri kaybolmadı. Yedeği alınan sistemdeki kullanıcı adı ve" "The data was synchronised from the cluster (settings, users, logs); the leader did not change and no data was lost. Log in with the user name and")
  $(L "parolayla giriş yapın:" "password of the system the backup was taken from:") https://${public_host}:${ui_port}${GUI_FINGERPRINT:+ $(L "(sertifika SHA-256 $GUI_FINGERPRINT)" "(certificate SHA-256 $GUI_FINGERPRINT)")}
  $(L "Log girişi       " "Log ingest      ") syslog ${public_host}:${syslog_port} · Kafka ${public_host}:${kafka_port} · SNMP ${public_host}:${snmp_port}/udp $(L "(kümede sanal IP varsa ona gönderin)" "(if the cluster has a virtual IP, send to it)")
  $(L "Küme durumu      " "Cluster status  ") $(L "Yedekleme ve Felaket Kurtarma → Küme" "Backup and Disaster Recovery → Cluster")
EOF
  rm -f "$NEW_INSTALL_MARK"
  exit 0
fi
qs_stage start
# Kafka authentication: Redpanda is started BEFORE the clients, users/topics/ACLs are written and SASL is enabled; then the rpk credential
# file and KAFKA_SASL_ENABLED=true are written and Redpanda is recreated with that file. The clients (Vector, worker, control-plane) therefore get the credentials
# at first start. On an old (without SASL) installation (--enable-kafka-auth) the old clients cannot connect the moment SASL is enabled: until they are
# recreated below, log ingest stops for a few seconds (Vector buffers, the worker reads from where it left off).
KAFKA_RECREATE_CLIENTS=0
if [ "$KAFKA_AUTH_PENDING" = 1 ]; then
  qs "detail start Kafka SASL/SCRAM + ACL"
  info "$(L "Kafka kimlik doğrulaması açılıyor (SASL/SCRAM kullanıcıları, konular, ACL'ler)..." "Turning on Kafka authentication (SASL/SCRAM users, topics, ACLs)...")"
  [ -z "$(docker compose ps -q worker control-plane vector 2>/dev/null || true)" ] || KAFKA_RECREATE_CLIENTS=1
  # shellcheck disable=SC2086
  docker compose up -d $UP_FLAGS redpanda || up_failed
  wait_healthy redpanda || fail "$(L "Redpanda sağlıklı olmadı ('docker compose logs redpanda' çıktısına bakın)." "Redpanda did not become healthy (see the output of 'docker compose logs redpanda').")"
  kafka_auth_run || fail "$(L "Kafka kimlik doğrulaması kurulamadı (yukarıdaki [kafka-auth] satırlarına bakın). Düzeltip ./install.sh'ı yeniden çalıştırın; adım yeniden çalıştırılabilir." "Kafka authentication could not be set up (see the [kafka-auth] lines above). Fix it and run ./install.sh again; the step can be re-run.")"
  kafka_rpk_env_write || fail "$(L "secrets/kafka_rpk.env yazılamadı" "secrets/kafka_rpk.env could not be written")"
  env_force KAFKA_SASL_ENABLED true
  docker compose up -d --no-deps --force-recreate redpanda || up_failed
  wait_healthy redpanda || fail "$(L "Redpanda SASL ile sağlıklı olmadı ('docker compose logs redpanda' çıktısına bakın)." "Redpanda did not become healthy with SASL (see the output of 'docker compose logs redpanda').")"
  info "$(L "Kafka SASL/SCRAM + ACL açık (kullanıcılar: qs-admin, qs-worker, qs-ingest, qs-filebeat)." "Kafka SASL/SCRAM + ACL is on (users: qs-admin, qs-worker, qs-ingest, qs-filebeat).")"
elif [ "$(env_get KAFKA_SASL_ENABLED)" = true ]; then
  kafka_rpk_env_write || fail "$(L "secrets/kafka_rpk.env yazılamadı" "secrets/kafka_rpk.env could not be written")"
fi
info "$(L "Servisler başlatılıyor..." "Starting the services...")"
# Infrastructure that keeps its image (qs_infra_guard): started if it is stopped, never recreated (with --recreate it is recreated on the image it already runs: the compose file
# is pinned to it); everything else is converged as before, without dragging the kept services back in through depends_on.
if [ -n "$QS_KEEP_SVCS" ]; then
  qs_keep_flags="--no-recreate"; [ "$FORCE_RECREATE" = 0 ] || qs_keep_flags=""
  # shellcheck disable=SC2086
  docker compose up -d $qs_keep_flags --no-deps $QS_KEEP_SVCS || up_failed
  qs_others="$(docker compose config --services 2>/dev/null </dev/null | grep -vxF -e "$(printf '%s\n' $QS_KEEP_SVCS)" | tr '\n' ' ' || true)"
  # shellcheck disable=SC2086
  [ -z "${qs_others// /}" ] || docker compose up -d $UP_FLAGS $GATEWAY_FLAGS --no-deps $qs_others || up_failed
else
  # shellcheck disable=SC2086
  docker compose up -d $UP_FLAGS $GATEWAY_FLAGS || up_failed
fi
# On a patch-managed installation (--no-recreate) running clients do not get the new credentials by themselves: only they are recreated.
if [ "$KAFKA_RECREATE_CLIENTS" = 1 ] && [ -n "$UP_FLAGS" ]; then
  info "$(L "Kafka istemcileri yeni kimlik bilgileriyle yeniden oluşturuluyor (vector, control-plane, worker, snmp-trap)..." "Recreating the Kafka clients with the new credentials (vector, control-plane, worker, snmp-trap)...")"
  docker compose up -d --no-deps --force-recreate vector control-plane worker snmp-trap || up_failed
fi
qs stage start ok
[ "$PODMAN_CNI" = 0 ] || cni_hairpin_install   # the networks exist now: the rules are set up with their subnets

# ---------------------------------------------------------------- 4. health verification
long_running="metadata-db clickhouse redpanda control-plane worker snmp-trap ui vector"
[ "$DEFER_GATEWAY" = 1 ] || long_running="$long_running gateway"
has_profile updater && long_running="$long_running updater"
has_profile minio && long_running="$long_running minio"
has_profile restore && long_running="$long_running restore-mysql"
one_shot="data-init"
has_profile minio && one_shot="$one_shot minio-init"

qs_stage health
info "$(L "Servislerin sağlıklı olması bekleniyor (en fazla ${WAIT_TIMEOUT} sn)..." "Waiting for the services to become healthy (at most ${WAIT_TIMEOUT} s)...")"
deadline=$(( $(date +%s) + WAIT_TIMEOUT ))
pending=""
while :; do
  pending=""
  for svc in $long_running; do
    st="$(service_state "$svc")"
    case "$st" in
      healthy) ;;
      running) [ "$svc" = "vector" ] || pending="$pending $svc=$st" ;;   # vector'de healthcheck yok
      exited:*|missing) pending="$pending $svc=$st" ;;
      *) pending="$pending $svc=$st" ;;
    esac
  done
  for svc in $one_shot; do
    st="$(service_state "$svc")"
    [ "$st" = "exited:0" ] || pending="$pending $svc=$st"
  done
  [ -n "$pending" ] || break
  qs "detail health ${pending# }"
  if [ "$(date +%s)" -ge "$deadline" ]; then
    printf "$(L '%s[hata]%s Süre doldu; hazır olmayan servisler:%s\n' '%s[error]%s Timed out; services that are not ready:%s\n')" "$c_red" "$c_off" "$pending" >&2
    for svc in $(printf '%s' "$pending" | tr ' ' '\n' | sed 's/=.*//' | grep -v '^$' | head -n 4); do
      printf '%s--- docker compose logs --tail=25 %s ---%s\n' "$c_dim" "$svc" "$c_off" >&2
      docker compose logs --tail=25 "$svc" 2>&1 | sed 's/^/    /' >&2 || true
    done
    exit 1
  fi
  sleep 5
done
info "$(L "Tüm servisler sağlıklı." "All services are healthy.")"
[ "$PODMAN_CNI" = 0 ] || dns_check_report
qs stage health ok

# A re-run on an installation where Kafka authentication was enabled earlier: users, topics and ACLs are rewritten with the values in .env
# (idempotent; a manually deleted ACL or a changed password is repaired). A failure does not stop the installation.
if [ "$KAFKA_AUTH_PENDING" = 0 ] && [ "$(env_get KAFKA_SASL_ENABLED)" = true ]; then
  if kafka_auth_run >/dev/null; then
    info "$(L "Kafka kullanıcıları, konuları ve ACL'leri doğrulandı." "Kafka users, topics and ACLs were verified.")"
  else
    warn "$(L "Kafka kullanıcıları/ACL'leri doğrulanamadı: './install.sh' çıktısını ve 'docker compose logs redpanda' çıktısını inceleyin." "Kafka users/ACLs could not be verified: check the './install.sh' output and the output of 'docker compose logs redpanda'.")"
  fi
elif [ "$KAFKA_AUTH_PENDING" = 0 ]; then
  broker_usage_report_off   # an installation without SASL: kafka-auth.sh does not run, the usage report property is handled here
fi

# Disaster recovery (2/2): the settings (PostgreSQL) are restored and the services restart with the new settings. The ClickHouse data (the ClickHouse backup in the locked store,
# the blocks after the backup) runs in the background in the control-plane: the installation does not wait for it. Until that job finishes the system is in restore
# mode: ingest waits in Kafka (no loss), dashboards/alarms/notifications/locked store verification stop; the UI shows a banner.
if [ -n "$RESTORE_FROM" ] && [ "$RESTORE_DONE" = 1 ]; then
  qs stage restore_data skip
elif [ -n "$RESTORE_FROM" ]; then
  qs_stage restore_data
  info "$(L "Ayarlar yedekten geri yükleniyor; ClickHouse verisi ardından arka planda dönecek..." "Restoring the settings from the backup; the ClickHouse data will then return in the background...")"
  restore_hot=()
  [ -z "$RESTORE_HOT_DAYS" ] || restore_hot=(--hot-days "$RESTORE_HOT_DAYS")
  # The first cluster node back: addresses and the host key are given to the control-plane; its place in the definition is prepared, the cluster opens when the data returns.
  [ "$CLUSTER_MODE" != first ] || restore_hot+=(--host-addrs "$(host_addrs)" --host-key-fps "$(host_key_fps)" --install-dir "$(env_get QUBESIGHT_HOST_DIR)")
  # The worker and the SNMP receiver stop while the settings return; when they restart they see restore mode and do not write to ClickHouse until the data returns.
  docker compose stop worker snmp-trap >/dev/null 2>&1 || warn "$(L "worker/snmp-trap durdurulamadı; geri yükleme yine de sürüyor." "could not stop worker/snmp-trap; the restore continues anyway.")"
  restore_out="$(docker compose exec -T -e QUBESIGHT_BACKUP_PASSPHRASE -e QS_RESTORE_S3_ACCESS_KEY -e QS_RESTORE_S3_SECRET_KEY -e QS_RESTORE_SFTP_PASSWORD \
    control-plane ./control-plane -disaster-restore --yes --background --source "$RESTORE_FROM" ${RESTORE_ARGS[@]+"${RESTORE_ARGS[@]}"} ${restore_hot[@]+"${restore_hot[@]}"})" \
    || fail "$(L "Geri yükleme tamamlanamadı: $restore_out" "The restore did not complete: $restore_out")"
  unset QUBESIGHT_BACKUP_PASSPHRASE QS_RESTORE_S3_ACCESS_KEY QS_RESTORE_S3_SECRET_KEY QS_RESTORE_SFTP_PASSWORD
  BACKUP_PASSPHRASE=""
  info "$(L "Geri yükleme raporu: $restore_out" "Restore report: $restore_out")"
  env_force QUBESIGHT_RESTORED_AT "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  docker compose restart control-plane >/dev/null || warn "$(L "control-plane yeniden başlatılamadı; elle yeniden başlatın." "could not restart the control-plane; restart it by hand.")"
  # shellcheck disable=SC2086
  docker compose up -d $UP_FLAGS worker snmp-trap >/dev/null || warn "$(L "worker/snmp-trap başlatılamadı: 'docker compose up -d worker snmp-trap'." "could not start worker/snmp-trap: 'docker compose up -d worker snmp-trap'.")"
  info "$(L "Ayarlar, kullanıcılar ve anahtarlar geri geldi; bu sunucu artık asıl sunucudur. ClickHouse verisi arka planda dönüyor: ilerleme arayüzdeki şeritte." "The settings, users and keys are back; this server is now the primary server. The ClickHouse data is returning in the background: progress is in the bar in the UI.")"
  qs stage restore_data ok
fi

if [ -n "$BACKUP_PASSPHRASE" ]; then
  qs_stage backup_key
  if printf '%s\n' "$BACKUP_PASSPHRASE" | docker compose exec -T control-plane ./control-plane -set-backup-passphrase >/dev/null; then
    info "$(L "Yedek parolası belirlendi: ayar yedekleri bu parolayla şifrelenecek." "The backup passphrase was set: the settings backups will be encrypted with this passphrase.")"
    qs stage backup_key ok
  else
    warn "$(L "Yedek parolası kaydedilemedi ('docker compose logs control-plane'); Yedekleme ve Felaket Kurtarma → Yedek ayarı'ndan belirleyin." "The backup passphrase could not be saved ('docker compose logs control-plane'); set it in Backup and Disaster Recovery → Backup settings.")"
    qs stage backup_key fail
  fi
  BACKUP_PASSPHRASE=""
fi

# SFTP backup location: the connection and server key are tried, the setting is written to PostgreSQL (the password/private key encrypted). Secrets go through standard input.
json_str() { local v="$1"; v="${v//\\/\\\\}"; v="${v//\"/\\\"}"; v="${v//$'\n'/\\n}"; v="${v//$'\r'/\\r}"; v="${v//$'\t'/\\t}"; printf '"%s"' "$v"; }
if [ "$BACKUP_LOCATION" = sftp ]; then
  qs_stage backup_dest
  sftp_key=""
  [ -z "$BACKUP_SFTP_KEY_FILE" ] || sftp_key="$(cat "$BACKUP_SFTP_KEY_FILE")"
  dest_json="{\"method\":\"sftp\",\"sftp\":{\"host\":$(json_str "$BACKUP_SFTP_HOST"),\"port\":${BACKUP_SFTP_PORT:-22},\"user\":$(json_str "$BACKUP_SFTP_USER"),\"path\":$(json_str "$BACKUP_SFTP_PATH"),\"host_key\":$(json_str "$BACKUP_SFTP_HOST_KEY"),\"password\":$(json_str "$BACKUP_SFTP_PASSWORD"),\"private_key\":$(json_str "$sftp_key")}}"
  set +e
  # The SFTP location given explicitly in this run replaces the saved one (retry / re-run).
  dest_out="$(printf '%s' "$dest_json" | docker compose exec -T control-plane ./control-plane -set-backup-destination --replace 2>/dev/null)"
  dest_rc=$?
  set -e
  dest_json=""; sftp_key=""; BACKUP_SFTP_PASSWORD=""
  dest_msg="$(printf '%s' "$dest_out" | sed -n 's/.*"message":"\([^"]*\)".*/\1/p')"
  case "$dest_rc" in
    0)
      info "$(L "Yedek yeri: SFTP ($BACKUP_SFTP_USER@$BACKUP_SFTP_HOST:$BACKUP_SFTP_PATH). Ayar ve ClickHouse yedekleri ile aktivite loglarının günlük kopyaları buraya şifreli yazılacak." "Backup location: SFTP ($BACKUP_SFTP_USER@$BACKUP_SFTP_HOST:$BACKUP_SFTP_PATH). The settings and ClickHouse backups and the daily copies of the activity logs will be written here, encrypted.")"
      qs stage backup_dest ok
      ;;
    3)
      dest_fp="$(printf '%s' "$dest_out" | sed -n 's/.*"fingerprint":"\(SHA256:[^"]*\)".*/\1/p')"
      warn "$(L "SFTP sunucusunun anahtarı onaylanmadı (sunucunun sunduğu: $dest_fp). Doğruysa --backup-sftp-host-key $dest_fp ile yeniden çalıştırın ya da Yedekleme ve Felaket Kurtarma → Yedek ayarı'ndan seçin." "The SFTP server's key was not approved (the server presented: $dest_fp). If it is correct, run again with --backup-sftp-host-key $dest_fp or choose it in Backup and Disaster Recovery → Backup settings.")"
      qs stage backup_dest fail
      ;;
    *)
      warn "$(L "SFTP yedek yeri kaydedilemedi${dest_msg:+: $dest_msg}. Yedekleme ve Felaket Kurtarma → Yedek ayarı'ndan seçin." "The SFTP backup location could not be saved${dest_msg:+: $dest_msg}. Choose it in Backup and Disaster Recovery → Backup settings.")"
      qs stage backup_dest fail
      ;;
  esac
fi

# Vault (--cold-mode vault): a locked MinIO is set up on another server. The control-plane connects with the product's SSH identity (the first authorisation password
# by environment variable, if the approved host key does not match the password is not sent), takes the image from this server through standard input (no internet needed),
# sets up and tests the Object Lock bucket and directs the cold tier + settings backups to the vault. It is done once (QUBESIGHT_VAULT_DONE).
if [ "$(env_get QUBESIGHT_COLD_MODE)" = vault ] && [ -z "$(env_get QUBESIGHT_VAULT_DONE)" ]; then
  qs_stage vault
  vault_licence_note
  vault_img="qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4"
  docker image inspect "$vault_img" >/dev/null 2>&1 || fail "$(L "Kasa imajı ($vault_img) bu sunucuda yok: çevrimdışı paketten yükleyin." "The vault image ($vault_img) is not on this server: load it from the offline bundle.")"
  export QS_VAULT_SSH_PASSWORD="$VAULT_SSH_PASSWORD" QS_VAULT_HOST_KEY="$(env_get QUBESIGHT_VAULT_HOST_KEY)" QS_VAULT_IMAGE_STDIN=1 \
    QS_VAULT_SSH_USER="$(env_get QUBESIGHT_VAULT_SSH_USER)" QS_VAULT_SSH_PORT="$(env_get QUBESIGHT_VAULT_SSH_PORT)"
  info "$(L "Kasa kuruluyor: $(env_get QUBESIGHT_VAULT_HOST) (imaj bu sunucudan aktarılıyor)..." "Setting up the vault: $(env_get QUBESIGHT_VAULT_HOST) (the image is being transferred from this server)...")"
  set +e
  docker save "$vault_img" | docker compose exec -T -e QS_VAULT_SSH_PASSWORD -e QS_VAULT_HOST_KEY -e QS_VAULT_IMAGE_STDIN -e QS_VAULT_SSH_USER -e QS_VAULT_SSH_PORT \
    control-plane ./control-plane -coldtier-vault "$(env_get QUBESIGHT_VAULT_HOST)" "$(env_get QUBESIGHT_VAULT_PORT | grep -E '^[0-9]+$' || echo 9400)" \
    "$(env_get QUBESIGHT_HOT_DAYS)" "$(env_get QUBESIGHT_COLD_YEARS)" 2>&1 | while IFS= read -r line; do info "$(L "[kasa]" "[vault]") $line"; qs "detail vault $line"; done
  rc="${PIPESTATUS[1]}"
  set -e
  unset QS_VAULT_SSH_PASSWORD; VAULT_SSH_PASSWORD=""
  if [ "$rc" = 0 ]; then
    env_force QUBESIGHT_VAULT_DONE "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
    info "$(L "Kasa hazır: soğuk katman ve ayar yedekleri $(env_get QUBESIGHT_VAULT_HOST) üzerindeki kilitli depoya yazılacak." "The vault is ready: the cold tier and the settings backups will be written to the locked store on $(env_get QUBESIGHT_VAULT_HOST).")"
    qs stage vault ok
  else
    fail "$(L "Kasa kurulamadı (yukarıdaki [kasa] satırlarına bakın). Sorunu giderip ./install.sh'ı yeniden çalıştırın (parolayı QUBESIGHT_VAULT_SSH_PASSWORD ile verin); kalan her şey kurulu." "The vault could not be set up (see the [vault] lines above). Fix the problem and run ./install.sh again (give the password with QUBESIGHT_VAULT_SSH_PASSWORD); everything else is installed.")"
  fi
fi

# The customer's model file (--assistant-model, or a single models/*.gguf): when given it is put into the models volume as the active model. The model is not part of
# the installation: if it cannot be verified or copied the installation finishes WITH A WARNING (the assistant service waits until a model arrives; it can be added from
# Settings -> Assistant). Nothing is ever downloaded. Volume contract (read by the control plane and the assistant service): model.gguf = the active model,
# model.json = manifest, .model-generation = a text that changes whenever the active model changes (the service restarts llama-server on change), incoming/ = drop directory.
QS_MODELS_DIR=/var/lib/qubesight/models
assistant_gguf_ok() { # the file starts with the GGUF magic bytes
  [ "$(LC_ALL=C head -c 4 "$1" 2>/dev/null | tr -d '\0')" = "GGUF" ]
}
assistant_copy_into_volume() { # FILE MANIFEST-JSON GENERATION -> models volume (.part first, then moved into place: a half file never carries the model name)
  local src="$1" json="$2" gen="$3" d="$QS_MODELS_DIR" base
  base="$(basename "$src")"
  docker compose run --rm --no-deps -T -v "$(cd "$(dirname "$src")" && pwd):/qs-model-src:ro" --entrypoint /bin/sh assistant \
    -c "cp '/qs-model-src/$base' '$d/model.gguf.part' && mv '$d/model.gguf.part' '$d/model.gguf' && printf '%s\n' '$json' > '$d/model.json.tmp' && mv '$d/model.json.tmp' '$d/model.json' && mkdir -p '$d/incoming' && printf '%s\n' '$gen' > '$d/.model-generation'"
}
assistant_model_in_volume() { # is any model file in the models volume (the active model.gguf, or an older model kept by an upgrade)
  local n
  n="$(docker compose run --rm --no-deps -T --entrypoint /bin/sh assistant -c "ls '$QS_MODELS_DIR'/*.gguf 2>/dev/null | wc -l" 2>/dev/null | tr -d '[:space:]')"
  case "$n" in ''|*[!0-9]*) return 1 ;; esac
  [ "$n" -gt 0 ]
}
provision_assistant_model() {
  local sum size base name json gen
  info "$(L "Model dosyası doğrulanıyor: $ASSISTANT_MODEL_PATH" "Checking the model file: $ASSISTANT_MODEL_PATH")"
  assistant_gguf_ok "$ASSISTANT_MODEL_PATH" || { warn "$(L "--assistant-model bir GGUF dosyası değil (ilk 4 bayt \"GGUF\" olmalı); yalnızca GGUF modelleri desteklenir." "--assistant-model is not a GGUF file (the first 4 bytes must be \"GGUF\"); only GGUF models are supported.")"; return 1; }
  sum="$(file_sha256 "$ASSISTANT_MODEL_PATH")" || { warn "$(L "SHA-256 aracı yok (sha256sum/shasum/openssl): model kaydı yazılamadı." "No SHA-256 tool (sha256sum/shasum/openssl): the model record could not be written.")"; return 1; }
  size="$(file_bytes "$ASSISTANT_MODEL_PATH")"
  base="$(basename "$ASSISTANT_MODEL_PATH")"
  name="${base%.[Gg][Gg][Uu][Ff]}"
  json="$(printf '{"name":"%s","file_name":"%s","size":%s,"sha256":"%s","source":"install"}' "$name" "$base" "$size" "$sum")"
  gen="install-$(date +%s)-$(printf '%s' "$sum" | cut -c1-12)"
  out="$(assistant_copy_into_volume "$ASSISTANT_MODEL_PATH" "$json" "$gen" 2>&1)" || { warn "$(L "Model, modeller birimine kopyalanamadı: $(printf '%s' "$out" | tail -n 2 | tr '\n' ' ')" "The model could not be copied to the models volume: $(printf '%s' "$out" | tail -n 2 | tr '\n' ' ')")"; return 1; }
  info "$(L "Model yüklendi: $name ($((size / 1048576)) MiB). Asistan servisi modeli kendisi açar (ilk soru ~10–15 sn); uygunluk denetimi Ayarlar → Asistan'da." "The model is loaded: $name ($((size / 1048576)) MiB). The assistant service opens the model itself (the first question takes ~10–15 s); the fitness check is in Settings → Assistant.")"
}
ASSISTANT_MODEL_STATE=""   # supplied-ok | supplied-fail | none (no model supplied) — used by the summary
if has_profile assistant && [ "$ASSISTANT_ACTION" != drop ] && [ -n "$ASSISTANT_MODEL_PATH" ]; then
  qs_stage assistant_model
  set +e
  provision_assistant_model
  rc=$?
  set -e
  if [ "$rc" = 0 ]; then
    ASSISTANT_MODEL_STATE=supplied-ok
    qs stage assistant_model ok
  else
    ASSISTANT_MODEL_STATE=supplied-fail
    warn "$(L "Model yüklenemedi; kurulumun geri kalanı tamam. Modeli QubeSight'ta Ayarlar → Asistan'dan yükleyin ya da: ./install.sh --assistant-model DOSYA" "The model was not loaded; the rest of the installation is complete. Upload the model in QubeSight under Settings → Assistant, or: ./install.sh --assistant-model FILE")"
    qs stage assistant_model fail "$(L "model dosyası doğrulanamadı ya da kopyalanamadı" "the model file could not be verified or copied")"
  fi
elif has_profile assistant && [ "$ASSISTANT_ACTION" != drop ]; then
  qs stage assistant_model skip "$(L "model verilmedi" "no model supplied")"
  ASSISTANT_MODEL_STATE=none
  if assistant_model_in_volume; then ASSISTANT_MODEL_STATE=present; fi
fi

# Virtual IP: applied while Vector is healthy. The container has the same form as the one the Join cluster wizard uses on the first node (qs-keepalived);
# when a cluster is formed the wizard recreates it with the peer list. install.sh does not touch a peered (cluster-managed) container.
if [ -n "$(vip_container_peers | tr -d ' ,')" ]; then
  [ -z "$VIP_ACTION" ] || warn "$(L "Sanal IP kümede yönetiliyor (qs-keepalived eşleriyle çalışıyor): değiştirmek için Yedekleme ve Felaket Kurtarma → Küme → Sanal IP." "The virtual IP is managed in the cluster (it works with the qs-keepalived peers): to change it use Backup and Disaster Recovery → Cluster → Virtual IP.")"
elif [ -n "$VIP_ADDR" ]; then
  qs_stage vip
  ensure_vip_image || fail "$(L "keepalived imajı derlenemedi" "The keepalived image could not be built")"
  if [ ! -s /srv/qs-keepalived/vrrp.pass ]; then
    ( umask 077; mkdir -p /srv/qs-keepalived && rand_hex 4 | tr -d '\n' > /srv/qs-keepalived/vrrp.pass ) || fail "$(L "/srv/qs-keepalived/vrrp.pass yazılamadı (root gerekir)" "/srv/qs-keepalived/vrrp.pass could not be written (root is required)")"
  fi
  docker stop -t 10 qs-keepalived >/dev/null 2>&1 || true   # it stops cleanly: takes the address back from the interface
  docker rm -f qs-keepalived >/dev/null 2>&1 || true
  docker run -d --name qs-keepalived --restart=always --network host --cap-add NET_ADMIN --cap-add NET_BROADCAST --cap-add NET_RAW \
    -v /srv/qs-keepalived/vrrp.pass:/run/vrrp.pass:ro -e QS_VIP="$VIP_ADDR/$VIP_PREFIX" -e QS_IFACE="$VIP_IFACE" -e QS_SELF_IP="$(host_ipv4)" \
    -e QS_PEERS= -e QS_PRIORITY=150 -e QS_NODE_NAME="$(hostname -s 2>/dev/null || echo qs)" -e QS_VRID=61 -e QS_CHECK_PORT="$(env_get SYSLOG_PORT | grep -E '^[0-9]+$' || echo 5140)" \
    -e QS_GUI_PORT="$(env_get UI_PORT | grep -E '^[0-9]+$' || echo 3000)" -e QS_VRRP_PASS_FILE=/run/vrrp.pass "$VIP_IMAGE" >/dev/null || fail "$(L "Sanal IP konteyneri başlatılamadı" "The virtual IP container could not be started")"
  ok=0
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    if [ -n "$(iface_of "$VIP_ADDR")" ] && (exec 3<>"/dev/tcp/$VIP_ADDR/$(env_get SYSLOG_PORT | grep -E '^[0-9]+$' || echo 5140)") 2>/dev/null; then ok=1; break; fi
    sleep 1
  done
  [ "$ok" = 1 ] || fail "$(L "Sanal IP $VIP_ADDR uygulanamadı ya da log portuna ulaşılamıyor ('docker logs qs-keepalived')" "The virtual IP $VIP_ADDR could not be applied or the log port cannot be reached ('docker logs qs-keepalived')")"
  info "$(L "Sanal IP hazır: $VIP_ADDR:$(env_get SYSLOG_PORT | grep -E '^[0-9]+$' || echo 5140) → Vector." "Virtual IP ready: $VIP_ADDR:$(env_get SYSLOG_PORT | grep -E '^[0-9]+$' || echo 5140) → Vector.")"
  qs stage vip ok
elif [ "$VIP_ACTION" = drop ]; then
  { docker stop -t 10 qs-keepalived >/dev/null 2>&1; docker rm -f qs-keepalived >/dev/null 2>&1; } && info "$(L "Sanal IP kaldırıldı." "Virtual IP removed.")"
fi

qs_stage verify
gw_scheme="$(gateway_scheme)"
tls_source=""; tls_fp=""
if [ "$DEFER_GATEWAY" = 0 ] && [ "$gw_scheme" = https ]; then
  [ "$(cp_http_code GET "https://gateway:8080/_qs/healthz")" = "200" ] || fail "$(L "Ön kapı HTTPS yanıt vermiyor ('docker compose logs gateway' çıktısına bakın)." "The front gateway does not answer over HTTPS (see the output of 'docker compose logs gateway').")"
  tls_json="$(gateway_tls_json)"
  tls_source="$(printf '%s' "$tls_json" | json_field source)"
  tls_fp="$(printf '%s' "$tls_json" | json_field fingerprint_sha256)"
  tls_src_disp="${tls_source:-$(L "bilinmiyor" "unknown")}"
  info "$(L "HTTPS doğrulandı: arayüz ve API TLS ile sunuluyor (sertifika: ${tls_src_disp})." "HTTPS verified: the UI and API are served over TLS (certificate: ${tls_src_disp}).")"
  if [ -n "$TLS_CERT_FILE" ] && [ "$tls_source" != "installer" ]; then
    warn "$(L "Verdiğiniz sertifika uygulanmadı (kullanılan: ${tls_src_disp}): ön kapının sertifika deposu doluydu ya da sertifika geçersizdi. 'docker compose logs gateway' çıktısına bakın; sertifikayı Ayarlar → GUI Sertifikası'ndan yükleyebilirsiniz." "The certificate you provided was not applied (in use: ${tls_src_disp}): the front gateway's certificate store was full or the certificate was invalid. See the output of 'docker compose logs gateway'; you can upload the certificate in Settings → GUI Certificate.")"
  fi
fi
# On a restore from a backup, if the GUI certificate in the backup will be installed on this server's front gateway (plan: QS_GUI_CERT_SERVED=1; an enterprise certificate or
# a certificate whose root is not in the backup) the control-plane installs it once it reaches the front gateway: even if the front gateway is deferred or has not yet come through, its fingerprint
# is reported. If the product's certificate returns with the root it is not installed: what the front gateway actually serves is reported (read above; it must be the same as
# what the browser sees).
if [ -n "$GUI_FINGERPRINT" ] && [ "$GUI_CERT_SERVED" = 1 ] && [ "$gw_scheme" = https ]; then tls_source="cluster"; tls_fp="$GUI_FINGERPRINT"; fi
# The control-plane may have just been restarted (restore from a backup, vault): it waits up to 2 minutes until ready (a single attempt lost the race).
ready_code=""
for _ in $(seq 1 60); do
  ready_code="$(cp_http_code GET "http://localhost:8080/readyz")"
  [ "$ready_code" = "200" ] && break
  sleep 2
done
[ "$ready_code" = "200" ] || fail "$(L "API hazır değil (/readyz HTTP $ready_code). 'docker compose logs control-plane worker' çıktısına bakın." "The API is not ready (/readyz HTTP $ready_code). See the output of 'docker compose logs control-plane worker'.")"
admin_user="$(env_get BOOTSTRAP_ADMIN_USER)"
if [ "$admin_from_wizard" = 1 ]; then
  login_code="skipped"
  info "$(L "Yönetici kurulum sihirbazında belirlenmiş; parola bilinmediğinden giriş denemesi atlandı." "The administrator was set in the installation wizard; the login attempt was skipped because the password is not known.")"
elif [ -n "$RESTORE_FROM" ]; then
  # Disaster recovery: the users and their passwords came from the backup (the first password in .env is not valid); no failed login attempt is made.
  login_code="skipped"
  info "$(L "Kullanıcılar yedekten geri geldi: yedeği alınan sistemdeki kullanıcı adı ve parolayla giriş yapın." "The users came back from the backup: log in with the user name and password of the system the backup was taken from.")"
else
  # If the front gateway is deferred (--defer-gateway) the login is tried directly through the control-plane.
  login_target="${gw_scheme}://gateway:8080"; [ "$DEFER_GATEWAY" = 0 ] || login_target="http://localhost:8080"
  login_code="$(cp_http_code POST "${login_target}/api/v1/auth/login" "{\"username\":\"${admin_user}\",\"password\":\"$(env_get BOOTSTRAP_ADMIN_PASSWORD)\"}")"
fi
if [ "$login_code" = "skipped" ]; then
  :
elif [ "$login_code" = "200" ] && [ "$DEFER_GATEWAY" = 1 ]; then
  info "$(L "Yönetici girişi control-plane üzerinden doğrulandı (ön kapı henüz başlatılmadı)." "The administrator login was verified through the control-plane (the front gateway has not been started yet).")"
elif [ "$login_code" = "200" ]; then
  info "$(L "Yönetici girişi ön kapı (gateway) üzerinden doğrulandı." "The administrator login was verified through the front gateway.")"
elif [ "$login_code" = "401" ] && [ -z "$generated_admin_password" ]; then
  warn "$(L "Yönetici girişi doğrulanamadı (HTTP 401): parola daha önce arayüzden değiştirilmiş olabilir (.env'deki yalnız ilk paroladır)." "The administrator login could not be verified (HTTP 401): the password may have been changed in the UI earlier (the one in .env is only the initial password).")"
else
  warn "$(L "Yönetici girişi doğrulanamadı (HTTP $login_code). 'docker compose logs control-plane ui' çıktısına bakın." "The administrator login could not be verified (HTTP $login_code). See the output of 'docker compose logs control-plane ui'.")"
fi

# The place of the first node back from a backup comes from the definition in the backup. On a single server the product's SSH key is added only if requested (SEC-05 #4).
if [ "$CLUSTER_MODE" = first ]; then
  :
elif [ "$CLUSTER_ENROLL" = 1 ]; then
  cluster_self_enroll
else
  info "$(L "Küme: ürünün SSH anahtarı bu sunucuya eklenmedi (tek sunucu). Kümeye geçerken arayüzde \"Küme düğümü ekle\" ile bu sunucuyu root parolasıyla bir kez kaydedin ya da ./install.sh --cluster-enroll çalıştırın." "Cluster: the product's SSH key was not added to this server (single server). When moving to a cluster, register this server once with its root password using \"Add cluster node\" in the UI, or run ./install.sh --cluster-enroll.")"
fi
# The installation settings into PostgreSQL (system_settings 'install_profile'): they go into the settings backup; on disaster recovery the wizard does not ask them again,
# install.sh --restore-from uses them for options not given. It contains no secret; a failure does not stop the installation.
install_profile_json() {
  local addr host profs="" p vip=""
  addr="$(host_ipv4 2>/dev/null || true)"; valid_ipv4 "$addr" || addr=""
  host="$(hostname -s 2>/dev/null || true)"; case "$host" in *[!A-Za-z0-9.-]*) host="" ;; esac
  for p in $(printf '%s' "$profiles" | tr ',' ' '); do profs="${profs:+$profs,}$(json_str "$p")"; done
  [ -z "$VIP_ADDR" ] || vip="$VIP_ADDR${VIP_PREFIX:+/$VIP_PREFIX}"
  # 2.0.140: the server's set resource limits and data settings (written back on cluster rejoin; no secret, only allowed keys)
  local tun="" k v
  for k in CLICKHOUSE_CPUS CLICKHOUSE_MEMORY WORKER_CPUS WORKER_MEMORY VECTOR_CPUS VECTOR_MEMORY CONTROL_PLANE_CPUS CONTROL_PLANE_MEMORY REDPANDA_SMP REDPANDA_MEMORY \
           QUBESIGHT_COLD_MODE QUBESIGHT_HOT_MODE QUBESIGHT_HOT_DAYS QUBESIGHT_HOT_DISK_PERCENT QUBESIGHT_COLD_YEARS; do
    v="$(env_get "$k")"
    case "$v" in ''|*[!A-Za-z0-9.]*) continue ;; esac
    tun="${tun:+$tun,}$(json_str "$k"):$(json_str "$v")"
  done
  printf '{"address":%s,"hostname":%s,"public_host":%s,"bind_public":%s,"ports":{"ui":%s,"api":%s,"syslog":%s,"kafka":%s,"snmp":%s,"clickhouse_http":%s,"clickhouse_native":%s},"timezone":%s,"profiles":[%s],"vip":%s,"tls":%s,"install_dir":%s,"version":%s,"tuning":{%s}}' \
    "$(json_str "$addr")" "$(json_str "$host")" "$(json_str "$public_host")" "$(json_str "$(env_get BIND_PUBLIC | grep . || echo 0.0.0.0)")" \
    "$ui_port" "$api_port" "$syslog_port" "$kafka_port" "$snmp_port" "$(env_get CLICKHOUSE_HTTP_PORT | grep -E '^[0-9]+$' || echo 8123)" "$(env_get CLICKHOUSE_NATIVE_PORT | grep -E '^[0-9]+$' || echo 9002)" \
    "$(json_str "$(env_get TZ)")" "$profs" "$(json_str "$vip")" "$(json_str "$(env_get GATEWAY_TLS | grep -E '^(on|off)$' || echo on)")" \
    "$(json_str "$(env_get QUBESIGHT_HOST_DIR)")" "$(json_str "$(env_get QUBESIGHT_VERSION | grep -E '^[A-Za-z0-9._+-]+$' || true)")" "$tun"
}
# -set-install-profile arrived in 2.0.4. An older control-plane (this package's install.sh with an old image: a node pinned to an old version in a cluster,
# an installation whose version is pinned with Patch Management) falls to server mode on an option it does not know and would start a second full control-plane
# inside the running container (migrations, schedulers, background jobs). Therefore the command's name is first looked for in the running binary; if absent the write is skipped. If the write hangs
# it is cut off at 60 s (inside the container: the client's death would not stop the process).
if ! docker compose exec -T control-plane grep -qF -e -set-install-profile ./control-plane >/dev/null 2>&1; then
  info "$(L "Çalışan control-plane kurulum ayarlarını kaydetmeyi bilmiyor (2.0.4'ten eski) ya da yanıt vermiyor: kurulum ayarları PostgreSQL'e yazılmadı (yedekten dönüşte portlar ve bileşenler yeniden sorulur)." "The running control-plane does not know how to save installation settings (older than 2.0.4) or is not answering: the installation settings were not written to PostgreSQL (after a restore from backup the ports and components are asked again).")"
elif profile_out="$(install_profile_json | docker compose exec -T control-plane timeout 60 ./control-plane -set-install-profile 2>/dev/null)"; then
  info "$(L "Kurulum ayarları PostgreSQL'e yazıldı (ayar yedeğine girer)." "The installation settings were written to PostgreSQL (they are part of the settings backup).")"
else
  warn "$(L "Kurulum ayarları PostgreSQL'e yazılamadı ($(printf '%s' "$profile_out" | sed -n 's/.*"message":"\([^"]*\)".*/\1/p')): yedekten dönüşte portlar ve bileşenler yeniden sorulur." "The installation settings could not be written to PostgreSQL ($(printf '%s' "$profile_out" | sed -n 's/.*"message":"\([^"]*\)".*/\1/p')): after a restore from backup the ports and components are asked again.")"
fi
qs stage verify ok
cold_mode_now="$(env_get QUBESIGHT_COLD_MODE)"
qs "result ui_url=${gw_scheme}://${public_host}:${ui_port} api_url=${gw_scheme}://127.0.0.1:${api_port} tls=$([ "$gw_scheme" = https ] && echo on || echo off)${tls_source:+ tls_source=$tls_source}${tls_fp:+ tls_fingerprint=$tls_fp} admin_user=${admin_user} admin_login=${login_code} syslog=${public_host}:${syslog_port} kafka=${public_host}:${kafka_port} snmp=${public_host}:${snmp_port}/udp gateway=$([ "$DEFER_GATEWAY" = 1 ] && echo deferred || echo running)${cold_mode_now:+ cold_mode=$cold_mode_now hot_days=$(env_get QUBESIGHT_HOT_DAYS) cold_years=$(env_get QUBESIGHT_COLD_YEARS)}${CLUSTER_MODE:+ cluster_mode=$CLUSTER_MODE}$([ "$CLUSTER_MODE" = first ] && printf " cluster_first=%s" "$CLUSTER_NODE")$([ -n "$(env_get QUBESIGHT_DATA_DIR)" ] && printf " data_dir=%s" "$(env_get QUBESIGHT_DATA_DIR)")"

# ---------------------------------------------------------------- summary
expected_note=""
[ -z "$(env_get EXPECTED_TPS)" ] || expected_note="$(L " ve $(env_get EXPECTED_TPS) olay/sn hedefiyle karşılaştırır" " and compares it with the $(env_get EXPECTED_TPS) events/s target")"
scale_note=""
if [ -n "$SCALE_REPLICAS" ] && [ "$SCALE_REPLICAS" -gt 1 ] 2>/dev/null; then
  scale_note="
                    $(L "Tek worker bu hızı karşılamaz: $SCALE_REPLICAS worker kopyası ve $SCALE_PARTITIONS Kafka bölümü gerekir (elle, kurulumdan sonra):" "A single worker cannot handle this rate: $SCALE_REPLICAS worker replicas and $SCALE_PARTITIONS Kafka partitions are needed (by hand, after the installation):")
                      docker compose exec redpanda rpk topic add-partitions raw-db-logs -n $((SCALE_PARTITIONS - 1))
                      docker compose up -d --scale worker=$SCALE_REPLICAS worker   $(L "(ayrıntı: docs/PERFORMANCE.md)" "(details: docs/PERFORMANCE.md)")"
fi
if [ "$(env_get KAFKA_SASL_ENABLED)" = true ]; then
  kafka_auth_note="
                    $(L "Kafka SASL/SCRAM-SHA-256 + ACL açık: Filebeat kullanıcısı qs-filebeat (yalnız filebeat-db-logs'a yazar); parola .env →" "Kafka SASL/SCRAM-SHA-256 + ACL is on: Filebeat user qs-filebeat (writes only to filebeat-db-logs); password in .env →")
                    $(L "KAFKA_FILEBEAT_PASSWORD ya da arayüzde Filebeat sayfası (yalnız yönetici, \"göster\" ile)" "KAFKA_FILEBEAT_PASSWORD or the Filebeat page in the UI (administrator only, with \"show\")")"
else
  kafka_auth_note="
                    $(L "Kafka kimlik doğrulaması KAPALI (eski kurulum): açmak için ./install.sh --enable-kafka-auth (docs/KAFKA_AUTH.md)" "Kafka authentication is OFF (old installation): to turn it on use ./install.sh --enable-kafka-auth (docs/KAFKA_AUTH.md)")"
fi
# Hot limit: the number of days or disk usage (while QUBESIGHT_HOT_MODE=disk, QUBESIGHT_HOT_DAYS is not used; the summary must not write it).
if [ "$(env_get QUBESIGHT_HOT_MODE)" = disk ]; then
  hot_summary="$(L "ClickHouse diski %$(env_get QUBESIGHT_HOT_DISK_PERCENT | grep -E '^[0-9]+$' || echo 85) dolana kadar ClickHouse'ta" "in ClickHouse until the ClickHouse disk is $(env_get QUBESIGHT_HOT_DISK_PERCENT | grep -E '^[0-9]+$' || echo 85)% full")"
else
  hot_summary="$(L "son $(env_get QUBESIGHT_HOT_DAYS) gün ClickHouse'ta" "the last $(env_get QUBESIGHT_HOT_DAYS) days in ClickHouse")"
fi
case "$cold_mode_now" in
  local|external)
    cold_where="$(L "yerel MinIO (bu sunucuda, minio:9000)" "local MinIO (on this server, minio:9000)")"
    [ "$cold_mode_now" = local ] || cold_where="$(L "harici depo" "external store") $(env_get QUBESIGHT_COLD_S3_ENDPOINT) ($([ "$(env_get QUBESIGHT_COLD_S3_SECURE)" = true ] && echo https || echo http))"
    cold_summary="$(L "sıcak: ${hot_summary} · soğuk: $(env_get QUBESIGHT_COLD_YEARS) yıl kilitli, ${cold_where}, bucket $(env_get QUBESIGHT_COLD_S3_BUCKET)" "hot: ${hot_summary} · cold: $(env_get QUBESIGHT_COLD_YEARS) years locked, ${cold_where}, bucket $(env_get QUBESIGHT_COLD_S3_BUCKET)")
                    $(L "(Object Lock COMPLIANCE: kilitli dosyalar süre dolmadan silinemez ve değiştirilemez; bucket'ı control-plane ilk açılışta oluşturur)" "(Object Lock COMPLIANCE: locked files cannot be deleted or changed until the period ends; the control-plane creates the bucket at first start)")"
    ;;
  vault) cold_summary="$(L "sıcak: ${hot_summary} · soğuk: $(env_get QUBESIGHT_COLD_YEARS) yıl kilitli, kasa sunucusu $(env_get QUBESIGHT_VAULT_HOST):$(env_get QUBESIGHT_VAULT_PORT | grep -E '^[0-9]+$' || echo 9400)" "hot: ${hot_summary} · cold: $(env_get QUBESIGHT_COLD_YEARS) years locked, vault server $(env_get QUBESIGHT_VAULT_HOST):$(env_get QUBESIGHT_VAULT_PORT | grep -E '^[0-9]+$' || echo 9400)")
                    $(L "(bu kurulum kurdu; Object Lock COMPLIANCE: kilitli dosyalar süre dolmadan silinemez ve değiştirilemez)" "(set up by this installation; Object Lock COMPLIANCE: locked files cannot be deleted or changed until the period ends)")" ;;
  off) cold_summary="$(L "sıcak: ${hot_summary} · soğuk depo kapalı" "hot: ${hot_summary} · cold store off")" ;;
  *) cold_summary="$(L "soğuk depo ayarlanmadı (veri yalnız ClickHouse'ta; açmak için ./install.sh --cold-mode local|external)" "cold store not set (data only in ClickHouse; to turn it on: ./install.sh --cold-mode local|external)")" ;;
esac
cat <<EOF

${c_grn}$(L "QubeSight kurulumu tamamlandı." "QubeSight installation is complete.")${c_off}

  $(L "Arayüz            " "UI                ")${gw_scheme}://${public_host}:${ui_port}$([ "$DEFER_GATEWAY" = 0 ] || printf "$(L '   (ön kapı henüz başlatılmadı: ./install.sh --start-gateway)' '   (front gateway not started yet: ./install.sh --start-gateway)')")
  $(L "Yönetici          " "Administrator     ")${admin_user}
EOF
if [ "$gw_scheme" = https ]; then
  cat <<EOF
  $(L "Sertifika         " "Certificate       ")${tls_source:-$(L "kendinden imzalı" "self-signed")}${tls_fp:+ · SHA-256 $tls_fp}
                    $(L "Arayüz kurulumda oluşan bu sertifikayı kullanmaya devam eder: tarayıcı uyarısını bir kez kabul etmeniz yeter." "The UI keeps using the certificate created during installation: you only need to accept the browser warning once.")
                    $(L "Kendi sertifikanız: Ayarlar → GUI Sertifikası (yeniden başlatma gerekmez). Düz http:// adresi aynı porttan https'e yönlenir." "Your own certificate: Settings → GUI Certificate (no restart needed). Plain http:// on the same port redirects to https.")
EOF
else
  echo "  $(L "Sertifika         yok: düz HTTP (GATEWAY_TLS=off). Önünüzdeki TLS sonlandırıcıyı GATEWAY_TRUSTED_PROXIES ile tanıtın." "Certificate        none: plain HTTP (GATEWAY_TLS=off). Declare the TLS terminator in front of it with GATEWAY_TRUSTED_PROXIES.")"
fi
if [ -n "$generated_admin_password" ]; then
  cat <<EOF
  $(L "İlk parola        " "Initial password  ")${generated_admin_password}
                    $(L "(bir kez gösterilir; .env içinde BOOTSTRAP_ADMIN_PASSWORD olarak da durur." "(shown once; it also stays in .env as BOOTSTRAP_ADMIN_PASSWORD.")
                     $(L "İlk girişten sonra Ayarlar'dan değiştirin.)" "Change it in Settings after the first login.)")
EOF
elif [ "$admin_from_wizard" = 1 ]; then
  echo "  $(L "Parola            kurulum sihirbazında belirlediğiniz parola (yalnızca bcrypt özeti saklanır)" "Password           the password you set in the installation wizard (only the bcrypt hash is stored)")"
else
  echo "  $(L "Parola            .env → BOOTSTRAP_ADMIN_PASSWORD (yalnız ilk parola; arayüzden değiştirildiyse güncel değildir)" "Password           .env → BOOTSTRAP_ADMIN_PASSWORD (the initial password only; not current if it was changed in the UI)")"
fi
# The state of start at boot on Podman (summary line; empty on Docker).
podman_boot_summary() {
  if [ "$PODMAN_START_STATE" = ok ]; then
    printf "$(L '\n  Açılışta         qubesight-podman-start@%s.service etkin: sunucu yeniden başlayınca servisler kendiliğinden açılır' '\n  At boot          qubesight-podman-start@%s.service is enabled: the services start by themselves when the server restarts')" "$PODMAN_START_PROJECT"
    return 0
  fi
  case "$PODMAN_BOOT_STATE" in
    '') [ "$PODMAN_START_STATE" != failed ] || printf "$(L '\n  Açılışta         DİKKAT: sunucu yeniden başlayınca servisler kendiliğinden AÇILMAZ (yukarıdaki uyarıya bakın: qubesight-podman-start)' '\n  At boot          ATTENTION: the services will NOT start by themselves when the server restarts (see the warning above: qubesight-podman-start)')" ;;
    *) printf "$(L '\n  Açılışta         DİKKAT: sunucu yeniden başlayınca servisler kendiliğinden AÇILMAZ (yukarıdaki uyarıya bakın: qubesight-podman-start / podman-restart.service)' '\n  At boot          ATTENTION: the services will NOT start by themselves when the server restarts (see the warning above: qubesight-podman-start / podman-restart.service)')" ;;
  esac
  return 0
}
# The update path is written only in a git working copy; in an offline bundle (no git) the update is with a signed patch (2.0.138 EC2 P11).
update_hint() {
  if [ -d .git ] && have git; then printf "$(L ' · ya da git pull && ./install.sh (veriler ve gizli değerler korunur)' ' · or git pull && ./install.sh (data and secrets are kept)')"; fi
  return 0
}
# One line in the final summary about the language model (only when the assistant profile is on and no model was supplied in this run).
assistant_model_summary() {
  local inc d
  [ "$ASSISTANT_MODEL_STATE" = none ] || return 0
  d="$(env_get QUBESIGHT_VOL_MODELS)"
  case "$d" in /*) inc="$d/incoming" ;; *) inc="$(L "modeller biriminin içindeki incoming/ dizini" "the incoming/ directory inside the models volume")" ;; esac
  printf '\n  %s%s' "$(L "Dil modeli        " "Language model    ")" "$(L "Yüklü model yok: Ayarlar → Asistan'dan yükleyin, ya da ./install.sh --assistant-model DOSYA, ya da bir .gguf dosyasını şuraya koyun: $inc" "No model is loaded: upload one in Settings → Assistant, or ./install.sh --assistant-model FILE, or drop a .gguf file into: $inc")"
}
am_user="$(env_get BOOTSTRAP_ACCESS_MANAGER_USER)"
[ -n "$am_user" ] || am_user="accessmgr"
if [ "$am_user" != "none" ]; then
  cat <<EOF
  $(L "Hesap yöneticisi  " "Account manager   ")${am_user}  $(L "(kullanıcı ve oturum yönetimi; yöneticiden ayrı rol — yalnızca boş veritabanında ilk kurulumda açılır)" "(user and session management; a separate role from the administrator — created only at the first installation on an empty database)")
                    $(L "ilk parola:" "initial password:") docker compose exec control-plane cat /var/lib/qubesight/secrets/accessmgr_password
                    $(L "(ilk girişte değiştirilir; LDAP etkinken yalnızca bu hesap ve yönetici yerel parolayla girer)" "(changed at the first login; when LDAP is on, only this account and the administrator log in with a local password)")
EOF
fi
cat <<EOF

  $(L "Log girişi        " "Log ingest        ")syslog (TCP)  ${public_host}:${syslog_port}
                    Kafka         ${public_host}:${kafka_port}   $(L "(Filebeat vb.)" "(Filebeat etc.)")${kafka_auth_note}
                    SNMP trap     ${public_host}:${snmp_port}/udp
  $(L "Yönetim (yerel)   " "Management (local)")API ${gw_scheme}://127.0.0.1:${api_port} · ClickHouse http://127.0.0.1:$(env_get CLICKHOUSE_HTTP_PORT)$(assistant_model_summary)

  $(L "Veri saklama      " "Data retention    ")${cold_summary}
  $(L "Veri dizini       " "Data directory    ")$(d="$(env_get QUBESIGHT_DATA_DIR)"; [ -n "$d" ] && printf "$(L '%s (ClickHouse, Redpanda, Vector tamponu, PostgreSQL, yedekler, model)' '%s (ClickHouse, Redpanda, Vector buffer, PostgreSQL, backups, model)')" "$d" || printf "$(L 'kurulum dizini (%s)' 'installation directory (%s)')" "$(pwd -P)")
  $(L "Kapasite          " "Capacity          ")$(L "Ayarlar → Benchmark: bu makinenin ortalama olay/sn (TPS) hızını ölçer" "Settings → Benchmark: measures this machine's average events/s (TPS) rate")${expected_note}${scale_note}
  $(L "Durum/log         " "Status/logs       ")docker compose ps · docker compose logs -f control-plane
  $(L "Durdur/başlat     " "Stop/start        ")docker compose stop · docker compose start   $(L "(veriler kalır)" "(data stays)")$(podman_boot_summary)
  $(L "Güncelle          " "Update            ")$(L "Ayarlar → Yama Yönetimi (imzalı yama, kesintisiz)" "Settings → Patch Management (signed patch, no downtime)")$(update_hint)
  $(L "Tümünü sil        " "Remove all        ")./uninstall.sh   $(L "(konteynerler, birimler ve veri dizinleri" "(containers, volumes and data directories")$([ -n "$(env_get QUBESIGHT_DATA_DIR)" ] && printf "$(L ' (%s dahil)' ' (including %s)')" "$(env_get QUBESIGHT_DATA_DIR)"); $(L "log verisi ve yerel soğuk depo silinir)" "log data and the local cold store are deleted)")

  $(L "Not: .env dosyası gizli değer içerir (0600). GUARDIUM_SECRET_KEY'i yedekleyin; kaybolursa kayıtlı entegrasyon" "Note: the .env file contains secrets (0600). Back up GUARDIUM_SECRET_KEY; if it is lost, the stored integration")
  $(L "parolaları çözülemez." "passwords cannot be decrypted.") $([ "$gw_scheme" = https ] && echo "$(L "Arayüz ve API HTTPS ile sunulur; üretimde .env'de ENVIRONMENT=production yapın." "The UI and API are served over HTTPS; in production set ENVIRONMENT=production in .env.")" || echo "$(L "Düz HTTP üzerinden çalışır; üretimde HTTPS (GATEWAY_TLS=on ya da TLS sonlandırıcı) kullanıp .env'de ENVIRONMENT=production yapın." "It runs over plain HTTP; in production use HTTPS (GATEWAY_TLS=on or a TLS terminator) and set ENVIRONMENT=production in .env.")")
  $(L "Sertifika depolama: qubesight_gateway_tls birimi (özel anahtar yalnızca orada); secrets/tls/ ilk açılış tohumudur ve gerekirse silinebilir." "Certificate storage: the qubesight_gateway_tls volume (the private key is only there); secrets/tls/ is the first-start seed and can be deleted if needed.")
EOF
rm -f "$NEW_INSTALL_MARK"
printf "$(L '%s  Proje adı: %s%s\n' '%s  Project name: %s%s\n')" "$c_dim" "$project" "$c_off"

# Offline (air-gapped) installation

This guide is for installing QubeSight on a server that has **no internet access**. It covers what the system team has to prepare, which container images must be on the server, how to move them there and how to start the installation.

> **Status (2026-10-24).** Installing from images that are already on the host works: when the build cannot reach a registry, `install.sh` falls back to the local images. A complete installation on a freshly installed Ubuntu 22.04 with networking cut off has **not** been run end to end yet. The signed offline bundles are produced in the official release process; for a source tree, follow the manual procedure below.

---

## 1. What the system team prepares

| Item | Requirement |
|---|---|
| Operating system | Ubuntu Server 22.04 LTS (24.04 also supported), **x86_64 / amd64**. The images are amd64 only; an ARM server will not run them. |
| Container engine | Docker Engine from Docker's own packages: `docker-ce`, `docker-ce-cli`, `containerd.io` and `docker-compose-plugin` (Compose v2, the `docker compose` command). `docker-buildx-plugin` is not needed because nothing is built on the server. Prefer these over Ubuntu's `docker.io` package. Tested on the lab with Docker 28.2.2 and with Podman 4.9.4 (Docker CLI emulation and docker-compose 2.29). |
| Node.js | **20 or newer**, only for the browser-based setup wizard (`npm run setup`). Ubuntu 22.04's own `nodejs` package is version 12 and is too old; use the Linux x64 archive from nodejs.org or NodeSource's `.deb`. Without the wizard, `./install.sh` runs from a terminal and needs no Node.js. |
| Shell tools | Present on a standard Ubuntu install: `bash`, `openssl`, `iproute2` (`ip`), `awk`, `sed`, `grep`, `df`. `python3` is optional: it is only used to print the sizing recommendation for an expected TPS. `arping` is optional: it is only used when a virtual IP is configured. |
| Access | `root`, or a user in the `docker` group with `sudo` for the virtual IP. |
| Sizing | RAM, CPU and disk depend on the expected events per second (TPS); agree these separately. The wizard prints a recommendation, and **System and Cluster → Capacity** measures the real throughput after installation. |
| Network | No internet access is needed. Open the ports chosen in the wizard: UI/API 3000 (HTTPS), syslog 5140/tcp, Kafka 9092, SNMP traps 162/udp. The server must also reach the Guardium appliances and, for a restore, the backup location (MinIO or SFTP). |

## 2. Container images

Images are not "installed"; they are **loaded** into Docker's local image store with `docker load`. The installer does not yet load `.tar` files itself, so the images must be loaded before the installation starts: either by the system team or by us on installation day.

An offline server cannot pull anything. QubeSight's own images are not published on any registry, so they always come from us. **Take the third-party images from us too, not from Docker Hub:** several tags float (`postgres:16-alpine`, `mysql:8.4`, `clickhouse-server:26.8.65.19`, `alpine:3.25.0`), and a later pull can bring a different patch version than the one we tested. When they must be pulled independently, pull by the digest below.

### 2.1 Always required

| Image | Exact version | Image ID (bundle 2026-10-26) | Repo digest (registry) |
|---|---|---|---|
| `qubesight/control-plane:2.0.0` | QubeSight 2.0.0 | `47061c93f917` | not on a registry (from us) |
| `qubesight/worker:2.0.0` | QubeSight 2.0.0; also runs `snmp-trap` | `9a2c006d681b` | from us |
| `qubesight/ui:2.0.0` | QubeSight 2.0.0 (Node.js 20.20.2 inside) | `db12827183da` | from us |
| `qubesight/gateway:2.0.0` | QubeSight 2.0.0 | `d3badcfb08ae` | from us |
| `qubesight/updater:2.0.0` | QubeSight 2.0.0 (signed patches) | `605b1190d4d6` | from us |
| `clickhouse/clickhouse-server:26.8.65.19` | 26.8.65.19 | `601993b8a42d` | `sha256:eecff5f5565942683ac41ad0a897b8eaf1dbd9fd27c17aee2a755c6a2e1b45f5` |
| `postgres:16-alpine` | 16.16 (Alpine 3.24) | `f20f2082b519` | `sha256:ac201f17237b0d5ef84ca3c8e6a3cc4923d97d11b22a91806f202b2b567291d1` |
| `docker.redpanda.com/redpandadata/redpanda:v26.2.8` | 26.2.8 | `7a9cd17da8f6` | `sha256:4c1941bf2ed85373bca4fc1a290b0462738e0ef2369c018ef006e56461f77f5d` |
| `timberio/vector:0.64.0-alpine` | 0.64.0 | `385adde8f1ac` | `sha256:27d3b143120b514d456d5bb0efbce544971321cbefe158c57995506fe45608c7` |
| `alpine:3.25.0` | 3.25.0 (data-directory preparation) | `444018b91268` | `sha256:69447917796609cfd4bc55d0e4989e311549510ca3c5ee4eb768e25dce5f78bc` |
| `mysql:8.4` | 8.4.13 (Guardium archive restore; profile `restore`, on by default) | `b95150ba8d7f` | `sha256:2eefa37102820b382a2655dd5f0d3c237dc9e7101881cf8606f0552b134676ac` |

### 2.2 Required only for some choices

| Image | Needed when |
|---|---|
| `qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4` | The cold tier is kept on this server (`--cold-mode local`, the Community default). Not needed with `--cold-mode external`, `--cold-mode off` or a disaster restore (the locked store is elsewhere). Built from source by us (MinIO no longer publishes images). |
| `qubesight/patroni:4.1.6-pg16` | High-availability cluster (Enterprise `ha_cluster`): PostgreSQL with Patroni on every full node. Built by us from `deploy/cluster/patroni` on the same `postgres:16-alpine` base. **Without it "Make this server the first node" stops at the images step** (the server would otherwise build it with `apk`/`pip` from the internet). |
| `quay.io/coreos/etcd:v3.5.37` | High-availability cluster: coordination for Patroni on every node (witness included). The cluster copies it from the first node to the others. |
| `docker.io/clickhouse/clickhouse-keeper:26.8.65.19` | High-availability cluster: the Keeper vote on every node (witness included), separate from the ClickHouse server (raft mutual TLS and the raft accept-loop fix, see `docs/CLUSTER.md`). Image ID `0ffc61fbc555`, index digest `sha256:594b5c60f64f097db20c1cd54befd66cd2d80b38574a93e15ffa61e1ae447755`. The cluster copies it from the first node to the others; `-cluster-keeper-upgrade` copies it between members when a member cannot pull. |
| `qubesight/keepalived:3` | A virtual IP is configured for log ingest (`--vip`, or the wizard's virtual IP field). Contains keepalived 2.3.4 and netcat-openbsd on Alpine 3.24. **Without this image a virtual-IP installation stops at the "virtual IP" step**, because the installer would otherwise build it with `apk add` from the internet. |

The same MinIO image (`qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4`) is also what a cluster runs as the `archive` service on the witness node (2.0.140); the control plane copies it from the source node, so no extra image is needed in the bundle. The witness must have the same image id as the source.

### 2.3 Not needed on the server

`golang:1.27.5-alpine` and `node:24-alpine` are build-stage images used only on the machine that builds QubeSight's images.

**Size:** about 3.1 GB uncompressed for the images in 2.1, about 3.3 GB with both optional images.

## 3. Preparing the image bundle (on a machine with internet access)

On the build machine (amd64, Docker), after building QubeSight's images for the release:

```bash
mkdir -p qubesight-images && cd qubesight-images
for img in \
  qubesight/control-plane:2.0.0 qubesight/worker:2.0.0 qubesight/ui:2.0.0 \
  qubesight/gateway:2.0.0 qubesight/updater:2.0.0 \
  clickhouse/clickhouse-server:26.8.65.19 postgres:16-alpine \
  docker.redpanda.com/redpandadata/redpanda:v26.2.8 \
  timberio/vector:0.64.0-alpine alpine:3.25.0 mysql:8.4 \
  qubesight/minio:RELEASE.2025-10-15T17-29-55Z-qs4 qubesight/keepalived:3 \
  qubesight/patroni:4.1.6-pg16 quay.io/coreos/etcd:v3.5.37; do
  docker image inspect "$img" >/dev/null 2>&1 || docker pull --platform linux/amd64 "$img"
  docker save "$img" | gzip > "$(echo "$img" | tr '/:' '__').tar.gz"
done
sha256sum *.tar.gz > SHA256SUMS
```

To pull a third-party image at exactly the tested version, use its digest, then re-tag it so that the compose file finds it:

```bash
docker pull postgres@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab
docker tag  postgres@sha256:0cefaabd882e42bcb2a2f3dc56d3ce4770560ba62fd7f197f1a2e008fd5731ab postgres:16-alpine
```

Copy the `qubesight-images/` folder and the QubeSight release (the repository tree, e.g. `git archive --prefix=qubesight/ <tag> | gzip > qubesight-2.0.0.tar.gz`) to the server by whatever transfer the site allows.

## 4. Loading the images (on the offline server)

```bash
cd qubesight-images
sha256sum -c SHA256SUMS                      # every line must say OK
for f in *.tar.gz; do gunzip -c "$f" | docker load; done
docker images                                # every image from section 2.1 must be listed with its tag
```

`docker load` keeps the repository names and tags, so nothing has to be re-tagged. Under Podman the names gain a `docker.io/` prefix; Compose still resolves them.

## 5. Installing

Unpack the release, for example to `/opt/qubesight`. Then use one of the following.

**Browser wizard** (needs Node.js 20+):

```bash
cd /opt/qubesight && npm run setup
```

Open the printed link from a browser that can reach the server. The wizard runs `install.sh`. Its build step fails because there is no registry; when every image of the release is already present, it continues with them and shows the step as skipped. If an image is missing, it stops and names it.

**Terminal**, explicitly without building:

```bash
cd /opt/qubesight && sudo ./install.sh --no-build
```

**Embedded language model (optional):** the package carries no model and the installer downloads none. The model server (the `assistant` profile) starts and waits. To load a model of your own,
copy a **GGUF file** (a GGUF build of the model you choose, from its publisher; check its licence) to the server and pass it, or add it later from Settings -> Assistant:

```bash
cd /opt/qubesight && sudo ./install.sh --no-build --with-assistant --assistant-model /media/usb/my-model.gguf
```

The file is checked for the GGUF header and copied into the models volume; nothing leaves the server. A single `models/*.gguf` placed next to `install.sh` is picked up the same way. Without a file the installation
completes and the assistant waits for a model (rule-based results work meanwhile). For a bigger model add `--assistant-memory 12G` (rule of thumb: file size + about 2 GiB). Details: [INSTALL.md](INSTALL.md) -> Embedded language model.

For a **disaster restore** onto the new server, choose "Restore from backup" in the wizard (or `--restore-from minio|sftp` on the terminal) and give the backup location, its access keys and the backup passphrase. See [DISASTER_RECOVERY.md](DISASTER_RECOVERY.md).

## 6. Checks after installation

```bash
cd /opt/qubesight
docker compose config --images | xargs -n1 docker image inspect --format '{{.RepoTags}} {{.Architecture}}' # all present, amd64
docker compose ps                                                                                         # all services healthy
```

Then sign in to the UI and open **System and Cluster → Capacity** to measure this server's throughput.

## 7. Known gaps

- **No end-to-end test.** No full offline installation on a fresh Ubuntu 22.04 has been run yet; do one before the first customer installation.
- **No bundle tool.** Nothing yet packs the images with a signed manifest, and the installer does not load `.tar` files itself. Section 3 is the manual stand-in. When a signed bundle manifest is used (the setup wizard's `--bundle-dir`), each image entry should carry `digest` (the image ID, `sha256:<hex>`): after `docker load` the wizard checks that the image under the name has exactly that ID (on Docker's containerd image store, which reports another ID, the layer list of the archive is compared instead) and stops if it does not. An entry without `digest` still loads, with a warning in the install log. `install.sh` with an `images/IMAGES.txt` bundle verifies the archive checksums only; it does not yet compare the loaded image ID with the ID in `IMAGES.txt`.
- **Floating base tags in the build.** The build files still use tags rather than digests for their base images (`golang:1.27.5-alpine`, `node:24-alpine`, `alpine:3.24`; the updater stays on `alpine:3.20`). Rebuilding later can produce slightly different images; ship the images built and tested for the release.
- **What stays in `.env`.** Product settings live in PostgreSQL and come back with the configuration backup; this includes Guardium certificate trust since 2026-10-24 (Guardium → Integrations → Guardium certificate verification). `.env` keeps only root keys (carried by the backup's sealed key escrow), what is needed to reach PostgreSQL, this machine's wiring (ports, address, limits, image versions, internal tokens), and installer answers read once on first start. See [DISASTER_RECOVERY.md](DISASTER_RECOVERY.md).

## 8. Message for the system team

> Please prepare one server: Ubuntu Server 22.04 LTS, x86_64 (amd64), sized as agreed. Install Docker Engine from Docker's official packages (docker-ce, docker-ce-cli, containerd.io, docker-compose-plugin) and Node.js 20 LTS (Linux x64 archive from nodejs.org). The server needs no internet access. We will provide the container images as `.tar.gz` files with a `SHA256SUMS` file. Please check them with `sha256sum -c SHA256SUMS` and load each one with `gunzip -c <file> | docker load`, or give us root (or docker group) access on installation day and we will do it. Please do not pull these images from Docker Hub yourselves: the versions must be exactly the ones we tested. Open these ports to the network: 3000/tcp (web UI, HTTPS), 5140/tcp (syslog), 9092/tcp (Kafka), 162/udp (SNMP traps).

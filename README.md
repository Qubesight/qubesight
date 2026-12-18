<p align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/assets/qubesight-logo-dark.svg">
    <img src="docs/assets/qubesight-logo-light.svg" alt="QubeSight" width="460">
  </picture>
</p>

<p align="center">
  <b>Database security, compliance and real-time observability.</b><br>
  See who ran which SQL, from where, against what — and get told when it matters.
</p>

<p align="center">
  <a href="https://github.com/Qubesight/qubesight/actions/workflows/ci.yml"><img src="https://github.com/Qubesight/qubesight/actions/workflows/ci.yml/badge.svg?branch=main" alt="CI"></a>
  <a href="https://github.com/Qubesight/qubesight/tags"><img src="https://img.shields.io/github/v/tag/Qubesight/qubesight?style=flat-square&color=6366f1&label=release" alt="Latest release tag"></a>
  <img src="https://img.shields.io/badge/Go-1.27-00ADD8?style=flat-square&logo=go&logoColor=white" alt="Go 1.27">
  <img src="https://img.shields.io/badge/Next.js-15-000000?style=flat-square&logo=nextdotjs&logoColor=white" alt="Next.js 15">
  <img src="https://img.shields.io/badge/ClickHouse-26.8-FFCC01?style=flat-square&logo=clickhouse&logoColor=black" alt="ClickHouse 26.8">
  <img src="https://img.shields.io/badge/Redpanda-Kafka%20API-E2401B?style=flat-square&logo=apachekafka&logoColor=white" alt="Redpanda">
  <img src="https://img.shields.io/badge/deploy-Docker%20Compose-2496ED?style=flat-square&logo=docker&logoColor=white" alt="Docker Compose">
</p>

<p align="center">
  <a href="#quick-start">Quick start</a> ·
  <a href="#features">Features</a> ·
  <a href="#architecture">Architecture</a> ·
  <a href="#documentation">Docs</a> ·
  <a href="README.tr.md">Türkçe</a>
</p>

<p align="center">
  <img src="docs/assets/readme/hero.gif" alt="Screen recording of QubeSight: the Activity overview switched to a one-year range, the Reports list, an All Activity report over one year returning 7.6 million records with its query time in the footer, the Decision Center and the Orchestration flows map" width="900">
</p>

<p align="center"><sub>Real recording (about 17 s, nothing sped up) of a QubeSight install holding about a year of audit data (about 7.6 million events): Activity overview, Reports, Decision Center, Orchestration. Names and addresses in the pictures are replaced with sample values.</sub></p>

---

## What is QubeSight?

QubeSight is a self-hosted, source-available **Data Activity Monitoring (DAM)** and audit platform. It collects database audit
events from many sources (IBM Guardium, syslog, Kafka/Filebeat, Azure Event Hub, AWS Kinesis), parses every SQL
statement into its structure, and stores the result in ClickHouse for fast search over billions of rows.

On top of that data it gives security and compliance teams:

- **Detection:** brute force, SQL injection (probing, exploitation, data access, command execution, side channel),
  data and schema tampering, privilege escalation, insider data leaks and database DoS, plus your own `DB_ALERT` rules.
- **Investigation:** dashboards, reports, and a per-user **Mindmap** of sessions, queries, sources and violations.
- **Evidence:** an **Assurance Center** that answers auditor questions with live evidence ("Who accessed customer
  data?", "Is the password policy enforced?", "Are backups verified?") and exports a signed evidence pack.

It installs with one command and runs on a single server or as a highly available cluster. It updates itself
without downtime from signed patches.

## Screens

Captured from a running install with about a year of audit data (about 7.6 million events); every host, address, database and user name shown is a sample value.

![Activity overview over the last year: 7.6 million events, client addresses, databases and users, loaded in under two seconds](docs/assets/readme/01-activity-overview.png)
*Activity overview over a one-year range.*

![A report over one year: 7,575,600 total records, query time in milliseconds and the live/archive source chip in the footer](docs/assets/readme/02-report-one-year.png)
*A report over one year: result count, query time and data source (live and archive) in the footer.*

![The Assistant answering how many failed logins happened in the last 12 months, with the figures and the time it took](docs/assets/readme/03-assistant-answer.png)
*Ask in plain language; the answer comes with its numbers and elapsed time.*

![Decision Center: today's summary and the list of things that need a decision](docs/assets/readme/04-decision-center.png)
*Decision Center: what needs a decision or a look today.*

![Orchestration flows map: triggers, conditions, agents and outcomes of the automations](docs/assets/readme/05-orchestration-flows.png)
*Orchestration: the flows map of automations and agents.*

![System and cluster map: servers, components and external connections](docs/assets/readme/06-system-map.png)
*System and cluster map (multi-node cluster management is an Enterprise feature).*

## Features

Edition marks: **Community** is a free, complete and production-ready product for a single server; **Enterprise** capabilities are switched on by a licence key in the official build (see [Editions](#editions)).

| | | Edition |
|---|---|---|
| **Ingest anything** | Syslog (TCP 5140), Kafka (9092) for Filebeat/Vector, SNMP traps (162/udp), and IBM Guardium live feeds and archive restore. MongoDB, Couchbase and PostgreSQL audit logs via Filebeat. Azure Event Hub, AWS Kinesis and Amazon CloudWatch Logs as cloud sources. | Community; cloud sources Enterprise |
| **Understand every query** | SQL is parsed into an AST (JOINs and subqueries included) to extract tables, operations and users. Unknown formats land in an *unparsed queue* until you add a parser rule, and are then reprocessed. | Community |
| **Detect threats** | Built-in detection categories for pattern and behaviour attacks, a structural `DB_ALERT` rule engine, Guardium policy alerts, and noise control (ignore rules with one click from an alert e-mail). | Community |
| **Ask and investigate** | Natural-language questions and an interactive investigation view on a local model you load yourself (bring your own GGUF file; the product ships none). Connecting your own large model, an MCP server for external assistants, and agents, flows and automations are Enterprise. | Community; own model, MCP, orchestration Enterprise |
| **Sensitive data** | A catalog of sensitive tables and columns (PCI, PII/KVKK, PHI, finance, credentials), discovered from the logs. Active scans that connect to PostgreSQL, MySQL, SQL Server, Oracle, MongoDB and Couchbase, assistant review, data masking and the entitlement inventory are Enterprise. Raw values are never stored. | Community; active scan, masking, entitlements Enterprise |
| **Guardium** | Manual archive restore is Community. Daily automatic restore, instant health of collectors, S-TAPs, Universal Connectors and GIM clients, and agent, policy and group management are Enterprise. | Community; management Enterprise |
| **Alerts and reports** | Alert rules and notifications by e-mail and webhook, self-audit chain for every admin action, dashboards and reports. Slack, Microsoft Teams, PagerDuty, syslog/SIEM forwarding, scheduled CSV/PDF report delivery and report-based alerts are Enterprise. | Community; channels and delivery Enterprise |
| **Identity** | Local accounts with a strong password policy, LDAP/AD and built-in TOTP MFA. SSO with any OIDC provider (Okta, Entra ID, Keycloak…) and separation of duties are Enterprise. | Community; SSO Enterprise |
| **Data lifecycle** | Hot/cold tiering, lossless disk guard, retention policies and an **immutable archive** on object-locked storage on the same server, verified row by row. A locked vault on a separate server is Enterprise. | Community; separate vault Enterprise |
| **High availability** | 2 nodes + witness or 3+ nodes. Replicated ClickHouse and PostgreSQL (Patroni), a Redpanda cluster, and a virtual IP for log intake *and* outbound connections. A live cluster map shows every port and flow. | Enterprise |
| **Operations** | Web installer, capacity sizing at install time, in-product benchmark, encrypted backups (MinIO or SFTP) and signed patches applied by manual upload. Automatic updates from the update channel are in both editions (the default policy only notifies). Disaster-recovery drills are Enterprise. | Community; DR drills Enterprise |

## Quick start

**The official package is the default way to install QubeSight.** It is a complete, production-ready product: free, it runs as the
Community edition, and a licence key turns on the Enterprise capabilities in about a minute (no reinstall, data and settings are
kept). Get it from [qubesight.io](https://qubesight.io): the package for Linux servers, or the AWS and Azure machine images.

### Installation

Run one of these on the Linux server. Each one installs the same official package; pick the tool you already have.

**1. npx** (Node.js 20 or newer). Starts the browser installer and prints a link; open it and follow the steps:

```bash
sudo npx qubesight install -- --web
```

To install from the terminal instead, leave out `-- --web`: `sudo npx qubesight install`.

**2. pip** (Python 3.9 or newer, with OpenSSL 3):

```bash
sudo pipx run qubesight install          # or: pip install qubesight && sudo qubesight install
```

Add `-- --web` for the browser installer (it needs Node.js 20 or newer on the server).

Both launchers download the package, check its checksum and the release signature, and start the installer. If the check
fails, nothing is run.

**3. Download and install by hand** (no Node.js or Python needed):

```bash
curl -fLO https://updates.qubesight.io/install/qubesight-latest.tar.gz
curl -fLO https://updates.qubesight.io/install/qubesight-latest.tar.gz.sha256
curl -fLO https://updates.qubesight.io/install/qubesight-latest.tar.gz.sha256.sig   # signature of the checksum file
sha256sum -c qubesight-latest.tar.gz.sha256
```

Then verify the signature, unpack and run `./install.sh`: see the
[on-premises installation guide](https://qubesight.io/docs/installation/on-premises/). The address always serves the newest
release (`https://updates.qubesight.io/install/latest.json` names it).

**In the cloud**, start from the ready machine image instead:

| Cloud | How | Guide |
|---|---|---|
| AWS | AMI and CloudFormation, from AWS Marketplace | [AWS installation guide](https://qubesight.io/docs/installation/aws/) |
| Microsoft Azure | Virtual machine image, from Azure Marketplace | [Azure installation guide](https://qubesight.io/docs/installation/azure/) |

All guides: [qubesight.io/docs](https://qubesight.io/docs/). After installation QubeSight updates itself from signed patches.

**Building from source is for those who want to inspect or change the code.** It gives the Community edition. The steps below
build and start it from this repository.

**Requirements:** a Linux server (or Docker Desktop) with Docker Engine and Docker Compose v2, at least 6 GB of free
RAM and about 10 GB of disk. An x86-64 CPU with AVX2 is needed (ClickHouse 26.8). The browser installer also needs Node.js 20 or newer. QubeSight ships no AI model: the optional local assistant runs a GGUF file that you load yourself.

```bash
git clone https://github.com/Qubesight/qubesight.git qubesight
cd qubesight
npm run setup
```

`npm run setup` prints a one-time link and opens a step-by-step installer in your browser at `https://<server>:3000`:
system check → admin account → network and ports → components → **expected events per second** (it sizes CPU,
RAM and disk for you). When it finishes, QubeSight opens at the same address.

<details>
<summary><b>Other ways to install</b></summary>

| Method | Command | When to use |
|---|---|---|
| Script | `./install.sh` | Unattended or scripted installs. It is the engine behind the browser installer. `./install.sh --yes --expected-tps 5000` runs without questions. |
| Prerequisites helper | `./setup.sh` | Checks and (with your consent) fixes Docker, Compose and Node.js on Ubuntu/Debian, then starts the installer. |
| Air-gapped | `qubesight-setup serve` | Offline bundle with a single Go binary; no Node.js needed (part of the release packages; see [docs/OFFLINE_SETUP.md](docs/OFFLINE_SETUP.md)). |
| Remove | `./uninstall.sh` | Removes containers, volumes, data and generated secrets for this install (`--keep-data`, `--keep-config`). |

</details>

After installation:

| Endpoint | Address |
|---|---|
| Web UI | `https://<server>:3000` (self-signed by default; upload your own certificate in *Settings → GUI Certificate*) |
| REST API | `https://<server>:8085` — OpenAPI docs at `/apidocs` |
| Syslog intake | `<server>:5140/tcp` |
| Kafka intake (Filebeat) | `<server>:9092` |
| SNMP traps | `<server>:162/udp` |

Send a test event and watch it arrive in the UI:

```bash
printf '<134>Nov 01 12:00:00 db01 audit: {"client_ip":"10.0.0.5","dbUser":"app","sql":"SELECT * FROM customers"}\n' \
  | nc -w 3 127.0.0.1 5140
```

## Architecture

```mermaid
flowchart LR
  subgraph Sources
    G[IBM Guardium]
    S[Syslog]
    F[Filebeat / Kafka]
    C[Event Hub · Kinesis]
  end

  subgraph QubeSight
    V[Vector<br/>parse + filter]
    R[(Redpanda<br/>Kafka API)]
    W[Worker · Go<br/>SQL AST · rules]
    CH[(ClickHouse<br/>hot / cold)]
    CP[Control plane · Go<br/>REST API · alerts]
    PG[(PostgreSQL<br/>config · users)]
    GW[Gateway · Go]
    UI[Web UI · Next.js]
    O[(S3 / MinIO<br/>immutable archive)]
  end

  S --> V
  G --> V
  F --> R
  V --> R --> W --> CH
  C --> W
  G -. archive restore .-> W
  CH --> CP
  PG --- CP
  CH -. cold tier .-> O
  CP --> GW --> UI
```

| Component | Technology | Role |
|---|---|---|
| Intake | [Vector](https://vector.dev) 0.64 | Syslog and SNMP listeners, parser rules, filtering; config generated by the control plane |
| Queue | [Redpanda](https://redpanda.com) 26.2 | Kafka-compatible buffer; nothing is lost when downstream slows down |
| Processing | Go worker | Kafka, Event Hub and Kinesis consumers, SQL AST parsing (Vitess parser), detections, batched writes |
| Storage | [ClickHouse](https://clickhouse.com) 26.8 LTS | Columnar analytics with materialized rollups, hot→cold tiering, optional S3/MinIO |
| Metadata | PostgreSQL 16 (+ Patroni and etcd in a cluster) | Users, configuration, policies, alert state |
| API | Go control plane | REST API, alert engine, Assurance Center, backup and cluster orchestration |
| Front door | Go gateway | Serves the UI and API over HTTPS and moves traffic between versions during a patch |
| UI | Next.js 15 · React 18 · Tailwind · React Flow · Recharts | Dashboards, investigation, configuration; English and Turkish |
| Updates | Go updater | Verifies signed (Ed25519 + SHA-256) patches, runs blue/green, rolls back on failure |

## Performance

Measured on an 8 vCPU (Xeon 2.3 GHz) server:

| Workload | Events per second, one worker |
|---|---|
| Short SQL statements | ~8,000–9,000 |
| Long / bulk SQL statements | ~3,300–3,600 |

Throughput scales with Kafka partitions and worker replicas (two replicas ≈ 13,500 events/s on the same box). When
the input exceeds capacity, events queue in Redpanda instead of being dropped.

- Measure your own environment: *System and Cluster → Capacity* (the product sizes a deployment from your expected events per second)

Details: [docs/PERFORMANCE.md](docs/PERFORMANCE.md) and [docs/BENCHMARK.md](docs/BENCHMARK.md).

## Editions

| | **Community** | **Enterprise** |
|---|---|---|
| Price | Free | Annual subscription per monitored database |
| Databases / log volume | Unlimited | Licensed database count (ingest never stops) |
| Collection, dashboards, reports, Interactive Investigation, Ask | ✓ | ✓ |
| Alerts with e-mail and webhook | ✓ | ✓ |
| Local users, MFA, LDAP sign-in | ✓ | ✓ |
| Manual Guardium archive restore, rule-based sensitive-data discovery | ✓ | ✓ |
| Encrypted backup and restore, locked archive on the same server | ✓ | ✓ |
| HA cluster, disaster recovery, separate locked vault | — | ✓ |
| SSO (OIDC), separation of duties | — | ✓ |
| Scheduled report delivery and compliance packs | — | ✓ |
| Slack / Teams / PagerDuty / syslog channels, source silence watchdog | — | ✓ |
| Guardium automation (daily restore, instant health, agent/policy management) | — | ✓ |
| Active database scan, entitlement inventory, data masking, assistant review of findings | — | ✓ |
| Audit export and signed evidence pack, cloud ingest, change-ticket reconciliation | — | ✓ |
| Your own large model, MCP server, agents, flows and automations, person tickets | — | ✓ |
| Automatic updates from the update channel (default policy: notify) | ✓ | ✓ |

Enterprise features become available when you install a licence file (*Settings → License*), and the same page shows this comparison.
Enforcement is on the server, not only in the menu. Details: [docs/EDITIONS.md](docs/EDITIONS.md).

**The official package is the default way to get QubeSight:** it is free, runs as Community, and a licence key turns on
Enterprise in about a minute (licences are issued on request, e.g. a 30-day Enterprise licence: [request one here](https://qubesight.io/contact/?topic=enterprise-licence)). It also updates itself from the
official update channel. **Building from source is for those who want to inspect or change the code** and gives the Community
edition; Enterprise features live in the official build. A source build can switch to the official build from *Settings → License*:
data and settings are kept (the database schema is shared).

## Documentation

Most guides are written in Turkish for now. Start with the [documentation index](docs/README.md).

| Guide | Topic |
|---|---|
| [INSTALL](docs/INSTALL.md) | Installation paths, HTTPS certificate, known limitations, troubleshooting |
| [CLUSTER](docs/CLUSTER.md) | High-availability cluster, virtual IP, failover |
| [PATCHING](docs/PATCHING.md) | Zero-downtime signed patches and rollback |
| [ASSURANCE_CENTER](docs/ASSURANCE_CENTER.md) | Identity, sensitive data, alerts, integrity, evidence packs |
| [GUARDIUM_LIVE](docs/GUARDIUM_LIVE.md) · [GUARDIUM_HEALTH](docs/GUARDIUM_HEALTH.md) | Guardium live feed, archive restore and health monitoring |
| [IMMUTABLE_ARCHIVE](docs/IMMUTABLE_ARCHIVE.md) · [DATA_LIFECYCLE](docs/DATA_LIFECYCLE.md) | Hot/cold tiers, object lock, retention, disk guard |
| [DISASTER_RECOVERY](docs/DISASTER_RECOVERY.md) | Encrypted backups and restore |
| [SSO](docs/SSO.md) · [MFA](docs/MFA.md) · [KAFKA_AUTH](docs/KAFKA_AUTH.md) | Authentication and transport security |

## Development

```bash
make check     # static analysis, type checks
make build     # control plane, worker, setup and UI
make test      # unit and integration tests (needs ClickHouse and PostgreSQL, see CONTRIBUTING.md)
make test-unit # Go tests only (integration tests need the services of scripts/ci/test-services.sh)
cd ui && npm run dev   # UI with hot reload against a running backend (BACKEND_URL points at its API)
```

Repository layout:

```
cmd/control-plane/   Go module: control plane, worker, gateway, updater and setup wizard
ui/                  Next.js web UI (English and Turkish dictionaries)
pipeline/            ClickHouse schema, Vector and PostgreSQL bootstrap
deploy/              Helm templates, MinIO image recipe, host hardening
scripts/             Installer, CI test services, demo data generator, third-party notice tooling
docs/                Guides
```

## Security

- The UI and API run over HTTPS with random secrets that are generated at install time. There is no default password.
- Cluster traffic (ClickHouse, Keeper, etcd, Patroni, Kafka) is TLS-protected, and Kafka uses SASL/SCRAM with ACLs.
- Every API endpoint requires authentication and is documented in OpenAPI.
- Patches are signed. The updater refuses anything it cannot verify.

Please report vulnerabilities privately (see [SECURITY.md](SECURITY.md)) rather than in a public issue.

## License

The Community edition is source-available under the [Business Source License 1.1](LICENSE). The licensor is FK Labs LLC.
Using it in production inside your organization is free. Selling it, offering it as a hosted service, embedding it in a
product sold to others, or circumventing the license checks is not permitted. Each version converts to the Apache License 2.0
(the Change License) four years after its release. Enterprise features require a commercial license key from FK Labs LLC.

QubeSight ships third-party software (container images, Go modules, web UI packages, the llama.cpp model server) under their
own licenses. They are listed in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) together with the written source offers.
QubeSight ships and downloads no language model: if you load one for the optional local assistant, that model's own license applies between you
and its publisher.

<p align="center"><sub>Made with care for DBAs, SOC teams and auditors.</sub></p>

# QubeSight documentation index

This directory collects the user and operator guides. The root [README.md](../README.md) is the product overview and quick start; the details are here.

## What are you looking for?

| Question | Document |
|---|---|
| How do I install QubeSight from scratch? **From the browser (`npm run setup`)**, one command (`install.sh`), offline wizard/bundle, limitations | [INSTALL.md](INSTALL.md), [INSTALL.md → Browser install](INSTALL.md#browser-install-npm-run-setup) |
| How do I install on a server without internet (offline)? What does the systems team prepare, which images are needed? | [OFFLINE_SETUP.md](OFFLINE_SETUP.md) |
| What is the "how many events per second do you expect?" question at install for, and how does it recommend an environment? | [INSTALL.md → Expected event rate](INSTALL.md#expected-event-rate-tps-and-environment-recommendation), [BENCHMARK.md → Expected TPS at install](BENCHMARK.md#expected-tps-at-install) |
| **How many events per second does my environment process? Is it enough for my target? Which component's CPU/RAM should I increase?** | [BENCHMARK.md](BENCHMARK.md) (System and Cluster → Capacity) |
| How many events/s does one worker process, how many resources are needed for N events/s, what happens when the limit is exceeded, is there a "flat record"? | [PERFORMANCE.md](PERFORMANCE.md) |
| How do I update a running system without downtime (signed patch)? | [PATCHING.md](PATCHING.md) |
| **Is there a problem on Guardium right now?** Appliances, S-TAP / UC / GIM agents, how long they have been down, events, alarms | [GUARDIUM_HEALTH.md](GUARDIUM_HEALTH.md) |
| **An activity is filling the Guardium disk: how do I ignore it with one click from the mail and refresh the policy?** (tuple group, session level, undo, safety brakes, mobile API) | [ACTIONABLE_ALERTS.md](ACTIONABLE_ALERTS.md) |
| **How do I set up SSO with the organisation's identity provider (Okta, Entra ID, Keycloak ...)?** Setup guide, role mapping, security, troubleshooting | [SSO.md](SSO.md) |
| **How do I turn on the built-in two-step verification (MFA) and make it mandatory for administrators? What do I do for a user who lost their phone?** | [MFA.md](MFA.md) |
| How are customer/auditor questions (identity, sensitive data, alarms, integrity, backup/DR) answered? | [ASSURANCE_CENTER.md](ASSURANCE_CENTER.md) |
| How do I investigate a database user's sessions and queries? | [MINDMAP.md](MINDMAP.md) |
| How do I test Event Hub / Kinesis ingest without opening a cloud account? | [CLOUD_INGEST_TESTING.md](CLOUD_INGEST_TESTING.md) |

## Documents

| Document | Contents | When to read |
|---|---|---|
| [INSTALL.md](INSTALL.md) | **web install wizard (`npm run setup`: steps, port 3000 handover, security model)**, `./install.sh` (secrets, services, health verification, `--expected-tps`), offline wizard (`qubesight-setup`) and bundle, stack and ports, known limitations, troubleshooting | Installation and first operation |
| [BENCHMARK.md](BENCHMARK.md) | System and Cluster → Capacity: how the measurement is done and why it does not touch real data, what to increase for the current environment and target, expected TPS at install, lab verification, security, API, troubleshooting | Capacity planning, the "is it enough?" question |
| [PERFORMANCE.md](PERFORMANCE.md) | Measured ingest rate (Kafka and syslog paths), sizing table and calculator, overrun behaviour and loss points, "flat record", scaling with resources, measuring on your own server | Sizing, event loss risk |
| [PATCHING.md](PATCHING.md) | Signed patch bundle, blue/green apply, front door, rollback, security design and limits | Updating |
| [SSO.md](SSO.md) | Single sign-on (OpenID Connect): flow, provider setup (Okta, Entra ID, Keycloak, generic), MFA/passkey notes, role mapping and account lifecycle, security design, endpoints, troubleshooting, verification limit | Identity management, SSO setup |
| [MFA.md](MFA.md) | Two-step verification (built-in TOTP + recovery codes): user setup/login, administrator policy and reset, security design (reuse protection, lockout, token), endpoints, automation note, rollback/emergency, verification limit | Identity management, security |
| [ASSURANCE_CENTER.md](ASSURANCE_CENTER.md) | Assurance Center pages and the questions they answer, sensitive data scan and log discovery, integrity and DR | Audit, compliance |
| [MINDMAP.md](MINDMAP.md) | Dashboards → Mindmap: session open/close and query review | Investigation |
| [GUARDIUM_HEALTH.md](GUARDIUM_HEALTH.md) | Guardium instant health: the sections of the screen, which reports are read every 5 minutes, how states and durations are computed, six alarm rules, API, verification status, troubleshooting | Guardium operations |
| [GUARDIUM_LIVE.md](GUARDIUM_LIVE.md) | Guardium live flow (SNMP/LEEF): the path of the trap, receiver address (the host IP, NOT the container address), troubleshooting, how the live row is stored (UTC time, `DB_SQL`) | Live flow problems |
| [ACTIONABLE_ALERTS.md](ACTIONABLE_ALERTS.md) | Excessive Guardium activity → "shall we ignore it?": detector thresholds, mail link and approval page, what is written to Guardium (tuple group, rule, reload), safety brakes, setup, action API for mobile | Guardium disk/noise management |
| [CLOUD_INGEST_TESTING.md](CLOUD_INGEST_TESTING.md) | Event Hubs and Kinesis emulators, `make test-cloud-emulators`, what is verified and what is not | Cloud ingest development/testing |

## How the capacity documents connect

```
 install (install.sh / wizard)            System and Cluster → Capacity               scripts/loadtest/
 "how many events/s do you expect?" ─────▶ "how many events/s does this environment ◀── sizing.py (model + calculator)
        │  writes the target to .env        │  do as it is?" compares with the target,   ingest_load.py + tools/loadgen
        ▼                                   ▼  says what to increase                      (end-to-end load test: PERFORMANCE.md)
   internal/capacity/model.json  ◀──── the same coefficients (equal in Go and Python via a golden file test) ────▶ docs/PERFORMANCE.md measurements
```

- Each coefficient is labelled **measured / observation / assumption** ([PERFORMANCE.md](PERFORMANCE.md) and `model.json`).
- The numbers belong to the lab hardware; to measure your own environment use Benchmark (after install) or `ingest_load.py` (on a disposable stack, end to end).

## Document writing rules (short)

- Guides are in English; product/technical terms (Docker, ClickHouse, Kafka, ...) are kept as they are. Next to every claim it is written **what was verified and what was not**.
- Numbers are given together with the date and environment; assumptions and measurements are labelled separately.
- When a new guide is added, add a row to this directory's index and to the "Documentation" table of the root README.

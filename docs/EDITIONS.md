# Editions: Community and Enterprise

Decision date: 2026-11-07. This document is the single source for the edition split. Its counterpart in code is `cmd/control-plane/internal/capabilities` (the capability registry) and in the UI the *Settings → Licence → Community and Enterprise* table (`ui/src/components/edition/EditionComparison.tsx`).

## Principles
- **Community is a real product; it is not a limited preview.**
  - The number of databases and the log volume are unlimited.
  - It runs on a single server.
- **Enterprise is separated by the needs of the corporate buyer:** continuity, corporate identity, compliance evidence and Guardium management. This is GitLab's "who buys this feature" (buyer-based) model.
- **Basic security is free:** TLS, local login, MFA and LDAP login are in Community.
- **Log ingest is never tied to the licence.**
  - If there is no licence, it has expired or the DB count is exceeded, logs are still ingested.
  - Recorded data can still be read.
  - Only Enterprise features are turned off.

## Feature matrix

| Area | Community | Enterprise | Capability |
|---|---|---|---|
| Log collection: syslog/LEEF, Filebeat, SNMP, Guardium live flow | ✓ | ✓ | `ingest_filebeat`, `ingest_guardium_live` |
| Cloud sources (AWS Kinesis, Azure Event Hub) | - | ✓ | `ingest_kinesis`, `ingest_eventhub` |
| Dashboards, reports, Interactive Review, session map, export from the screen | ✓ | ✓ | `analytics`, `reports` |
| Ask a question (local model you load yourself, GGUF; the product ships none; `--with-assistant` at install, on by default if the server is ≥ 11 GiB / 4 cores; rule-based answers work without a model) | ✓ | ✓ | `analytics` |
| Assistant chat page ("Ask AI": multi-turn conversation with saved chats and tools; runs on the local model or on a connected large model) | - | ✓ | edition check |
| Connecting your own large model (OpenAI, Anthropic, Azure, Gemini, Mistral, Bedrock, Ollama, OpenAI-compatible endpoint) | - | ✓ | `external_llm` |
| MCP server and API keys (external assistants reading QubeSight) | - | ✓ | `mcp_server` |
| Orchestration: agents, flows, automations, run history | - | ✓ | `orchestration` |
| Scheduled report delivery (PDF/CSV/link mail), compliance bundles | - | ✓ | `scheduled_reports` |
| Alarm rules, alarm inbox, e-mail and webhook notification, component status | ✓ | ✓ | `alerts` |
| Slack, Teams, PagerDuty, syslog/SIEM channels and SIEM forwarding (Splunk HEC / syslog) | - | ✓ | `alert_delivery` |
| Report-based alarms (an alarm tied to a report's result) | - | ✓ | `report_alerts` |
| Change record reconciliation (ServiceNow, Jira, REST, CSV) | - | ✓ | `change_reconciliation` |
| Source silence watchdog (Source health) | - | ✓ | `dead_mans_switch` |
| Manual restore from the Guardium archive | ✓ | ✓ | `ingest_guardium_restore` |
| Guardium daily automatic restore, instant health, agent/policy/group management, one-click ignore | - | ✓ | `guardium_management` |
| Rule-based sensitive data discovery from logs | ✓ | ✓ | `audit_logs` |
| Active sensitive data scan that connects to the database | - | ✓ | `active_sensitive_scan` |
| Data masking manager (the database's own masking: suggestion, preview, apply, undo, drift) | - | ✓ | `data_masking` |
| Entitlement inventory (database user, role and privilege views; diff and excess privilege review) | - | ✓ | `entitlements` |
| Bulk review of sensitive data findings with a language model (Assistant analysis), suggestion queue, add to group, false-positive block | - | ✓ | `sensitive_ai_review` |
| Local users, roles, password policy, MFA, login with LDAP/AD | ✓ | ✓ | `identity` |
| SSO (OIDC), separation of duties (access manager), Guardium account review | - | ✓ | `enterprise_auth` |
| Hot/cold tier, locked archive on the same server | ✓ | ✓ | `audit_logs` |
| Locked vault on a separate server or an S3 Object Lock store | - | ✓ | `immutable_vault` |
| Encrypted backup, verification, restore from backup, SFTP log copies | ✓ | ✓ | `backup` |
| Disaster recovery: drill, DR readiness and topology, region loss | - | ✓ | `disaster_recovery` |
| HA cluster, virtual IP, automatic takeover | - | ✓ | `ha_cluster` |
| Viewing the product audit record | ✓ | ✓ | `audit_logs` |
| Audit record export, signed evidence bundle, compliance report (PDF) | - | ✓ | `audit_export` |
| Account directory (account → person mapping) | ✓ | ✓ | `identity` |
| Opening a ticket to a person by e-mail, reply chain, AI classification (Assurance Center → Tickets) | - | ✓ | `ai_tickets` |
| Signed update bundles (manual upload) | ✓ | ✓ | (no gate) |
| Automatic update (updates.qubesight.io channel; in Community too since 2.0.140: an unlicensed install downloads with an anonymous, rate-limited proof, the default policy is "notify") | ✓ | ✓ | `auto_update` |
| Licence page | ✓ | ✓ | `offline_license` (always on) |

Decisions and their reasons:
- **Manual restore from Guardium is in Community.** A Guardium customer trying the product must be able to see their archive immediately; everyday automation is Enterprise.
- **Ask a question (the local model server) is in Community.** The product ships no model: the customer loads their own GGUF model (Settings -> Assistant); without one the rule-based answers work. This is the product's attractive feature. Connecting the organisation's own large model is Enterprise.
- **Backup is in Community, disaster recovery is in Enterprise.** A single server's backup and restore are needed by everyone. The drill, the DR topology and the cluster are Enterprise.
- **2.0.140: automatic update in Community too.** There is one official package; downloading does not turn on Enterprise, a licence key does. On an unlicensed install the policy is `notify` (checks, shows, does not download) until the administrator saves it.
- **Signed update is for now in both editions.** Non-disruptive (blue/green) update from the UI was planned to be reserved for Enterprise. But Community has no other update path and security fixes must reach everyone quickly; so it was not locked. It will be reconsidered when command-line update for Community is written.
- **2.0.140: new capability ids.** Features that previously had no id or borrowed another id received their own: `external_llm`, `mcp_server`, `orchestration` (previously `ai_tickets`), `entitlements` (previously `active_sensitive_scan`), `report_alerts` (previously `scheduled_reports`); the SIEM forwarding save and test endpoints were tied to the `alert_delivery` gate. The licence file carries no capability list: an Enterprise licence turns on every capability in the Enterprise category; so existing licence files stay valid unchanged and the features visible on a licensed install are the same as before.
- **Existing Enterprise settings are not deleted when the licence ends.**
  - Scheduled deliveries and active scan targets stop but their definitions are kept; when a licence arrives they continue from their next scheduled times.
  - Previously set up Slack/Teams/PagerDuty/syslog channels keep sending alarms (so that no alarm is lost). Only a new one cannot be set up.
  - Installed cloud ingest integrations also keep working (log ingest is not tied to the licence); only the configuration screen is closed.

## How it is enforced
- **Capability category.** In the `internal/capabilities` registry every capability is in the `core`, `ingest` or `enterprise` category. A capability in the Enterprise category counts as on only with a valid Enterprise licence (`capabilities.SetLicenseCheck`).
- **The gate starts closed (2.0.140).** `capabilities.Licensed()` is true only if a licence check was connected and the check says "valid Enterprise licence". If no check is ever connected (a version built from source, code from which the line connecting the check was deleted, a test) the whole Enterprise category is closed, endpoints return 501, background jobs do not run, `Edition()` returns "community". Tests open the gate explicitly with `capabilities.EnterpriseForTest(t)`.
- **The licence is read at process start.**
  - The control-plane and worker set up the licence manager at start: `license.LicenseManager.IsEnterprise`.
  - The licence is loaded on one node in the cluster. The other nodes and workers read it every minute (`StartAutoReload`); if the record has not changed no re-verification is done.
- **Server-side gate.**
  - Enterprise endpoints return `501 capability_disabled` when there is no licence (`capabilities.RequireCapability`).
  - An Enterprise option inside a Community endpoint (e.g. a Slack channel) returns `403 enterprise_required`.
  - Background jobs look at `enterpriseOn()` every round: Guardium automatic restore, scheduled delivery, active scan.
  - Hiding only the menu is not enough; this rule is protected by tests: `TestCommunityEditionGatesEnterpriseRoutes`, `TestEditionGateFollowsLicense`, `TestNoLicenseCheckFailsClosed` and `TestEditionRouteManifest`. The last reads every `mux.HandleFunc` registration in the `internal/api` package from the source (there is no manual list), calls it on an unlicensed install and compares with `internal/api/testdata/route_editions.txt`: if a new endpoint is not in the file, or an endpoint registered as Enterprise slips out of the gate, the test fails.
- **UI.**
  - The menu and tabs look at the same capabilities (`ui/src/lib/nav.ts`).
  - In the Enterprise parts inside Community screens a lock card and an "Enterprise" badge are shown (`components/edition/EnterpriseLock.tsx`). These parts: SSO, active scan, audit export, evidence bundle, scheduled delivery, advanced channels.
- **When adding a new capability** the edition must be chosen deliberately. `TestEditionGateFollowsLicense` requires every capability in the registry to be in the Community or Enterprise list.

## Licence file (Enterprise)
- **Format.** The offline licence file (`.lic`) is an EdDSA JWS signed with the release signing key embedded in the product. It contains the customer, version, expiry, grace period and DB count.
- **Obtaining.** Licences are issued by FK Labs LLC on request (for example a 30-day Enterprise licence): <https://qubesight.io/contact/?topic=enterprise-licence>.
- **Loading.** The customer uploads the file from *Settings → Licence*. The file reaches the whole cluster within a minute.
- **When it expires.** When the grace period (default 30 days) also ends the product returns to Community. Log ingest and data are not affected.

## Building from source and the official release
- **Official releases (package, patch, AWS/Azure image) are a single build:** they contain the Enterprise features and a licence key turns them on. Entering the key turns the release from Community into Enterprise; the data schema is the same. For most users this is the default path: free, it runs as Community, and a licence key turns Enterprise on in about a minute.
- **A version built from source is Community** and is for "those who want to examine or change the code". The public repository contains only the Community source; the Enterprise server code stays in the private repository.
- **Build type marker (2.0.140).** `internal/buildinfo.Type` is `official` only in an official release build (`--build-arg QUBESIGHT_BUILD=official`), otherwise `source`. The marker is a **label, not a trust boundary**: anything that writes `official` into its own build gains nothing; what the install trusts is the package signature and the licence key. `GET /api/v1/system/build` and the support bundle (`build_type`) show it.
- **"Switch to the official build".** On an install built from source the licence screen offers a single button: the official full package of the **same or a newer** version is downloaded from the channel, its signature is verified and it is applied as a normal update (backup, schema step, automatic rollback). Local code changes are replaced by the official build; data and settings are kept. A previously entered licence key is stored and turns Enterprise on after the switch. The updater accepts a same-version package **only** for this switch (a marked package; an older version is always rejected). Schema check before the switch: if the installed schema is newer than what the official build knows, or unknown, the switch is not made (`schema_unknown`). Offline alternative: download the official package and upload it from the same screen (`POST /api/v1/admin/patches/{id}/source-switch` marks it).

### Source build vs unlicensed official build: differences (2.0.140)
A version built from source has **no** Enterprise code (the build tag `ee` is not given; the files are `*_ee.go` or under `ee/` and are not exported to the public repository). An unlicensed official build carries the same code but the gate is closed. The difference is only the following; each line is protected by a test or by code:
- **The endpoints are the same.** Every Enterprise endpoint returns `501 capability_disabled` in both builds (or `403` for an option inside a Community endpoint); `testdata/route_editions.txt` binds both builds (`TestEditionRouteManifest`, `TestCommunityBuildAnswers501ForEnterpriseRoutes`). Everything an unlicensed official build shows or does also works in the source build (2.0.140 round 4): masking suggestions, agents, flows, person ticket reply links, the name normalisation rule, masking/scan/history import health rules and the ticket marker give the same response (`ce_parity_test.go`, golden files `testdata/ce_equiv/`, only the `ee` build can write them). The remaining difference is only data/configuration behaviour left from an earlier Enterprise period (a saved SSO/SoD setting, MCP keys, LLM providers, SIEM forwarders, cloud sources, existing Slack/Teams/PagerDuty/syslog channels) and the rejected Enterprise CLIs.
- **Data saved earlier in an Enterprise period** is not visible or does not work in the source build: MCP keys, LLM providers, SIEM forwarders, cloud ingest integrations (the list comes back empty), Slack/Teams/PagerDuty/syslog channels (the row is visible, delivery ends with a permanent error), the SSO provider (the login page says "not configured"), the separation-of-duties policy (not applied; the default conflict pairs still choose the least privileged role in LDAP role mapping).
- **Source silence watchdog management, DR management and cluster operator commands are not in the source build.** Cluster and ingest heartbeat target create/delete/suggest, the ingest heartbeat trial job, DR topology record/verification, drill record, replication polling and the `-cluster-*` commands (all exit with code 2 and the "belongs to the Enterprise edition" message) are only in the `ee` build. Community behaviour that keeps working in the same build: the "audit record stopped" alarm (the worker writes the heartbeat in every build), the alarm engine reading the recorded data for clusters and heartbeat targets, the Assurance score and backup panel reading DR readiness/drill, restore from backup (`-disaster-restore`, the restore job and strip) and the shared lock of the jobs. Cluster/heartbeat targets recorded earlier in an Enterprise period are not polled in the source build (a recorded-data class).
- **HA cluster is not in the source build.** Wherever the cluster state is asked the answer is "single server" (the cluster definition is not read: `loadClusterSpec` returns empty). The cluster screens' endpoints return `501 capability_disabled`; archive move endpoints (Community in the manifest) give the same answer as the unlicensed official build: a suggestion and size estimate come back, both targets (witness: `ha_cluster`, company S3: `immutable_vault`) are rejected at verification, and there is no move record. The rejoin kit (`rejoin-kit`, `-disaster-restore --source kit`), `-cluster-archive-move/-rotate` and `-vault-ssh-check` exit with code 2 and the "belongs to the Enterprise edition" message. Restore from backup is Community: a backup taken in a cluster returns to a single server (the cluster records are moved to `cluster_before_restore`, replicated ClickHouse tables are converted to plain tables: `internal/chschema`), the read-only DR assessment is also Community. When the update service starts it writes this server's configured limits (`install_profile.tuning`) from `.env` if they are not in the record (in both builds).
- **Guardium management is not in the source build.** Group/policy management, snapshot, rollback, diff and audit endpoints, the instant health summary and "check now", agent deletion, the session pull setting and the ignore suggestion endpoints return `501 capability_disabled` (`guardium_management`); the daily automatic restore and the session pull loop do not run. Everything an unlicensed official build shows and does stays the same in Community: live flow (SNMP/LEEF, SMTP, TLS, appliances, buffer usage), the 5-minute health collector and Guardium health alarms, manual restore and "run now", reports, noise management (ignore setting, rejection, mail link approval).
- **There are no background jobs** (not registered at all rather than a closed gate): cloud ingest readers (Event Hub, Kinesis/DAS, CloudWatch Logs), SIEM forwarding, the source silence watchdog's removal/undo flow, active scan, scheduled delivery.
- **External large models cannot be set up:** `llm.New` sets up only the local model (`openai_compatible`, `ollama`). Ask a question works the same with the local model.
- **Command line:** `-coldtier-vault`, `-coldtier-vault-upgrade` and `-cold-vault-check` exit with code 2 and the "belongs to the Enterprise edition" message.
- **Vault integrity check (`immutable_vault`) is not in the source build.** The check of the locked store against the product's records (at start, after a vault update, daily; `-cold-vault-check`) does not exist: no request row, no state row, no findings. The local MinIO update step keeps its "vault check" line and says it is not part of this edition. The cold-tier alarm texts for finding kinds written by an earlier Enterprise period stay readable.
- **Tests that run only in the Enterprise build:** `*_ee_test.go` and the tests under `ee/`; the Community build does not run them, the official build's CI does.

## Source code licence
- **Community: Business Source License 1.1** (`LICENSE` in the root directory).
  - Using it in production inside the organisation is free.
  - Selling, reselling, offering as a service, embedding in another product and circumventing the licence check are forbidden.
  - Each release converts to Apache 2.0 4 years after it is published.
- **Enterprise features** require a valid commercial licence. The Enterprise server code is not in this repository; the official build carries it and it is turned on with a licence key.
- **Use of the name.** BSL is not an OSI open source licence. The product is described not as "open source" but as "source available" or "the Community edition is free".

## Pricing model
- **Model.** An annual subscription per database, tiered. Support is included.
- **DB counting.** The DB counted in the licence is a database server that has shown activity in its logs in the last 30 days.
- **Exceeding.**
  - A licence file smaller than the number of DBs monitored at that moment is not loaded; this means the wrong tier and it is recorded.
  - If the DB count grows after loading, *Settings → Licence* shows the usage; log ingest does not stop.
- List prices are not kept in this repository.

# Guardium instant health

**"Is there a problem on Guardium right now?"** - the one-glance answer: the Central Manager, collectors, aggregators and application nodes; the **S-TAP**, **Universal Connector (UC)** and **GIM** clients connected to the collectors;
the state of each, how long it has been in that state, the last healthy and last outage times; Guardium's own event reports and the policy alarms it sends. The screen does not make requests to Guardium: the data comes from reports
the server reads in the background (below).

The screen is in two places and shows the same summary:

- **Guardium → Health** (summary on top; the topology map, SNMP / Buff Usage charts and engine settings are in the collapsed **Detailed telemetry** section below),
- the one-line Guardium summary at the top of the **Data Sources → Source Health** page (visible only when there is a live Guardium integration).

## What is on the screen

| Section | Question it answers |
|---|---|
| **Decision strip** | Green *healthy*, yellow *attention needed*, red *critical*, grey *waiting for data*; how long ago the last successful check was; **Check now** |
| **Summary boxes** | Appliances, agents, GIM clients (healthy/total), open Guardium alarms, the number of policy alarms in the last 24 hours |
| **Problems** | Everything that needs attention right now (most severe and oldest first); each row links to the related **alarm** (if the alarm threshold has not yet been reached "waiting for alarm threshold") |
| **Appliances** | State and duration, the **30-minute state strip of the last 24 hours** and availability percentage, CPU (with chart), root and /var disk fullness, **free sniffer buffer** (collector only, with chart), uptime, agent count, version and patch |
| **Agents** | S-TAP, UC and (those that cannot be matched to an S-TAP) GIM clients: state, the collector they are connected to, audit engines (database type:port and the state of each), 24-hour strip, version. Clicking a row shows the engines, KTAP/TEE, last healthy/last outage, **GIM modules** and **outdated modules** |
| **Events** | State transitions (healthy → down ...) and events from Guardium's **S-TAP Events** and **GIM Events List** reports; filterable by source |
| **Guardium policy alarms** | Violations Guardium rules produced in the last 24 hours (severity > 0): the five most-triggered rules. The alarms themselves are on the Alarms and Notification page (the `guardium-policy-alert` rule) |

## Where the data comes from

Every **5 minutes** (and within ~15 s at the latest on a **Check now** request) the worker reads these reports from Guardium's `online_report` REST endpoint; all are read-only:

| Report | From which appliance | What for |
|---|---|---|
| `Managed Units` | Central Manager | unit list, is it online, **Last Ping**, version, patch, installed policy |
| `S-TAP Status Monitor` | CM and every online unit | S-TAP / UC state, **Last Response Received**, version, KTAP/TEE, audit engines |
| `S-TAP Events` | CM and every online unit | S-TAP events of the last 6 hours (warning, connection drop ...) |
| `GIM Clients Status` | Central Manager | GIM client and module states, which collector it reports to |
| `GIM Installed Modules` | Central Manager | the client IP and module version difference (is there an update) |
| `GIM Events List` | Central Manager | GIM events |
| `Unit Utilization Distribution` | Central Manager | the CM's real host name (only if the name in the settings is the automatic `CM-<ip>`; kept for one hour) |

In addition (these are separate, older features; the summary only reads them): **SNMP** samples (every minute: CPU, memory, root and /var disk, uptime, network) and **Buff Usage Monitor** (every ten minutes: free sniffer buffer, queues).
Policy alarms come from the event store (`request_type = POLICY_VIOLATION`).

Report timestamps are in the device's local time; the **time zone in Settings** must be the same as the device's time zone (the same rule as Buff Usage). The reports' mandatory filter parameters (`hostLike`, `CLIENT_NAME_LIKE` ...)
are sent with known values; if a Guardium version asks for another parameter it is read from the error message, completed with `%` and remembered for the lifetime of the process.

## States

| State | Meaning |
|---|---|
| **Healthy** (`up`) | Online / active, no problem |
| **Attention** (`degraded`) | Working but needs attention: even if the CM sees `online` there has been **no ping for 20 minutes**; the S-TAP is active but there has been **no response for 10 minutes**; **some of the audit engines on an S-TAP host are passive**; a GIM module operation is in progress (`PENDING-...`, `IP`, updating); the CM is reachable but the API token was rejected or a report could not be read |
| **Down** (`down`) | The unit is offline; the CM cannot be reached; S-TAP/UC passive (no engine active); a GIM module failed |
| **Unknown** (`unknown`) | No data because the parent appliance cannot be reached (e.g. the agents under a collector while it is offline). **Deliberately different from "down":** when the aggregator cannot be reached a false "passive" alarm is not produced for the agents; the parent appliance has its own problem |

Several audit engines on the same S-TAP host (e.g. MongoDB and PostgreSQL) appear as **a single agent**; its state is the sum of the engines.

### How "how long" is computed

Every round compares each entity's state with the previous round. **Duration** = the moment the state began; **last healthy** and **last outage** = the last time these states were witnessed. For a passive agent the start is the
**Last Response Received** time the device reports (it gives the right duration even for an agent that went down before monitoring started). For a healthy entity the time before monitoring started cannot be known: if the state
has not changed since monitoring started the screen says "being **monitored** for N" (the device's real uptime is the SNMP "uptime" in the CPU column). If an entity is deleted from Guardium (not in the list while its scope can be read) it is
recorded as *removed* and drops off the screen.

## Alarm rules

Six built-in **state rules** (Assurance Center → Alarms and Notification → Rules; category *Source health*). When the condition clears the alarm **resolves itself**; notification channels, severity and thresholds are changed on the rule.

| Rule | When | Default |
|---|---|---|
| `guardium-unit-down` - Guardium appliance offline | the CM or a managed unit is down / the CM cannot be reached | **critical**; `min_minutes` 10 |
| `guardium-agent-down` - S-TAP / agent passive | the S-TAP/UC is passive (high), some engines are passive or the response is late (medium) | **high**; `min_minutes` 15 |
| `guardium-gim-fault` - GIM client has a problem | failed (high→medium) or a module operation pending for a long time | **medium**; `min_minutes` 60 |
| `guardium-stap-events` - S-TAP / GIM warning event | an error/warning event within the last `window_minutes` | **medium**; `window_minutes` 60 |
| `guardium-data-stale` - health data is not updating | the round failed or was not refreshed for `max_age_minutes` (the worker stopped, the CM cannot be reached, the token was rejected) | **high**; `max_age_minutes` 20 |
| `guardium-resource` - appliance resource critical | root or /var disk ≥ `disk_percent`; on a **collector** free sniffer buffer < `buffer_free_percent` | **high** (critical above 95% / below 5%); 90 / 20 |

Entities in the `unknown` state do not produce alarms. For the separate rule that finds an activity burst that fills the disk **before the disk** and lets you ignore it with one click from the mail, see [ACTIONABLE_ALERTS.md](ACTIONABLE_ALERTS.md). Memory usage is deliberately not an alarm: memory usage including cache is normally high on Guardium appliances. Free sniffer buffer is evaluated only in the collector role
(there is no sniffer on the CM and application nodes; Buff Usage shows 0 there).

## API

| Endpoint | |
|---|---|
| `GET /api/v1/guardium/health/overview` | The whole summary (decision, problems, appliances, agents, events, alarms). Cached on the server for 15 s; does not make requests to Guardium |
| `POST /api/v1/guardium/health/refresh` | Asks the worker for a round immediately (`202`); the auditor role (read-only) cannot |

Authorisation: the `ingest_guardium_live` capability; the `access_manager` role cannot access it.

## Storage

ClickHouse: `guardium_health_state` (one row per entity per round, 120 days), `guardium_health_events` (transitions and device events, 365 days; events from the device are de-duplicated by id, the same event is not written again),
`guardium_health_runs` (round records, 60 days), `guardium_health_refresh` ("check now" requests, 7 days). The tables are created on first use. If there are several workers a new round is not started for the same CM while there is a successful round newer than 90 seconds.

## Verification status

Against a real Guardium 12.2 lab (CM + collector + application node; a Linux S-TAP, a passive Couchbase UC, a GIM client): all reports were read, states and durations verified (the passive UC's duration was computed from the last response
the device reported), an alarm was opened and resolved, the screen was checked in TR/EN and on a narrow screen with a browser (`ui/scripts/guardium-health-smoke.cjs`). End-to-end tests with real ClickHouse/PostgreSQL:
`guardium_health_reports_integration_test.go`.

**Not yet verified with real data:** in the lab the `S-TAP Events` and `GIM Events List` reports return empty; since the columns of these reports (time, host, type, message) can vary by version they are looked up flexibly and
with unrecognised columns the whole row is shown as the message, but this has not been tested with a real event row. For a GIM client there is no "offline" information in the report (only module states); the client's liveness is read from the state of the S-TAP whose IP
matches. A multi-CM environment was tried only with tests (fake responses).

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| "Waiting for data" | The worker has not run its first round yet (~15-30 s after it starts) or the worker is not running: *Check now*; look at the worker state in System and Cluster → Status |
| "Last check round failed" / `guardium-data-stale` alarm | The CM cannot be reached by REST (firewall, 8443), the API token was rejected (Integrations → reconnect) or the `Managed Units` report could not be read; details are in the round row at the bottom of the screen |
| Times are off by hours | The time zone in Settings is not the same as the device's |
| An agent is "unknown" | The collector it is connected to is offline or the S-TAP Status Monitor could not be read from that collector; look at the collector's own state |
| Free buffer looks low on a collector | The Buff Usage Monitor's latest sample (10 min); examine the sniffer queues and the S-TAP load |

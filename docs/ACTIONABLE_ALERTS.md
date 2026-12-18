# One-click action from the mail: excessive Guardium activity → "shall we ignore it?"

**Problem.** An application or user suddenly starts making Guardium write excessive records; the Guardium disk fills up, the disk alarm goes off but users see it late and until then nothing can be done.
**Solution.** QubeSight finds activity (DB user + client IP + source program) that did not fill the disk before but has started to produce excessive records **in the last few hours or the last day**, and in the alarm mail asks
**"shall we ignore this activity?"**. When you click the link and approve, the tuple is written to the **tuple group** in Guardium, the **ignore rule** at the top of the policy ignores it and the **policy is reinstalled**.
The same action can be done from the UI, and soon from the **mobile app** (the action API is channel independent).

Screen: **Pipeline → Noise management** (shared by Guardium + QubeSight; the old Pipeline → Noise management address is redirected): suggestions, active rules (QubeSight summarising + Guardium ignore), summary rows, history; settings in a window. Approval page: `https://<qubesight>/a/<single-use token>` (target choice: Guardium / QubeSight / both). For the QubeSight side see [QubeSight side: "Summarise"](#qubesight-side-summarise).

## Flow

```
Guardium events ──► dash_tuple_hourly (hourly tuple summary) ──► detector (alarm rule guardium-excessive-activity, every 30 s; heavy query at most every 10 min)
                                                                    │ excessive tuple
                                                                    ▼
                                         proposal (guardium_ignore_proposals) + alarm ──► e-mail: [Ignore this activity] [Keep watching] [Review in QubeSight]
                                                                                              │ (the link is produced at send time; there is no token in the queue)
                                                                                              ▼
                                        /a/<token>  → PREVIEW (GET: changes nothing) → confirm button (POST) → Apply
                                                                                              │
                                        Guardium: member of the tuple group ─► ignore rule at the TOP of the policy ─► reinstall the policy
                                                                                              │
                                        active ignore (timed) ─► when the time runs out / manual undo: remove the member + reinstall the policy
```

## Detector: what "excessive" means

Data is read from the hourly summary table instead of the raw table (`dash_tuple_hourly`: DB user × source program × client IP × server IP × service × collector). The table is fed **independently** of the Dashboards summaries, with its own cursor (`dash_tuple_wm`), by a resumable, time-boxed (≤ 2 min per round) catch-up: its failure or a long first fill does not block the dashboards from updating; on first start it is filled with past 1-hour slices, continuing where it left off. The cursor does not pass the Dashboards summary's cursor (it runs after it in the same round): since the worker writes rows in bulk, a cursor advancing up to "now - 20 s" skipped rows that had not yet entered the table (2.0.4). For the regular check of an interrupted slice and of the summaries see [GUARDIUM_LIVE.md](GUARDIUM_LIVE.md#dashboards-and-summaries-why-repair-is-needed).
A tuple counts as excessive **only if all are met** (default thresholds; they are the alarm rule's parameters):

| Condition | Parameter | Default |
|---|---|---|
| The hourly volume in the last window exceeds a floor | `min_events_per_hour` | 20,000 |
| A multiple of the **per-active-hour average** on previous days | `ratio` (`baseline_days` = 7) | 5 times |
| A multiple of the **busiest hour** on previous days (an already fluctuating source is not flagged) | `peak_factor` | 2 times |
| The share of the total records written to Guardium (it is what really fills the disk) | `min_share_percent` | 10% |
| Windows | `window_hours` | 3 and 24 hours (one is enough) |

For a tuple with no baseline (never seen before) the ratio conditions are not applied; being new and the volume and share thresholds are enough. Only **live collector** rows are counted (restore/archive rows are not a "burst in the last hours").
**Disk context:** the /var fullness of the Guardium units and its 24-hour change (SNMP) are added to the mail and the proposal; if fullness is above `disk_warn_percent` (85%) or has grown by `disk_growth_points` (5 points) in 24 hours the alarm becomes **critical**. The disk is context, not a condition.
The alarm is a **state rule**: if the tuple returns to normal or is ignored the alarm resolves by itself; after an ignore it is not proposed again for `grace_hours` (6) (activity may continue until open sessions end).

The excessiveness conditions (share, multiple of the baseline, multiple of the busiest hour) are applied **in SQL** and read page by page: deferred / ignored tuples are excluded **before the limit**, steady heavy tuples (or excluded ones) cannot push a new excessive tuple past the limit. If the result is cut to `max_candidates` this is known.
Pending proposals that are no longer excessive are **closed** automatically - but only (a) detector proposals of **this rule** (proposals of other rules and manually opened ones are not closed), (b) if **data was seen** in the window in the summary table **and the summary is fresh** (cursor ≤ 30 min behind) and (c) if the result was not cut by the limit. If the summary has stopped, is empty or a backfill is in progress, the "no excessive tuple" result cannot be concluded; proposals are not closed (otherwise a new proposal/mail would be produced again and again for the same tuple).

To try the thresholds use **Dry run**: it shows which tuples would be proposed and why the others would not; it opens no proposal and sends no notification. If the summary is not fresh (`data_seen: false`, `lag_minutes`) it says the result may be incomplete.

## Safety brakes (as a security product)

"Excessive volume" is also the signature of data exfiltration; a one-click ignore must not make an attacker invisible.

- **Review-required class:** if the tuple produced a **policy violation** or **failed login** in the last window, if its user accessed **sensitive objects**, or if it is a **protected user** (default: sys, system, root, postgres, sa, dba ...; configurable), the mail has **no button**, only "Review in QubeSight"; it is applied in the UI with a session and an **explicit confirmation box**. Even if a mail token was produced by hand the server does not apply these proposals from the mail.
- **Incomplete tuple → review required:** if the client IP **or** the source program is empty (`incomplete_tuple`) the scope widens to all of that user's clients / all programs; it is not applied with one click from the mail, it asks for explicit confirmation in the UI. If both are empty (only the user) it cannot be applied by any path.
- **Protected user patterns** also catch the forms `DOMAIN\user`, `domain/user`, nested prefixes (`CORP\app\sys`, `a\b\sa`, `domain/sub/sys`) and `user@host` (`CORP\SA`, `corp/sys`, `sa@sqlprod01`). Earlier defaults that stand unchanged in the settings are automatically upgraded to the new default; a customised pattern is not touched.
- **The review decision is made on the current state, not on the recorded flag:** the preview, link generation, the buttons in the mail, "keep watching" and apply evaluate the recorded flag **and** the current protected-user/incomplete-tuple check together. **At apply time** the tuple's violation / failed login / sensitive access flags for the last 24 hours (including the scope widened by a wildcard for an empty server IP / service name) are recomputed: a violation that appeared after the proposal was opened prevents it being applied from the mail and asks for explicit confirmation in the UI. If the flags cannot be computed safely (no summary table / cannot be read / more than 60 minutes behind) "unknown" is **not counted as clean**: review is requested with the reason `signals_unavailable`. If the setting cannot be read the link page does not fall back to the default (session mandatory = off), it gives an error.
- **Mail/notification text is sanitised:** values from the DB client (user, program, IP, service) are stripped of control/invisible characters before being put in the mail, subject and audit text, whitespace collapses to a single space and they are limited to 128 characters (a plain-text mail cannot have a line injected to print a fake link).
- **Manual proposals go through the same gates as the detector:** if a manually added tuple produced a policy violation / failed login / sensitive object access in the last 24 hours or is a protected user it becomes "review required". A manual request cannot remove a flag the detector set.
- **Cannot be applied by any path:** no DB user; only a user (no client IP and program: it would hide ALL of that user's activity); characters that corrupt the member text or are not noticed by the human eye: `%` (wildcard), `+` `,` and the separator in the settings, every kind of whitespace and control character (line end, NUL, DEL, C1, U+2028/2029), zero-width and bidirectional format characters, invalid UTF-8, a field longer than 128 characters; an invalid client address.
- **`_` warning:** underscore is a very common character in user/application names and is **not blocked**. If in Guardium's member matching `_` behaves like a LIKE wildcard (version dependent; not verified in the lab) the `APP_BATCH` tuple could also cover `APPXBATCH`. That is why the protected-user and review gates were kept wide; review the active ignore members in Guardium from time to time.
- **Global switch** (default **off**), at most `max_applies_per_hour` (6) ignores per hour - the limit is checked under the same lock when the ignore record is opened, BEFORE the first write to Guardium (concurrent requests cannot exceed the limit together; failed attempts are not counted), every ignore is **timed** (default 30 days; when the time runs out it is undone automatically).
- **Link:** a 256-bit random token, **only its SHA-256 digest** in the database; **single use**; timed (72 hours); bound to the proposal and a single action; when a decision is made the other links are cancelled; cancelled after 3 consecutive failures; the public endpoints are rate limited per IP.
  **GET changes nothing** (mail security scanners open links beforehand): when the page opens only the preview is shown, the change is POSTed with the button on the page.
  **Duration options are limited:** with the link only 1 / 7 / 30 / 90 days can be chosen (no unlimited; if the default in the settings is unlimited or longer than 90 it is lowered to 90, a custom default between 1-90 is added to the options); an invalid choice is rejected without burning the token. An unlimited ignore can only be given by a signed-in user.
  **A review proposal is neither ignored with the link nor silenced with "keep watching"** (silencing a tuple for days is also a decision; it is given with a session). **Only on a transient error is the token given back**; on a permanent error (decision made, no permission ...) it stays burnt.
  **Public responses are narrowed:** the preview and confirmation return only the fields the page shows (tuple, evidence summary, disk fullness, applied member/policy/duration); the last error, apply log, alarm/record ids, deciders, collector and appliance addresses are not returned; the Guardium/database error text is not shown to an unauthenticated caller (details are in the audit record).
  Links are produced only on the **e-mail** channel and are created **at send time**: there is no token in the notification queue (Queue tab). If the public address (setting or `QUBESIGHT_PUBLIC_URL`) is not defined only "Review in QubeSight" appears instead of the button.
- **Mandatory sign-in mode** (setting): when on, the link's approval page asks for a login; the action is done in the name of the signed-in user (if they have the permission: `policies:reinstall`).
- **Self-audit:** every step is written (`guardium_ignore_proposed / applied / apply_failed / apply_denied / declined / decline_denied / reverted / revert_failed / token_rejected / link_issued / settings_changed / preflight`): who (user or `mail-link:<token id>`), through which channel, IP/User-Agent, tuple, level, policy. **Rejected apply attempts are also written** (with a reason code); an ignore applied with review confirmation carries `acknowledged_review` and its reasons; a settings change lists the changed fields as **old → new**. Attempts with a nonexistent/corrupt token are not written (so that the audit record does not swell with random attempts). The Guardium side also gets a policy snapshot (before/after) and a sync audit record.

## What is written to Guardium

| Step | What | Note |
|---|---|---|
| 1 | **Tuple group** `QubeSight Ignore - S-TAP session` (type `Client IP/Src App./DB User/Server IP/Svc. Name`, application `Public`); a separate `... - SQL per session` for the SQL level | created if missing; if a group with the same name is of another type an error is given (it is not overwritten) |
| 2 | **Member**: `clientIP+sourceProgram+DBUser+serverIP+serviceName` (components separated by **plus (+)**; an empty field is `%`) | e.g. `10.1.2.3+java+APP_BATCH+%+%`; read back after writing. The error the real CM gave on the first pre-check: "must have 5 components, each separated by a plus (+) sign" |
| 3 | **Rule** `QubeSight Ignore (S-TAP session)`: criterion "Client IP/Source application/Database user/Server IP/Service name" **in group**, action `IGNORE S-TAP SESSION` (SQL level: `IGNORE SQL PER SESSION`), does **not continue** to the next rule, **1st position** in the policy | a manually changed rule with the same name is not overwritten |
| 4 | **Policy reinstall** (`reinstall_policy`, to every installed appliance with `api_target_host`) | installed appliances are read **live** with `list_installed_policies` (if that fails the synced cache; if the policy is not in the live list it is counted as not installed); **if no appliance is known the apply is rejected without writing anything to Guardium** (`no_installed_appliance`): a reinstall with no target could go to the wrong place and although the ignore looks written it would be active on no collector |

**The rule carries no ignore action without a criterion.** An Access rule without a criterion matches **all** sessions; therefore the rule is first created without an action, the tuple group criterion is written and **verified by reading back**, the ignore action is added **last** and the rule is finally moved to position 1. Even if the process crashed between these steps and someone reinstalled the policy nothing would be ignored.
For the same reason **no rule bound to an empty group is left either** (how Guardium evaluates an empty group can depend on the version): the rule is created after the first member is added; when the **last member** is removed the rule is **deleted first**, then the member is removed and the policy reinstalled (the group stays empty, harmless).

**Apply order (crash resilient):** validation → claim the proposal → **open** the ignore record as `applying` (the hourly limit here, under the same lock) → lock the policy → write to Guardium → make the record `active`. Because the record is opened **before the first write** to Guardium, even if the process dies during the write a reversible trace remains: a record that stays in `applying` for more than 10 minutes is made `revert_failed` and the background round cleans Guardium; a stuck proposal becomes pending again.
The operation is **separate from the request context** (a browser tab closing or the mail client dropping the connection does not leave the write to Guardium half done; upper bound 4 minutes, policy lease 5 minutes). If the policy is locked by another operation (`policy_locked`, transient) nothing is written: the apply leaves a `failed` record and the link is given back; **an undo does not change state because of the lock**, it can be retried. (The lease is now also protected against the "no row affected" race: two processes cannot take the same policy together.)

Every step is idempotent. If a step fails **exactly what this call wrote** is rolled back (no half ignore is left) and order matters: if this call created the rule or the group will become empty **the rule is deleted first, then the member is removed**; if the rule cannot be deleted the member is also left in place (no rule bound to an empty group arises). A rule with the same name that was changed manually (not bound to our tuple group) is not touched. If the reinstall partly succeeded on several appliances the rolled-back policy is reinstalled on the appliances that received the policy with the ignore. Even if the member write call returns an error (like a timeout) the real state is determined by reading from the group.
**Uncertain errors:** an error Guardium itself gives (HTTP 4xx or `ErrorCode`) is a **definite rejection**; a timeout, connection drop, context cancellation and 5xx are **uncertain** (Guardium may have completed the operation). If the reinstall call fails in an uncertain way that appliance is also counted as "may have received the new policy" and on rollback the clean policy is reinstalled **on it too** (if that fails it does not count as clean, the system retries); if the member write fails in an uncertain way and the member does not currently appear in the group a trace (`revert_failed`) is left and the system looks again after 5 minutes and removes the member if it has appeared. The policy lease is operation (4 min) + rollback (90 s) + 1 min = 6.5 minutes and its times are written with the database clock (clock drift of the application server does not drop the lease early/late).
If the rollback fully succeeds the record stays `failed` (traceable, Guardium returned to its old state), the proposal becomes pending again and the link can be retried. If the rollback **could not complete** (e.g. Guardium refused to remove the member) the record becomes `revert_failed`, the user is told explicitly and the system retries on every round (5-minute interval); a new apply for that tuple (`revert_pending`) waits until this cleanup finishes.
If an ignore that was applied earlier and whose record could not be kept is applied again for the same tuple it is not written to Guardium again, it is bound to the existing ignore (there can be only one live record at a time for a tuple and level: a partial unique index in the database).
**Undo:** first the record is made retryable with a "being undone" mark without touching Guardium (`revert_failed` + mark; in the UI "being undone", not an error): even if the process dies after cleaning Guardium but before updating the record or the database write fails the record does not stay "active", the background round completes it within 5 minutes; if nothing was written because of the lock the mark is removed and the record returns to active. Then (in the order above) if the last member is being removed **the rule is deleted first** (only if it is bound to our tuple group), then the member is removed, the policy is reinstalled; if the member was already removed by hand the emptied group's rule is also cleaned. If Guardium refuses the record becomes `revert_failed` and **is retried on every round at 5-minute intervals** (even if its time has not expired); if the system undid it because its time expired the record is `expired`, otherwise `reverted`.

**Policies page cache:** when an ignore is applied and undone the policy's rules are read live from Guardium and written to the cache **and the cache rows of rules no longer present in Guardium are deleted** (the general refresh only adds; without cleanup an undone ignore rule would remain as a ghost on the Policies page - two such ghost rows were seen in the lab after real apply/undo rounds and this cleanup was added).

**Pre-check** (Pipeline → Noise management → Pre-check): creates a temporary tuple group and adds a member/reads back/deletes; then, **without touching the installed policy**, tries the ignore rule path (criterion + action + position 1, both levels) and deletes everything. It reinstalls no policy.
A temporary policy is created for the rule path; if your Guardium version does not accept creating a policy through REST with these parameters (lab 12.2: it did not) the administrator can choose a policy that is **NOT installed**: a temporary rule is created and deleted in it (it has no effect on monitoring since it is not installed; an installed policy cannot be chosen).
Run it before turning the feature on; here you see your Guardium version's action names and member format.

## Setup

1. **Public address**: Pipeline → Noise management → Settings → *Public address* (e.g. `https://qubesight.example.com`; the base of the links in the mail). If empty the `QUBESIGHT_PUBLIC_URL` environment variable (if your deployment passes it) is used; if neither exists no button appears in the mail.
2. Define an **e-mail channel** (Alarms and Notification → Channels).
3. Pipeline → Noise management → **Settings**: choose the **installed policy** the ignore rule will be written to → **Pre-check** → if it passes **Turn the feature on**.
4. Alarms and Notification → Rules → **"Guardium: excessive activity (ignore proposal)"**: try the thresholds with **Dry run**, choose the **notification channel** and **turn on** the rule (it is off by default).

## API (for the mobile app and automation)

Session endpoints (cookie + CSRF or the future mobile identity); writing endpoints require the `policies:reinstall` permission (admin; analyst/DBA only with an explicit permission; the auditor reads, cannot write). A client that sends `"via": "mobile"` in the bodies records the channel of the decision in the audit record.

| Endpoint | Job |
|---|---|
| `GET /api/v1/guardium/ignore/overview` | settings, pending/active/recent decisions, readiness |
| `GET /api/v1/guardium/ignore/proposals?status=pending` · `GET .../proposals/{id}` | proposal list / detail (evidence, reason codes, member sample) |
| `POST .../proposals/{id}/apply` `{mode, ttl_days, note, acknowledge_review, via}` | apply (`acknowledge_review: true` for those needing review) |
| `POST .../proposals/{id}/decline` `{snooze_days, note, via}` | keep watching |
| `POST .../proposals/{id}/link` `{action: "ignore"\|"dismiss"}` | produce a single-use approval link (to forward to the owner) |
| `POST .../proposals` `{tuple, mode}` | manual proposal (independent of the detector) |
| `GET .../rules?status=active` · `POST .../rules/{id}/revert` `{note}` | active ignores (`reverting: true` = undo in progress, not an error) / undo |
| `GET/PUT .../settings` (PUT admin only; partial update) · `POST .../preflight` · `POST .../dry-run` | settings, pre-check, dry run (`data_seen`, `lag_minutes`) |
| `GET /api/v1/actions/preview?token=` · `POST /api/v1/actions/confirm` `{token, mode, ttl_days}` | **public** (the token is the credential); the preview changes nothing |

Error body: `{"error": "<text>", "code": "<code>", "transient": bool}`; codes: `disabled`, `policy_not_set`, `not_pending`, `tuple_not_allowed`, `review_required`, `ack_required` (HTTP 412), `rate_limited`, `guardium_failed`, `policy_locked`, `policy_in_use`, `no_installed_appliance`, `revert_pending`, `already_processing`, `bad_ttl` ... On transient (`transient: true`) errors the same action can be retried.

`PUT .../settings` is a **partial update**: the request is resolved on top of the existing settings; fields not sent are kept (`{"enabled": false}` only turns the switch off). **While there are active (or not undone) ignores the policy name cannot be changed** (`409 policy_in_use`): group and rule names are independent of the policy, rules bound to the same group arise in two policies and an undo could leave one bound to an empty group; first all are undone.

**Action contract in the notification:** `notify.Notification.actions[] = {kind: "ignore"|"dismiss"|"review", label, style, ref, url?}`. `ref` = the proposal id. In the queue and in the webhook payload there is only `ref`; the **URL is produced at send time, specific to the channel** (currently only e-mail).
The mobile app carries the same `actions[]` on its own push channel and when the user taps it calls the authenticated `apply`/`decline` endpoints with `ref` (`via: "mobile"`); no token is needed.

## QubeSight side: "Summarise"

A Guardium ignore does not make Guardium record the activity at all; the QubeSight side protects QubeSight's own store and works **even without a Guardium integration**.
For each proposal (or manually opened rule) a target is chosen: **Guardium** (the path above), **QubeSight** or **both**. If there is no Guardium integration (or it is closed in the licence) only QubeSight is offered.

**What happens.** While the rule is active the worker (`internal/worker/noise_summarize.go`), for every **pattern** matching the rule's tuple (DB user + client IP + source program [+ server IP + service]; an empty field is a wildcard) and optionally an SQL pattern (the same tuple values + the same SQL fingerprint, `internal/noisefp`: literal values `?`, `IN (...)` lists a single `?`), writes **the first N rows of every minute** (default 20, per worker) as they are; the rest of that minute is folded into **a single summary row**:
- the summary row carries the fields of the first folded row (including an SQL sample); `event_count` = the number of events folded; `additional_info` starts with `{"qs_summary":{v, rule, fp, pattern, minute, n, first, last, keep, p, o1, i1, o2, i2, k}, ...original keys}`;
- the individual detail of the folded rows is **lost** (user decision); without a rule, without approval (or other than the automatic mode turned on in the settings) no row is folded;
- **never folded** (EE-13's review class, at row level): every request type other than DB_SQL (policy violation, session/login, exception), a failed or erroneous statement, the DDL/DCL/ADMIN/AUTH/ALERT/UNKNOWN class, a DB_ALERT match, protected DB users (the pattern in the settings), a statement touching a high/critical **sensitive object** (the catalogue `qs_sensitive_objects`; if the list cannot be read nothing is folded).

**Counts.** `event_count` is the product's execution counter (the same meaning as the DB_ACCESS rows of the Guardium archive): grouped counts in reports, "top" lists, Ask a question answers, the dashboards' execution counts (`dash_facts_hourly.execs`, `dash_tuple_hourly.execs`, `dash_object_access.events`) and alarms using `sum(event_count)` count a summary row as N. Record counts (`events`) are stored rows - integrity checks (summary ↔ raw table, cold tier pruning) compare this, it does not change; the events a summary row carries above the record count are kept in the `folded` column (`dash_facts_hourly.folded`, `dash_tuple_hourly.folded/live_folded`) and the dashboards' event volume shows `events + folded`. The "Total N records" of a flat report list is the number of stored rows; a summary row appears in the list as "1 row = N events" (the event_count column). The **Summary rows** tab on the screen shows the summary rows of the last 7 days.

**Crash and redelivery.** The decision is stored on the row (a retry of the same batch writes the same rows and the **same summary ids**: the summary `log_id` is derived from the pattern + partition + the Kafka position of the first folded message). Besides Kafka, summarising with the same rules is also done on the **Event Hub** (partition = integration + Event Hub partition, position = offset) and **Kinesis** (Database Activity Streams and CloudWatch Logs; partition = integration + shard, position = the record's sequence number, `s1`/`s2` in the summary row) paths; the partition ids of these sources are above 2^30 and do not collide with the main topic's partitions. On Kinesis a partition enters recovery when the shard consumer starts or when a record before the last checkpointed record is read. When the process restarts or a partition moves to another worker, a partition that does not continue from the last acknowledged position enters **recovery**: messages at the positions covered by summary rows are skipped (already counted), messages whose own `log_id` is in the table are still written in full (ReplacingMergeTree de-duplicates); recovery ends if the highest-position message matching the rule is not in the table (the previous process did not reach there) or if there is no trace in 3 consecutive batches. No event is counted twice; in the worst case more than N rows in a minute stay in full. Summarising is done only **before writing**; a written row is never rewritten (the cold tier and integrity proof are not affected). If a live Guardium row comes from the archive the next day the archive wins (the summary row is replaced by the archive row it matches; the archive has all events).

**Triggering (Settings).** *Proposal + approval* (default): a sudden burst or the hourly detector opens a proposal, a notification goes out, the decision is given from the UI/mail; the duration (`qs_default_ttl_hours`, default 7 days) and the per-minute limit are chosen. *Automatic*: on a sudden burst QubeSight opens the rule by itself, **timed** (`qs_auto_ttl_minutes`, 60 min) and sends a notification; it closes if the burst is not seen for `qs_quiet_minutes` (10 min) or when the time runs out (the alarm resolves with "condition recovered"). The automatic mode **never touches Guardium**; for a protected user or an incomplete tuple a proposal is still opened.
The review gate of the QubeSight target is the tuple's **scope** (protected user, incomplete tuple: asks for explicit confirmation, not applied with one click from the mail). Violation / failed login / sensitive access / "flags could not be verified" are reasons for a Guardium ignore; since QubeSight does not fold these rows anyway they do not block its target (they appear in the proposal as information).

**Sudden burst detector** (alarm rule `noise-burst`, type `noise_burst`, at most every 50 s): from the raw table over the last full minutes (write time `received_at`; narrowed by the primary key `sql_timestamp ± 15 h`, only low-cardinality columns) `sum(event_count)` per tuple; the average of the last `burst_sustain_minutes` (2) minutes ≥ `burst_min_per_minute` (3000) and the last minute ≥ half of it and ≥ `burst_ratio` (10) times the baseline (dash_tuple_hourly, 7 days, excluding the last 2 hours, executions per active hour / 60) (no ratio on a new tuple). The three most frequent SQL patterns are added to the evidence. It puts no load on the worker.

**Worker cost.** With no rule (and no rule that ended in the last 3 hours) only a time comparison per batch. With a rule, a fingerprint only for rows matching the rule (~1.5 µs, M4) and a map update; the rules are refreshed from PostgreSQL every 20 s, the sensitive object list every 5 min.

**API** (Pipeline gate `policies`; no Guardium licence needed; read admin/analyst/DBA/auditor, write `policies:reinstall`, settings admin only; every write goes to the audit record - `noise_qs_rule_created/extended/ended/expired/auto_ended`, `noise_burst_proposed`):

| Endpoint | Job |
|---|---|
| `GET /api/v1/noise/overview` | settings, available/recommended targets, proposals (+ their targets), Guardium ignores (if any), QubeSight rules (with summary row statistics), detector state |
| `PUT /api/v1/noise/settings` | the shared settings row (partial update; `qs_*`, `burst_*`) |
| `POST /api/v1/noise/proposals/{id}/apply` `{targets, mode, ttl_days, qs_ttl_hours, keep_per_minute, note, acknowledge_review}` | apply the proposal to the target(s) (Guardium first, then QubeSight) |
| `POST /api/v1/noise/proposals/{id}/decline` | keep watching |
| `POST /api/v1/noise/manual` `{tuple, targets, sql_sample, keep_per_minute, qs_ttl_hours, ...}` | manual rule (QubeSight only: directly; if Guardium is also chosen a manual proposal + apply) |
| `GET /api/v1/noise/qs-rules?status=` · `POST .../qs-rules/{id}/end` | QubeSight rules / end |
| `GET /api/v1/noise/summaries?rule_id=&limit=` | recent summary rows |
| `GET /api/v1/noise/token/preview` · `POST /api/v1/noise/token/confirm` `{token, mode, ttl_days, targets}` | the mail link's session approval (target choice) |

**Verification (10 November 2026, TEST lab, synthetic LEEF traffic .128 → Vector .10:5140).** Manual rule (20 per minute): 9447 events sent → 628 rows,
`sum(event_count)` 9447, 20 full rows per minute × pattern, none of the 359 failed + 89 GRANT rows was folded. Sudden burst (~6000 per minute): proposal + alarm
mail (Mailpit) → approval with only the QubeSight target → total 29996 preserved. Automatic mode: ~2 min after the burst the timed rule opened by itself,
the mail went out, when the burst ended the alarm resolved (mail) and the rule closed after 3 min of silence with `burst_over`; 30295 events preserved. When the rule ended the rows
were written in full again (599/599). Lab dashboards: `dash_facts_hourly`/`dash_tuple_hourly` events = raw rows, execs = events + folded = events sent;
the Dashboards user list showed the real event count. Nothing was written to Guardium (CM .7).

**Data.** PostgreSQL `059_noise_qs_summarize.sql`: `qs_noise_rules` (the active rule is unique: tuple + pattern), `guardium_ignore_proposals.targets/qs_rule_id`. ClickHouse: summary rows are in `global_db_activity_logs` (`request_type = 'DB_SQL' AND event_count > 1 AND startsWith(additional_info, '{"qs_summary"')`), `dash_facts_hourly.folded`, `dash_tuple_hourly.folded/live_folded`.

## Data

PostgreSQL (`021_guardium_ignore.sql`, `022_guardium_ignore_hardening.sql`; additions/expansion only): `guardium_ignore_proposals`, `guardium_ignore_tokens` (digest only), `guardium_ignore_rules` (states: `applying`, `active`, `reverted`, `expired`, `revert_failed`, `failed`), `guardium_ignore_settings`. ClickHouse: `dash_tuple_hourly` (TTL 120 days) and its cursor `dash_tuple_wm`.

## Verification status

**Verified on a real Guardium 12.2 lab (CM `192.0.2.7`, collector `collector-demo` `.8`, policy `- Log full details`)** (2026-10-19). Repeated after the independent review's fixes were deployed (installed version 2.0.6):

- **Pre-check**: tuple group creation, adding a member (`+` format), reading back, deleting, group deletion passed; the appliance where the policy is installed was read **live** with `list_installed_policies`; the rule path passed on a non-installed policy (`-Demo`) for both ignore levels (criterion `clientProgramUserServerInstanceGroup`, action, position 1, deletion); no leftovers. Creating a temporary policy with REST with these parameters was not accepted on this CM (that is why the "non-installed policy" path exists).
- **Real apply + undo (from the browser, synthetic tuple `203.0.113.77+qs-smoke+QS_SMOKE_PROBE+%+%`, a TEST-NET address)**: the button on the approval page → the group + member + `IGNORE S-TAP SESSION` rule at position 1 were written to the installed collector policy, the policy was reinstalled on `collector-demo`, seen in the active list; **undone from the UI** (rule deleted, member removed, policy reinstalled) and **live Guardium is exactly the same as the original policy** (rule, criterion, actions, receivers). The same round had earlier also been done through the API. In these rounds ghost rows of the undone rule were seen in the Policies page cache and fixed (above).
- Unit and integration tests (real ClickHouse + PostgreSQL + a real SMTP test server, a stateful fake CM): in the ignore package **105 tests** (unit + real ClickHouse/PostgreSQL/SMTP integration) and lease tests passed: the detector (SQL conditions, exclusion, fresh data, cursor/resume), independence of the summary feed, proposal classification, mail link → preview (changes nothing) → approval (once) → apply, concurrent double click, giving the link back on a transient error, burning it on a permanent error, cancellation after 3 errors, expiry, undo and retry, rate limit (concurrent), permissions, mandatory-session mode, partly failed reinstall, cancellation of the request context, automatic undo of a half-finished apply, policy lock, an ignore action never being created without a criterion, a rule bound to an empty group never being loaded, narrowing of public responses, duration limit, audit records. **25 deliberate faults** (mutations) broke the relevant test; two survived the first round and led to tightening the tests.
- **Independent review (two rounds):** the first round 14 findings (1 high), the second round (hardened code) found no critical/high and reported 2 medium + 10 low; all were fixed or accepted with a reason (details in the evidence file).

**Not verified (honest limit):**

- That the `IGNORE S-TAP SESSION` action actually cuts the traffic of a real S-TAP session: there is no live traffic to match in the lab; that Guardium accepts the action and loads the policy was verified, not the behaviour. The SQL level was tried only in the pre-check (on a non-installed policy); it was not loaded onto a collector.
- The detector working with live traffic: there is no live flow in the lab (all rows are restore archive; the dry run said "0 excessive tuples"). The algorithm was verified with synthetic data in integration tests (a steady heavy tuple is not flagged, a new burst is flagged, a tuple with a violation/protected enters the review class).
- Reinstall on multiple appliances (several collectors) was tried only with a fake CM (rollback on partial failure).
- Delivery of the mail to a real mailbox and opening the link from there: the format and link were verified with a real SMTP test server; no public address was defined in the lab.
- How Guardium evaluates a rule bound to an empty tuple group and whether the `_` character is a wildcard in member matching are unknown: the design **does not depend on** the first (no rule bound to an empty group is left); for the second see the warning in the safety brakes section.
- After a reinstall the policy **content** on the collector is not separately read and compared: only the `reinstall_policy` response and then the installed list are checked (for an appliance not appearing in the list a WARNING record is written, not counted as an error).

## Troubleshooting

| Symptom | Cause / fix |
|---|---|
| No button in the mail | The public address is undefined (setting or `QUBESIGHT_PUBLIC_URL`); the feature is off; the channel is not e-mail; the tuple is "review required" (the reason is written in the mail) |
| "Could not write to Guardium: ... tuple ..." | Run the pre-check: your Guardium version may reject the tuple member format/action name; correct the action name in the settings |
| "the policy is currently being changed ..." (`policy_locked`) | Another operation is changing the same policy; nothing was written, retry from the same link after a few seconds |
| `no_installed_appliance` | The policy does not appear installed on any appliance: sync from Guardium → Policies and verify that the policy is **installed** on a collector; the Pre-check "Appliance where the policy is installed" step also shows this |
| `could not be undone` in the active ignores list | Guardium refused to remove the member/rule or reinstall the policy; the system retries every 5 minutes (`last_error` shows the reason). You can also try **Undo** by hand; a new ignore for that tuple (`revert_pending`) waits until the cleanup finishes |
| The dry run says "the summary is not fresh" | `dash_tuple_hourly` has not been set up yet or is behind (on first start while the past is being filled it takes a few minutes); pending proposals are not closed during this time |
| The policy was reinstalled but the activity continues | `IGNORE S-TAP SESSION` affects only **new** sessions; it continues until open sessions end. For non-S-TAP (UC) traffic try the SQL level |
| The alarm stays open | The tuple is still excessive (the ignore was not applied or its effect has not started); it is proposed again after `grace_hours` |

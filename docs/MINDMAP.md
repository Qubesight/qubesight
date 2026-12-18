# Dashboards → Mindmap: per-person session and query review

Review **when a database user opened a session, when they closed it, and which queries they ran in each session** in a single interactive mind map.
The tab is on the *Dashboards* page (**Dashboards → Mindmap**); it uses the same time window as the Security / Optimisation / Audit dashboards and is subject to the same authorisation rules
(`admin`, `analyst`, `dba`, `auditor`; the account manager does not see it; if the `analytics` capability is off the tab is hidden).

## How to use it

1. **Pick a person.** Users active in the selected window (those who ran the most queries first) are listed as cards; the search box filters by name. You can also open a person's map directly by adding `&user=<name>` to the link.
2. **Timeline** (above the map): the person's sessions are horizontal bars - green *closed*, blue *closed (approximate)*, yellow *no close record*, red *attention* (failed login, violation or high risk). Clicking a bar opens the session in the map.
3. **Map:** the root is the person; there are four branches.
   - **Sessions** → each session (newest first; grows with "more") → operation types (SELECT, UPDATE, DDL ...) → individual queries. Clicking a node opens its detail in the right panel and expands the node; queries are loaded when needed.
   - **Sources:** the IP/host/application they connected from. If you pick a source and choose *Filter by this source* the whole map shows only activity from that source (a removable label appears at the top).
   - **Databases and objects:** the databases they accessed and the tables they used most; can also be filtered by database.
   - **Violations and errors:** the policy violations they triggered and SQL errors; opening a rule lists the related events.
4. The **Search in SQL text** box filters the opened query lists by SQL text. Drag to pan, use the wheel to zoom; nodes can also be navigated with the keyboard (Tab, Enter/Space, left/right arrows).
5. **Right panel:** person summary (sessions, queries, failed queries, violations, failed logins, highest risk, operation type distribution); for a session the open/close/duration/source/database; for a query the **full SQL** (copyable) and details.

## How a session's open and close are found

The source (e.g. Guardium) writes the session's start and end time on every record **without a time zone, in the device's own clock**; the event's own time (`sql_timestamp`) is a real instant (UTC). The two cannot be compared directly. Therefore:

- **Open:** the time of the session's *login (connect) event* if there is one; otherwise the time of the session's first record.
- **Close:** the **difference** between the start and end the source reports is correct regardless of time zone; close = open + this duration. The close does not fall before the last recorded activity.
  If the open was taken from the first record and not from a login event the close is **approximate** (shown with `~`; the error is the difference between the first record and the real connection, usually seconds).
- If the source reported no end (or the end equals the start) it is called **no close record** and the last activity time is shown; the session may still be open or the end record may never have arrived.
- The raw values the source reported are shown in the detail panel as in the "Reported by the device" row (in the device's clock).

Times are shown in the display time zone in *Settings*.

## Limits

- Query and session data is read from the raw event table; the person list comes from the **summary table** the Dashboards use (the summary can be a few minutes behind; the summary's readiness is shown at the top right of the person picker).
- At most 200 sessions are fetched for a person (the default is the first 60, the map grows by 8 at a time); the total count is always shown. Very wide windows ("All time") can take a few seconds for heavy users.
- At most 8 operation types are shown per session in the map; query lists are paged. SQL text is truncated at 4000 characters.
- Records without session information are collected in a "no session information" bucket.
- Service accounts (e.g. monitoring tools) produce many short sessions; use the filters (source/database).

## Audit and privacy

Looking at a person's session and query history is an individual review: the **two per-person endpoints** (`/api/v1/analytics/mindmap/user`, `/events`) write **who looked at whom, in which window and with which filters** to the *Assurance Center → Audit and Integrity* records on every call
(`access` / `mindmap_view_user`, `mindmap_view_events`) (the SQL text is not put in the record). The person list is an ordinary dashboard read and is not recorded separately.
The full SQL text is seen with the same authorisation as the Security dashboard's event details and **as recorded**; masking is not applied in this view (an open item in task UX-03). Because values inside SQL can be sensitive, it is not opened to anyone outside the read roles and every per-person look goes into the audit record.

## API

All are `GET`, `analytics` capability + read roles; the time window is `hours=24|168|720|0` or `from=&to=` (same as the Dashboards).

| Endpoint | Parameters | Returns |
|---|---|---|
| `/api/v1/analytics/mindmap/users` | `q`, `limit` | users active in the window: queries, sessions, failed, violations, last seen (+ the summary's readiness) |
| `/api/v1/analytics/mindmap/user` | `user` (required), `source`, `db`, `limit` | profile, sessions (open/close/duration/source/operation types), sources, databases and objects, violations |
| `/api/v1/analytics/mindmap/events` | `user` (required), `session`, `verb`, `class`, `kind=query\|violation\|connect\|all`, `rule`, `source`, `db`, `q`, `order`, `limit`, `offset` | paged events (full SQL, result, risk, rule, duration) |

## Verification

Handler tests on a real ClickHouse (temporary database): session open/close derivation (when the time zone differs from the device), approximate/no-close cases, verb distribution, source/database/violation branches, filters, paging, isolation between people, window, self-audit record.
On real (development) data: a service account with 6,019 sessions / 33,603 queries in a 30-day window ≈ 1.8 s; on a SQL Server account with login events the open/close came out the same as the local time the device reported (shifted by the UTC offset).
Browser: `ui/scripts/mindmap-browser-smoke.cjs` (person selection, session → operation → query, timeline, keyboard, source filter, SQL search, English, opening by link, no console/API errors); logic: `ui/scripts/mindmap-tree.test.cjs`.

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// API contract of the user mindmap (cmd/control-plane/internal/api/analytics_mindmap.go) and the tree node model.

export interface MmUserRow {
  user: string;
  sessions: number;
  queries: number;
  failed: number;
  violations: number;
  last_seen: string;
}

export interface MmOp {
  verb: string;
  class: string;
  n: number;
}

export interface MmSession {
  id: string;
  /** One life of the id on one server (SQL Server reuses session ids): the node identity. */
  key: string;
  /** The life's first and last record (ms) and server: its events are read within them. */
  events_from?: string;
  events_to?: string;
  events_server?: string;
  opened_at: string;
  closed_at: string | null;
  /** Approximate: the open time comes from the first record, not from the connect event. */
  closed_approx: boolean;
  last_activity: string;
  /** closed: the source reported the session ended; no_end: there is no close record. */
  status: 'closed' | 'no_end';
  duration_s: number;
  login_seen: boolean;
  login_failed: boolean;
  client_ip: string;
  client_host: string;
  program: string;
  database: string;
  /** User of the session (in the database map, sessions can belong to different people). */
  user?: string;
  server_ip: string;
  queries: number;
  execs: number;
  failed: number;
  violations: number;
  max_risk: number;
  ops: MmOp[];
  /** Raw session times as reported by the source (device clock, no time zone). */
  reported_start?: string;
  reported_end?: string;
}

export interface MmSource {
  ip: string;
  host: string;
  program: string;
  sessions: number;
  queries: number;
}

export interface MmDatabase {
  name: string;
  queries: number;
  objects: { name: string; n: number }[];
}

export interface MmViolation {
  kind: 'POLICY_VIOLATION' | 'EXCEPTION' | string;
  label: string;
  policy: string;
  n: number;
  last_at: string;
}

interface MmProfile {
  sessions: number;
  queries: number;
  execs: number;
  failed: number;
  violations: number;
  failed_logins: number;
  max_risk: number;
  first_seen?: string;
  last_seen?: string;
}

/** Person who accesses the database, in the database map. */
export interface MmPerson {
  user: string;
  queries: number;
  sessions: number;
  failed: number;
  violations: number;
  last_seen: string;
}

export type MmSubject = 'user' | 'db';

export interface MmUserData {
  /** Name at the center of the map (person or database). */
  user: string;
  subject?: MmSubject;
  people?: MmPerson[];
  from: string;
  to: string;
  window_hours: number;
  profile: MmProfile;
  sessions: MmSession[];
  sessions_total: number;
  sessions_truncated: boolean;
  /** When set, details (sessions, sources, tables, violation rules) cover only the time after this; totals cover the whole window. */
  detail_since?: string;
  sources: MmSource[];
  databases: MmDatabase[];
  violations: MmViolation[];
  filters: { source: string; db: string; user?: string };
}

export interface MmEvent {
  id: string;
  time: string;
  kind: string;
  verb: string;
  class: string;
  sql: string;
  objects: string;
  database: string;
  ok: boolean;
  error: string;
  risk: number;
  rule: string;
  policy: string;
  severity: string;
  rows: string;
  response_ms: string;
  client_ip: string;
  program: string;
  execs: number;
  session_id: string;
}

export interface MmEventsPage {
  total: number;
  limit: number;
  offset: number;
  events: MmEvent[];
}

// ---- tree ----

export type MmKind = 'user' | 'branch' | 'session' | 'op' | 'query' | 'source' | 'database' | 'object' | 'violation' | 'more';

/** Left-edge color / emphasis of a node. */
type MmTone = 'default' | 'ok' | 'warn' | 'danger' | 'info' | 'muted';

export interface MmNode {
  id: string;
  kind: MmKind;
  label: string;
  sub?: string;
  badge?: string;
  tone: MmTone;
  /** Operation class (op and query nodes), used for the color palette. */
  opClass?: string;
  /** Has children, or loads them on click. */
  expandable: boolean;
  expanded: boolean;
  loading?: boolean;
  children: MmNode[];
}

export interface PlacedNode {
  node: MmNode;
  x: number;
  y: number;
  w: number;
  h: number;
  depth: number;
  parentId: string | null;
}

export interface TreeLayout {
  nodes: PlacedNode[];
  width: number;
  height: number;
}

/** Event-list parameters of one session node: its id, bounded to its own life on its own server. */
export function sessionEventParams(s: MmSession): Record<string, string> {
  return s.events_from && s.events_to
    ? { session: s.id, session_from: s.events_from, session_to: s.events_to, session_server: s.events_server ?? '' }
    : { session: s.id };
}

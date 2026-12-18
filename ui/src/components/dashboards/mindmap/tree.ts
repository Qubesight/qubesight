// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Builds the mindmap tree from API data. Pure function (no React/DOM): visible nodes derive from which branches are open and the
// loaded event pages; the data each node hands to the detail panel is kept in a separate index.
// Type-only imports (no runtime dependencies) so it can be tested directly under Node.

import type { MmDatabase, MmEvent, MmNode, MmOp, MmPerson, MmSession, MmSource, MmUserData, MmViolation } from './types';

type TFunc = (key: string, params?: Record<string, string | number>) => string;

/** Display name of a person: Guardium writes "?" for an empty name, so "?" and empty both show as "(unnamed user)"; queries use the raw name. */
export function mmUserLabel(user: string | null | undefined, t: TFunc): string {
  const u = (user ?? '').trim();
  return u === '' || u === '?' ? t('mindmap.pick.unnamed') : u;
}

export interface TreeFormat {
  t: TFunc;
  /** Short date-time (node label), e.g. "16.10 09:12:03". */
  time: (iso: string) => string;
  /** Time only, e.g. "09:12:03". */
  clock: (iso: string) => string;
  duration: (sec: number) => string;
  num: (n: number) => string;
}

/** Loaded pages of one event list (op/violation node). */
export interface EventCache {
  events: MmEvent[];
  total: number;
  loading: boolean;
  error?: string;
}

export type Payload =
  | { t: 'user' }
  | { t: 'branch'; branch: string }
  | { t: 'session'; s: MmSession }
  | { t: 'op'; s: MmSession; op: MmOp }
  | { t: 'query'; e: MmEvent; s?: MmSession }
  | { t: 'source'; src: MmSource }
  | { t: 'database'; db: MmDatabase }
  | { t: 'object'; db: MmDatabase; obj: { name: string; n: number } }
  | { t: 'violation'; v: MmViolation }
  | { t: 'person'; p: MmPerson }
  /** Violations and errors of a session (under the session node, next to the operation types). */
  | { t: 'sessviol'; s: MmSession }
  | { t: 'more'; of: string };

interface TreeInput {
  data: MmUserData;
  /** Open nodes (id -> open). Default: root and the sessions branch are open. */
  expanded: Record<string, boolean>;
  /** op/violation node id -> loaded events. */
  events: Record<string, EventCache>;
  /** Number of sessions shown (grows with "show more"). */
  sessionsShown: number;
  fmt: TreeFormat;
}

interface BuiltTree {
  root: MmNode;
  index: Map<string, Payload>;
}

export const SESSIONS_PAGE = 8;
export const QUERIES_PAGE = 15;

export const nodeIds = {
  user: 'user',
  branch: (b: string) => `b:${b}`,
  session: (id: string) => `s:${id}`,
  op: (sid: string, verb: string) => `o:${sid}\u0001${verb}`,
  query: (id: string) => `q:${id}`,
  more: (of: string) => `m:${of}`,
  source: (ip: string) => `src:${ip}`,
  database: (name: string) => `db:${name}`,
  object: (db: string, name: string) => `obj:${db}\u0001${name}`,
  violation: (kind: string, label: string) => `v:${kind}\u0001${label}`,
  person: (user: string) => `p:${user}`,
  sessViol: (sid: string) => `sv:${sid}`,
};

function clipOne(s: string, n: number): string {
  const one = s.replace(/\s+/g, ' ').trim();
  return one.length > n ? one.slice(0, n - 1) + '…' : one;
}

/** Default open state of a node: root and the "sessions" branch are open, everything else is closed. */
export function isExpanded(id: string, expanded: Record<string, boolean>): boolean {
  if (id in expanded) return expanded[id];
  return id === nodeIds.user || id === nodeIds.branch('sessions');
}

export function sessionTone(s: MmSession): MmNode['tone'] {
  if (s.login_failed || s.violations > 0 || s.max_risk >= 70) return 'danger';
  if (s.status === 'no_end') return 'warn';
  return s.closed_approx ? 'info' : 'ok';
}

function sessionLabel(s: MmSession, fmt: TreeFormat, withUser: boolean): { label: string; sub: string } {
  const { t } = fmt;
  const opened = fmt.time(s.opened_at);
  const label = s.closed_at ? `${opened} → ${fmt.clock(s.closed_at)}${s.closed_approx ? ' ~' : ''}` : `${opened} → ${t('mindmap.session.noEndShort')}`;
  const parts: string[] = [];
  if (withUser) parts.push(mmUserLabel(s.user, t));
  if (s.id === '') parts.push(t('mindmap.session.noSessionId'));
  parts.push(s.closed_at ? fmt.duration(s.duration_s) : t('mindmap.session.activeFor', { d: fmt.duration(s.duration_s) }));
  parts.push(t('mindmap.session.queriesShort', { n: fmt.num(s.queries) }));
  const where = s.client_host || s.client_ip;
  if (where) parts.push(where);
  if (s.login_failed) parts.unshift(t('mindmap.session.loginFailedShort'));
  return { label, sub: parts.join(', ') };
}

function queryNode(e: MmEvent, fmt: TreeFormat): MmNode {
  return {
    id: nodeIds.query(e.id), kind: 'query', label: clipOne(e.sql || e.error || e.rule || e.verb, 60),
    sub: `${fmt.clock(e.time)} ${e.verb}${e.ok ? '' : ', ' + fmt.t('mindmap.event.failedShort')}`,
    tone: e.ok ? 'default' : 'danger', opClass: e.class, expandable: false, expanded: false, children: [],
  };
}

export function buildTree(input: TreeInput): BuiltTree {
  const { data, expanded, events, fmt } = input;
  const { t } = fmt;
  // Database map: the database is the center; sessions carry their person, there is a "people" branch, and the single database's objects replace the databases branch.
  const isDb = data.subject === 'db';
  const index = new Map<string, Payload>();
  const put = (n: MmNode, p: Payload): MmNode => { index.set(n.id, p); return n; };
  const exp = (id: string) => isExpanded(id, expanded);

  // ---- sessions ----
  const shown = data.sessions.slice(0, input.sessionsShown);
  const sessionNodes: MmNode[] = shown.map((s) => {
    const sid = nodeIds.session(s.key);
    const { label, sub } = sessionLabel(s, fmt, isDb);
    const opNodes: MmNode[] = s.ops.map((op) => {
      const oid = nodeIds.op(s.key, op.verb);
      const cache = events[oid];
      const open = exp(oid);
      const kids: MmNode[] = (cache?.events || []).map((e) => put(queryNode(e, fmt), { t: 'query', e, s }));
      if (cache && cache.total > cache.events.length) {
        kids.push(put({
          id: nodeIds.more(oid), kind: 'more', label: t('mindmap.more', { n: fmt.num(cache.total - cache.events.length) }), tone: 'muted',
          expandable: false, expanded: false, loading: cache.loading, children: [],
        }, { t: 'more', of: oid }));
      }
      return put({
        id: oid, kind: 'op', label: op.verb || t('mindmap.noVerb'), badge: `×${fmt.num(op.n)}`, tone: 'default', opClass: op.class,
        expandable: true, expanded: open, loading: !!cache?.loading && (cache?.events.length ?? 0) === 0, children: kids,
      }, { t: 'op', s, op });
    });
    // Session violations get their own node next to the operation types; the count alone in the session label had no branch to open.
    if (s.violations > 0) {
      const vid = nodeIds.sessViol(s.key);
      const cache = events[vid];
      const kids: MmNode[] = (cache?.events || []).map((e) => put(queryNode(e, fmt), { t: 'query', e, s }));
      if (cache && cache.total > cache.events.length) {
        kids.push(put({
          id: nodeIds.more(vid), kind: 'more', label: t('mindmap.more', { n: fmt.num(cache.total - cache.events.length) }), tone: 'muted',
          expandable: false, expanded: false, loading: cache.loading, children: [],
        }, { t: 'more', of: vid }));
      }
      opNodes.push(put({
        id: vid, kind: 'violation', label: t('mindmap.session.violationsNode'), badge: `×${fmt.num(s.violations)}`, tone: 'danger',
        expandable: true, expanded: exp(vid), loading: !!cache?.loading && (cache?.events.length ?? 0) === 0, children: kids,
      }, { t: 'sessviol', s }));
    }
    return put({
      id: sid, kind: 'session', label, sub, tone: sessionTone(s), expandable: opNodes.length > 0, expanded: exp(sid), children: opNodes,
    }, { t: 'session', s });
  });
  if (data.sessions.length > shown.length) {
    sessionNodes.push(put({
      id: nodeIds.more('sessions'), kind: 'more', tone: 'muted', expandable: false, expanded: false, children: [],
      label: t('mindmap.moreSessions', { n: fmt.num(Math.min(SESSIONS_PAGE, data.sessions.length - shown.length)), rest: fmt.num(data.sessions.length - shown.length) }),
    }, { t: 'more', of: 'sessions' }));
  }
  const sessionsBranch = put({
    id: nodeIds.branch('sessions'), kind: 'branch', label: t('mindmap.branch.sessions'), badge: fmt.num(data.sessions_total), tone: 'default',
    expandable: sessionNodes.length > 0, expanded: exp(nodeIds.branch('sessions')), children: sessionNodes,
  }, { t: 'branch', branch: 'sessions' });

  // ---- sources ----
  const sourceNodes = data.sources.map((src) => put({
    id: nodeIds.source(src.ip), kind: 'source', label: src.host ? `${src.host} (${src.ip})` : src.ip,
    sub: [src.program, t('mindmap.source.counts', { s: fmt.num(src.sessions), q: fmt.num(src.queries) })].filter(Boolean).join(', '),
    tone: 'info', expandable: false, expanded: false, children: [],
  }, { t: 'source', src }));
  const sourcesBranch = put({
    id: nodeIds.branch('sources'), kind: 'branch', label: t('mindmap.branch.sources'), badge: fmt.num(data.sources.length), tone: 'default',
    expandable: sourceNodes.length > 0, expanded: exp(nodeIds.branch('sources')), children: sourceNodes,
  }, { t: 'branch', branch: 'sources' });

  // ---- databases and objects ----
  const dbNodes = data.databases.map((db) => {
    const did = nodeIds.database(db.name);
    const objs = db.objects.map((obj) => put({
      id: nodeIds.object(db.name, obj.name), kind: 'object', label: obj.name, badge: fmt.num(obj.n), tone: 'muted', expandable: false, expanded: false, children: [],
    }, { t: 'object', db, obj }));
    return put({
      id: did, kind: 'database', label: db.name, sub: t('mindmap.db.queries', { n: fmt.num(db.queries) }), tone: 'info',
      expandable: objs.length > 0, expanded: exp(did), children: objs,
    }, { t: 'database', db });
  });
  const dbBranch = isDb
    ? (() => {
        const db = data.databases[0];
        const objs = (db?.objects || []).map((obj) => put({
          id: nodeIds.object(db.name, obj.name), kind: 'object', label: obj.name, badge: fmt.num(obj.n), tone: 'muted', expandable: false, expanded: false, children: [],
        }, { t: 'object', db, obj }));
        return put({
          id: nodeIds.branch('objects'), kind: 'branch', label: t('mindmap.branch.objects'), badge: fmt.num(objs.length), tone: 'default',
          expandable: objs.length > 0, expanded: exp(nodeIds.branch('objects')), children: objs,
        }, { t: 'branch', branch: 'objects' });
      })()
    : put({
        id: nodeIds.branch('databases'), kind: 'branch', label: t('mindmap.branch.databases'), badge: fmt.num(data.databases.length), tone: 'default',
        expandable: dbNodes.length > 0, expanded: exp(nodeIds.branch('databases')), children: dbNodes,
      }, { t: 'branch', branch: 'databases' });

  // ---- people (database map only) ----
  const personNodes = (data.people || []).map((pp) => put({
    id: nodeIds.person(pp.user), kind: 'source', label: mmUserLabel(pp.user, t),
    sub: t('mindmap.person.counts', { s: fmt.num(pp.sessions), q: fmt.num(pp.queries) }),
    tone: pp.violations > 0 ? 'danger' : pp.failed > 0 ? 'warn' : 'info', expandable: false, expanded: false, children: [],
  }, { t: 'person', p: pp }));
  const peopleBranch = put({
    id: nodeIds.branch('people'), kind: 'branch', label: t('mindmap.branch.people'), badge: fmt.num(personNodes.length), tone: 'default',
    expandable: personNodes.length > 0, expanded: exp(nodeIds.branch('people')), children: personNodes,
  }, { t: 'branch', branch: 'people' });

  // ---- violations and errors ----
  const violNodes = data.violations.map((v) => {
    const vid = nodeIds.violation(v.kind, v.label);
    const cache = events[vid];
    const kids: MmNode[] = (cache?.events || []).map((e) => put(queryNode(e, fmt), { t: 'query', e }));
    if (cache && cache.total > cache.events.length) {
      kids.push(put({
        id: nodeIds.more(vid), kind: 'more', label: t('mindmap.more', { n: fmt.num(cache.total - cache.events.length) }), tone: 'muted',
        expandable: false, expanded: false, loading: cache.loading, children: [],
      }, { t: 'more', of: vid }));
    }
    return put({
      id: vid, kind: 'violation', label: v.label, sub: `${v.kind === 'POLICY_VIOLATION' ? t('mindmap.violation.policy') : t('mindmap.violation.exception')}, ${t('mindmap.violation.last', { t: fmt.time(v.last_at) })}`,
      badge: `×${fmt.num(v.n)}`, tone: v.kind === 'POLICY_VIOLATION' ? 'danger' : 'warn',
      expandable: true, expanded: exp(vid), loading: !!cache?.loading && (cache?.events.length ?? 0) === 0, children: kids,
    }, { t: 'violation', v });
  });
  const violBranch = put({
    id: nodeIds.branch('violations'), kind: 'branch', label: t('mindmap.branch.violations'), badge: fmt.num(data.violations.reduce((n, v) => n + v.n, 0)),
    tone: data.violations.length ? 'danger' : 'default', expandable: violNodes.length > 0, expanded: exp(nodeIds.branch('violations')), children: violNodes,
  }, { t: 'branch', branch: 'violations' });

  const p = data.profile;
  const root = put({
    id: nodeIds.user, kind: 'user', label: isDb ? data.user : mmUserLabel(data.user, t),
    sub: t(isDb ? 'mindmap.root.dbSub' : 'mindmap.root.sub', { s: fmt.num(p.sessions), q: fmt.num(p.queries) }), tone: 'default',
    expandable: true, expanded: exp(nodeIds.user), children: isDb ? [sessionsBranch, peopleBranch, sourcesBranch, dbBranch, violBranch] : [sessionsBranch, sourcesBranch, dbBranch, violBranch],
  }, { t: 'user' });
  return { root, index };
}

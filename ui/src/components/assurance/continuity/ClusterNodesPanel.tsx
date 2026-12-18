// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useRef, useState } from 'react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { versionLine, runningDiffers } from './ClusterMap';
import { normalizeVersion } from './versionCompare';
import { pickVersions } from './clusterMapSources';
import { reachReason, type NodeReach } from './types';
import { Skeleton, SkeletonTable } from '@/components/ui/Skeleton';
import InfoHint from '@/components/ui/InfoHint';
import { Card, CardHeader } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import MetaList from '@/components/ui/MetaList';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import { Btn, CodeBlock, ErrorBox, Field, Modal, Select, Spinner, StatusIcon, TextInput, apiCall, fmtAgo, fmtTime, useApi, type Status } from '../shared';

interface Check { key: string; status: 'pass' | 'warn' | 'fail'; tr: string; en: string }
interface JobStep { key: string; tr: string; en: string; state: 'pending' | 'running' | 'done' | 'failed' | 'skipped'; detail?: string; detail_en?: string; at?: string }
interface Job { kind: 'join' | 'detach' | 'update' | 'init'; state: 'running' | 'succeeded' | 'failed' | 'interrupted'; by: string; started_at: string; finished_at?: string; error?: string; error_en?: string; steps: JobStep[] }
interface Node {
  id: number;
  name: string;
  address: string;
  ssh_port: number;
  ssh_user: string;
  host_key_fp: string;
  role: 'full' | 'witness';
  status: string;
  checks: Check[];
  preflight: '' | 'pass' | 'warn' | 'fail';
  last_error?: string;
  created_by: string;
  created_at: string;
  checked_at?: string;
  membership: '' | 'member' | 'detached';
  job?: Job;
  /** Earlier jobs, newest first (an interrupted or failed job stays visible after the next one starts). */
  job_history?: Job[];
}
interface SpecInfo { configured: boolean; vip?: { address: string; prefix: number; check_port: number } | null; ingest?: { provider: string; address: string } | null; version?: string; etcd?: boolean; source_node?: string; archive_node?: string; archive?: { node: string; endpoint: string; free_gb?: number; need_gb?: number; months?: number; disk_path?: string }; lost?: { name: string; address: string; role: string }[] }
interface NodesResp { nodes: Node[]; identity?: { fingerprint: string; public_key: string }; spec?: SpecInfo; install_vip?: { address: string; prefix: number }; this_host?: string; self_node?: { id: number; name: string; address: string }; pending_joins?: number[]; voters?: number; min_voters?: number; rejoin_kit?: RejoinKitState }
interface VipCheck { address: string; prefix: number; iface: string; subnet: string; free: boolean; current: boolean; message: string }

// Command that prints the host key fingerprint on the server's console (a command, not translated).
const hostKeyCommand = (keyType: string) =>
  ['ssh-keygen', '-lf', `/etc/ssh/ssh_host_${keyType === 'ssh-ed25519' ? 'ed25519' : keyType.startsWith('ecdsa') ? 'ecdsa' : 'rsa'}_key.pub`].join(' ');
// Command that adds the product's public key on the server by hand (a command, not translated).
const authorizeCommand = (pub: string) => ['umask 077; mkdir -p ~/.ssh; echo', `'${pub}'`, '>> ~/.ssh/authorized_keys'].join(' ');

type JobKind = 'join' | 'detach' | 'update' | 'init';

// Preflight summary: pass | warn | fail. Older records store the install's own server as "ok"; an unknown value becomes "none" so a raw
// dictionary key never reaches the screen.
const pfState = (s?: string): 'pass' | 'warn' | 'fail' | 'none' => (s === 'ok' ? 'pass' : s === 'pass' || s === 'warn' || s === 'fail' ? s : 'none');
const tone = (s: string): 'success' | 'warning' | 'danger' | 'neutral' => {
  const p = pfState(s);
  return p === 'pass' ? 'success' : p === 'warn' ? 'warning' : p === 'fail' ? 'danger' : 'neutral';
};
const stepStatus = (s: JobStep['state']): Status => (s === 'done' ? 'pass' : s === 'failed' ? 'fail' : s === 'running' ? 'warn' : 'info');

function ChecksList({ checks }: { checks: Check[] }) {
  const { locale } = useI18n();
  return (
    <ul className="divide-y divide-border">
      {checks.map((c) => (
        <li key={c.key} className="py-1.5 flex gap-2 text-xs">
          <StatusIcon status={c.status as Status} className="w-4 h-4 mt-px shrink-0" />
          <span>{locale === 'en' ? c.en : c.tr}</span>
        </li>
      ))}
    </ul>
  );
}

function JobView({ job }: { job: Job }) {
  const { t, locale } = useI18n();
  return (
    <div className="space-y-2" data-testid="cluster-job">
      <div className="flex items-center gap-2 text-xs">
        <span className="font-semibold">{t(`assurance.continuity.nodes.job_${job.kind}`)}</span>
        <StatusBadge tone={job.state === 'succeeded' ? 'ok' : job.state === 'failed' ? 'danger' : job.state === 'interrupted' ? 'warn' : 'running'} label={t(`assurance.continuity.nodes.jobState_${job.state}`)} />
        {/* Jobs the product starts itself (restore, automatic update) are recorded with the owner "sistem" (older records: "system"). */}
        <span className="text-muted">{job.by === 'sistem' || job.by === 'system' ? t('assurance.continuity.nodes.jobBySystem') : job.by}</span>
        <span className="text-muted tabular-nums">{fmtTime(job.started_at)}</span>
      </div>
      <ul className="divide-y divide-border">
        {job.steps.map((s) => (
          <li key={s.key} className="py-1.5 flex gap-2 text-xs">
            <StatusIcon status={stepStatus(s.state)} className="w-4 h-4 mt-px shrink-0" />
            <div className="min-w-0">
              <p className={s.state === 'pending' || s.state === 'skipped' ? 'text-muted' : ''}>{locale === 'en' ? s.en : s.tr}{s.state === 'skipped' ? ` — ${t('assurance.continuity.nodes.skipped')}` : ''}</p>
              {s.detail && <p className={`text-xs break-words ${s.state === 'failed' ? 'text-danger' : 'text-muted'}`}>{(locale === 'en' && s.detail_en) || s.detail}</p>}
            </div>
          </li>
        ))}
      </ul>
      {job.error && <Notice tone="danger" size="xs">{(locale === 'en' && job.error_en) || job.error}</Notice>}
    </div>
  );
}

/** A node's earlier jobs: each one with its steps once expanded. */
function JobHistory({ jobs }: { jobs: Job[] }) {
  const { t } = useI18n();
  if (!jobs.length) return null;
  return (
    <details className="text-xs" data-testid="cluster-job-history">
      <summary className="cursor-pointer text-muted">{t('assurance.continuity.nodes.jobHistory', { n: jobs.length })}</summary>
      <div className="mt-2 space-y-3 pl-2 border-l border-border">
        {jobs.map((j, i) => <JobView key={`${j.started_at}-${i}`} job={j} />)}
      </div>
    </details>
  );
}

/** Answer of a join job: without a cluster this server becomes the first node first (kind "init"); the chosen node joins when that ends. */
interface JobStartResp { kind?: JobKind; init_node?: string; init_node_id?: number; then_join?: string }

function ConfirmJobModal({ node, kind, askVip, defaultVip, firstNode, need = 0, candidates = [], initialAlso = [], onClose }: {
  node: Node; kind: JobKind; askVip?: boolean; defaultVip?: { address: string; prefix: number }; firstNode?: string;
  /** A cluster needs at least three votes: servers still to pick with this join, the candidates and the ones picked in advance. */
  need?: number; candidates?: Node[]; initialAlso?: number[]; onClose: (started: boolean, resp?: JobStartResp) => void;
}) {
  // Cluster job confirmed with the admin password (init / join / update / detach).
  const { t } = useI18n();
  const [also, setAlso] = useState<number[]>(initialAlso);
  const [pw, setPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  // A virtual IP given at install time (the single server already answers on it) is reused for the cluster.
  const [vip, setVip] = useState({ address: defaultVip?.address || '', prefix: String(defaultVip?.prefix || 24) });
  // 2.0.140: a witness joining a cluster whose archive is product-managed can take the archive over ("Place the archive on this node", ticked by default;
  // never offered when the archive is on an external S3). The move is the last join step; its failure does not fail the join.
  const archiveReco = useApi<{ recommendation?: { local?: boolean } }>(kind === 'join' ? '/api/v1/assurance/cluster/archive/move' : null);
  const hasWitness = node.role === 'witness' || also.some((id) => candidates.find((c) => c.id === id)?.role === 'witness');
  const offerArchive = kind === 'join' && hasWitness && !!archiveReco.data?.recommendation?.local;
  const [placeArchive, setPlaceArchive] = useState(true);
  const go = async () => {
    setBusy(true);
    setErr('');
    const body: Record<string, unknown> = { admin_password: pw };
    if (also.length) body.also_node_ids = also;
    if (offerArchive && placeArchive) body.place_archive = true;
    if (askVip && vip.address.trim()) Object.assign(body, { vip_address: vip.address.trim(), vip_prefix: Number(vip.prefix) || 24 });
    const r = await apiCall('POST', `/api/v1/assurance/cluster/nodes/${node.id}/${kind}`, body, 60000);
    setPw('');
    setBusy(false);
    if (!r.ok) return setErr(r.error);
    onClose(true, (r.data || {}) as JobStartResp);
  };
  return (
    <Modal
      open
      onClose={() => onClose(false)}
      title={t(`assurance.continuity.nodes.${kind}Title`, { name: node.name })}
      footer={
        <>
          <Btn onClick={() => onClose(false)}>{t('assurance.common.cancel')}</Btn>
          <Btn variant={kind === 'detach' ? 'danger' : 'primary'} onClick={go} loading={busy} disabled={pw === '' || also.length < need} testId={`cluster-${kind}-confirm`}>
            {t(`assurance.continuity.nodes.${kind}`)}
          </Btn>
        </>
      }
    >
      {offerArchive && (
        <div className="space-y-1.5 rounded-md border border-border p-3 text-xs" data-testid="cluster-join-archive">
          <p data-keep-visible>{t('archiveMove.witnessBothSentence')}</p>
          <label className="flex items-center gap-2 font-medium"><input type="checkbox" checked={placeArchive} onChange={(e) => setPlaceArchive(e.target.checked)} data-testid="cluster-place-archive" />{t('archiveMove.placeArchive')}</label>
        </div>
      )}
      {kind === 'join' && firstNode && <p className="text-xs" data-testid="cluster-join-first" data-keep-visible>{t('assurance.continuity.nodes.joinFirstHint', { first: firstNode, name: node.name })}</p>}
      {kind === 'join' && need > 0 && (
        <div className="border border-border rounded-lg p-3 space-y-2" data-testid="cluster-join-also">
          <p className="text-xs font-semibold">{t('assurance.continuity.nodes.alsoTitle')} <InfoHint text={t('assurance.continuity.nodes.alsoHint', { n: need })} /></p>
          {candidates.length === 0 ? (
            <Notice tone="danger" size="xs">{t('assurance.continuity.nodes.alsoNone')}</Notice>
          ) : (
            <ul className="space-y-1">
              {candidates.map((c) => (
                <li key={c.id}>
                  <label className="flex items-center gap-2 text-xs">
                    <input
                      type="checkbox"
                      checked={also.includes(c.id)}
                      onChange={(e) => setAlso(e.target.checked ? [...also, c.id] : also.filter((x) => x !== c.id))}
                      data-testid={`cluster-join-also-${c.name}`}
                    />
                    <span>{c.name} ({c.address}) — {t(`assurance.continuity.nodes.role_${c.role}`)}</span>
                  </label>
                </li>
              ))}
            </ul>
          )}
        </div>
      )}
      <p className="text-xs text-muted" data-keep-visible>{t(`assurance.continuity.nodes.${kind}Hint`, { name: node.name, addr: node.address })}</p>
      {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
      {askVip && (
        <div className="border border-border rounded-lg p-3 space-y-2">
          <p className="text-xs font-semibold">{t('assurance.continuity.vip.title')} <InfoHint text={t('assurance.continuity.vip.firstJoinHint')} /></p>
          <div className="grid grid-cols-3 gap-2">
            <div className="col-span-2"><Field label={t('assurance.continuity.vip.address')}><TextInput value={vip.address} onChange={(e) => setVip({ ...vip, address: e.target.value })} placeholder="192.0.2.200" data-testid="cluster-join-vip" /></Field></div>
            <Field label={t('assurance.continuity.vip.prefix')}><TextInput value={vip.prefix} onChange={(e) => setVip({ ...vip, prefix: e.target.value })} inputMode="numeric" /></Field>
          </div>
        </div>
      )}
      <Field label={t('assurance.continuity.nodes.adminPassword')} hint={t('assurance.continuity.nodes.adminPasswordHint')}>
        <TextInput type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} data-testid="cluster-admin-password" />
      </Field>
    </Modal>
  );
}

/** The outstanding rejoin kit of the cluster (one at a time): who issued it, until when, and whether it was revoked. */
interface RejoinKitState { node: string; token_id: string; issued_by: string; issued_at: string; expires_at: string; revoked: boolean; revoked_by?: string }
interface KitResp { node: string; address: string; expires_at: string; token_id: string; filename: string; kit_b64: string; passphrase: string; command: string }

/** 2.0.140: re-create a lost installer-script node from the live cluster (no backup passphrase): a one-time, 2-hour kit file plus its passphrase. */
function RejoinKitModal({ node, onClose }: { node: Node; onClose: () => void }) {
  const { t } = useI18n();
  const toast = useToast();
  const [pw, setPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [kit, setKit] = useState<KitResp | null>(null);
  const issue = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall('POST', `/api/v1/assurance/cluster/nodes/${node.id}/rejoin-kit`, { admin_password: pw }, 60000);
    setPw('');
    setBusy(false);
    if (!r.ok) return setErr(r.error);
    setKit(r.data as KitResp);
  };
  const download = () => {
    if (!kit) return;
    const bytes = Uint8Array.from(atob(kit.kit_b64), (c) => c.charCodeAt(0));
    const url = URL.createObjectURL(new Blob([bytes], { type: 'application/octet-stream' }));
    const a = document.createElement('a');
    a.href = url;
    a.download = kit.filename;
    a.click();
    setTimeout(() => URL.revokeObjectURL(url), 1000);
  };
  const command = kit ? kit.command.replace('<passphrase>', kit.passphrase) : '';
  return (
    <Modal
      open
      onClose={onClose}
      title={t('assurance.continuity.nodes.kitTitle', { name: node.name })}
      footer={kit ? (
        <>
          <Btn onClick={download} testId="cluster-kit-download">{t('assurance.continuity.nodes.kitDownload')}</Btn>
          <Btn variant="primary" onClick={onClose} testId="cluster-kit-close">{t('assurance.common.close')}</Btn>
        </>
      ) : (
        <>
          <Btn onClick={onClose}>{t('assurance.common.cancel')}</Btn>
          <Btn variant="primary" onClick={issue} loading={busy} disabled={pw === ''} testId="cluster-kit-confirm">{t('assurance.continuity.nodes.kitIssue')}</Btn>
        </>
      )}
    >
      {!kit && <p className="text-xs text-muted" data-keep-visible>{t('assurance.continuity.nodes.kitHint', { name: node.name, addr: node.address })}</p>}
      {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
      {!kit && (
        <Field label={t('assurance.continuity.nodes.adminPassword')} hint={t('assurance.continuity.nodes.adminPasswordHint')}>
          <TextInput type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} data-testid="cluster-kit-password" />
        </Field>
      )}
      {kit && (
        <div className="space-y-2" data-testid="cluster-kit-result">
          <Notice tone="warning" size="xs">{t('assurance.continuity.nodes.kitOnce', { until: fmtTime(kit.expires_at) })}</Notice>
          <Field label={t('assurance.continuity.nodes.kitPassphrase')}>
            <div className="flex items-center gap-2">
              <code className="font-mono text-xs break-all" data-testid="cluster-kit-passphrase">{kit.passphrase}</code>
              <Btn onClick={() => { void navigator.clipboard?.writeText(kit.passphrase); toast(t('assurance.continuity.nodes.kitCopied'), 'success'); }}>{t('assurance.continuity.nodes.kitCopy')}</Btn>
            </div>
          </Field>
          <p className="text-xs font-semibold">{t('assurance.continuity.nodes.kitCommand')} <InfoHint text={t('assurance.continuity.nodes.kitCommandHint', { name: node.name, addr: node.address })} /></p>
          <CodeBlock>{command}</CodeBlock>
        </div>
      )}
    </Modal>
  );
}

/** Servers added to the cluster and the "Add cluster node" wizard (Enterprise: ha_cluster). */
export default function ClusterNodesPanel({ canEdit }: { canEdit: boolean }) {
  const { t, locale } = useI18n();
  const toast = useToast();
  const { data, loading, error, reload } = useApi<NodesResp>('/api/v1/assurance/cluster/nodes');
  // Versions and reachability come from the (cached) cluster map, refreshed quietly every 30 s; the previous result stays in place until
  // the refresh ends, so rows do not flicker. Without a cluster definition (spec) the map endpoint answers 404: it is not called then.
  const map = useApi<{ version?: string; nodes: { name: string; address: string; role?: string; error?: string; versions?: Record<string, string>; outdated?: string[]; reach?: NodeReach }[] }>(data?.spec ? '/api/v1/assurance/cluster/map' : null, 30000);
  const nodeMap = (n: Node) => map.data?.nodes.find((m) => m.address === n.address || m.name === n.name);
  // The live map needs 7-11 s (every node is read over SSH). The server keeps the last map it built (also from its background observer): that one answers at
  // once and fills the version column until the live read arrives (lab F4: the column stayed empty about 7 s after opening the tab).
  const cachedMap = useApi<{ checked_at?: string; nodes: { name: string; address: string; versions?: Record<string, string> }[] }>(data?.spec ? '/api/v1/assurance/cluster/map?cached=1' : null);
  // Last version read that worked, per node: a refresh whose container list timed out for one node (cold SSH read) must not blank that node's version
  // (a dash for up to 30 s, lab round 8); the last good value stays, marked as last known, until the next good read.
  const lastVersions = useRef<Record<string, Record<string, string>>>({});
  // Reachability only means something for a member (the map shows the nodes of the cluster definition); during a job components restart on purpose.
  const reachOf = (n: Node): NodeReach | undefined => (n.membership === 'member' && n.job?.state !== 'running' ? nodeMap(n)?.reach : undefined);
  const lastSeen = (r: NodeReach) => (r.last_seen ? t('assurance.continuity.nodes.lastSeen', { at: fmtTime(r.last_seen), ago: fmtAgo(r.last_seen) }) : t('assurance.continuity.nodes.lastSeenNone'));
  // When a started job ends, say the result out loud (jobs can finish within seconds and the detail is in a dialog).
  const [watch, setWatch] = useState<{ id: number; since: number } | null>(null);
  const [wizard, setWizard] = useState(false);
  const [busy, setBusy] = useState<number | null>(null);
  const [rowErr, setRowErr] = useState('');
  const [del, setDel] = useState<Node | null>(null);
  const [revoke, setRevoke] = useState(true);
  const [open, setOpen] = useState<number | null>(null);
  const [confirm, setConfirm] = useState<{ node: Node; kind: JobKind; also?: number[] } | null>(null);
  const [kitFor, setKitFor] = useState<Node | null>(null);
  const [kitRevoke, setKitRevoke] = useState<Node | null>(null);
  const running = !!data?.nodes.some((n) => n.job?.state === 'running');
  // A cluster is formed with at least three votes: when the members plus enrolled servers waiting to join are short of that, the wizard
  // asks for the missing servers in the same dialog.
  const minVoters = data?.min_voters || 3;
  const voters = data?.voters || 1;
  const waiting = (data?.nodes || []).filter((x) => x.membership !== 'member' && x.id !== data?.self_node?.id && x.preflight !== 'fail').length;
  const wizardNeed = voters >= minVoters ? 1 : Math.max(1, minVoters - voters - waiting);
  const members = (data?.nodes || []).filter((x) => x.membership === 'member').length;
  // Version comparison from the cluster map: does the node run an application service with a different version than the definition.
  const nodeOutdated = (n: Node) => ((map.data?.nodes || []).find((x) => x.name === n.name || x.address === n.address)?.outdated || []).length > 0;

  // While a job runs (or the result of a just-started job is awaited) refresh the steps every 3 seconds.
  useEffect(() => {
    if (!running && !watch) return;
    const id = window.setInterval(() => void reload(), 3000);
    return () => window.clearInterval(id);
  }, [running, watch, reload]);
  useEffect(() => {
    if (!watch || !data) return;
    const n = data.nodes.find((x) => x.id === watch.id);
    const job = n?.job;
    if (!n || !job || job.state === 'running' || new Date(job.started_at).getTime() < watch.since - 5000) return;
    const loc = (st: JobStep) => (locale === 'en' ? st.detail_en || st.detail || st.en : st.detail || st.tr);
    const last = [...job.steps].reverse().find((st) => st.state === 'done' && st.key === 'compare') || [...job.steps].reverse().find((st) => st.state === 'done');
    if (job.state === 'succeeded') toast(t(`assurance.continuity.nodes.jobDone_${job.kind}`, { name: n.name, detail: last ? loc(last) : '' }), 'success');
    else toast(t('assurance.continuity.nodes.jobFailed', { name: n.name, err: (locale === 'en' && job.error_en) || job.error || '' }), 'error');
    setWatch(null);
    void map.reload();
  }, [watch, data, locale, t, toast, map]);

  const preflight = async (n: Node) => {
    setBusy(n.id);
    setRowErr('');
    const r = await apiCall('POST', `/api/v1/assurance/cluster/nodes/${n.id}/preflight`, undefined, 90000);
    setBusy(null);
    if (!r.ok) setRowErr(r.error);
    void reload();
  };
  const remove = async () => {
    if (!del) return;
    setBusy(del.id);
    const r = await apiCall<{ key_revoked?: boolean; revoke_error?: string }>('DELETE', `/api/v1/assurance/cluster/nodes/${del.id}${revoke ? '?revoke=1' : ''}`);
    setBusy(null);
    setDel(null);
    if (!r.ok) setRowErr(r.error);
    else if (revoke && r.data && !r.data.key_revoked) setRowErr(t('assurance.continuity.nodes.revokeFailed', { err: r.data.revoke_error || '' }));
    else toast(t('assurance.continuity.nodes.removedNode', { name: del.name }), 'success');
    void reload();
  };
  // Cancel the outstanding rejoin kit of a node (issued by mistake or the file was lost): the token stops working at once.
  const revokeKit = async () => {
    if (!kitRevoke) return;
    const n = kitRevoke;
    setBusy(n.id);
    const r = await apiCall('DELETE', `/api/v1/assurance/cluster/nodes/${n.id}/rejoin-kit`);
    setBusy(null);
    setKitRevoke(null);
    if (!r.ok) setRowErr(r.error);
    else toast(t('assurance.continuity.nodes.kitRevokedToast', { name: n.name }), 'success');
    void reload();
  };
  const kitState = data?.rejoin_kit;
  const kitNode = kitState ? data?.nodes.find((x) => x.name === kitState.node) : undefined;
  const lost = data?.spec?.lost || [];
  const isLost = (n: Node) => lost.some((l) => l.name === n.name && l.address === n.address);
  // Without a cluster the first node is the server this UI runs on (the server side checks it is the same install).
  const canInit = (n: Node) => !data?.spec?.configured && n.role === 'full' && (!data?.this_host || data.this_host === n.address);
  const memberBadge = (n: Node) =>
    isLost(n) ? <StatusBadge tone="danger" label={t('assurance.continuity.nodes.m_lost')} />
      : n.membership === 'member' ? <StatusBadge tone="ok" label={t('assurance.continuity.nodes.m_member')} />
      : n.membership === 'detached' ? <StatusBadge tone="neutral" label={t('assurance.continuity.nodes.m_detached')} />
        : <StatusBadge tone="info" label={t('assurance.continuity.nodes.m_enrolled')} />;
  const reachBox = (n: Node) => {
    const r = reachOf(n);
    if (!r || (r.state !== 'unreachable' && r.state !== 'partial')) return null;
    return (
      <Notice variant="strip" tone={r.state === 'unreachable' ? 'danger' : 'warn'}>
        <Notice tone={r.state === 'unreachable' ? 'danger' : 'warn'} size="xs">
          {r.state === 'unreachable' ? t('assurance.continuity.nodes.unreachable') : t('assurance.continuity.nodes.reach_partial')}
          <InfoHint text={t('assurance.continuity.nodes.reachHint')} className="ml-1" />
          {r.state === 'unreachable' && <span className="block text-muted">{lastSeen(r)}</span>}
          <span className="block break-words">{reachReason(r, t, locale)}</span>
        </Notice>
      </Notice>
    );
  };
  const versionCell = (n: Node) => {
    const m = nodeMap(n);
    let versions = m?.versions;
    let stale = false;
    let staleAt: string | undefined;
    if (versionLine(versions, t)) lastVersions.current[n.name] = versions as Record<string, string>;
    else if (lastVersions.current[n.name]) {
      versions = lastVersions.current[n.name];
      stale = true;
    } else {
      // Nothing from the live map yet: the map the server built earlier, shown as last known until the live read replaces it.
      const c = pickVersions(map.data, cachedMap.data, n);
      if (c.versions && versionLine(c.versions, t)) {
        versions = c.versions;
        stale = true;
        staleAt = c.at;
      }
    }
    const line = versionLine(versions, t);
    if (!line) {
      // Versions come from the live map (container list over SSH on every node; up to ~12 s on a cold cache). Show a skeleton while it is
      // read, the reason when it could not be read, and "vote only" on a witness (no application containers).
      if (!map.data && map.loading) return <span className="inline-block w-28" data-testid={`cluster-version-${n.name}`} data-state="loading" role="status" aria-label={`${t('assurance.continuity.nodes.reachChecking')}…`}><Skeleton className="h-3.5 w-28 rounded" /></span>;
      const why = n.role === 'witness' ? t('assurance.continuity.nodes.versionWitness') : m?.error || (map.error ? String(map.error) : '') || t('assurance.continuity.nodes.versionUnknown');
      return <span className="block max-w-[14rem] truncate text-xs text-muted" title={why} data-testid={`cluster-version-${n.name}`} data-state="none">{n.role === 'witness' ? why : '—'}</span>;
    }
    if (stale) {
      return (
        <span className="inline-flex max-w-[20rem] flex-wrap items-center gap-1.5 opacity-70" data-testid={`cluster-version-${n.name}`} data-state="stale" title={[m?.error || t('assurance.continuity.nodes.versionLastKnown'), staleAt ? fmtTime(staleAt) : ''].filter(Boolean).join(' · ')}>
          <span className="font-mono text-xs break-words">{line}</span>
          <StatusBadge tone="neutral" dot={false} label={t('assurance.continuity.nodes.versionLastKnown')} />
        </span>
      );
    }
    const behind = (m?.outdated || []).length > 0;
    const installed = map.data?.version;
    const diffs = runningDiffers(m?.versions, installed);
    const gw = m?.versions?.gateway;
    return (
      <span className="inline-flex max-w-[20rem] flex-wrap items-center gap-1.5" data-testid={`cluster-version-${n.name}`}>
        <span className="font-mono text-xs break-words" title={line}>{line}</span>
        {diffs.length > 0 && !behind && (
          <span className="inline-flex items-center gap-1" data-testid={`cluster-differs-${n.name}`}>
            <StatusBadge tone="info" label={t('assurance.continuity.nodes.differs', { v: installed || '' })} />
            <InfoHint text={[t('assurance.continuity.nodes.differsHint', { v: installed || '' }), diffs.map(([k, b]) => [t('assurance.continuity.map.ver.' + k), b].join(': ')).join('; ') + '.', gw ? t('assurance.continuity.nodes.gatewayUnchanged', { v: gw }) : ''].filter(Boolean).join(' ')} />
          </span>
        )}
        {behind ? <StatusBadge tone="warn" label={t('assurance.continuity.map.outdated')} /> : normalizeVersion(map.data?.version) && normalizeVersion(m?.versions?.['control-plane']) === normalizeVersion(map.data?.version) ? <StatusBadge tone="ok" label={t('assurance.continuity.nodes.current')} /> : null}
      </span>
    );
  };
  const membershipCell = (n: Node) => {
    if (n.job?.state === 'running') return <StatusBadge tone="running" label={`${t(`assurance.continuity.nodes.job_${n.job.kind}`)}…`} />;
    const r = reachOf(n);
    // While the map is read for the first time "member" alone would look healthy: show that the live state is being read.
    const pending = n.membership === 'member' && !map.data && map.loading;
    const bad = r?.state === 'unreachable' || r?.state === 'partial';
    const reason = r && bad ? reachReason(r, t, locale) : '';
    return (
      <div className="space-y-0.5" data-testid={`cluster-reach-${n.name}`} data-reach={r?.state || (pending ? 'loading' : '')}>
        <span className="inline-flex flex-wrap items-center gap-1.5">
          {memberBadge(n)}
          {pending && <span className="text-xs text-muted" title={t('assurance.continuity.nodes.reachChecking')}>…</span>}
          {r?.state === 'unreachable' && <StatusBadge tone="danger" label={t('assurance.continuity.nodes.unreachable')} title={`${lastSeen(r)}${reason ? `\n${reason}` : ''}`} />}
          {r?.state === 'partial' && <StatusBadge tone="warn" label={t('assurance.continuity.nodes.reach_partial')} title={reason} />}
          {n.membership !== 'member' && data?.pending_joins?.includes(n.id) && <StatusBadge tone="running" label={t('assurance.continuity.nodes.queuedJoin')} />}
        </span>
      </div>
    );
  };
  // A preflight is the check before joining; showing an old result on a member would mislead (live state: cluster health and version).
  const preflightCell = (n: Node) => (n.status === 'unreachable' ? <StatusBadge tone="danger" label={t('assurance.continuity.nodes.unreachable')} />
    : n.membership === 'member' ? <span className="inline-flex items-center gap-1 text-muted">—<InfoHint text={t('assurance.continuity.nodes.pfMemberHint')} /></span>
      : <StatusBadge tone={tone(n.preflight)} label={t(`assurance.continuity.nodes.pf_${pfState(n.preflight)}`)} />);
  const checkedOf = (n: Node) => (n.membership === 'member' ? (n.job?.finished_at ? fmtTime(n.job.finished_at) : '—') : n.checked_at ? fmtTime(n.checked_at) : '—');
  const opened = data?.nodes.find((n) => n.id === open) || null;
  const runningJobs = (data?.nodes || []).filter((n) => n.job?.state === 'running' && n.id !== open);

  return (
    <Card testId="cluster-nodes">
      <CardHeader
        title={t('assurance.continuity.nodes.title')}
        info={`${t('assurance.continuity.nodes.hintShort')} ${t('assurance.continuity.nodes.hint')}`}
        actions={canEdit ? <Btn variant="primary" onClick={() => setWizard(true)} testId="cluster-add-node">{t('assurance.continuity.nodes.add')}</Btn> : undefined}
      />
      {loading && !data ? (
        <div className="p-4"><SkeletonTable rows={3} cols={6} /></div>
      ) : error && !data ? (
        <div className="p-4"><ErrorBox error={error} onRetry={reload} /></div>
      ) : (
        <div className="space-y-3 p-3">
          {rowErr && <Notice tone="danger" role="alert" size="xs">{rowErr}</Notice>}
          {data && !data.spec?.configured && (
            <div data-testid="cluster-no-spec">
              <Notice tone="info" size="xs">{t('assurance.continuity.nodes.noClusterHint')} <InfoHint text={t('assurance.continuity.nodes.noClusterInfo')} guide="installation/cluster-nodes/" /></Notice>
            </div>
          )}
          {kitState && (() => {
            const kitText = kitState.revoked
              ? t('assurance.continuity.nodes.kitRevoked', { name: kitState.node, by: kitState.revoked_by || '' })
              : t('assurance.continuity.nodes.kitLive', { name: kitState.node, by: kitState.issued_by, until: fmtTime(kitState.expires_at) });
            // One row from 1280 px up (text truncated with the full sentence in the title, the button always visible); below that it may wrap.
            return (
              <Notice variant="strip" tone={kitState.revoked ? 'info' : 'warning'} testId="cluster-kit-live" className="flex flex-wrap items-center justify-between gap-x-3 gap-y-1 !space-y-0 xl:flex-nowrap">
                <Notice tone={kitState.revoked ? 'info' : 'warning'} size="xs" className="min-w-0 flex-1">
                  <span className="flex min-w-0 items-center gap-1">
                    <span className="min-w-0 break-words xl:truncate" title={kitText} data-testid="cluster-kit-text">{kitText}</span>
                    <InfoHint text={t('assurance.continuity.nodes.kitRevokeHint')} />
                  </span>
                </Notice>
                {canEdit && !kitState.revoked && kitNode && (
                  <span className="shrink-0">
                    <Btn variant="danger" size="sm" onClick={() => setKitRevoke(kitNode)} disabled={busy === kitNode.id} testId="cluster-kit-revoke">{t('assurance.continuity.nodes.kitRevoke')}</Btn>
                  </span>
                )}
              </Notice>
            );
          })()}
          {lost.length > 0 && (
            <Notice variant="strip" tone="danger" testId="cluster-lost">
              <Notice tone="danger" size="xs">
                {t('assurance.continuity.nodes.lostTitle')}
                <InfoHint text={t('assurance.continuity.nodes.lostHint')} className="ml-1" />
              </Notice>
              <ul className="flex flex-wrap gap-x-4 gap-y-1 pl-5 text-xs">
                {lost.map((l) => (
                  <li key={l.name} className="flex flex-wrap items-center gap-2">
                    <span className="font-medium">{l.name}</span>
                    <span className="font-mono text-muted">{l.address}</span>
                    <StatusBadge tone="neutral" dot={false} label={t(`assurance.continuity.nodes.role_${l.role}`)} />
                  </li>
                ))}
              </ul>
            </Notice>
          )}
          <DataTable
            rows={data?.nodes || []}
            rowKey={(n) => n.id}
            emptyTitle={t('assurance.continuity.nodes.empty')}
            onRowClick={(n) => setOpen(n.id)}
            rowLabel={(n) => n.name}
            rowTestId="cluster-node-row"
            columns={[
              { key: 'name', header: t('assurance.continuity.cluster.colName'), className: 'whitespace-nowrap', render: (n) => <span className="font-medium">{n.name}</span> },
              { key: 'address', header: t('assurance.continuity.cluster.colAddress'), className: 'whitespace-nowrap', render: (n) => <span className="font-mono text-xs">{n.address}</span> },
              { key: 'role', header: t('assurance.continuity.cluster.colRole'), className: 'whitespace-nowrap', render: (n) => (
                <span className="inline-flex flex-col gap-0.5">
                  <span className="self-start"><StatusBadge tone="neutral" dot={false} label={n.role === 'witness' && data?.spec?.archive_node === n.name ? t('assurance.continuity.nodes.role_witness_archive') : t(`assurance.continuity.nodes.role_${n.role}`)} /></span>
                  {n.role === 'witness' && data?.spec?.archive?.node === n.name && data.spec.archive.free_gb != null && (
                    <span className="text-2xs text-muted tabular-nums" data-testid={`cluster-archive-disk-${n.name}`}>{t('assurance.continuity.nodes.archiveDisk', { free: data.spec.archive.free_gb, months: data.spec.archive.months ?? '?', need: data.spec.archive.need_gb ?? '?' })}</span>
                  )}
                </span>
              ) },
              { key: 'version', header: t('assurance.continuity.nodes.colVersion'), render: versionCell },
              { key: 'membership', header: t('assurance.continuity.nodes.colMembership'), render: membershipCell },
              { key: 'preflight', header: t('assurance.continuity.nodes.colPreflight'), className: 'whitespace-nowrap', render: preflightCell },
              { key: 'checked', header: t('assurance.continuity.nodes.colChecked'), className: 'whitespace-nowrap', render: checkedOf },
            ]}
            rowActions={canEdit ? (n) => {
              const member = n.membership === 'member';
              const init = !member && canInit(n);
              return (
                <RowActions
                  testId={`cluster-node-${n.name}`}
                  menuLabel={t('assurance.continuity.nodes.actions', { name: n.name })}
                  items={[
                    // The source node is updated with patch management; wizard-built full nodes are brought to the same version with this job.
                    // Shown only when the node is really behind: a current node or a witness (no application services) has nothing to update.
                    { id: 'update', label: t('assurance.continuity.nodes.update'), disabled: running, onSelect: () => setConfirm({ node: n, kind: 'update' }), hidden: !(member && n.name !== data?.spec?.source_node && n.role === 'full' && nodeOutdated(n)), testId: `cluster-update-${n.name}` },
                    { id: 'init', label: t('assurance.continuity.nodes.init'), disabled: running, onSelect: () => setConfirm({ node: n, kind: 'init' }), hidden: member || !init, testId: `cluster-init-${n.name}` },
                    { id: 'join', label: t('assurance.continuity.nodes.join'), disabled: running, onSelect: () => setConfirm({ node: n, kind: 'join' }), hidden: member || init || !!data?.pending_joins?.includes(n.id), testId: `cluster-join-${n.name}` },
                    { id: 'recheck', label: t('assurance.continuity.nodes.recheck'), disabled: running || busy === n.id, onSelect: () => void preflight(n), hidden: member, testId: `cluster-recheck-${n.name}` },
                    // A one-member cluster has nothing to remove (the first node cannot remove itself).
                    // 2.0.140: a lost script-installed node is re-created from the live cluster (one-time kit; the node serving this page cannot be the target).
                    { id: 'kit', label: t('assurance.continuity.nodes.kit'), disabled: running, onSelect: () => setKitFor(n), hidden: !(member && n.role === 'full' && n.id !== data?.self_node?.id), testId: `cluster-kit-${n.name}` },
                    { id: 'kit-revoke', label: t('assurance.continuity.nodes.kitRevoke'), danger: true, onSelect: () => setKitRevoke(n), hidden: !(data?.rejoin_kit && !data.rejoin_kit.revoked && data.rejoin_kit.node === n.name), testId: `cluster-kit-revoke-${n.name}` },
                    { id: 'detach', label: t('assurance.continuity.nodes.detach'), danger: true, disabled: running, onSelect: () => setConfirm({ node: n, kind: 'detach' }), hidden: !(member && members > 1), testId: `cluster-detach-${n.name}` },
                    { id: 'remove', label: t('assurance.continuity.nodes.remove'), danger: true, disabled: running, onSelect: () => { setRevoke(true); setDel(n); }, hidden: member, testId: `cluster-remove-${n.name}` },
                  ]}
                />
              );
            } : undefined}
          />
          {runningJobs.map((n) => (
            <div key={n.id} className="space-y-2 rounded-md border border-border p-3" data-testid="cluster-running-job">
              <p className="text-xs font-medium">{n.name} <span className="font-mono font-normal text-muted">{n.address}</span></p>
              {n.job && <JobView job={n.job} />}
            </div>
          ))}
          {data?.identity && (
            <MetaList items={[{ label: t('assurance.continuity.nodes.identity'), value: <span className="font-mono text-xs">{data.identity.fingerprint}</span> }]} testId="cluster-identity" />
          )}
        </div>
      )}

      <Modal open={!!opened} onClose={() => setOpen(null)} title={opened ? opened.name : ''} wide>
        {opened && (
          <div className="space-y-3" data-testid="cluster-node-detail">
            <MetaList
              layout="grid"
              items={[
                { label: t('assurance.continuity.cluster.colAddress'), value: <span className="font-mono text-xs">{opened.ssh_user}@{opened.address}:{opened.ssh_port}</span> },
                { label: t('assurance.continuity.cluster.colRole'), value: t(`assurance.continuity.nodes.role_${opened.role}`) },
                { label: t('assurance.continuity.nodes.colVersion'), value: versionCell(opened) },
                { label: t('assurance.continuity.nodes.colMembership'), value: membershipCell(opened) },
                { label: t('assurance.continuity.nodes.colPreflight'), value: preflightCell(opened) },
                { label: t('assurance.continuity.nodes.colChecked'), value: checkedOf(opened) },
                { label: t('assurance.continuity.nodes.hostKeyPinned'), value: <span className="font-mono text-xs break-all">{opened.host_key_fp}</span> },
              ]}
            />
            {reachBox(opened)}
            {opened.job && <JobView job={opened.job} />}
            {opened.job_history && <JobHistory jobs={opened.job_history} />}
            {opened.last_error && <Notice tone="danger" size="xs">{opened.last_error}</Notice>}
            <ChecksList checks={opened.checks} />
          </div>
        )}
      </Modal>

      {wizard && (
        <AddNodeWizard
          need={wizardNeed}
          onClose={(join) => {
            setWizard(false);
            void reload();
            if (join && join.length) {
              // The places missing to three votes are prefilled with servers enrolled earlier that wait to join.
              const also = join.slice(1).map((x) => x.id);
              const short = Math.max(0, minVoters - voters - join.length);
              const others = (data?.nodes || []).filter((x) => x.membership !== 'member' && x.id !== data?.self_node?.id && x.preflight !== 'fail' && !join.some((j) => j.id === x.id));
              setConfirm({ node: join[0], kind: 'join', also: [...also, ...others.slice(0, short).map((x) => x.id)] });
            }
          }}
        />
      )}
      {/* The node detail opens only once the job has started: opened before the confirmation, the old job's steps would look as if a job
          had started without asking for the password. */}
      {kitFor && <RejoinKitModal node={kitFor} onClose={() => setKitFor(null)} />}
      <Modal
        open={!!kitRevoke}
        onClose={() => setKitRevoke(null)}
        title={t('assurance.continuity.nodes.kitRevokeTitle', { name: kitRevoke?.name || '' })}
        footer={
          <>
            <Btn onClick={() => setKitRevoke(null)}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="danger" onClick={revokeKit} loading={busy === kitRevoke?.id} testId="cluster-kit-revoke-confirm">{t('assurance.continuity.nodes.kitRevoke')}</Btn>
          </>
        }
      >
        <p className="text-xs text-muted" data-keep-visible>{t('assurance.continuity.nodes.kitRevokeText')}</p>
      </Modal>
      {confirm && (
        <ConfirmJobModal
          node={confirm.node}
          kind={confirm.kind}
          // Virtual IP: asked when a cluster exists without one; without a cluster only if none was given at install time (the first node uses that one).
          askVip={confirm.kind === 'join' && !data?.spec?.ingest && (data?.spec?.configured ? !data.spec.vip : !data?.install_vip)}
          defaultVip={data?.install_vip}
          firstNode={!data?.spec?.configured ? data?.self_node?.name : undefined}
          need={confirm.kind === 'join' ? Math.max(0, (data?.min_voters || 3) - (data?.voters || 1) - 1) : 0}
          candidates={(data?.nodes || []).filter((x) => x.id !== confirm.node.id && x.id !== data?.self_node?.id && x.membership !== 'member' && x.preflight !== 'fail' && !data?.pending_joins?.includes(x.id))}
          initialAlso={confirm.also}
          onClose={(started, resp) => {
            setConfirm(null);
            if (started && resp?.kind === 'init' && resp.init_node_id) {
              setOpen(resp.init_node_id);
              setWatch({ id: resp.init_node_id, since: Date.now() });
              toast(t('assurance.continuity.nodes.initThenJoin', { first: resp.init_node || '', name: confirm.node.name }), 'info');
            } else if (started) {
              setOpen(confirm.node.id);
              setWatch({ id: confirm.node.id, since: Date.now() });
              toast(t('assurance.continuity.nodes.jobStarted', { name: confirm.node.name }), 'info');
            }
            void reload();
          }}
        />
      )}

      <Modal
        open={!!del}
        onClose={() => setDel(null)}
        title={t('assurance.continuity.nodes.removeTitle', { name: del?.name || '' })}
        footer={
          <>
            <Btn onClick={() => setDel(null)}>{t('assurance.common.cancel')}</Btn>
            <Btn variant="danger" onClick={remove} loading={busy === del?.id}>{t('assurance.continuity.nodes.remove')}</Btn>
          </>
        }
      >
        <p className="text-xs text-muted" data-keep-visible>{t('assurance.continuity.nodes.removeHint')}</p>
        <label className="flex items-center gap-2 text-xs">
          <input type="checkbox" checked={revoke} onChange={(e) => setRevoke(e.target.checked)} />
          {t('assurance.continuity.nodes.revoke')}
        </label>
      </Modal>
    </Card>
  );
}

type WizardServer = {
  form: { name: string; address: string; port: string; user: string; role: string };
  fp: { fingerprint: string; key_type: string; product_public_key?: string } | null;
  confirmed: boolean;
  useKey: boolean;
  password: string;
  result: Node | null;
};

const newServer = (role: string): WizardServer => ({ form: { name: '', address: '', port: '22', user: 'root', role }, fp: null, confirmed: false, useKey: false, password: '', result: null });

/**
 * "Add cluster node" wizard. need: how many servers must be added together in this dialog (a cluster needs at least three votes; when the
 * members plus enrolled servers fall short, the extra server, witness or full node, is required here). It ends by offering "Join" for them.
 */
function AddNodeWizard({ need, onClose }: { need: number; onClose: (join?: Node[]) => void }) {
  const { t } = useI18n();
  const [step, setStep] = useState<'target' | 'confirm' | 'result'>('target');
  const wizardArchive = useApi<{ recommendation?: { local?: boolean } }>('/api/v1/assurance/cluster/archive/move');
  const [servers, setServers] = useState<WizardServer[]>(() => Array.from({ length: Math.max(1, need) }, (_, i) => newServer(i === 0 ? 'full' : 'witness')));
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const patch = (i: number, p: Partial<WizardServer>) => setServers((cur) => cur.map((x, k) => (k === i ? { ...x, ...p } : x)));
  const setField = (i: number, k: keyof WizardServer['form']) => (e: React.ChangeEvent<HTMLInputElement>) =>
    setServers((cur) => cur.map((x, j) => (j === i ? { ...x, form: { ...x.form, [k]: e.target.value } } : x)));
  const label = (i: number) => servers[i].form.name.trim() || t('assurance.continuity.nodes.serverN', { n: i + 1 });

  const readHostKeys = async () => {
    setBusy(true);
    setErr('');
    const next = [...servers];
    for (let i = 0; i < next.length; i++) {
      const sv = next[i];
      if (sv.result) continue;
      const r = await apiCall<{ fingerprint: string; key_type: string; product_public_key?: string }>('POST', '/api/v1/assurance/cluster/nodes/hostkey', { address: sv.form.address.trim(), port: Number(sv.form.port) || 22 }, 30000);
      if (!r.ok || !r.data) {
        setBusy(false);
        setServers(next);
        return setErr(`${label(i)}: ${r.error}`);
      }
      next[i] = { ...sv, fp: r.data, confirmed: false };
    }
    setServers(next);
    setBusy(false);
    setStep('confirm');
  };
  const enrollAll = async () => {
    setBusy(true);
    setErr('');
    const next = [...servers];
    for (let i = 0; i < next.length; i++) {
      const sv = next[i];
      if (sv.result || !sv.fp) continue;
      const body = { name: sv.form.name.trim(), address: sv.form.address.trim(), port: Number(sv.form.port) || 22, user: sv.form.user.trim(), role: sv.form.role, host_key_fp: sv.fp.fingerprint, password: sv.useKey ? '' : sv.password, use_key: sv.useKey };
      const r = await apiCall<Node>('POST', '/api/v1/assurance/cluster/nodes', body, 120000);
      next[i] = { ...sv, password: '' };
      if (!r.ok || !r.data) {
        setServers(next);
        setBusy(false);
        return setErr(`${label(i)}: ${r.error}`);
      }
      next[i] = { ...next[i], result: r.data };
    }
    setServers(next);
    setBusy(false);
    setStep('result');
  };

  const filled = servers.every((sv) => sv.form.name.trim() !== '' && sv.form.address.trim() !== '');
  const distinct = new Set(servers.map((sv) => sv.form.address.trim())).size === servers.length && new Set(servers.map((sv) => sv.form.name.trim())).size === servers.length;
  const ready = servers.every((sv) => sv.result || (sv.confirmed && (sv.useKey || sv.password !== '')));
  const results = servers.map((sv) => sv.result).filter((x): x is Node => !!x);
  const footer =
    step === 'target' ? (
      <>
        <Btn onClick={() => onClose()}>{t('assurance.common.cancel')}</Btn>
        <Btn variant="primary" onClick={readHostKeys} loading={busy} disabled={!filled || !distinct} testId="cluster-read-hostkey">{t('assurance.continuity.nodes.readHostKey')}</Btn>
      </>
    ) : step === 'confirm' ? (
      <>
        <Btn onClick={() => setStep('target')}>{t('assurance.continuity.nodes.back')}</Btn>
        <Btn variant="primary" onClick={enrollAll} loading={busy} disabled={!ready} testId="cluster-enroll">{t('assurance.continuity.nodes.enroll')}</Btn>
      </>
    ) : (
      <>
        <Btn onClick={() => onClose()}>{t('assurance.continuity.nodes.done')}</Btn>
        {results.length === servers.length && results.every((r) => r.preflight !== 'fail') && (
          <Btn variant="primary" onClick={() => onClose(results)} testId="cluster-wizard-join">{t('assurance.continuity.nodes.joinNow')}</Btn>
        )}
      </>
    );

  return (
    <Modal open onClose={() => onClose()} title={t('assurance.continuity.nodes.wizardTitle')} footer={footer} wide>
      <ol className="flex gap-3 text-xs text-muted">
        {(['target', 'confirm', 'result'] as const).map((s, i) => (
          <li key={s} className={step === s ? 'text-foreground font-semibold' : ''}>{i + 1}. {t(`assurance.continuity.nodes.step_${s}`)}</li>
        ))}
      </ol>
      {servers.length > 1 && step === 'target' && <Notice tone="warn" size="xs" testId="cluster-wizard-need">{t('assurance.continuity.nodes.wizardNeed', { n: servers.length })}</Notice>}
      {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}

      {step === 'target' && servers.map((sv, i) => (
        <div key={i} className={servers.length > 1 ? 'border border-border rounded-lg p-3 space-y-2' : ''} data-testid={`cluster-wizard-server-${i}`}>
          {servers.length > 1 && <p className="text-xs font-semibold">{t('assurance.continuity.nodes.serverN', { n: i + 1 })}</p>}
          <div className="grid sm:grid-cols-2 gap-3">
            <Field label={t('assurance.continuity.nodes.fName')} hint={t('assurance.continuity.nodes.fNameHint')}><TextInput value={sv.form.name} onChange={setField(i, 'name')} data-testid={i ? `cluster-f-name-${i}` : 'cluster-f-name'} placeholder={`node-${i + 2}`} /></Field>
            <Field label={t('assurance.continuity.nodes.fRole')} hint={t(`assurance.continuity.nodes.roleHint_${sv.form.role}`)}>
              <Select value={sv.form.role} onChange={(v) => patch(i, { form: { ...sv.form, role: v } })} options={[
                { value: 'full', label: t('assurance.continuity.nodes.role_full') },
                { value: 'witness', label: t('assurance.continuity.nodes.role_witness') },
              ]} />
            </Field>
            <Field label={t('assurance.continuity.nodes.fAddress')}><TextInput value={sv.form.address} onChange={setField(i, 'address')} data-testid={i ? `cluster-f-address-${i}` : 'cluster-f-address'} placeholder="192.0.2.21" /></Field>
            <div className="grid grid-cols-2 gap-3">
              <Field label={t('assurance.continuity.nodes.fPort')}><TextInput value={sv.form.port} onChange={setField(i, 'port')} data-testid={i ? `cluster-f-port-${i}` : 'cluster-f-port'} inputMode="numeric" /></Field>
              <Field label={t('assurance.continuity.nodes.fUser')}><TextInput value={sv.form.user} onChange={setField(i, 'user')} data-testid={i ? `cluster-f-user-${i}` : 'cluster-f-user'} /></Field>
            </div>
          </div>
        </div>
      ))}
      {step === 'target' && servers.some((sv) => sv.form.role === 'witness') && wizardArchive.data?.recommendation?.local && (
        <Notice tone="warn" size="xs" testId="cluster-wizard-archive">{t('archiveMove.witnessBothSentence')} {t('archiveMove.positioningShort')}</Notice>
      )}
      {step === 'target' && filled && !distinct && <Notice tone="danger" size="xs">{t('assurance.continuity.nodes.wizardDistinct')}</Notice>}

      {step === 'confirm' && servers.map((sv, i) => sv.fp && !sv.result && (
        <div key={i} className={servers.length > 1 ? 'border border-border rounded-lg p-3 space-y-3' : 'space-y-3'}>
          {servers.length > 1 && <p className="text-xs font-semibold">{label(i)} ({sv.form.address})</p>}
          <p className="text-xs">{t('assurance.continuity.nodes.fpIntro', { addr: `${sv.form.address}:${sv.form.port}` })}</p>
          <CodeBlock>{sv.fp.key_type} {sv.fp.fingerprint}</CodeBlock>
          <p className="text-xs text-muted" data-keep-visible>{t('assurance.continuity.nodes.fpVerify')}</p>
          <CodeBlock>{hostKeyCommand(sv.fp.key_type)}</CodeBlock>
          <label className="flex items-center gap-2 text-xs">
            <input type="checkbox" checked={sv.confirmed} onChange={(e) => patch(i, { confirmed: e.target.checked })} data-testid={i ? `cluster-fp-confirm-${i}` : 'cluster-fp-confirm'} />
            {t('assurance.continuity.nodes.fpConfirm')}
          </label>
          <label className="flex items-center gap-2 text-xs">
            <input type="checkbox" checked={sv.useKey} onChange={(e) => patch(i, { useKey: e.target.checked })} data-testid={i ? `cluster-use-key-${i}` : 'cluster-use-key'} />
            {t('assurance.continuity.nodes.useKey')}
          </label>
          {sv.useKey ? (
            sv.fp.product_public_key && (
              <div className="space-y-1">
                <p className="text-xs text-muted">{t('assurance.continuity.nodes.useKeyHint', { user: sv.form.user })}</p>
                <CodeBlock>{authorizeCommand(sv.fp.product_public_key)}</CodeBlock>
              </div>
            )
          ) : (
            <Field label={t('assurance.continuity.nodes.fPassword', { user: sv.form.user })} hint={t('assurance.continuity.nodes.fPasswordHint')}>
              <TextInput type="password" autoComplete="new-password" value={sv.password} onChange={(e) => patch(i, { password: e.target.value })} data-testid={i ? `cluster-f-password-${i}` : 'cluster-f-password'} disabled={!sv.confirmed} />
            </Field>
          )}
        </div>
      ))}

      {step === 'result' && results.map((result) => (
        <div key={result.id} className="space-y-3">
          <Notice tone="ok" size="xs">{t('assurance.continuity.nodes.enrolled', { name: result.name })}</Notice>
          <MetaList items={[{ label: t('assurance.continuity.nodes.colPreflight'), value: <StatusBadge tone={tone(result.preflight)} label={t(`assurance.continuity.nodes.pf_${pfState(result.preflight)}`)} /> }]} />
          {result.last_error && <Notice tone="danger" size="xs">{result.last_error}</Notice>}
          <ChecksList checks={result.checks} />
        </div>
      ))}
      {step === 'result' && <p className="text-xs text-muted">{t('assurance.continuity.nodes.nextStepsShort')} <InfoHint text={t('assurance.continuity.nodes.nextSteps')} /></p>}
      {busy && step === 'confirm' && <Spinner label={t('assurance.continuity.nodes.enrolling')} />}
    </Modal>
  );
}

/** Log ingest virtual IP: the current address and changing it (is-it-free check on the network + admin password). */
export function ClusterVipPanel({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const { data, reload } = useApi<NodesResp>('/api/v1/assurance/cluster/nodes');
  const [form, setForm] = useState<{ address: string; prefix: string } | null>(null);
  const [check, setCheck] = useState<VipCheck | null>(null);
  const [pw, setPw] = useState('');
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [done, setDone] = useState<string[] | null>(null);
  const spec = data?.spec;
  if (!spec?.configured) return null;
  if (spec.ingest) {
    // AWS: the ingest address is the template's internal NLB; no virtual IP can be assigned (the server refuses too).
    return (
      <Card variant="setting" heading={t('assurance.continuity.vip.title')} testId="cluster-vip">
        <p className="text-xs">{t('assurance.continuity.vip.cloud', { address: spec.ingest.address })}</p>
      </Card>
    );
  }
  const cur = spec.vip;
  const doCheck = async () => {
    if (!form) return;
    setBusy(true);
    setErr('');
    setCheck(null);
    const r = await apiCall<VipCheck>('POST', '/api/v1/assurance/cluster/vip/check', { address: form.address.trim(), prefix: Number(form.prefix) || 24 }, 60000);
    setBusy(false);
    if (!r.ok || !r.data) return setErr(r.error);
    setCheck(r.data);
  };
  const apply = async () => {
    if (!form) return;
    setBusy(true);
    setErr('');
    const r = await apiCall<{ results: string[] }>('POST', '/api/v1/assurance/cluster/vip', { address: form.address.trim(), prefix: Number(form.prefix) || 24, admin_password: pw }, 300000);
    setPw('');
    setBusy(false);
    if (!r.ok || !r.data) return setErr(r.error);
    setDone(r.data.results);
    setForm(null);
    setCheck(null);
    void reload();
  };
  const close = () => { setForm(null); setCheck(null); setErr(''); setPw(''); };
  return (
    <Card
      variant="setting"
      heading={t('assurance.continuity.vip.title')}
      info={t('assurance.continuity.vip.hint')}
      testId="cluster-vip"
      footer={canEdit ? <Btn onClick={() => { setDone(null); setErr(''); setForm({ address: cur?.address || '', prefix: String(cur?.prefix || 24) }); }} testId="cluster-vip-edit">{cur ? t('assurance.continuity.vip.change') : t('assurance.continuity.vip.set')}</Btn> : undefined}
    >
      <div className="space-y-2 text-xs">
        {cur ? (
          <MetaList
            items={[
              { label: t('assurance.continuity.vip.current'), value: <span className="font-mono">{cur.address}/{cur.prefix}</span> },
              { label: t('assurance.continuity.vip.checkPort'), value: <span className="tabular-nums">{cur.check_port}</span> },
            ]}
          />
        ) : (
          <StatusBadge tone="warn" label={t('assurance.continuity.vip.none')} />
        )}
        {done && (
          <div className="space-y-0.5" data-testid="cluster-vip-done">
            {done.map((d, i) => <Notice key={i} tone="ok" size="xs">{d}</Notice>)}
            <p className="text-muted">{t('assurance.continuity.vip.repoint')}</p>
          </div>
        )}
      </div>
      <Modal
        open={!!form}
        onClose={close}
        title={cur ? t('assurance.continuity.vip.change') : t('assurance.continuity.vip.set')}
        footer={
          <>
            <Btn onClick={close}>{t('assurance.common.cancel')}</Btn>
            <Btn variant={check?.free && !check.current ? undefined : 'primary'} onClick={doCheck} loading={busy && !check} testId="cluster-vip-check">{t('assurance.continuity.vip.check')}</Btn>
            {check?.free && !check.current && <Btn variant="primary" onClick={apply} loading={busy} disabled={pw === ''} testId="cluster-vip-apply">{t('assurance.continuity.vip.apply')}</Btn>}
          </>
        }
      >
        {form && (
          <div className="space-y-3 text-xs">
            <p className="text-muted" data-keep-visible>{t('assurance.continuity.vip.hint')}</p>
            <div className="grid grid-cols-3 gap-2">
              <div className="col-span-2"><Field label={t('assurance.continuity.vip.address')}><TextInput value={form.address} onChange={(e) => { setCheck(null); setForm({ ...form, address: e.target.value }); }} placeholder="192.0.2.200" data-testid="cluster-vip-address" /></Field></div>
              <Field label={t('assurance.continuity.vip.prefix')}><TextInput value={form.prefix} onChange={(e) => { setCheck(null); setForm({ ...form, prefix: e.target.value }); }} inputMode="numeric" /></Field>
            </div>
            {err && <Notice tone="danger" size="xs" role="alert">{err}</Notice>}
            {check && (
              <Notice tone={check.free ? 'ok' : 'danger'} size="xs" testId="cluster-vip-check-result">
                {check.message}
                {check.subnet && <span className="block font-mono text-muted">{check.subnet} ({check.iface})</span>}
              </Notice>
            )}
            {check?.free && !check.current && (
              <>
                <Notice tone="warn" size="xs">{t('assurance.continuity.vip.applyWarn')}</Notice>
                <Field label={t('assurance.continuity.nodes.adminPassword')} hint={t('assurance.continuity.nodes.adminPasswordHint')}>
                  <TextInput type="password" autoComplete="current-password" value={pw} onChange={(e) => setPw(e.target.value)} />
                </Field>
              </>
            )}
          </div>
        )}
      </Modal>
    </Card>
  );
}

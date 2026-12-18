// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';
import { Plus, Trash2 } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useToast } from '@/components/ui/Toast';
import { Btn, ErrorBox, Field, Panel, Select, TextInput, apiCall, apiCallRaw, useApi, useLoc, type Loc } from '../shared';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import { Card } from '@/components/ui/Card';
import DataTable from '@/components/ui/DataTable';
import EmptyState from '@/components/ui/EmptyState';
import InfoHint from '@/components/ui/InfoHint';
import Notice from '@/components/ui/Notice';
import RowActions from '@/components/ui/RowActions';
import StatusBadge from '@/components/ui/StatusBadge';
import Toolbar from '@/components/ui/Toolbar';
import { useCapabilities } from '@/lib/capabilities';
import type { Topology } from './types';

interface Component {
  id: string;
  name: string;
  /** Both languages of the name (missing in older responses). */
  name_loc?: Loc;
  kind: string;
  endpoint: string;
  critical: boolean;
}

interface Resp {
  topology: Topology;
  configured: boolean;
  components: Component[];
}

type Zone = Topology['zones'][number];

const slug = (s: string) => s.toLowerCase().replace(/[^a-z0-9_-]+/g, '-').replace(/^-+/, '').slice(0, 32);

export default function TopologyTab({ canEdit }: { canEdit: boolean }) {
  const { t } = useI18n();
  const toast = useToast();
  const { data, error, reload } = useApi<Resp>('/api/v1/assurance/dr/topology');
  const [topo, setTopo] = useState<Topology | null>(null);
  const [busy, setBusy] = useState(false);
  const [err, setErr] = useState('');
  const [notes, setNotes] = useState<Loc[] | null>(null);
  const loc = useLoc();
  const { hasCapability } = useCapabilities();
  useEffect(() => {
    if (data) setTopo(JSON.parse(JSON.stringify(data.topology)));
  }, [data]);
  if (error && !data) return <ErrorBox error={error} onRetry={reload} />;
  if (!data || !topo) return <SkeletonPanel cards={0} rows={6} cols={4} testId="topology-skeleton" />;
  const auto = topo.source === 'cluster';
  const ro = !canEdit;
  // In automatic mode zones, placements and replicas come from the cluster definition; only the DR site and contact are edited.
  const roDecl = ro || auto;
  // In automatic mode names and notes are generated from the cluster definition in both languages; a manual entry is shown as typed.
  const autoText = (plain: string, l?: Loc) => (auto && l ? loc(l) : plain);
  const zoneOpts = topo.zones.map((z) => ({ value: z.id, label: autoText(z.name, z.name_loc) || z.id }));
  const compName = (c: Component) => (c.name_loc ? loc(c.name_loc) : c.name);
  const compOpts = data.components.map((c) => ({ value: c.id, label: `${compName(c)} (${c.id})` }));
  const set = (patch: Partial<Topology>) => setTopo({ ...topo, ...patch });
  // Back from a manual declaration to automatic mode: the suggestion from the cluster definition is loaded into the form; Save turns
  // automatic mode on.
  const suggest = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCall<{ topology: Topology; notes: Loc[] }>('GET', '/api/v1/assurance/dr/topology/suggest');
    setBusy(false);
    if (!r.ok || !r.data) return setErr(r.error);
    setTopo({ ...r.data.topology, targets: topo.targets, source: 'cluster' });
    setNotes(r.data.notes);
  };
  const save = async () => {
    setBusy(true);
    setErr('');
    const r = await apiCallRaw('PUT', '/api/v1/assurance/dr/topology', topo);
    setBusy(false);
    if (!r.ok) setErr(r.json?.detail || r.json?.error || `HTTP ${r.status}`);
    else {
      toast(t('assurance.continuity.topologySaved'), 'success');
      void reload();
    }
  };
  const zoneComps = (z: Zone) => data.components.filter((c) => (topo.placements[c.id]?.zone || topo.zones[0]?.id) === z.id);
  const zoneReps = (z: Zone) => topo.replicas.filter((r) => r.zone === z.id);
  return (
    <div className="space-y-4">
      <Toolbar
        testId="topology-toolbar"
        filters={
          <span className="inline-flex items-center gap-1 text-sm text-muted">
            {t('assurance.continuity.topologySub')} <InfoHint text={t('assurance.continuity.topologyIntro')} guide="concepts/ha-and-dr/" />
          </span>
        }
        actions={
          !ro ? (
            <>
              {hasCapability('ha_cluster') && !auto && <Btn onClick={suggest} loading={busy} testId="topology-from-cluster">{t('assurance.continuity.fromCluster')}</Btn>}
              {auto && <Btn onClick={() => { setNotes(null); set({ source: '' }); }} testId="topology-manual">{t('assurance.continuity.autoOff')}</Btn>}
              <Btn variant="primary" onClick={save} loading={busy} testId="topology-save">{t('assurance.common.save')}</Btn>
            </>
          ) : undefined
        }
      />
      {auto && (
        <Notice variant="strip" tone="info" role="status" testId="topology-auto">
          <Notice tone="info">
            <span className="inline-flex items-center gap-1 font-medium">{t('assurance.continuity.autoTitle')} <InfoHint text={t('assurance.continuity.autoHint')} /></span>
          </Notice>
        </Notice>
      )}
      {notes && (
        <Notice variant="strip" tone="warn" role="status" testId="topology-suggest-notes">
          <Notice tone="warn"><span className="font-medium">{t('assurance.continuity.fromClusterLoaded')}</span></Notice>
          <ul className="list-disc space-y-0.5 pl-10 text-sm text-foreground">
            {notes.map((n, i) => <li key={i}>{loc(n)}</li>)}
          </ul>
        </Notice>
      )}
      {err && <ErrorBox error={err} />}
      {auto ? (
        <Panel rule title={t('assurance.continuity.autoSummary')} info={t('assurance.continuity.autoSummaryHint')} bodyClassName="p-0">
          <DataTable<Zone>
            testId="topology-summary"
            rows={topo.zones}
            rowKey={(z) => z.id}
            columns={[
              { key: 'name', header: t('assurance.continuity.zone'), render: (z) => <span className="font-medium">{autoText(z.name, z.name_loc) || z.id}</span> },
              { key: 'kind', header: t('assurance.alerts.colKind'), render: (z) => <StatusBadge tone="neutral" dot={false} label={t(`assurance.continuity.zoneKind.${z.kind}`)} /> },
              { key: 'primary', header: t('assurance.continuity.summaryPrimary'), render: (z) => zoneComps(z).map((c) => compName(c)).join(', ') || '—' },
              { key: 'replicas', header: t('assurance.continuity.summaryReplicas'), render: (z) => zoneReps(z).map((r) => `${r.name || r.id} (${t(`assurance.continuity.replMode.${r.replication}`)})`).join(', ') || '—' },
            ]}
          />
        </Panel>
      ) : (
        <>
          <Panel
            rule
            title={t('assurance.continuity.zones')}
            info={t('assurance.continuity.zonesHint')}
            actions={!roDecl && <Btn onClick={() => set({ zones: [...topo.zones, { id: `zone-${topo.zones.length + 1}`, name: '', kind: 'secondary', location: '' }] })}><Plus className="w-3.5 h-3.5" /> {t('assurance.continuity.addZone')}</Btn>}
          >
            <div className="space-y-2" data-testid="topology-zones">
              {topo.zones.map((z, i) => (
                <div key={i} className="grid grid-cols-2 items-end gap-2 md:grid-cols-[repeat(4,minmax(0,1fr))_auto]">
                  <Field label={t('assurance.continuity.idLabel')} required><TextInput value={z.id} disabled={roDecl} onChange={(e) => set({ zones: topo.zones.map((x, j) => (j === i ? { ...x, id: slug(e.target.value) } : x)) })} /></Field>
                  <Field label={t('assurance.alerts.fName')} required><TextInput value={autoText(z.name, z.name_loc)} disabled={roDecl} onChange={(e) => set({ zones: topo.zones.map((x, j) => (j === i ? { ...x, name: e.target.value } : x)) })} /></Field>
                  <Field label={t('assurance.alerts.colKind')}><Select value={z.kind} disabled={roDecl} onChange={(v) => set({ zones: topo.zones.map((x, j) => (j === i ? { ...x, kind: v } : x)) })} options={['primary', 'secondary', 'dr'].map((k) => ({ value: k, label: t(`assurance.continuity.zoneKind.${k}`) }))} /></Field>
                  <Field label={t('assurance.continuity.location')}><TextInput value={z.location} disabled={roDecl} onChange={(e) => set({ zones: topo.zones.map((x, j) => (j === i ? { ...x, location: e.target.value } : x)) })} /></Field>
                  <div className="pb-1">
                    {!roDecl && (
                      <RowActions
                        testId={`topology-zone-${i}`}
                        menuLabel={t('assurance.continuity.zoneActions', { n: z.id })}
                        items={[{ id: 'delete', icon: Trash2, label: t('assurance.continuity.deleteZone'), danger: true, hidden: topo.zones.length <= 1, onSelect: () => set({ zones: topo.zones.filter((_, j) => j !== i) }) }]}
                      />
                    )}
                  </div>
                </div>
              ))}
            </div>
          </Panel>
          <Panel rule title={t('assurance.continuity.placements')} info={t('assurance.continuity.placementsHint')}>
            <div className="space-y-2" data-testid="topology-placements">
              {data.components.map((c) => {
                const p = topo.placements[c.id] || { zone: topo.zones[0]?.id || '', role: 'standalone', notes: '' };
                const upd = (patch: Partial<typeof p>) => set({ placements: { ...topo.placements, [c.id]: { ...p, ...patch } } });
                return (
                  <div key={c.id} className="grid grid-cols-2 items-end gap-2 md:grid-cols-5">
                    <div className="min-w-0 text-sm">
                      <span className="inline-flex flex-wrap items-center gap-1.5">
                        <span className="font-medium">{compName(c)}</span>
                        {c.critical && <StatusBadge tone="neutral" dot={false} label={t('assurance.continuity.critical')} />}
                      </span>
                      <div className="truncate font-mono text-xs text-muted" title={c.endpoint}>{c.endpoint}</div>
                    </div>
                    <Field label={t('assurance.continuity.zone')}><Select value={p.zone} disabled={roDecl} onChange={(v) => upd({ zone: v })} options={zoneOpts} /></Field>
                    <Field label={t('assurance.continuity.role')}><Select value={p.role} disabled={roDecl} onChange={(v) => upd({ role: v })} options={['standalone', 'primary', 'cluster'].map((r) => ({ value: r, label: t(`assurance.continuity.placementRole.${r}`) }))} /></Field>
                    <Field label={t('assurance.sensitive.note')} className="md:col-span-2"><TextInput value={autoText(p.notes, p.notes_loc)} disabled={roDecl} onChange={(e) => upd({ notes: e.target.value })} /></Field>
                  </div>
                );
              })}
            </div>
          </Panel>
          <Panel
            rule
            title={t('assurance.continuity.replicas')}
            info={t('assurance.continuity.replicasHint')}
            actions={!roDecl && <Btn onClick={() => set({ replicas: [...topo.replicas, { id: `replica-${topo.replicas.length + 1}`, name: '', replica_of: data.components[0]?.id || '', zone: topo.zones[1]?.id || topo.zones[0]?.id || '', endpoint: '', replication: 'async', notes: '' }] })}><Plus className="w-3.5 h-3.5" /> {t('assurance.continuity.addReplica')}</Btn>}
          >
            {topo.replicas.length === 0 && <EmptyState size="sm" title={t('assurance.continuity.noReplicas')} />}
            <div className="space-y-3" data-testid="topology-replicas">
              {topo.replicas.map((r, i) => {
                const upd = (patch: Partial<typeof r>) => set({ replicas: topo.replicas.map((x, j) => (j === i ? { ...x, ...patch } : x)) });
                return (
                  <div key={i} className="grid grid-cols-2 items-end gap-2 border-t border-border pt-3 first:border-t-0 first:pt-0 md:grid-cols-[repeat(6,minmax(0,1fr))_auto]">
                    <Field label={t('assurance.continuity.idLabel')}><TextInput value={r.id} disabled={roDecl} onChange={(e) => upd({ id: slug(e.target.value) })} /></Field>
                    <Field label={t('assurance.alerts.fName')}><TextInput value={r.name} disabled={roDecl} onChange={(e) => upd({ name: e.target.value })} /></Field>
                    <Field label={t('assurance.continuity.replicaOf')}><Select value={r.replica_of} disabled={roDecl} onChange={(v) => upd({ replica_of: v })} options={compOpts} /></Field>
                    <Field label={t('assurance.continuity.zone')}><Select value={r.zone} disabled={roDecl} onChange={(v) => upd({ zone: v })} options={zoneOpts} /></Field>
                    <Field label={t('assurance.continuity.replication')}><Select value={r.replication} disabled={roDecl} onChange={(v) => upd({ replication: v })} options={['sync', 'async', 'active', 'standby'].map((k) => ({ value: k, label: t(`assurance.continuity.replMode.${k}`) }))} /></Field>
                    <Field label={t('assurance.continuity.endpoint')} hint={t('assurance.continuity.endpointHint')}><TextInput value={r.endpoint} disabled={roDecl} onChange={(e) => upd({ endpoint: e.target.value })} placeholder="db01.example.com:5432" /></Field>
                    <div className="pb-1">
                      {!roDecl && (
                        <RowActions
                          testId={`topology-replica-${i}`}
                          menuLabel={t('assurance.continuity.replicaActions', { n: r.id })}
                          items={[{ id: 'delete', icon: Trash2, label: t('assurance.continuity.deleteReplica'), danger: true, onSelect: () => set({ replicas: topo.replicas.filter((_, j) => j !== i) }) }]}
                        />
                      )}
                    </div>
                    <Field label={t('assurance.sensitive.note')} className="col-span-2 md:col-span-6"><TextInput value={autoText(r.notes, r.notes_loc)} disabled={roDecl} onChange={(e) => upd({ notes: e.target.value })} /></Field>
                  </div>
                );
              })}
            </div>
          </Panel>
        </>
      )}
      {/* RPO/RTO targets are shown in the readiness section (from Backup settings); here only the DR site and the contact. */}
      <Card variant="setting" heading={t('assurance.continuity.targets')} testId="topology-targets">
        <div className="grid grid-cols-2 gap-3 md:grid-cols-3">
          <Field label={t('assurance.continuity.drSite')}><TextInput value={topo.targets.site} disabled={ro} onChange={(e) => set({ targets: { ...topo.targets, site: e.target.value } })} /></Field>
          <Field label={t('assurance.continuity.runbook')} className="md:col-span-2"><TextInput value={topo.targets.runbook} disabled={ro} onChange={(e) => set({ targets: { ...topo.targets, runbook: e.target.value } })} placeholder="https://wiki.example.com/dr-runbook" /></Field>
          <Field label={t('assurance.continuity.contact')}><TextInput value={topo.targets.contact} disabled={ro} onChange={(e) => set({ targets: { ...topo.targets, contact: e.target.value } })} /></Field>
        </div>
      </Card>
    </div>
  );
}

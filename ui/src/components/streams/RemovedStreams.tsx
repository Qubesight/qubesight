// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Stream Sources <-> Source Health: sources removed from monitoring in Source Health are read from the same record on the stream tabs.
// An integration whose every source was removed is hidden by default; "Show / restore" brings it back and "Restore to monitoring" puts its
// sources back into Source Health. Neither the integration setting nor its logs are deleted (the integration's own Delete does that).

import React, { useCallback, useEffect, useState } from 'react';
import { EyeOff, RotateCcw } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { useToast } from '@/components/ui/Toast';
import { apiCallRaw } from '@/components/assurance/shared';
import { useAccess } from '@/components/shell/useAccess';
import { leafVisible, navLeaf } from '@/lib/nav';

type StreamKind = 'eventhub' | 'kinesis' | 'cloudwatch' | 'filebeat';

interface StreamEntry {
  source: string;
  kind: StreamKind;
  name: string;
  assets: string[];
  removed_assets: string[];
  all_removed: boolean;
}

export function useRemovedStreams(kind: StreamKind) {
  const [entries, setEntries] = useState<StreamEntry[]>([]);
  const [showRemoved, setShowRemoved] = useState(false);
  // Without Source Health (capability or role missing) the endpoint is not called: no 501 in Community, the tab shows everything.
  const access = useAccess();
  const leaf = navLeaf('sources-health');
  const allowed = !!leaf && leafVisible(leaf, access);
  const load = useCallback(async () => {
    if (!allowed) return;
    try {
      const r = await fetch('/api/v1/assurance/sources/streams', { cache: 'no-store' });
      if (!r.ok) return;
      const d = await r.json();
      setEntries(((d.streams || []) as StreamEntry[]).filter((e) => e.kind === kind));
    } catch {
      /* without Source Health the tab shows everything, as before */
    }
  }, [kind, allowed]);
  useEffect(() => { load(); }, [load]);
  const removedByName = new Map(entries.filter((e) => e.all_removed).map((e) => [e.name, e]));
  const isRemoved = (name: string) => removedByName.has(name);
  return { removedByName, isRemoved, showRemoved, setShowRemoved, reload: load };
}

// Strip above the list: how many integrations were removed in Source Health, with Show / restore.
export function RemovedStreamsBar({ count, show, onToggle }: { count: number; show: boolean; onToggle: () => void }) {
  const { t } = useI18n();
  if (count === 0) return null;
  return (
    <div className="flex flex-wrap items-center gap-2 rounded-lg border border-border bg-surface-2 px-3 py-2 text-xs" data-testid="removed-streams-bar">
      <EyeOff className="h-3.5 w-3.5 text-muted" aria-hidden="true" />
      <span className="text-foreground">{t('streamRemoved.bar', { n: count })}</span>
      <button type="button" onClick={onToggle} className="rounded-md border border-border bg-surface px-2 py-1 font-semibold text-primary hover:bg-surface-2">
        {show ? t('streamRemoved.hide') : t('streamRemoved.show')}
      </button>
    </div>
  );
}

// Note on a hidden integration with its restore action (admin only, the same right as in Source Health).
export function RemovedStreamNote({ assets, onRestored }: { assets: string[]; onRestored: () => void }) {
  const { t } = useI18n();
  const { user } = useAuth();
  const toast = useToast();
  const [busy, setBusy] = useState(false);
  const restore = async () => {
    setBusy(true);
    try {
      const r = await apiCallRaw('POST', '/api/v1/assurance/sources/restore', { assets });
      if (!r.ok) throw new Error(String(r.status));
      toast(t('streamRemoved.restored', { n: assets.length }), 'success');
      onRestored();
    } catch {
      toast(t('streamRemoved.restoreFailed'), 'error');
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="mb-2 flex flex-wrap items-center gap-2 rounded-md bg-warning/10 px-2 py-1.5 text-xs text-foreground" data-testid="removed-stream-note">
      <EyeOff className="h-3.5 w-3.5 text-warning" aria-hidden="true" />
      <span className="min-w-0 flex-1 break-words">{t('streamRemoved.note', { assets: assets.join(', ') })}</span>
      {user?.role === 'admin' && (
        <button type="button" disabled={busy} onClick={restore} className="inline-flex items-center gap-1 rounded-md border border-border bg-surface px-2 py-0.5 font-semibold text-primary disabled:opacity-50">
          <RotateCcw className="h-3 w-3" /> {t('streamRemoved.restore')}
        </button>
      )}
    </div>
  );
}

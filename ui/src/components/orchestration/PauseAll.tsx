// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Orchestration -> "Pause all": the SINGLE switch for agents and automations. Once in the page header,
// only for the administrator and when Enterprise orchestration is present. The state is read from the overview (paused); when it changes, open panels are refreshed via an announcement.
// After a successful click the label updates immediately from the call's OWN response (the cached overview
// gave a stale state for ~6 s); the server clears the overview cache on pause/resume, then the overview is read again.

import React, { useEffect, useState } from 'react';
import { Pause, Play } from 'lucide-react';
import { useI18n } from '@/i18n';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';
import { useCapabilities } from '@/lib/capabilities';
import { useToast } from '@/components/ui/Toast';
import { Btn, apiCall, useApi } from '@/components/assurance/shared';
import { AI_HUB_URL, type AIHubOverview } from '@/components/assistant/aiHubShared';
import { ORCH_CHANGED, announceOrchChanged } from '@/components/agents/types';

export default function PauseAll() {
  const { user } = useAuth();
  const { capabilities, hasCapability } = useCapabilities();
  if (canonicalRole(user?.role) !== 'admin' || !capabilities || !hasCapability('orchestration')) return null;
  return <PauseAllButton />;
}

function PauseAllButton() {
  const { t } = useI18n();
  const toast = useToast();
  const api = useApi<AIHubOverview>(AI_HUB_URL);
  const [busy, setBusy] = useState(false);
  const { reload, setData } = api;
  useEffect(() => {
    const on = () => void reload();
    window.addEventListener(ORCH_CHANGED, on);
    return () => window.removeEventListener(ORCH_CHANGED, on);
  }, [reload]);
  if (!api.data) return null;
  const paused = !!api.data.paused;
  const set = async (p: boolean) => {
    setBusy(true);
    const r = await apiCall<{ paused?: boolean }>('POST', '/api/v1/agents/pause', { paused: p });
    setBusy(false);
    if (!r.ok) return toast(r.error, 'error');
    const now = typeof r.data?.paused === 'boolean' ? r.data.paused : p;
    setData((prev) => (prev ? { ...prev, paused: now } : prev));
    toast(t(p ? 'orch.pause.on' : 'orch.pause.off'), 'success');
    announceOrchChanged();
  };
  return paused ? (
    <Btn variant="secondary" loading={busy} onClick={() => void set(false)} testId="orch-resume-all">
      <Play className="h-3.5 w-3.5" />
      {t('orch.pause.resume')}
    </Btn>
  ) : (
    <Btn variant="ghost" loading={busy} onClick={() => void set(true)} testId="orch-pause-all">
      <Pause className="h-3.5 w-3.5" />
      {t('orch.pause.all')}
    </Btn>
  );
}

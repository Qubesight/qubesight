// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Hub page frame: the same header as PageShell (title, one-line description, tabs) on top, the active tab's page below. Tabs gather
// related views on one page instead of separate menu rows; a tab may be an existing page with its own header and actions (the body fits
// their full-height root layout into the hub).

import React from 'react';
import { useSearchParams } from 'next/navigation';
import { Lock } from 'lucide-react';
import { useI18n } from '@/i18n';
import { HUB_TABS, visibleTabs, gateDenial, lockKeys, roleAllows, type DenialReason, type HubId, type HubTab } from '@/lib/nav';
import { useAccess } from './useAccess';
import { useCapabilities } from '@/lib/capabilities';
import { CapabilityState } from '@/components/CapabilityRouteGuard';
import { PageHeader, useTab, type TabAliases, type TabDef } from './PageShell';

export interface HubState {
  /** Tabs visible to the user. */
  tabs: TabDef[];
  /** Active tab; empty when the requested tab is closed by role or capability. */
  active: string;
  setTab: (id: string) => void;
  /** The tab named in the URL is closed for this installation or role. */
  blocked: boolean;
  /** Why it is closed: role (an admin can grant it) or capability / edition. */
  reason: DenialReason;
}

/** Requested tab after alias resolution: a same-page alias returns the new id; a cross-page alias returns empty (the redirect runs). */
function resolveTabAlias(requested: string, aliases?: TabAliases): string {
  const target = requested && aliases && Object.prototype.hasOwnProperty.call(aliases, requested) ? aliases[requested] : '';
  if (!target) return requested;
  return target.startsWith('/') ? '' : target.split('?')[0];
}

/** Tab state of a hub page: filters the visible tabs, syncs them with ?tab=; old tab ids (aliases) move to their new place. */
export function useHub(hub: HubId, aliases?: TabAliases): HubState {
  const { t } = useI18n();
  const access = useAccess();
  const sp = useSearchParams();
  const all = HUB_TABS[hub] as readonly HubTab[];
  const visible = visibleTabs(all, access);
  const tabs = visible.map((x) => ({ id: x.id, label: t(x.labelKey), more: x.more }));
  const [active, setTab] = useTab(tabs, undefined, aliases);
  const requested = resolveTabAlias(sp.get('tab') || '', aliases);
  const blocked = requested !== '' && all.some((x) => x.id === requested) && !visible.some((x) => x.id === requested);
  const asked = blocked ? all.find((x) => x.id === requested) : undefined;
  const reason: DenialReason = asked ? (gateDenial(asked, access) ?? 'capability') : all.every((x) => !roleAllows(x, access)) ? 'role' : 'capability';
  return { tabs, active: blocked ? '' : active, setTab, blocked, reason };
}

/** Fits the full-height (h-screen) root layout of embedded pages into the hub body. */
const EMBED = '[&>div]:!h-auto [&>div]:!min-h-0 [&>main]:!min-h-0 [&>main]:flex-1 [&>main]:overflow-y-auto';
/** Narrow screens: tab roots centred with `mx-auto` would size to their widest unbreakable content and overflow; force full width. */
const EMBED_NARROW = '[@media(max-width:767px)]:[&>div]:w-full [@media(max-width:767px)]:[&>div]:min-w-0';

/** State shown when a hub tab is closed for this installation or role (same test id as the route guard). */
export function HubBlocked({ reason = 'capability' }: { reason?: DenialReason }) {
  const { t } = useI18n();
  const community = useCapabilities().capabilities?.edition === 'community';
  const k = lockKeys(reason, community);
  return (
    <CapabilityState
      embedded
      icon={Lock}
      title={t(k.title)}
      message={t(k.message)}
      testId="capability-disabled"
    />
  );
}

export function HubShell({
  title,
  subtitle,
  info,
  guide,
  actions,
  hub,
  children,
}: {
  icon?: React.ElementType;
  title: string;
  info?: React.ReactNode;
  guide?: string;
  /** Optional one-line description: what the page is for, not how it works. */
  subtitle?: React.ReactNode;
  /** Optional actions right of the title. */
  actions?: React.ReactNode;
  hub: HubState;
  children: React.ReactNode;
}) {
  const empty = hub.tabs.length === 0;
  return (
    <div className="flex-1 flex flex-col h-screen max-h-screen overflow-hidden bg-background">
      <PageHeader
        title={title}
        subtitle={subtitle}
        info={info}
        guide={guide}
        subtitleOnce
        actions={actions}
        tabs={empty ? undefined : hub.tabs}
        active={hub.active}
        onTab={hub.setTab}
        testId="hub-bar"
      />
      <div className={`flex-1 min-h-0 flex flex-col overflow-y-auto custom-scrollbar ${EMBED} ${EMBED_NARROW}`}>
        {empty || hub.blocked ? <HubBlocked reason={hub.reason} /> : children}
      </div>
    </div>
  );
}

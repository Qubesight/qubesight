// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useEffect } from 'react';
import { useRouter } from 'next/navigation';
import { useAuth } from '@/lib/auth';
import RouteSkeleton from '@/components/shell/RouteSkeleton';
import { prefetchHomeSummary } from '@/lib/homePrefetch';

// "/" has no screen of its own: the Activity summary is the first tab of Dashboards. Old links and bookmarks land here and go on to it with their query.
// The access manager is sent to Identity and Access by AppShell (no data dashboards for that role).
export default function RootRedirect() {
  const router = useRouter();
  const { user, loading } = useAuth();
  // The summary's first reads start now, while the session check and the Dashboards script are still loading.
  useEffect(() => { prefetchHomeSummary(); }, []);
  useEffect(() => {
    if (loading || !user || user.role === 'access_manager') return;
    router.replace(`/dashboards${window.location.search}`);
  }, [loading, user, router]);
  return <RouteSkeleton variant="overview" tabs={0} />;
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useMemo } from 'react';
import { useAuth } from '@/lib/auth';
import { useCapabilities } from '@/lib/capabilities';
import { canonicalRole, type AccessContext } from '@/lib/nav';

/** The current user's role and capability context (the sidebar and hub pages use the same rules). */
export function useAccess(): AccessContext {
  const { capabilities, hasCapability } = useCapabilities();
  const { user } = useAuth();
  const role = canonicalRole(user?.role);
  const live = capabilities?.has_guardium_live === true;
  const archive = capabilities?.has_guardium_archive === true;
  return useMemo(() => ({ hasCapability, hasGuardiumLive: live, hasGuardiumArchive: archive, role }), [hasCapability, live, archive, role]);
}

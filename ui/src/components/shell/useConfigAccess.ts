// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import { useMemo } from 'react';
import { useAuth } from '@/lib/auth';
import { canonicalRole } from '@/lib/nav';

export interface ConfigAccess {
  /** May change product/integration configuration (server-side only the admin: auth.Decide -> ConfigMutationPath). */
  canConfigure: boolean;
  /** Admin or holder of an explicit permission (e.g. 'policies:reinstall', 'reports:export', 'restore:trigger'). */
  can: (permission: string) => boolean;
}

/**
 * Decision on whether to show the edit buttons of configuration screens. Same as the server rule: only the admin changes settings,
 * analyst/DBA work with data (run reports, approve alerts). If user info has not arrived yet, editing stays hidden.
 */
export function useConfigAccess(): ConfigAccess {
  const { user } = useAuth();
  const role = canonicalRole(user?.role);
  const perms = user?.permissions;
  return useMemo(() => {
    const admin = role === 'admin';
    const list = perms ?? [];
    return {
      canConfigure: admin,
      can: (permission: string) => admin || (role !== 'auditor' && (list.includes(permission) || list.includes('all'))),
    };
  }, [role, perms]);
}

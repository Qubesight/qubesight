// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Which of the background reads done by the shell (the strips that run on every page and module info) the role can make.
// access_manager (separation of duties) can only reach account/identity endpoints on the server (cmd/control-plane/internal/auth/decision.go ->
// accessManagerAllowed): licence status, disaster recovery status and Guardium archive environments return 403 to it. These reads are never
// made for that role; otherwise every page would produce a 403 and archive verification would drop module info (and thus the Identity and Access page).
// Pure module (no React/alias imports): scripts/access-manager-ui.test.cjs loads it directly.

/** Shell reads that are closed to the access_manager role on the server (Go: TestAccessManagerShellReadsStayForbidden verifies the same list). */
export const ACCESS_MANAGER_FORBIDDEN_SHELL_READS = ['/api/v1/license', '/api/v1/assurance/restore/status', '/api/v1/guardium/restore/envs'] as const;

/** Can the role make this shell read? true for an unknown/empty role (the server still decides). */
export function shellReadAllowed(role: string | undefined | null, path: string): boolean {
  if ((role || '').trim() !== 'access_manager') return true;
  return !(ACCESS_MANAGER_FORBIDDEN_SHELL_READS as readonly string[]).includes(path);
}

/**
 * In-page reads that the server opens to a few roles only (the handler rejects others with requireRole). A role outside the list never
 * makes the call, so the screen does not produce a 403 and a console error on every open. The Go test TestRoleReadListsMatchServer
 * checks that these lists match the server.
 */
/** GET /api/v1/assurance/notifications/channels: Go notifyReaderRoles (assurance_http_notify.go). */
export const NOTIFY_CHANNELS_READ_ROLES = ['admin', 'auditor'] as const;
/** GET /api/v1/assurance/identity/password-policy: Go identityReaderRoles (assurance_http_identity.go). */
export const PASSWORD_POLICY_READ_ROLES = ['admin', 'access_manager', 'auditor'] as const;

/**
 * Roles the server lets act on monitored data (refresh a Guardium health check, plan and open person tickets): the auditor stays
 * read-only and the account manager has no data access. Screens hide or disable these actions for the other roles.
 */
export const DATA_ACTION_ROLES = ['admin', 'analyst', 'dba'] as const;

/** May this canonical role (lib/nav canonicalRole) make the read? False for an empty role (session not loaded yet); the read runs once the role arrives. */
export function roleMayRead(role: string | undefined | null, roles: readonly string[]): boolean {
  const r = (role || '').trim();
  return r !== '' && roles.includes(r);
}

/**
 * Decision after the second verification of the "no archive" answer in module info (GET /api/v1/guardium/restore/envs).
 * - 'present': the environment list is non-empty -> an archive exists.
 * - 'absent': the list was read and is empty, or the role cannot read the list (401/403) -> the server's answer stands.
 * - 'keep': the read failed temporarily, the previous good answer said an archive existed -> the archive stays.
 * - 'unverified': the read failed and there is no previous good answer -> module info could not be verified.
 */
type ArchiveVerdict = 'present' | 'absent' | 'keep' | 'unverified';

export function archiveVerdict(res: { ok: boolean; status: number; envs?: unknown }, previouslyHadArchive: boolean): ArchiveVerdict {
  if (res.ok && Array.isArray(res.envs)) return res.envs.length > 0 ? 'present' : 'absent';
  if (res.status === 401 || res.status === 403) return 'absent';
  return previouslyHadArchive ? 'keep' : 'unverified';
}

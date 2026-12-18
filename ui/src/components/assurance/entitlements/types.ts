// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// API types of the entitlement inventory (GET/PUT/POST under /api/v1/assurance/entitlements).

export const ENT_API = '/api/v1/assurance/entitlements';

export interface EntSettings {
  target_id: string; enabled: boolean; schedule_time: string; dormant_days: number; next_run_at?: string | null; running: boolean;
  last_run_id: number; last_run_at?: string | null; last_state: string; last_error: string; last_error_en: string;
}
export interface EntWarning { tr: string; en: string }
export interface EntRun {
  id: number; target_id: string; trigger: string; started_by: string; started_at: string; finished_at?: string | null; status: string; engine: string;
  server_version: string; snapshot_run_id: number; principals: number; memberships: number; grants: number; changes: number;
  truncated: string[] | null; warnings: EntWarning[] | null; error: string; error_en: string; unchanged: boolean;
}
export interface EntTarget {
  id: string; name: string; engine: string; supported: boolean; has_credentials: boolean; settings: EntSettings; last_run?: EntRun; hint: { tr: string; en: string };
}
export interface EntPrincipal {
  key: string; name: string; scope: string; kind: string; can_login: boolean; superuser: boolean; system: boolean; locked: boolean | null; expired: boolean | null;
  privileged: boolean; dormant: boolean; roles: string[]; effective_roles: number; grants: number; sensitive_grants: number; login: string;
  password_changed_at?: string | null; valid_until?: string | null; last_login?: string | null; last_activity?: string | null; first_seen?: string | null;
}
export interface EntReason { kind: string; detail: string; via: string[] | null; set_role: boolean }
export interface EntGrant {
  grantee: string; privilege: string; level: string; db: string; schema: string; object: string; column: string; grantable: boolean; deny: boolean; implicit: boolean;
}
export interface EntGrantView extends EntGrant { text: string; via: string[]; sensitive: boolean; privileged: boolean }
export interface EntRoleView { key: string; name: string; via: string[]; set_role: boolean; admin_option: boolean }
export interface EntDetail {
  principal: { key: string; name: string; kind: string; scope: string; can_login: boolean; superuser: boolean };
  roles: EntRoleView[]; members: string[]; grants: EntGrantView[]; reasons: EntReason[];
}
export interface EntPrivRow { key: string; name: string; scope: string; kind: string; can_login: boolean; system: boolean; locked: boolean | null; dormant: boolean; reasons: EntReason[] }
export interface EntSensRow { db: string; schema: string; table: string; readers: number; partial: number; direct: number; privileges: string[] }
export interface EntAccess {
  principal: string; name: string; kind: string; scope: string; can_login: boolean; locked: boolean; reason: string; grant?: EntGrant; via: string[] | null;
  via_names: string[] | null; set_role: boolean; partial: boolean; columns?: string[]; denied: boolean;
}
export interface EntChange {
  id: number; target_id: string; run_id: number; at: string; kind: string; severity: string; principal_key: string; principal_name: string;
  privileged: boolean; sensitive: boolean; subject: string;
}

/** Display name of an object: empty parts are skipped (MySQL has no schema; in Oracle the database is the schema). */
export function objName(db?: string, schema?: string, table?: string, column?: string): string {
  return [db, schema && schema !== db ? schema : '', table, column].filter(Boolean).join('.');
}

export const ENGINE_LABEL: Record<string, string> = { postgresql: 'PostgreSQL', mysql: 'MySQL / MariaDB', sqlserver: 'SQL Server', oracle: 'Oracle', mongodb: 'MongoDB' };

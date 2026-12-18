// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import type { Loc, Status } from '../shared';

export interface UserView {
  id: string;
  username: string;
  display_name: string;
  email: string;
  person_ref: string;
  role: string;
  auth_source: string;
  status: 'active' | 'disabled' | 'locked';
  disabled: boolean;
  locked: boolean;
  locked_until: string | null;
  failed_attempts: number;
  must_change_password: boolean;
  password_changed_at: string | null;
  password_age_days: number | null;
  password_expires_at: string | null;
  password_policy_ok: boolean | null;
  last_login_at: string | null;
  last_login_ip: string;
  mfa_enabled: boolean;
  /** SSO account: the second factor happens at the identity provider, so it is exempt from the built-in MFA. */
  mfa_exempt?: boolean;
  /** The MFA policy requires it for this account. */
  mfa_required?: boolean;
  permissions: string[];
  created_at: string;
  created_by: string;
  local_login_blocked: boolean;
}

export interface PasswordPolicy {
  min_length: number;
  min_classes: number;
  history_count: number;
  max_age_days: number;
  min_age_hours: number;
  lockout_threshold: number;
  lockout_minutes: number;
  idle_timeout_minutes: number;
  session_max_hours: number;
  deny_username: boolean;
  deny_common: boolean;
  enforce_on_login: boolean;
}

export interface PolicyCheck {
  key: string;
  title: Loc;
  standard: string;
  required: string;
  actual: string;
  /** English form of language-bound values such as yes/no; absent when the value is numeric and the same in both languages. */
  required_en?: string;
  actual_en?: string;
  met: boolean;
  implemented: boolean;
}

export interface Finding {
  key: string;
  severity: 'high' | 'medium' | 'low' | 'info';
  title: Loc;
  detail: Loc;
  users?: string[];
}

export interface LdapSummary {
  configured: boolean;
  enabled: boolean;
  host: string;
  transport: string;
  mappings: number;
  /** Number of per-user (group-less) role mappings. */
  user_mappings?: number;
  auto_provision: boolean;
  /** Enabled local admin/access_manager accounts that can still sign in with a local password while LDAP is on. */
  break_glass_accounts: number;
  /** Enabled local accounts whose local sign-in is blocked by LDAP (or will be once it is enabled). */
  blocked_local_accounts: string[];
  directory_users: number;
  last_test_at: string | null;
  last_test_ok: boolean | null;
  last_test_by: string;
  insecure_skip_verify: boolean;
}

export interface MfaPolicyState {
  enabled: boolean;
  /** none | admins | all */
  required: 'none' | 'admins' | 'all' | string;
  updated_by?: string;
  updated_at?: string;
}

export interface MfaPendingUser {
  username: string;
  role: string;
  auth_source: string;
  /** Required by policy: the next request hits the enrolment gate. */
  required: boolean;
}

/** Two-step verification policy and coverage summary (holds no secrets). */
export interface MfaSummary {
  policy: MfaPolicyState;
  configured: boolean;
  eligible: number;
  enrolled: number;
  exempt_sso: number;
  privileged: number;
  privileged_enrolled: number;
  pending: MfaPendingUser[];
  pending_total: number;
}

export interface MfaPolicyView extends MfaSummary {
  defaults: MfaPolicyState;
  /** Whether the requesting admin has MFA on their own account (required before enforcement can be saved). */
  self_enrolled: boolean;
}

export interface IdentityOverview {
  totals: {
    users: number;
    active: number;
    disabled: number;
    locked: number;
    never_logged_in: number;
    stale_90d: number;
    must_change: number;
    noncompliant_password: number;
    unknown_password_age: number;
    expired_password: number;
    mfa_enabled: number;
    by_role: Record<string, number>;
    by_source: Record<string, number>;
    active_sessions: number;
  };
  policy: PasswordPolicy;
  policy_configured: boolean;
  policy_checks: PolicyCheck[];
  mfa?: MfaSummary;
  ldap: LdapSummary;
  sod: { enforced: boolean; verdict: string; access_managers: number; admins: number; person_conflicts: number };
  findings: Finding[];
}

export interface SoDCheck {
  key: string;
  status: Status;
  title: Loc;
  detail: Loc;
  evidence?: unknown;
}

export interface SoDEvent {
  seq: number;
  occurred_at: string;
  action: string;
  outcome: string;
  actor: string;
  actor_role: string;
  target_type: string;
  target_id: string;
  http_path: string;
  details: Record<string, unknown>;
}

export interface SoDReport {
  verdict: 'compliant' | 'partial' | 'non_compliant';
  enforced: boolean;
  enforced_since: string | null;
  enforced_by: string;
  policy: { enforce: boolean; conflicts: [string, string][] };
  checks: SoDCheck[];
  roles: { role: string; active: number; accounts: { username: string; display_name: string; source: string; person_ref: string; disabled: boolean; last_login_at: string | null }[] }[];
  conflicts: { person: string; accounts: string[]; roles: string[]; pairs: [string, string][] }[];
  matrix: {
    roles: string[];
    areas: { key: string; title: Loc; method: string; path: string }[];
    cells: Record<string, Record<string, { allowed: boolean; reason?: Loc | string; reason_loc?: Loc }>>;
    source: Loc;
  };
  actions_90d: { actor_role: string; action: string; outcome: string; count: number; last_at: string }[];
  denied_attempts: SoDEvent[];
  change_log: SoDEvent[];
  generated_at: string;
}

export const ROLES = ['admin', 'access_manager', 'analyst', 'dba', 'auditor'] as const;

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/** Secret-clear list and save body of the channel form (ChannelsTab; checked by scripts/channel-body.test.cjs). */

/** Endpoint settings of a channel; which fields apply depends on the channel type. */
export interface ChannelConfig {
  host?: string;
  port?: number;
  security?: string;
  from?: string;
  to?: string[];
  username?: string;
  subject_prefix?: string;
  timeout_seconds?: number;
  network?: string;
  address?: string;
  format?: string;
  facility?: string;
  hostname?: string;
  app_name?: string;
  server_name?: string;
  ca_pem?: string;
  insecure_skip_verify?: boolean;
  url?: string;
}

/** The channel being edited in the form. `secrets` holds only newly typed values; stored ones are never sent back by the server. */
export interface ChannelDraft {
  name: string;
  type: string;
  enabled: boolean;
  config: ChannelConfig;
  secrets: Record<string, string>;
  secrets_set?: Record<string, boolean>;
  clear_secrets?: string[];
  min_severity: string;
  categories?: string[];
  audit_forward: boolean;
  audit_categories: string[];
  include_sql: boolean;
  rate_limit_per_min: number;
}

/** Adds a stored secret to the delete list, or takes it off again (delete / undo). */
export function toggleClearSecret(list: string[] | undefined, key: string): string[] {
  const cur = list || [];
  return cur.includes(key) ? cur.filter((x) => x !== key) : [...cur, key];
}

/**
 * Save request body. clear_secrets is sent only for an existing channel and only for fields without a new value: the server writes new
 * values first and deletes afterwards, so a field that got a new value must not be deleted. When the endpoint (server, address, user)
 * changes the server does not send the stored value to the new target; the administrator enters it again or deletes it here.
 */
export function channelSaveBody(edit: ChannelDraft, editId: string): Record<string, unknown> {
  const secrets: Record<string, string> = edit.secrets || {};
  const clearSecrets = (edit.clear_secrets || []).filter((k) => !secrets[k]);
  return {
    name: edit.name,
    type: edit.type,
    enabled: edit.enabled,
    config: edit.config,
    secrets,
    ...(editId && clearSecrets.length ? { clear_secrets: clearSecrets } : {}),
    min_severity: edit.min_severity,
    categories: edit.categories || [],
    audit_forward: edit.audit_forward,
    audit_categories: edit.audit_categories || [],
    include_sql: edit.include_sql,
    rate_limit_per_min: edit.rate_limit_per_min,
  };
}

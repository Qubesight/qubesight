// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Edition matrix (single source for the comparison table and the "With Enterprise you also get" card). Mirrors docs/EDITIONS.md.
import type { CapabilityID } from '@/lib/capabilities';

const yes = true;
const no = false;

/** Cell: true = included, false = not included, object = translated text value. */
export type Cell = boolean | { key: string };

export interface Row {
  key: string;
  ce: Cell;
  ee: Cell;
  /** Enterprise-category capability ids this row stands for (checked against the server registry by ui/scripts/edition-matrix.test.cjs). */
  caps?: CapabilityID[];
}

export interface Group {
  key: string;
  rows: Row[];
}

export const EDITION_MATRIX: Group[] = [
  {
    key: 'ingest',
    rows: [
      { key: 'ingestCore', ce: yes, ee: yes },
      { key: 'ingestCloud', ce: no, ee: yes, caps: ['ingest_kinesis','ingest_eventhub'] },
    ],
  },
  {
    key: 'analysis',
    rows: [
      { key: 'analysis', ce: yes, ee: yes },
      { key: 'ask', ce: yes, ee: yes },
      { key: 'ownModel', ce: no, ee: yes, caps: ['external_llm'] },
      { key: 'exportScreen', ce: yes, ee: yes },
      { key: 'mcp', ce: no, ee: yes, caps: ['mcp_server'] },
      { key: 'orchestration', ce: no, ee: yes, caps: ['orchestration'] },
      { key: 'scheduled', ce: no, ee: yes, caps: ['scheduled_reports'] },
    ],
  },
  {
    key: 'alerts',
    rows: [
      { key: 'alertRules', ce: yes, ee: yes },
      { key: 'alertChannels', ce: no, ee: yes, caps: ['alert_delivery'] },
      { key: 'deadMan', ce: no, ee: yes, caps: ['dead_mans_switch'] },
      { key: 'reportAlerts', ce: no, ee: yes, caps: ['report_alerts'] },
      { key: 'tickets', ce: no, ee: yes, caps: ['ai_tickets'] },
      { key: 'changeRecon', ce: no, ee: yes, caps: ['change_reconciliation'] },
    ],
  },
  {
    key: 'guardium',
    rows: [
      { key: 'gManual', ce: yes, ee: yes },
      { key: 'gAuto', ce: no, ee: yes, caps: ['guardium_management'] },
      { key: 'gMgmt', ce: no, ee: yes, caps: ['guardium_management'] },
    ],
  },
  {
    key: 'sensitive',
    rows: [
      { key: 'sLog', ce: yes, ee: yes },
      { key: 'sScan', ce: no, ee: yes, caps: ['active_sensitive_scan'] },
      { key: 'sReview', ce: no, ee: yes, caps: ['sensitive_ai_review'] },
      { key: 'masking', ce: no, ee: yes, caps: ['data_masking'] },
      { key: 'entitlements', ce: no, ee: yes, caps: ['entitlements'] },
    ],
  },
  {
    key: 'identity',
    rows: [
      { key: 'iLocal', ce: yes, ee: yes },
      { key: 'iLdap', ce: yes, ee: yes },
      { key: 'iSso', ce: no, ee: yes, caps: ['enterprise_auth'] },
    ],
  },
  {
    key: 'storage',
    rows: [
      { key: 'tiers', ce: yes, ee: yes },
      { key: 'backup', ce: yes, ee: yes },
      { key: 'vault', ce: no, ee: yes, caps: ['immutable_vault'] },
      { key: 'dr', ce: no, ee: yes, caps: ['disaster_recovery'] },
      { key: 'ha', ce: no, ee: yes, caps: ['ha_cluster'] },
    ],
  },
  {
    key: 'product',
    rows: [
      { key: 'auditView', ce: yes, ee: yes },
      { key: 'auditExport', ce: no, ee: yes, caps: ['audit_export'] },
      { key: 'patch', ce: yes, ee: yes },
      { key: 'autoUpdate', ce: yes, ee: yes },
      { key: 'limits', ce: { key: 'unlimited' }, ee: { key: 'perDb' } },
      { key: 'support', ce: { key: 'community' }, ee: { key: 'sla' } },
      { key: 'license', ce: { key: 'bsl' }, ee: { key: 'commercial' } },
    ],
  },
];


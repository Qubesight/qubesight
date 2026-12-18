// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Settings -> Web certificate: types of the control-plane /api/v1/admin/tls responses (Go: internal/tlsmgr and internal/api/tls_admin.go).
// Go nil slices arrive as JSON null, so list fields are typed `| null` and read with `?? []`.

export interface ChainCert {
  subject: string;
  issuer: string;
  not_after: string;
  fingerprint_sha256: string;
  is_ca: boolean;
}

/** cluster: the cluster-wide certificate of an HA cluster (the control plane installs it on every node's gateway). */
export type CertSource = 'self-signed' | 'installer' | 'custom' | 'cluster';

export interface CertInfo {
  id?: string;
  source?: CertSource | string;
  subject: string;
  common_name: string;
  issuer: string;
  issuer_common_name: string;
  dns_names: string[] | null;
  ip_addresses: string[] | null;
  serial: string;
  not_before: string;
  not_after: string;
  days_left: number;
  key_type: string;
  signature_algorithm: string;
  fingerprint_sha256: string;
  self_signed: boolean;
  chain: ChainCert[] | null;
  applied_at?: string;
}

export interface CsrInfo {
  common_name: string;
  hosts: string[] | null;
  key_type: string;
  created_at: string;
  csr_pem: string;
}

export interface TlsStatus {
  active: CertInfo;
  previous?: CertInfo | null;
  persistent: boolean;
  hosts: string[] | null;
  pending_csr?: CsrInfo | null;
  min_tls_version: string;
}

/** The cluster-wide certificate (HA cluster only; Go: internal/api/tls_cluster.go). */
export interface ClusterCertInfo {
  fingerprint_sha256: string;
  common_name: string;
  not_after: string;
  origin: string;
  set_at: string;
  set_by: string;
  node: string;
  /** adopt | apply | regenerate | rollback | renew */
  reason: string;
}

/** in_sync: serves the cluster certificate; different: another certificate; error: sync failed; stale: report is old; unknown: never reported; pending: no cluster certificate yet. */
export type ClusterNodeState = 'in_sync' | 'different' | 'error' | 'stale' | 'unknown' | 'pending';

export interface ClusterNode {
  name: string;
  address: string;
  current: boolean;
  state: ClusterNodeState | string;
  fingerprint_sha256?: string;
  source?: string;
  error?: string;
  checked_at?: string;
}

export interface ClusterView {
  node?: string;
  /** store_unavailable: the cluster state could not be read from PostgreSQL. */
  error?: string;
  certificate?: ClusterCertInfo | null;
  nodes?: ClusterNode[] | null;
  in_sync?: number;
  total?: number;
  hosts?: string[] | null;
  /** Node / virtual IP / DNS names the uploaded cluster certificate (which the product cannot renew) does not cover. */
  uncovered_hosts?: string[] | null;
}

/** Cluster part of a change response. */
export interface ClusterResult {
  stored: boolean;
  fingerprint_sha256?: string;
  error?: string;
}

/** GET /api/v1/admin/tls */
export interface TlsState {
  manageable: boolean;
  /** When manageable=false: not_configured | gateway_unreachable | token_mismatch */
  reason?: string;
  /** false: the gateway serves plain HTTP (GATEWAY_TLS=off). */
  enabled?: boolean;
  status?: TlsStatus;
  /** The name/address the administrator reached the UI through, and whether the certificate covers it. */
  current_host?: string;
  current_host_covered?: boolean | null;
  /** Cluster only. */
  cluster?: ClusterView | null;
  /** The installation's root certificate (UI certificates are issued from it; trusted once). */
  product_ca?: ProductCA | null;
}

export interface ProductCA {
  fingerprint_sha256: string;
  common_name: string;
  not_after: string;
  download: string;
  active_from_ca?: boolean;
}

export type FindingLevel = 'error' | 'warning' | 'info';

export interface Finding {
  level: FindingLevel;
  code: string;
  detail?: string;
}

export interface Report {
  ok: boolean;
  findings: Finding[] | null;
  info?: CertInfo | null;
}

export interface SelfCheck {
  ok: boolean;
  skipped?: boolean;
  detail?: string;
}

/** Known error codes (tls.err.*); an unknown code is shown as "internal". */
export const KNOWN_ERRORS = [
  'tls_not_configured', 'tls_service_rejected', 'tls_gateway_unavailable', 'tls_management_disabled', 'tls_disabled', 'too_large', 'bad_request', 'no_previous',
  'generate_failed', 'csr_failed', 'apply_failed', 'rollback_failed', 'tls_cluster_unavailable', 'tls_cluster_store_failed', 'no_certificate', 'install_failed', 'dns_leaf_rejected', 'forbidden', 'network', 'internal',
] as const;

export function errorCode(code: string): string {
  return (KNOWN_ERRORS as readonly string[]).includes(code) ? code : 'internal';
}

/** Largest certificate/key file accepted (same as the server limit: 256 KB). */
export const MAX_PEM_BYTES = 256 * 1024;

/** Turns a comma-, space- or newline-separated name list into an array without duplicates. */
export function splitHosts(text: string): string[] {
  const out: string[] = [];
  for (const part of text.split(/[\s,;]+/)) {
    const h = part.trim();
    if (h && !out.some((x) => x.toLowerCase() === h.toLowerCase())) out.push(h);
  }
  return out;
}

/** Splits findings by severity. */
export function groupFindings(findings: Finding[] | null | undefined): Record<FindingLevel, Finding[]> {
  const out: Record<FindingLevel, Finding[]> = { error: [], warning: [], info: [] };
  for (const f of findings ?? []) (out[f.level] ?? out.info).push(f);
  return out;
}

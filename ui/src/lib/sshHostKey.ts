// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// SSH host key confirmation. Connections to the Guardium CLI (CM, collector) and the archive server stop without sending a password if the key is unconfirmed or
// changed, and return the presented fingerprint (409 body or the last line of the bootstrap flow:
// host_key_unknown / host_key_changed / fingerprint - same fields as the SFTP backup location flow). If the admin sees and confirms the fingerprint the request
// is repeated with host_key_fingerprint and the server pins the key.

interface SSHHostKeyPrompt {
  fingerprint: string;
  key_type?: string;
  host_key_address?: string;
  host_key_unknown?: boolean;
  host_key_changed?: boolean;
}

type Translate = (key: string, params?: Record<string, string | number>) => string;

/** Returns the fields if the body (object or JSON text) asks for host key confirmation, null if not. */
export function sshHostKeyPrompt(body: unknown): SSHHostKeyPrompt | null {
  let rec: unknown = body;
  if (typeof body === 'string') {
    try {
      rec = JSON.parse(body);
    } catch {
      return null;
    }
  }
  if (!rec || typeof rec !== 'object' || Array.isArray(rec)) return null;
  const r = rec as Record<string, unknown>;
  if (r.host_key_unknown !== true && r.host_key_changed !== true) return null;
  if (typeof r.fingerprint !== 'string' || !r.fingerprint) return null;
  return {
    fingerprint: r.fingerprint,
    key_type: typeof r.key_type === 'string' ? r.key_type : undefined,
    host_key_address: typeof r.host_key_address === 'string' ? r.host_key_address : undefined,
    host_key_unknown: r.host_key_unknown === true,
    host_key_changed: r.host_key_changed === true,
  };
}

/** In-app confirmation dialog (components/ui/ConfirmModal -> useConfirm). */
type AskConfirm = (o: {
  title: string;
  body?: string;
  confirmLabel?: string;
  tone?: 'danger' | 'primary';
}) => Promise<boolean>;

/** Shows the fingerprint in the app's confirmation dialog and asks the admin; true if confirmed. */
export async function confirmSSHHostKey(p: SSHHostKeyPrompt, t: Translate, ask: AskConfirm, fallbackAddress = ''): Promise<boolean> {
  const changed = !!p.host_key_changed;
  const params = { address: p.host_key_address || fallbackAddress, fp: p.fingerprint, type: p.key_type || 'ssh' };
  return ask({
    title: t(changed ? 'guardWs.sshHostKeyChangedTitle' : 'guardWs.sshHostKeyUnknownTitle', params),
    body: t(changed ? 'guardWs.sshHostKeyChanged' : 'guardWs.sshHostKeyUnknown', params),
    confirmLabel: t('guardWs.sshHostKeyAccept'),
    tone: changed ? 'danger' : 'primary',
  });
}

/**
 * send(fingerprint?) sends the request. If the response asks for host key confirmation (promptOf) the admin is asked; if confirmed the request is repeated
 * once with the fingerprint, if rejected an error is thrown. If no confirmation is needed the first response is returned as is.
 */
export async function withSSHHostKeyConfirm<R>(
  send: (fingerprint?: string) => Promise<R>,
  promptOf: (r: R) => SSHHostKeyPrompt | null,
  t: Translate,
  ask: AskConfirm,
  fallbackAddress = ''
): Promise<R> {
  const first = await send();
  const p = promptOf(first);
  if (!p) return first;
  if (!(await confirmSSHHostKey(p, t, ask, fallbackAddress))) throw new Error(t('guardWs.sshHostKeyRejected'));
  return send(p.fingerprint);
}

/** Confirmation request in the fetchWithRetry result: 409 and host key fields in the body. */
export function sshHostKeyPromptOfResult(r: { status: number; error: string | null }): SSHHostKeyPrompt | null {
  return r.status === 409 ? sshHostKeyPrompt(r.error) : null;
}

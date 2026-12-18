// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// HTTP side of the per-user preference store: GET / PUT / DELETE /api/v1/me/preferences/{key}. Open to every signed-in role.
import { CSRF_HEADER, readCsrfToken } from '@/lib/csrf';
import type { PrefApi, PrefReply } from '@/components/dashboards/layoutSync';

const url = (key: string) => `/api/v1/me/preferences/${encodeURIComponent(key)}`;
const isJson = (r: Response) => (r.headers.get('content-type') || '').includes('json');

async function call(method: 'GET' | 'PUT' | 'DELETE', key: string, body?: unknown): Promise<PrefReply> {
  const headers: Record<string, string> = {};
  if (body !== undefined) headers['Content-Type'] = 'application/json';
  if (method !== 'GET') { const tok = readCsrfToken(); if (tok) headers[CSRF_HEADER] = tok; }
  const res = await fetch(url(key), { method, headers, credentials: 'same-origin', body: body === undefined ? undefined : JSON.stringify({ value: body }) });
  const json = isJson(res);
  if ((method === 'GET' || method === 'PUT') && res.status === 200 && json) {
    const b = (await res.json().catch(() => null)) as { value?: unknown } | null;
    return { status: 200, json, value: b?.value };
  }
  return { status: res.status, json };
}

export const prefApi: PrefApi = {
  get: (key) => call('GET', key),
  put: (key, value) => call('PUT', key, value),
  del: (key) => call('DELETE', key),
};

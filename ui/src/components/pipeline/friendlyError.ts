// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// How a server error is shown on the Pipeline screens. 502/503/504 and "upstream_unavailable" (the backend is restarting or a proxy answers
// 503) are shown as a readable sentence + "Try again", not as a raw code; the code is a small detail.

const SERVER_DOWN = '__qs_server_down__';

/** Response error -> Error. When the server is unreachable the message starts with the SERVER_DOWN marker (detail after it). */
export async function responseError(res: Response, textOf: (t: string) => string): Promise<Error> {
  const body = await res.text().catch(() => '');
  if (res.status === 502 || res.status === 503 || res.status === 504 || /upstream_unavailable/i.test(body)) {
    return new Error(`${SERVER_DOWN}HTTP ${res.status}${/upstream_unavailable/i.test(body) ? ' (upstream_unavailable)' : ''}`);
  }
  return new Error(textOf(body) || `HTTP ${res.status}`);
}

/** A network error (rejected fetch) also counts as server unreachable. */
export function errorText(e: unknown): string {
  if (e instanceof TypeError) return `${SERVER_DOWN}${e.message}`;
  return e instanceof Error ? e.message : String(e);
}

export function isServerDown(msg: string | null | undefined): boolean {
  return !!msg && (msg.startsWith(SERVER_DOWN) || /upstream_unavailable/i.test(msg));
}

export function serverDownDetail(msg: string): string {
  return msg.startsWith(SERVER_DOWN) ? msg.slice(SERVER_DOWN.length) : msg;
}

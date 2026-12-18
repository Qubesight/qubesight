// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/**
 * Validates the path to return to after login: only an in-app path starting with a single slash is accepted (no open redirect).
 * Same rule as safeReturnTo on the server (internal/auth/sso_handlers.go): "//host", "https://host", backslash, control characters,
 * paths longer than 512 characters and login/API paths are replaced by "/".
 */
export function safeRedirect(raw: string | null | undefined): string {
  const v = (raw ?? '').trim();
  if (!v || v.length > 512 || v[0] !== '/' || v.startsWith('//')) return '/';
  if (/[\\\u0000-\u001f\u007f-\u009f]/.test(v)) return '/';
  if (v === '/login' || v.startsWith('/login?') || v.startsWith('/login/') || v.startsWith('/api/')) return '/';
  return v;
}

// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

// Pages that open without a session, and when the shell asks the server for the session. Pure module (no React/alias imports) so a
// script test can load it directly.
// - /r/<token> (ticket reply link): the token is bound to one ticket and one recipient; the page uses no session, so
//   /api/v1/auth/me is never asked here.
// - /login needs no session either; signing in returns the user, and the session is read once afterwards.
// - /licenses (third-party licences and the MinIO source offer) is public: anyone reaching the product may read it.
// - /a/<token> (mail approval link) is public, but with an open session it goes to the signed-in endpoint: the session is still asked.

/** Is this a page that never asks for session info? */
export function isSessionlessPath(pathname: string | null | undefined): boolean {
  return (pathname || '').startsWith('/r/');
}

/** Public pages drawn without the app frame; a signed-in user keeps the session while reading them. */
export const PUBLIC_PAGES: readonly string[] = ['/login', '/licenses'];

/** Pages on which the shell does not ask /api/v1/auth/me by itself. */
export function skipsSessionCheck(pathname: string | null | undefined): boolean {
  return isSessionlessPath(pathname) || PUBLIC_PAGES.includes(pathname || '');
}

/**
 * Must the shell ask /api/v1/auth/me now? The session is read once per page load: in-app navigation does not ask again. A new read
 * becomes due only after an event that can change the session (sign-in, sign-out, a 401 from another call): `checked` is reset then.
 */
export function shouldCheckSession(pathname: string | null | undefined, checked: boolean): boolean {
  return !checked && !skipsSessionCheck(pathname);
}


/** A tab that comes back (visible again, window focused) reads the session again at most this often: an admin's role change shows. */
export const RETURN_RECHECK_MS = 5 * 60_000;
/** A 403 from an API call reads the session again at most this often. */
export const FORBIDDEN_RECHECK_MS = 60_000;

/**
 * Must the session be read again now, for a signed-in user on a page that reads the session? `lastAt` is the time of the last read for
 * this reason (0 = never). Returning to the tab is measured against the last session read of any kind; a 403 against the last 403 re-read.
 */
export function shouldRecheckSession(reason: 'return' | 'forbidden', now: number, lastAt: number, signedIn: boolean, pathname: string | null | undefined): boolean {
  if (!signedIn || skipsSessionCheck(pathname)) return false;
  const gap = reason === 'return' ? RETURN_RECHECK_MS : FORBIDDEN_RECHECK_MS;
  return now - lastAt >= gap;
}

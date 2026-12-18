// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { createContext, useContext, useState, useEffect, useCallback, useRef } from 'react';
import { useRouter, usePathname } from 'next/navigation';
import { invalidateCache } from './cache';
import { translate } from '@/i18n';
import { CSRF_HEADER, readCsrfToken } from './csrf';
import { isSessionlessPath, shouldCheckSession, shouldRecheckSession } from './publicPaths';
import { FORBIDDEN_EVENT } from './netwatch';

interface UserDTO {
  id: string;
  username: string;
  role: 'admin' | 'analyst' | 'dba' | 'auditor' | 'access_manager' | 'operator' | 'viewer' | string;
  permissions?: string[];
  groups?: string[];
  display_name?: string;
  /** The account's email address (if any). */
  email?: string;
  auth_method?: string;
  /** Temporary/expired password: until the password is changed only /change-password is open. */
  must_change_password?: boolean;
  /** Idle timeout from the password policy (minutes); 0/absent = off. */
  idle_timeout_minutes?: number;
  /** Two-step verification is mandatory for this account by policy and the account has no MFA: until MFA is set up only /account/security is open. */
  mfa_enrollment_required?: boolean;
}

/** Second step after a correct password: the one-time token is kept in memory only (a page reload repeats the password step). */
export interface MfaChallenge {
  token: string;
  /** Remaining validity of the token (seconds). */
  expiresIn: number;
}

export interface LoginResult {
  ok: boolean;
  error?: string;
  /** The server's machine-readable error code (account_locked, account_disabled, no_role_mapped, directory_unavailable, local_login_disabled, invalid_credentials, mfa_invalid_code, mfa_challenge_expired...). */
  code?: string;
  /** Seconds remaining before a retry for a locked account (Retry-After). */
  retryAfterSeconds?: number;
  /** Password correct but the second step (authenticator code) is pending: the session was NOT opened; the login page shows the code step. */
  mfa?: MfaChallenge;
  /** Login completed but policy requires MFA enrollment: the user is redirected to /account/security. */
  mfaEnrollmentRequired?: true;
  /** Login completed with a recovery code: number of recovery codes left. */
  recoveryCodesRemaining?: number;
}

interface AuthContextType {
  user: UserDTO | null;
  loading: boolean;
  isAuthenticated: boolean;
  login: (username: string, password: string) => Promise<LoginResult>;
  /** Second login step: the token from the password step + a 6-digit code (or recovery code). */
  verifyMfa: (token: string, code: string) => Promise<LoginResult>;
  logout: (reason?: string) => Promise<void>;
  checkAuth: () => Promise<void>;
  /**
   * Reads the session again without signing out on a network error: the user (role, permissions) is updated, a 401 signs out. Used by
   * the idle guard's keep-alive and by the re-reads on tab return and after a 403.
   */
  refreshSession: () => Promise<void>;
}

const AuthContext = createContext<AuthContextType | undefined>(undefined);

// Turns login failures (password step and second step) into a UI result: known codes become localized, actionable messages,
// unknown ones carry the server message.
function loginFailureResult(res: Response, errJson: any): LoginResult {
  const code: string = typeof errJson.error === 'string' ? errJson.error : '';
  const retryAfterSeconds = Number(res.headers.get('Retry-After')) || undefined;
  const known: Record<string, string> = {
    account_locked: 'assurance.auth.errors.locked',
    account_disabled: 'assurance.auth.errors.disabled',
    no_role_mapped: 'assurance.auth.errors.noRole',
    directory_unavailable: 'assurance.auth.errors.directory',
    local_login_disabled: 'assurance.auth.errors.localDisabled',
    mfa_invalid_code: 'mfa.login.errors.invalid',
    mfa_challenge_expired: 'mfa.login.errors.expired',
    mfa_unavailable: 'mfa.login.errors.unavailable',
    login_unavailable: 'login.errors.codes.login_unavailable',
  };
  let error: string;
  if (code === 'account_locked') {
    const mins = Math.max(1, Math.ceil((retryAfterSeconds || 60) / 60));
    error = translate('assurance.auth.errors.locked', { n: mins });
  } else if (known[code]) {
    error = translate(known[code]);
  } else {
    error = errJson.message || translate('i18nExtra.lib.loginInvalid');
  }
  return { ok: false, error, code, retryAfterSeconds };
}

export function AuthProvider({ children }: { children: React.ReactNode }) {
  const [user, setUser] = useState<UserDTO | null>(null);
  const [loading, setLoading] = useState(true);
  const router = useRouter();
  const pathname = usePathname();

  // Time of the last session read (any reason) and of the last re-read caused by a 403.
  const lastReadAt = useRef(0);
  const lastForbiddenAt = useRef(0);

  const checkAuth = useCallback(async () => {
    try {
      lastReadAt.current = Date.now();
      const res = await fetch('/api/v1/auth/me', {
        credentials: 'include',
        headers: { 'Accept': 'application/json' },
      });
      if (res.ok) {
        const data = await res.json();
        setUser(data);
      } else {
        setUser(null);
      }
    } catch {
      setUser(null);
    } finally {
      setLoading(false);
    }
  }, []);

  // Sessionless page (the /r/ ticket reply): the session is not asked and there is no user (lib/publicPaths).
  const sessionless = isSessionlessPath(pathname);
  // The session is read once per page load, not on every in-app navigation; sign-in, sign-out and a 401 make the next read due.
  const checked = useRef(false);
  const [checkDue, setCheckDue] = useState(0);
  const pathRef = useRef(pathname);
  pathRef.current = pathname;

  useEffect(() => {
    if (sessionless) {
      setUser(null);
      setLoading(false);
      return;
    }
    if (!shouldCheckSession(pathname, checked.current)) return;
    checked.current = true;
    void checkAuth();
  }, [checkAuth, pathname, sessionless, checkDue]);

  // Listen for unauthorized 401 events dispatched from API calls
  useEffect(() => {
    const handleUnauthorized = () => {
      invalidateCache(); // the previous session's API responses (report rows, device lists ...) must not stay in memory/sessionStorage
      setUser(null);
      checked.current = false;
      if (pathRef.current !== '/login') {
        router.push('/login');
      }
    };
    window.addEventListener('qubesight:unauthorized', handleUnauthorized);
    return () => {
      window.removeEventListener('qubesight:unauthorized', handleUnauthorized);
    };
  }, [router]);

  const refreshSession = useCallback(async () => {
    lastReadAt.current = Date.now();
    try {
      const res = await fetch('/api/v1/auth/me', { credentials: 'include', headers: { Accept: 'application/json' } });
      if (res.ok) setUser(await res.json());
      else if (res.status === 401) window.dispatchEvent(new CustomEvent('qubesight:unauthorized'));
    } catch {
      // network error: keep the current session state; the next re-read tries again
    }
  }, []);

  // An administrator may change this account's role while the tab is open: the session is read again when the tab comes back (visible
  // again or the window regains focus; at most every 5 minutes) and after a 403 from an API call (at most once a minute).
  const signedIn = !!user;
  useEffect(() => {
    if (sessionless) return undefined;
    const onReturn = () => {
      if (document.visibilityState !== 'visible') return;
      if (shouldRecheckSession('return', Date.now(), lastReadAt.current, signedIn, pathRef.current)) void refreshSession();
    };
    const onForbidden = () => {
      const now = Date.now();
      if (!shouldRecheckSession('forbidden', now, lastForbiddenAt.current, signedIn, pathRef.current)) return;
      lastForbiddenAt.current = now;
      void refreshSession();
    };
    document.addEventListener('visibilitychange', onReturn);
    window.addEventListener('focus', onReturn);
    window.addEventListener(FORBIDDEN_EVENT, onForbidden);
    return () => {
      document.removeEventListener('visibilitychange', onReturn);
      window.removeEventListener('focus', onReturn);
      window.removeEventListener(FORBIDDEN_EVENT, onForbidden);
    };
  }, [sessionless, signedIn, refreshSession]);

  // Common end of a successful login (password step or second step): the CSRF token is stored, the session owner is set up.
  const completeLogin = (data: any): LoginResult => {
    invalidateCache(); // if another user signs in in the same tab, they must not see the previous user's cache
    if (typeof localStorage !== 'undefined' && data.csrf_token) {
      localStorage.setItem('qubesight_csrf', data.csrf_token);
    }
    const enrollmentRequired = !!data.mfa_enrollment_required;
    setUser({
      ...data.user,
      must_change_password: !!data.must_change_password,
      idle_timeout_minutes: data.idle_timeout_minutes,
      ...(enrollmentRequired ? { mfa_enrollment_required: true } : {}),
    });
    // The login answer carries the essentials; the full session (permissions, groups, e-mail) is read once more after sign-in.
    checked.current = false;
    setCheckDue((n) => n + 1);
    setLoading(false);
    const result: LoginResult = { ok: true };
    if (enrollmentRequired) result.mfaEnrollmentRequired = true;
    if (typeof data.recovery_codes_remaining === 'number') result.recoveryCodesRemaining = data.recovery_codes_remaining;
    return result;
  };

  const login = async (username: string, password: string): Promise<LoginResult> => {
    try {
      const res = await fetch('/api/v1/auth/login', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        credentials: 'include',
        body: JSON.stringify({ username, password }),
      });

      if (!res.ok) {
        const errJson = await res.json().catch(() => ({}));
        // Account with a correct password and MFA on: the server returns 401 + a one-time token (no session/cookie).
        if (res.status === 401 && errJson && errJson.error === 'mfa_required' && typeof errJson.mfa_token === 'string' && errJson.mfa_token) {
          return { ok: false, code: 'mfa_required', mfa: { token: errJson.mfa_token, expiresIn: Number(errJson.expires_in) || 300 } };
        }
        return loginFailureResult(res, errJson);
      }

      return completeLogin(await res.json());
    } catch (e: any) {
      return { ok: false, error: e.message || translate('i18nExtra.lib.loginConnection') };
    }
  };

  const verifyMfa = async (token: string, code: string): Promise<LoginResult> => {
    try {
      const res = await fetch('/api/v1/auth/mfa/verify', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        credentials: 'include',
        body: JSON.stringify({ mfa_token: token, code }),
      });
      if (!res.ok) return loginFailureResult(res, await res.json().catch(() => ({})));
      return completeLogin(await res.json());
    } catch (e: any) {
      return { ok: false, error: e.message || translate('i18nExtra.lib.loginConnection') };
    }
  };

  const logout = async (reason?: string) => {
    try {
      const csrfToken = readCsrfToken();
      const headers: Record<string, string> = {};
      if (csrfToken) headers[CSRF_HEADER] = csrfToken;

      await fetch('/api/v1/auth/logout', {
        method: 'POST',
        headers,
        credentials: 'include',
      });
    } catch {
      // ignore network errors on logout
    } finally {
      if (typeof localStorage !== 'undefined') {
        localStorage.removeItem('qubesight_csrf');
      }
      invalidateCache(); // the whole client cache (not only capabilities): so the next user cannot see this user's data
      setUser(null);
      checked.current = false;
      const target = reason ? `/login?reason=${encodeURIComponent(reason)}` : '/login';
      // Full-page navigation on logout: resets all in-memory user state and does not race with AppShell's "no session -> /login?redirect=" redirect
      // (which would overwrite the logout reason).
      if (typeof window !== 'undefined') window.location.assign(target);
      else router.push(target);
    }
  };

  return (
    <AuthContext.Provider
      value={{
        user,
        loading,
        isAuthenticated: !!user,
        login,
        verifyMfa,
        logout,
        checkAuth,
        refreshSession,
      }}
    >
      {children}
    </AuthContext.Provider>
  );
}

export function useAuth(): AuthContextType {
  const context = useContext(AuthContext);
  if (!context) {
    throw new Error('useAuth must be used within an AuthProvider');
  }
  return context;
}

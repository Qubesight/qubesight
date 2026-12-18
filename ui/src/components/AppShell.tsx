// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useCallback, useEffect, useRef, useState } from 'react';
import { usePathname, useRouter } from 'next/navigation';
import { useAuth } from '@/lib/auth';
import Sidebar from '@/components/Sidebar';
import AppHeader from '@/components/shell/AppHeader';
import RestoreBanner from '@/components/shell/RestoreBanner';
import LicenseBanner from '@/components/shell/LicenseBanner';
import InfraBehindBanner from '@/components/shell/InfraBehindBanner';
import CertTrustBanner from '@/components/shell/CertTrustBanner';
import CapabilityRouteGuard from '@/components/CapabilityRouteGuard';
import IdleGuard from '@/components/IdleGuard';
import { CapabilitiesProvider } from '@/lib/capabilities';
import { useI18n } from '@/i18n';
import RouteSkeleton from '@/components/shell/RouteSkeleton';
import { installCsrfFetch } from '@/lib/csrf';
import { installNetworkErrorWatch } from '@/lib/netwatch';

// Plain fetch() calls carry the CSRF header on mutating requests too (the server rejects a cookie POST/PUT/DELETE without it).
installCsrfFetch();
// Requests that fail at network level are announced (CertTrustBanner shows the cause).
installNetworkErrorWatch();

const PINNED_KEY = 'qubesight-nav-pinned';

export default function AppShell({ children }: { children: React.ReactNode }) {
  const { t } = useI18n();
  const { user, loading, isAuthenticated } = useAuth();
  const pathname = usePathname();
  const router = useRouter();

  // On narrow screens the side menu is a drawer; its open state lives here (shared by the top bar button and the drawer).
  const [navOpen, setNavOpen] = useState(false);
  const [mounted, setMounted] = useState(false);
  useEffect(() => setMounted(true), []);
  const menuButtonRef = useRef<HTMLButtonElement>(null);
  // Desktop: the side menu is kept open or folded to the icon rail; the header's menu button changes it and the choice is stored per browser.
  const [pinned, setPinned] = useState(true);
  useEffect(() => {
    try { const v = localStorage.getItem(PINNED_KEY); if (v !== null) setPinned(v === '1'); } catch { /* storage may be unavailable */ }
  }, []);
  const togglePin = useCallback(() => setPinned((v) => {
    try { localStorage.setItem(PINNED_KEY, v ? '0' : '1'); } catch { /* the in-memory state is enough */ }
    return !v;
  }), []);
  const closeNav = useCallback(() => setNavOpen(false), []);
  const toggleNav = useCallback(() => setNavOpen((v) => !v), []);
  useEffect(() => {
    setNavOpen(false); // the drawer closes when the page changes
  }, [pathname]);

  const isLoginPage = pathname === '/login';
  // The mail action page (/a/<token>) is public: the one-time token in the link is the credential; no side menu, no sign-in redirect.
  // The ticket reply page (/r/<token>) is public the same way: the token is bound to one ticket and one recipient and accepts only a reply text.
  const isActionLinkPage = pathname.startsWith('/a/') || pathname.startsWith('/r/');
  // Third-party licences and the MinIO source offer: public reading, drawn without the app frame, no sign-in redirect.
  const isLicensesPage = pathname === '/licenses';
  const isChangePasswordPage = pathname === '/change-password';
  const isSecurityPage = pathname === '/account/security';
  const mustChange = !!user?.must_change_password;
  // Two-step verification is required for this account and not set up yet: only the account security page opens until enrolment is done.
  const mfaGate = !!user?.mfa_enrollment_required;

  useEffect(() => {
    if (!loading && !isAuthenticated && !isLoginPage && !isActionLinkPage && !isLicensesPage) {
      // The deep link's query (?tab=...) is carried too, so the same tab opens after sign-in. It is read from the address bar (useSearchParams
      // would put the shell under Suspense on every page); safeRedirect accepts in-app paths only.
      const search = typeof window !== 'undefined' ? window.location.search : '';
      router.push(`/login?redirect=${encodeURIComponent(pathname + search)}`);
    }
  }, [loading, isAuthenticated, isLoginPage, isActionLinkPage, isLicensesPage, pathname, router]);

  // Temporary or expired password: no other page opens until it is changed (the server rejects the other endpoints too).
  useEffect(() => {
    if (!loading && isAuthenticated && mustChange && !isChangePasswordPage && !isLoginPage) {
      router.replace(`/change-password?redirect=${encodeURIComponent(pathname)}`);
    }
  }, [loading, isAuthenticated, mustChange, isChangePasswordPage, isLoginPage, pathname, router]);

  // Required MFA enrolment (the server rejects the other endpoints too). A password change comes first, then this gate.
  useEffect(() => {
    if (!loading && isAuthenticated && mfaGate && !mustChange && !isSecurityPage && !isChangePasswordPage && !isLoginPage && !isActionLinkPage) {
      const back = pathname && pathname !== '/' ? `&redirect=${encodeURIComponent(pathname)}` : '';
      router.replace(`/account/security?required=1${back}`);
    }
  }, [loading, isAuthenticated, mfaGate, mustChange, isSecurityPage, isChangePasswordPage, isLoginPage, isActionLinkPage, pathname, router]);

  // The access manager has no data dashboards; the home page redirects to Identity and Access.
  useEffect(() => {
    if (!loading && isAuthenticated && !mustChange && !mfaGate && user?.role === 'access_manager' && pathname === '/') {
      router.replace('/assurance/identity');
    }
  }, [loading, isAuthenticated, mustChange, mfaGate, user?.role, pathname, router]);

  if (isLoginPage || isActionLinkPage || isLicensesPage) {
    return <main className="min-h-screen w-full">{children}</main>;
  }

  if (loading) {
    // While the session is verified the rail and the page frame are drawn at once (RouteSkeleton); the real page fills in afterwards.
    return (
      <div className="flex min-h-screen w-full flex-col bg-background text-foreground [--app-header-h:3rem]">
        <div className="h-12 shrink-0 border-b border-border bg-surface" aria-hidden="true" />
        <div className="flex min-w-0 flex-1">
          <aside className="hidden w-14 shrink-0 border-r border-border bg-surface lg:block" aria-hidden="true" />
          <div className="min-w-0 flex-1">
            <RouteSkeleton variant="hub" />
          </div>
        </div>
        <span className="sr-only" role="status">{mounted ? t('miscUi.appShell.verifyingSession') : '\u00a0'}</span>
      </div>
    );
  }

  if (!isAuthenticated) {
    return null; // Will redirect in useEffect
  }

  if (isChangePasswordPage || mustChange) {
    return (
      <main className="min-h-screen w-full">
        <IdleGuard />
        {isChangePasswordPage ? children : null}
      </main>
    );
  }

  if (mfaGate) {
    return (
      <main className="min-h-screen w-full">
        <IdleGuard />
        {isSecurityPage ? children : null}
      </main>
    );
  }

  return (
    <CapabilitiesProvider role={user?.role}>
      <IdleGuard />
      {/* The header spans the window; the side menu and the page share the rest. --app-header-h feeds the h-screen / min-h-screen utilities (tailwind.config.ts),
          so full-height pages end at the bottom of the window. */}
      <div className="flex min-h-screen w-full min-w-0 flex-col [--app-header-h:3rem]">
        <AppHeader navOpen={navOpen} onToggleNav={toggleNav} pinned={pinned} onTogglePin={togglePin} menuButtonRef={menuButtonRef} />
        <div className="flex min-w-0 flex-1">
          <Sidebar mobileOpen={navOpen} onMobileClose={closeNav} returnFocusRef={menuButtonRef} pinned={pinned} />
          {/* Desktop: page column next to the menu. Narrow: a fixed-height column with its own scrolling page area (page roots use h-screen). */}
          <div className="flex-1 min-w-0 flex flex-col h-[calc(100dvh-var(--app-header-h))] min-h-0 overflow-hidden lg:h-auto lg:min-h-screen lg:overflow-visible lg:overflow-x-hidden">
            <RestoreBanner />
            <LicenseBanner />
            <InfraBehindBanner />
            <CertTrustBanner />
            {/* Main content landmark ("skip to content" lands here); pages do not open their own <main>. */}
            <main id="main-content" className="flex min-h-0 flex-1 flex-col overflow-y-auto lg:contents" data-testid="app-content">
              <CapabilityRouteGuard>{children}</CapabilityRouteGuard>
            </main>
          </div>
        </div>
      </div>
    </CapabilitiesProvider>
  );
}

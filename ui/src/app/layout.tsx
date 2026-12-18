// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

import type { Metadata } from "next";
import "./globals.css";
import "@xyflow/react/dist/style.css";
import { ThemeProvider } from "@/components/ThemeProvider";
import { I18nProvider } from "@/i18n";
import { ToastProvider } from "@/components/ui/Toast";
import { AuthProvider } from "@/lib/auth";
import AppShell from "@/components/AppShell";
import { TimeZoneProvider } from "@/lib/timezone";
import { PatchUploadProvider } from "@/lib/patchUpload";
import PatchUploadIndicator from "@/components/shell/PatchUploadIndicator";
import ChartMouseFocusGuard from "@/components/shell/ChartMouseFocusGuard";

export const metadata: Metadata = {
  title: "QubeSight - Database Security & Observability",
  description: "Enterprise Database Security & Real-Time Monitoring",
};

/**
 * FOUC prevention: the correct theme class is set before React hydration.
 * Dark (default) if there is no saved preference.
 */
const themeInitScript = `
try {
  var t = localStorage.getItem('qubesight-theme');
  if (t !== 'light') document.documentElement.classList.add('dark');
  if (localStorage.getItem('qubesight-text-size') === 'large') document.documentElement.classList.add('text-large');
  // The server HTML is Turkish; a browser that chose English keeps the page hidden until the language provider has switched (never longer than 2 s).
  if (localStorage.getItem('qubesight-locale') === 'en') { document.documentElement.classList.add('qs-locale-pending'); setTimeout(function () { document.documentElement.classList.remove('qs-locale-pending'); }, 2000); }
} catch (e) { document.documentElement.classList.add('dark'); }
`;

export default function RootLayout({
  children,
}: Readonly<{
  children: React.ReactNode;
}>) {
  return (
    <html lang="tr" suppressHydrationWarning>
      <head>
        <script dangerouslySetInnerHTML={{ __html: themeInitScript }} />
      </head>
      <body
        suppressHydrationWarning
        className="antialiased bg-background text-foreground flex"
      >
        <ThemeProvider>
          <I18nProvider>
            <AuthProvider>
              <TimeZoneProvider>
                <ToastProvider>
                  {/* The patch upload lives in the shell so page changes do not interrupt it; its indicator is visible on every page. */}
                  <PatchUploadProvider>
                    <AppShell>{children}</AppShell>
                    <PatchUploadIndicator />
                    <ChartMouseFocusGuard />
                  </PatchUploadProvider>
                </ToastProvider>
              </TimeZoneProvider>
            </AuthProvider>
          </I18nProvider>
        </ThemeProvider>
      </body>
    </html>
  );
}

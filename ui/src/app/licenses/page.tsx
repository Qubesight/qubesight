// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// Third-party licences: the product licence in one line, the MinIO written source offer (AGPL-3.0 section 13: network users reach the
// Corresponding Source offer through this page, so it is in the first view), then the repository's third-party notices. Public page
// (lib/publicPaths): no session is read. The texts are build-time copies (scripts/sync-legal.cjs); Markdown is drawn as React text only.

import React from 'react';
import Link from 'next/link';
import { ArrowLeft } from 'lucide-react';
import { useI18n } from '@/i18n';
import ChatMarkdown from '@/components/assistant/ChatMarkdown';
import { MINIO_SOURCE_OFFER, THIRD_PARTY_NOTICES } from '@/legal/legalTexts.generated';
import { SUPPORT_EMAIL } from '@/lib/vendor';

/** Repository links mean nothing inside the product: [text](target) keeps its text; hard-wrapped lines join their paragraph or item. */
function forDisplay(md: string): string {
  const out: string[] = [];
  for (const line of md.replace(/\r\n/g, '\n').split('\n')) {
    const plain = line.replace(/\[([^\]]+)\]\(([^)\s]+)\)/g, (_m, text: string, href: string) => (/^https?:\/\//.test(href) && href !== text ? `${text} (${href})` : text));
    const prev = out[out.length - 1];
    const block = (l: string) => l.trim() === '' || /^\s*(#|\||```|>)/.test(l);
    if (/^ {2,}\S/.test(plain) && prev !== undefined && /^\s*([-*]|\d+[.)])\s+/.test(prev)) out[out.length - 1] = `${prev} ${plain.trim()}`;
    else if (prev !== undefined && !block(prev) && !block(plain) && !/^\s*([-*]|\d+[.)])\s+/.test(plain)) out[out.length - 1] = `${prev} ${plain.trim()}`;
    else out.push(plain);
  }
  return out.join('\n');
}

export default function LicensesPage() {
  const { t } = useI18n();
  return (
    <div className="min-h-screen bg-background text-foreground" data-testid="licenses-page">
      <div className="mx-auto max-w-6xl space-y-3 px-6 py-5">
        <div className="flex items-center justify-between gap-4">
          <h1 className="text-lg font-semibold">{t('legal.title')}</h1>
          <Link href="/" className="inline-flex items-center gap-1 text-sm text-primary hover:underline" data-testid="licenses-back">
            <ArrowLeft className="h-4 w-4" /> {t('legal.back')}
          </Link>
        </div>
        <p className="text-sm" data-testid="licenses-product">{t('legal.product')}</p>
        <section className="space-y-2 rounded-lg border border-border bg-surface p-4" data-testid="licenses-minio-offer" aria-labelledby="licenses-minio-title">
          <h2 id="licenses-minio-title" className="text-sm font-medium">{t('legal.minioTitle')}</h2>
          <pre className="overflow-x-auto whitespace-pre font-mono text-xs leading-snug" data-code-block="">{MINIO_SOURCE_OFFER}</pre>
        </section>
        <section className="space-y-2 rounded-lg border border-border bg-surface p-4" data-testid="licenses-notices" aria-label={t('legal.noticesTitle')}>
          <ChatMarkdown text={forDisplay(THIRD_PARTY_NOTICES)} />
        </section>
        <p className="text-xs text-muted">{t('legal.contact', { mail: SUPPORT_EMAIL })}</p>
      </div>
    </div>
  );
}

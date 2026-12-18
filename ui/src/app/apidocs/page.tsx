// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// API documentation: the control plane's OpenAPI 3 document (English) in the standard Swagger view. The document comes from the
// session-protected /api/v1/docs/openapi.json; "Try it out" requests use the same session and send the CSRF header.

import { useCallback, useEffect, useRef, useState } from 'react';
import { BookOpen, Download, RotateCw } from 'lucide-react';
import { PageShell } from '@/components/shell/PageShell';
import 'swagger-ui-dist/swagger-ui.css';
import { SkeletonPanel } from '@/components/ui/Skeleton';
import Button from '@/components/ui/Button';
import Notice from '@/components/ui/Notice';
import { useI18n } from '@/i18n';

const SPEC_URL = '/api/v1/docs/openapi.json';

function csrfToken(): string {
  const m = /(?:^|;\s*)qubesight_csrf=([^;]+)/.exec(typeof document === 'undefined' ? '' : document.cookie);
  return m ? decodeURIComponent(m[1]) : '';
}

export default function ApiDocsPage() {
  const { t } = useI18n();
  const host = useRef<HTMLDivElement>(null);
  const [state, setState] = useState<'loading' | 'ready' | 'error'>('loading');
  const [error, setError] = useState('');
  const [attempt, setAttempt] = useState(0);
  // The long API overview (authentication, roles, error format) and the section descriptions are folded by default so the endpoint list is
  // the first view; the toggle shows them.
  const [overview, setOverview] = useState(false);

  useEffect(() => {
    let cancelled = false;
    (async () => {
      try {
        const res = await fetch(SPEC_URL, { credentials: 'include', cache: 'no-store', headers: { Accept: 'application/json' } });
        if (!res.ok) throw new Error(`HTTP ${res.status}`);
        const spec = await res.json();
        const mod = await import('swagger-ui-dist/swagger-ui-bundle.js');
        const SwaggerUIBundle = (mod as { default?: unknown }).default ?? mod;
        if (cancelled || !host.current) return;
        (SwaggerUIBundle as (opts: Record<string, unknown>) => unknown)({
          domNode: host.current,
          spec,
          deepLinking: true,
          docExpansion: 'none',
          defaultModelsExpandDepth: 0,
          displayOperationId: true,
          filter: true,
          tryItOutEnabled: false,
          withCredentials: true,
          // Cookie-authenticated mutating requests must carry the CSRF header.
          requestInterceptor: (req: { method?: string; headers: Record<string, string> }) => {
            if (req.method && req.method.toUpperCase() !== 'GET') {
              const tok = csrfToken();
              if (tok) req.headers['X-CSRF-Token'] = tok;
            }
            return req;
          },
        });
        setState('ready');
      } catch (e) {
        if (cancelled) return;
        setError(e instanceof Error ? e.message : String(e));
        setState('error');
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [attempt]);

  const retry = useCallback(() => {
    setError('');
    setState('loading');
    setAttempt((n) => n + 1);
  }, []);

  return (
    <PageShell
      title={t('apidocs.title')}
      subtitle={t('apidocs.subtitle')}
      info={t('apidocs.info')}
      actions={
        <div className="flex items-center gap-2">
          {state === 'ready' && (
            <Button
              variant="secondary"
              size="sm"
              icon={<BookOpen className="h-3.5 w-3.5" />}
              aria-pressed={overview}
              title={t('apidocs.overviewHint')}
              onClick={() => setOverview((v) => !v)}
              data-testid="apidocs-overview-toggle"
            >
              {t('apidocs.overview')}
            </Button>
          )}
          <a
            className="inline-flex h-control-sm items-center gap-1.5 rounded-md border border-border-strong px-3 text-xs font-medium text-foreground hover:bg-surface-2"
            href={SPEC_URL}
            target="_blank"
            rel="noreferrer"
            title={t('apidocs.download')}
            data-testid="apidocs-download"
          >
            <Download className="h-3.5 w-3.5" aria-hidden="true" />
            {t('apidocs.downloadLabel')}
          </a>
        </div>
      }
    >
      <div data-testid="apidocs-page" className="space-y-4">
        {state === 'loading' && <SkeletonPanel cards={0} rows={10} cols={3} />}
        {state === 'error' && (
          <Notice variant="strip" tone="danger" role="alert" testId="apidocs-error">
            <div className="flex flex-wrap items-center gap-3">
              <Notice tone="danger" className="min-w-0 flex-1">{t('apidocs.error', { err: error })}</Notice>
              <Button variant="secondary" size="sm" icon={<RotateCw className="h-3.5 w-3.5" />} onClick={retry}>
                {t('apidocs.retry')}
              </Button>
            </div>
          </Notice>
        )}
        {/* Swagger UI draws its own light theme; the box keeps a light background in the dark theme so it stays readable. */}
        <div
          ref={host}
          data-overview={overview ? 'on' : 'off'}
          className={`rounded-md border border-border bg-white p-2 text-black [color-scheme:light] [&_.opblock-tag]:!text-black [&_h1]:!text-black [&_h2]:!text-black [&_h3]:!text-black [&_h4]:!text-black ${overview ? '' : '[&_.information-container]:hidden [&_.opblock-tag_small]:hidden [&_.opblock-tag>a]:flex-1'} ${state === 'ready' ? '' : 'hidden'}`}
        />
      </div>
    </PageShell>
  );
}

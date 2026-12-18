// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

import React, { useEffect, useState } from 'react';

// Left brand panel of the login screen (wide screens). On first paint the cube panel's own frame without the canvas (same ground, same brand block): the form is usable immediately,
// and the layout is fixed. After the form is wired and the browser is idle, the animated cube showcase (LoginCube: canvas, pauses while the tab is hidden,
// static cube with "reduce motion") is loaded into the same box. The cube is the design language's single documented exception.
// While the cube chunk loads the static panel STAYS in place and is swapped in one step when the chunk is ready. Previously next/dynamic drew
// null until the chunk arrived: the left panel vanished and the card shifted to the left edge, then moved back when the cube arrived (layout shift).

export interface ShowcaseSteps { monitor: string; detect: string; respond: string }

type CubeComponent = React.ComponentType<{ tagline: string; steps?: ShowcaseSteps }>;

export default function LoginShowcase({ tagline, steps }: { tagline: string; steps?: ShowcaseSteps }) {
  const lines = steps ? [steps.monitor, steps.detect, steps.respond] : [];
  const [Cube, setCube] = useState<CubeComponent | null>(null);
  useEffect(() => {
    let alive = true;
    const w = window as Window & { requestIdleCallback?: (cb: () => void, o?: { timeout: number }) => number; cancelIdleCallback?: (h: number) => void };
    const go = () => {
      import('./LoginCube').then((m) => {
        if (alive) setCube(() => m.default);
      }).catch(() => undefined);
    };
    let cancel: () => void;
    if (w.requestIdleCallback) {
      const h = w.requestIdleCallback(go, { timeout: 1500 });
      cancel = () => w.cancelIdleCallback?.(h);
    } else {
      const h = window.setTimeout(go, 600);
      cancel = () => window.clearTimeout(h);
    }
    return () => {
      alive = false;
      cancel();
    };
  }, []);
  if (Cube) return <Cube tagline={tagline} steps={steps} />;
  // First paint = the cube panel's own frame (same dark ground, same brand block in the same place, an empty square where the cube will be drawn).
  // When the cube chunk arrives only the canvas is added: no second "plain" screen flashes before the animated one.
  return (
    <div className="relative hidden min-h-screen flex-1 overflow-hidden bg-[#0a0d12] text-white select-none lg:flex" data-testid="login-showcase">
      <div className="pointer-events-none absolute inset-0 bg-[radial-gradient(ellipse_at_center,rgba(10,13,18,0)_0%,rgba(10,13,18,0.55)_68%,rgba(10,13,18,0.95)_100%)]" />
      <div className="pointer-events-none relative z-10 flex w-full flex-col items-center justify-center px-10">
        <div className="aspect-square w-full max-w-[460px]" aria-hidden="true" />
        {lines.length > 0 && (
          <div className="-mt-2 flex items-center gap-2 text-xs font-medium tracking-wide" aria-hidden="true">
            {lines.map((l, i) => (
              <React.Fragment key={i}>
                {i > 0 && <span className="text-slate-600">→</span>}
                <span className="rounded-full border border-white/10 px-3 py-1 text-slate-400">{l}</span>
              </React.Fragment>
            ))}
          </div>
        )}
        <h1 className="mt-4 text-4xl font-semibold tracking-tight text-white xl:text-5xl">QubeSight</h1>
        <div className="mt-3 h-px w-16 bg-white/20" />
        <p className="mt-3 max-w-md text-center text-sm leading-relaxed text-slate-400">{tagline}</p>
      </div>
    </div>
  );
}

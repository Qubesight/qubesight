// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

'use client';

// DL3 EXCEPTION (docs/ux/DESIGN_LANGUAGE.md, "Login cube"): the single brand moment on the login page. Color/gradient/motion stay as designed here (justified in the check:design allow-list); not used anywhere else in the app.
// LoginShowcase lazy-loads it AFTER the form is wired and usable; until then a static panel of the same dimensions is shown (no layout shift).

import React, { useEffect, useRef, useState } from 'react';

// Left showcase of the login screen (wide screens): a single canvas, drawn in code (no image/network request). In the middle a real 3D brand cube (3x3x3, dark body + glowing
// stickers, a single cyan "eye" cell); around it data packets flowing toward the cube and scan rings radiating from it. Story: watch (cube solved,
// data flows, eye cell glows) -> detect (one layer of the cube gets scrambled, corrupted packets are marked red) -> respond (moves are undone,
// marked packets turn cyan). Drawing pauses while the tab is hidden; with "reduce motion" the solved cube is drawn static.
// The cube drawing and layer-move logic speak the same language as the marketing site's home page cube (same ease-in-out curve, same color family).

type Mat = number[]; // 3x3, row-major
type Vec = [number, number, number];
const I3: Mat = [1, 0, 0, 0, 1, 0, 0, 0, 1];
const mul = (a: Mat, b: Mat): Mat => {
  const r = new Array<number>(9);
  for (let i = 0; i < 3; i++) for (let j = 0; j < 3; j++) r[i * 3 + j] = a[i * 3] * b[j] + a[i * 3 + 1] * b[3 + j] + a[i * 3 + 2] * b[6 + j];
  return r;
};
const ap = (m: Mat, v: number[]): Vec => [m[0] * v[0] + m[1] * v[1] + m[2] * v[2], m[3] * v[0] + m[4] * v[1] + m[5] * v[2], m[6] * v[0] + m[7] * v[1] + m[8] * v[2]];
const rot = (axis: number, a: number): Mat => {
  const c = Math.cos(a), s = Math.sin(a);
  if (axis === 0) return [1, 0, 0, 0, c, -s, 0, s, c];
  if (axis === 1) return [c, 0, s, 0, 1, 0, -s, 0, c];
  return [c, -s, 0, s, c, 0, 0, 0, 1];
};
const rnd = (m: number[]) => m.map((x) => Math.round(x));
const easeInOut = (p: number) => (p < 0.5 ? 4 * p * p * p : 1 - Math.pow(-2 * p + 2, 3) / 2);

// Sticker colors (the faces in the logo): top lavender, left indigo, right dark indigo, hidden faces related tones. Eye cell cyan.
const COL: Record<string, [number, number, number]> = {
  '0,1,0': [176, 186, 252], '0,0,1': [99, 102, 241], '1,0,0': [67, 56, 202],
  '-1,0,0': [139, 92, 246], '0,-1,0': [49, 46, 129], '0,0,-1': [129, 140, 248],
};
const SIGHT: [number, number, number] = [34, 211, 238];
const NORMALS: Vec[] = [[1, 0, 0], [-1, 0, 0], [0, 1, 0], [0, -1, 0], [0, 0, 1], [0, 0, -1]];
const nkey = (v: number[]) => v.join(',');
const LIGHT: Vec = (() => { const v: Vec = [-0.45, 0.8, 0.55]; const n = Math.hypot(...v); return [v[0] / n, v[1] / n, v[2] / n]; })();
const shade = (c: number[], k: number) => `rgb(${Math.min(255, Math.round(c[0] * k))},${Math.min(255, Math.round(c[1] * k))},${Math.min(255, Math.round(c[2] * k))})`;

type Sticker = { col: [number, number, number]; sight: boolean };
type Cubie = { p: number[]; R: Mat; st: Record<string, Sticker> };
type Move = { axis: number; layer: number; dir: number };

function makeCubies(): Cubie[] {
  const out: Cubie[] = [];
  for (let x = -1; x <= 1; x++) for (let y = -1; y <= 1; y++) for (let z = -1; z <= 1; z++) {
    if (!x && !y && !z) continue;
    const p = [x, y, z];
    const st: Record<string, Sticker> = {};
    for (const n of NORMALS) {
      const k = n.findIndex((c) => c !== 0);
      if (p[k] === n[k]) st[nkey(n)] = { col: COL[nkey(n)], sight: false };
    }
    out.push({ p, R: I3.slice(), st });
  }
  const eye = out.find((c) => nkey(c.p) === '1,0,1');
  if (eye) eye.st['1,0,0'].sight = true; // an edge sticker on the right face: the outer layer moves carry it around
  return out;
}

function scramble(n: number): Move[] {
  const seq: Move[] = [];
  let last: Move | null = null;
  for (let i = 0; i < n; i++) {
    let m: Move;
    do m = { axis: Math.floor(Math.random() * 3), layer: Math.random() < 0.5 ? -1 : 1, dir: Math.random() < 0.5 ? -1 : 1 };
    while (last && m.axis === last.axis && m.layer === last.layer);
    seq.push(m);
    last = m;
  }
  return seq;
}

export type ShowcasePhase = 'monitor' | 'detect' | 'respond';
type Stage = 'rest' | 'scramble' | 'hold' | 'solve';
type Packet = { a: number; r: number; bend: number; dur: number; t0: number; hue: number; bad: boolean; cleared: boolean };

const TWIST_MS = 560;
const PACKETS = 34;

function Scene({ anchor, onPhase }: { anchor: React.RefObject<HTMLDivElement>; onPhase: (p: ShowcasePhase) => void }) {
  const ref = useRef<HTMLCanvasElement>(null);
  const cb = useRef(onPhase);
  cb.current = onPhase;
  useEffect(() => {
    const canvas = ref.current;
    const ctx = canvas?.getContext('2d');
    if (!canvas || !ctx) return;
    const mq = window.matchMedia ? window.matchMedia('(prefers-reduced-motion: reduce)') : null;
    let reduced = !!mq?.matches;
    const cubies = makeCubies();
    let W = 1, H = 1, dpr = 1, cx = 0, cy = 0, scale = 60, cubeR = 120;
    let raf = 0, running = false;
    let stage: Stage = 'rest';
    let stageUntil = 0;
    let queue: Move[] = [];
    let history: Move[] = [];
    let cur: (Move & { t0: number }) | null = null;
    let lastPhase = '';
    let ring0 = 0;
    const mouse = { x: 0, y: 0, tx: 0, ty: 0 };
    const rand = (a: number, b: number) => a + Math.random() * (b - a);
    const mkPacket = (t: number, spread: boolean): Packet => ({
      a: Math.random() * Math.PI * 2,
      r: 1,
      bend: rand(-0.9, 0.9),
      dur: rand(3600, 6800),
      t0: spread ? t - rand(0, 6000) : t,
      hue: Math.random() < 0.16 ? 1 : 0,
      bad: false,
      cleared: false,
    });
    let packets: Packet[] = [];

    const phase = (p: ShowcasePhase) => { if (p !== lastPhase) { lastPhase = p; cb.current(p); } };

    const size = () => {
      const host = canvas.parentElement;
      if (!host) return;
      const r = host.getBoundingClientRect();
      dpr = Math.min(2, window.devicePixelRatio || 1);
      W = Math.max(1, Math.round(r.width));
      H = Math.max(1, Math.round(r.height));
      canvas.width = W * dpr;
      canvas.height = H * dpr;
      const a = anchor.current?.getBoundingClientRect();
      if (a) { cx = a.left - r.left + a.width / 2; cy = a.top - r.top + a.height / 2; scale = Math.min(a.width, a.height) / 5.8; }
      else { cx = W / 2; cy = H * 0.4; scale = Math.min(W, H) / 8; }
      // So the cube does not overflow the frame on a small canvas (1280x720: canvas ~700x720): the size is limited by the canvas's SHORT side, and while rotating its farthest corner (radius ~2.65 units)
      // stays at least 6% away from the top edge. At 1920x1080 and larger the anchor size is the binding one (unchanged).
      scale = Math.max(28, Math.min(scale, Math.min(W, H) * 0.085, (cy - H * 0.06) / 2.7));
      cubeR = scale * 2.1;
    };

    const finish = (m: Move, now: number) => {
      const q = rot(m.axis, (m.dir * Math.PI) / 2);
      for (const c of cubies) if (c.p[m.axis] === m.layer) { c.p = rnd(ap(q, c.p)); c.R = rnd(mul(q, c.R)); }
      if (stage === 'scramble') history.push(m);
      if (!queue.length) {
        if (stage === 'scramble') { stage = 'hold'; stageUntil = now + 900; }
        else if (stage === 'solve') { stage = 'rest'; stageUntil = now + 3800; ring0 = now; }
      } else stageUntil = now + 80;
    };

    const step = (now: number) => {
      if (cur) {
        if (now - cur.t0 >= TWIST_MS) { const m = cur; cur = null; finish(m, now); }
        return;
      }
      if (now < stageUntil) return;
      if (stage === 'rest') {
        queue = scramble(5);
        history = [];
        stage = 'scramble';
        packets.filter((p) => (now - p.t0) / p.dur < 0.6).slice(0, 4).forEach((p) => { p.bad = true; });
      } else if (stage === 'hold') {
        queue = history.slice().reverse().map((m) => ({ axis: m.axis, layer: m.layer, dir: -m.dir }));
        stage = 'solve';
      }
      const m = queue.shift();
      if (m) cur = { ...m, t0: now };
      if (stage === 'solve' && cur) packets.forEach((p) => { if (p.bad) { p.bad = false; p.cleared = true; } });
    };

    const poly = (pts: number[][]) => {
      ctx.beginPath();
      ctx.moveTo(pts[0][0], pts[0][1]);
      for (let n = 1; n < pts.length; n++) ctx.lineTo(pts[n][0], pts[n][1]);
      ctx.closePath();
    };

    const drawGrid = (t: number) => {
      // Calm dot grid; a wide wave of light passes over it and glows around the cube.
      const gap = 24;
      const buckets: number[][][] = [[], [], [], [], []];
      for (let y = gap / 2; y < H; y += gap) {
        for (let x = gap / 2; x < W; x += gap) {
          const d = Math.sin((x * 0.6 + y) / 240 - t * 0.0007) * 0.5 + 0.5;
          const near = Math.max(0, 1 - Math.hypot(x - cx, (y - cy) * 1.15) / (cubeR * 3.2));
          const a = 0.07 + 0.2 * Math.pow(d, 6) + near * 0.16;
          buckets[Math.min(4, Math.floor(a / 0.1))].push([x, y]);
        }
      }
      buckets.forEach((b, i) => {
        ctx.fillStyle = `rgba(${i >= 3 ? '129,140,248' : '148,163,184'},${(0.07 + i * 0.075).toFixed(3)})`;
        for (const [x, y] of b) ctx.fillRect(x - 1, y - 1, 2, 2);
      });
    };

    const drawPackets = (t: number) => {
      const reach = Math.hypot(W, H) * 0.55;
      for (let i = 0; i < packets.length; i++) {
        const k = packets[i];
        const p = (t - k.t0) / k.dur;
        if (p >= 1) { packets[i] = mkPacket(t, false); continue; }
        if (p < 0) continue;
        const pe = p * p * (3 - 2 * p) * 0.4 + p * 0.6; // a flow that starts slow and speeds up as it nears the cube
        const sx = cx + Math.cos(k.a) * reach, sy = cy + Math.sin(k.a) * reach * 0.7;
        const bx = (sx + cx) / 2 - Math.sin(k.a) * reach * 0.35 * k.bend, by = (sy + cy) / 2 + Math.cos(k.a) * reach * 0.25 * k.bend;
        const at = (q: number): [number, number] => {
          const u = 1 - q;
          return [u * u * sx + 2 * u * q * bx + q * q * cx, u * u * sy + 2 * u * q * by + q * q * cy];
        };
        const fade = Math.min(1, p * 5) * (1 - Math.max(0, (p - 0.86) / 0.14));
        const color = k.bad ? '244,63,94' : k.cleared || k.hue ? '34,211,238' : '165,180,252';
        let prev: [number, number] | null = null;
        for (let s = 5; s >= 0; s--) {
          const q = Math.max(0, pe - s * 0.014);
          const pt = at(q);
          if (prev && s < 5) {
            ctx.strokeStyle = `rgba(${color},${(fade * (1 - s / 6) * 0.55).toFixed(3)})`;
            ctx.lineWidth = 1.4;
            ctx.beginPath(); ctx.moveTo(prev[0], prev[1]); ctx.lineTo(pt[0], pt[1]); ctx.stroke();
          }
          prev = pt;
        }
        const [hx, hy] = at(pe);
        const rr = (1.6 + (k.bad ? 1.4 : 0.6)) * (1 - p * 0.45);
        ctx.fillStyle = `rgba(${color},${(fade * 0.95).toFixed(3)})`;
        ctx.fillRect(hx - rr, hy - rr, rr * 2, rr * 2);
        if (k.bad) {
          ctx.strokeStyle = `rgba(244,63,94,${(fade * (0.5 + 0.4 * Math.sin(t / 130))).toFixed(3)})`;
          ctx.lineWidth = 1.5;
          ctx.strokeRect(hx - 7, hy - 7, 14, 14);
        }
      }
    };

    const drawRings = (t: number) => {
      // Scan rings: thin cyan ellipses radiating outward from the cube ("being watched").
      for (let i = 0; i < 3; i++) {
        const q = ((t - ring0) / 5200 + i / 3) % 1;
        const rr = cubeR * (1.15 + q * 1.9);
        ctx.strokeStyle = `rgba(34,211,238,${((1 - q) * 0.2).toFixed(3)})`;
        ctx.lineWidth = 1;
        ctx.beginPath(); ctx.ellipse(cx, cy + scale * 0.35, rr, rr * 0.42, 0, 0, Math.PI * 2); ctx.stroke();
      }
    };

    const drawCube = (t: number) => {
      const yaw = -Math.PI / 4 + (reduced ? 0 : Math.sin(t / 6500) * 0.32) + mouse.x * 0.5;
      const pitch = 0.6155 + (reduced ? 0 : Math.sin(t / 8300) * 0.05) + mouse.y * 0.25;
      const V = mul(rot(0, pitch), rot(1, yaw));
      let angle = 0;
      if (cur) angle = cur.dir * (Math.PI / 2) * easeInOut(Math.min(1, (t - cur.t0) / TWIST_MS));
      const ox = cx, oy = cy + scale * 0.1;
      const proj = (v: number[]): number[] => [ox + v[0] * scale, oy - v[1] * scale, v[2]];
      type Face = { body: number[][]; stick: number[][] | null; st?: Sticker; light: number };
      const groups: { depth: number; faces: Face[] }[][] = [[], []];
      for (const c of cubies) {
        const moving = !!cur && c.p[cur.axis] === cur.layer;
        const A = moving && cur ? rot(cur.axis, angle) : I3;
        const O = mul(A, c.R), ctr = ap(A, c.p);
        const faces: Face[] = [];
        for (const n of NORMALS) {
          const vn = ap(V, ap(O, n));
          if (vn[2] <= 0.002) continue;
          const k = n.findIndex((x) => x !== 0), i = (k + 1) % 3, j = (k + 2) % 3;
          const corner = (h: number, a: number, b: number) => {
            const l = [0, 0, 0]; l[k] = n[k] * h; l[i] = a; l[j] = b;
            const w = ap(O, l);
            return proj(ap(V, [ctr[0] + w[0], ctr[1] + w[1], ctr[2] + w[2]]));
          };
          const s = 0.47, q = 0.385, st = c.st[nkey(n)];
          faces.push({
            body: [corner(s, s, s), corner(s, s, -s), corner(s, -s, -s), corner(s, -s, s)],
            stick: st ? [corner(0.474, q, q), corner(0.474, q, -q), corner(0.474, -q, -q), corner(0.474, -q, q)] : null,
            st,
            light: Math.max(0, vn[0] * LIGHT[0] + vn[1] * LIGHT[1] + vn[2] * LIGHT[2]),
          });
        }
        groups[moving ? 1 : 0].push({ depth: ap(V, ctr)[2], faces });
      }
      let order = [0, 1];
      if (cur) {
        const ax: Vec = [cur.axis === 0 ? 1 : 0, cur.axis === 1 ? 1 : 0, cur.axis === 2 ? 1 : 0];
        if (ap(V, ax)[2] * cur.layer < 0) order = [1, 0];
      }
      // A soft floor shadow under the cube.
      const sh = ctx.createRadialGradient(cx, cy + scale * 2.4, 0, cx, cy + scale * 2.4, scale * 2.6);
      sh.addColorStop(0, 'rgba(99,102,241,0.22)');
      sh.addColorStop(1, 'rgba(99,102,241,0)');
      ctx.fillStyle = sh;
      ctx.fillRect(cx - scale * 3, cy + scale * 1.2, scale * 6, scale * 2.4);
      const pulse = reduced ? 1 : 0.85 + 0.15 * Math.sin(t / 380);
      ctx.lineJoin = 'round';
      for (const gi of order) {
        groups[gi].sort((a, b) => a.depth - b.depth).forEach((cbi) => cbi.faces.forEach((f) => {
          poly(f.body);
          ctx.fillStyle = shade([12, 14, 22], 0.9 + f.light * 0.5);
          ctx.fill();
          if (!f.stick || !f.st) return;
          poly(f.stick);
          ctx.lineWidth = scale * 0.05;
          if (f.st.sight) {
            ctx.save();
            ctx.shadowColor = 'rgba(34,211,238,0.9)';
            ctx.shadowBlur = scale * 0.55 * pulse;
            ctx.fillStyle = ctx.strokeStyle = shade(SIGHT, 0.95 + 0.15 * pulse);
            ctx.fill(); ctx.stroke();
            ctx.restore();
          } else {
            ctx.fillStyle = ctx.strokeStyle = shade(f.st.col, 0.72 + f.light * 0.38);
            ctx.fill(); ctx.stroke();
          }
        }));
      }
    };

    const draw = (t: number) => {
      mouse.x += (mouse.tx - mouse.x) * 0.06;
      mouse.y += (mouse.ty - mouse.y) * 0.06;
      ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
      ctx.clearRect(0, 0, W, H);
      drawGrid(t);
      drawRings(t);
      drawPackets(t);
      drawCube(t);
    };

    const loop = (now: number) => {
      if (!running) return;
      step(now);
      phase(stage === 'rest' ? 'monitor' : stage === 'solve' ? 'respond' : 'detect');
      draw(now);
      raf = requestAnimationFrame(loop);
    };
    const start = () => {
      if (running || reduced || document.hidden) return;
      running = true;
      raf = requestAnimationFrame(loop);
    };
    const stop = () => { running = false; cancelAnimationFrame(raf); };
    const still = () => {
      stop();
      // Static: solved cube, fixed packet positions.
      const t = 4000;
      packets = Array.from({ length: PACKETS }, () => { const k = mkPacket(t, true); k.t0 = t - k.dur * rand(0.1, 0.8); return k; });
      draw(t);
    };

    const now0 = performance.now();
    size();
    stageUntil = now0 + 1600;
    ring0 = now0;
    packets = Array.from({ length: PACKETS }, () => mkPacket(now0, true));
    if (reduced) still(); else start();

    const onVis = () => (document.hidden ? stop() : start());
    const onMq = () => { reduced = !!mq?.matches; if (reduced) still(); else start(); };
    const host = canvas.parentElement;
    const onMove = (e: PointerEvent) => {
      if (!host) return;
      const r = host.getBoundingClientRect();
      mouse.tx = (e.clientX - r.left) / r.width - 0.5;
      mouse.ty = (e.clientY - r.top) / r.height - 0.5;
    };
    const onLeave = () => { mouse.tx = 0; mouse.ty = 0; };
    const ro = new ResizeObserver(() => { size(); if (reduced) draw(4000); });
    if (host) { ro.observe(host); host.addEventListener('pointermove', onMove); host.addEventListener('pointerleave', onLeave); }
    document.addEventListener('visibilitychange', onVis);
    mq?.addEventListener?.('change', onMq);
    return () => {
      stop();
      ro.disconnect();
      document.removeEventListener('visibilitychange', onVis);
      mq?.removeEventListener?.('change', onMq);
      if (host) { host.removeEventListener('pointermove', onMove); host.removeEventListener('pointerleave', onLeave); }
    };
  }, [anchor]);
  return <canvas ref={ref} className="absolute inset-0 h-full w-full" role="img" aria-label="QubeSight" />;
}

import type { ShowcaseSteps } from './LoginShowcase';

export default function LoginCube({ tagline, steps }: { tagline: string; steps?: ShowcaseSteps }) {
  const [phase, setPhase] = useState<ShowcasePhase>('monitor');
  const anchor = useRef<HTMLDivElement>(null);
  const order: { key: ShowcasePhase; label: string }[] = steps
    ? [{ key: 'monitor', label: steps.monitor }, { key: 'detect', label: steps.detect }, { key: 'respond', label: steps.respond }]
    : [];
  return (
    <div className="relative hidden lg:flex flex-1 overflow-hidden bg-[#0a0d12] text-white select-none" data-testid="login-showcase" data-animated="true">
      <Scene anchor={anchor} onPhase={setPhase} />
      {/* Darkening toward the edges: the grid and packets stay calm behind the cube and the text. */}
      <div className="pointer-events-none absolute inset-0 bg-[radial-gradient(ellipse_at_center,rgba(10,13,18,0)_0%,rgba(10,13,18,0.55)_68%,rgba(10,13,18,0.95)_100%)]" />
      <div className="pointer-events-none relative z-10 flex w-full flex-col items-center justify-center px-10">
        <div ref={anchor} className="aspect-square w-full max-w-[460px]" aria-hidden="true" />
        {order.length > 0 && (
          <div className="-mt-2 flex items-center gap-2 text-xs font-medium tracking-wide" aria-hidden="true">
            {order.map((s, i) => {
              const on = phase === s.key;
              const tone = s.key === 'detect' ? 'text-rose-400 border-rose-400/50 bg-rose-500/10' : s.key === 'respond' ? 'text-cyan-300 border-cyan-300/50 bg-cyan-400/10' : 'text-indigo-300 border-indigo-300/50 bg-indigo-500/10';
              return (
                <React.Fragment key={s.key}>
                  {i > 0 && <span className="text-slate-600">→</span>}
                  <span className={`rounded-full border px-3 py-1 transition-all duration-300 ${on ? tone : 'border-white/10 text-slate-400'}`}>{s.label}</span>
                </React.Fragment>
              );
            })}
          </div>
        )}
        <h1 className="mt-4 text-4xl xl:text-5xl font-semibold tracking-tight text-white">QubeSight</h1>
        <div className="mt-3 h-px w-16 bg-white/20" />
        <p className="mt-3 max-w-md text-center text-sm leading-relaxed text-slate-400">{tagline}</p>
      </div>
    </div>
  );
}

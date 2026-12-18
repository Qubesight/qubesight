// Beklenen olay hızından ortam önerisi: install.sh ve Ayarlar → Benchmark ile AYNI model (scripts/loadtest/sizing.py → model.json).

import path from 'node:path';
import { run } from './preflight.mjs';

export const SIZING_LIMITS = { minEps: 1, maxEps: 1_000_000 };

export function sizingInputsValid({ eps, path: ingestPath, mix }) {
  return Number.isInteger(eps) && eps >= SIZING_LIMITS.minEps && eps <= SIZING_LIMITS.maxEps && (ingestPath === 'syslog' || ingestPath === 'kafka') && (mix === 'simple' || mix === 'heavy');
}

/** { plan, env } ya da { error }. */
export async function computeSizing(repo, { eps, path: ingestPath, mix }) {
  if (!sizingInputsValid({ eps, path: ingestPath, mix })) return { error: 'invalid_input' };
  const script = path.join(repo, 'scripts', 'loadtest', 'sizing.py');
  const out = await run('python3', [script, '--eps', String(eps), '--path', ingestPath, '--sql-mix', mix, '--json'], { cwd: repo, timeout: 20000 });
  if (out.missing) return { error: 'python_missing' };
  if (out.code !== 0) return { error: 'sizing_failed', detail: out.stderr.trim().split('\n').pop() };
  try {
    const parsed = JSON.parse(out.stdout);
    return { plan: parsed.plan, spike: parsed.spike || null };
  } catch {
    return { error: 'sizing_failed' };
  }
}

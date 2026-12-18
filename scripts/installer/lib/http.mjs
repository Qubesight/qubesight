// Small HTTP helpers: reading/writing JSON bodies, static files, security headers.

import fs from 'node:fs';
import path from 'node:path';

const TYPES = {
  '.html': 'text/html; charset=utf-8',
  '.js': 'text/javascript; charset=utf-8',
  '.mjs': 'text/javascript; charset=utf-8',
  '.css': 'text/css; charset=utf-8',
  '.svg': 'image/svg+xml',
  '.json': 'application/json; charset=utf-8',
  '.txt': 'text/plain; charset=utf-8',
};

/** Her yanıta eklenen başlıklar. İç içe betik yok; yalnızca aynı kaynaktan betik/stil/bağlantı. */
export function securityHeaders(extra = {}) {
  return {
    'Content-Security-Policy': "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'",
    'X-Content-Type-Options': 'nosniff',
    'X-Frame-Options': 'DENY',
    'Referrer-Policy': 'no-referrer',
    'Cache-Control': 'no-store',
    'Cross-Origin-Resource-Policy': 'same-origin',
    // Is it the wizard itself or the installed product that answers? (the browser uses this to tell the switch to the front door)
    'X-QubeSight-Installer': '1',
    ...extra,
  };
}

export function sendJson(res, status, body, headers = {}) {
  const data = Buffer.from(JSON.stringify(body));
  res.writeHead(status, securityHeaders({ 'Content-Type': 'application/json; charset=utf-8', 'Content-Length': data.length, ...headers }));
  res.end(data);
}

export function sendText(res, status, text, headers = {}) {
  const data = Buffer.from(text);
  res.writeHead(status, securityHeaders({ 'Content-Type': 'text/plain; charset=utf-8', 'Content-Length': data.length, ...headers }));
  res.end(data);
}

export async function readJson(req, limit = 64 * 1024) {
  const chunks = [];
  let size = 0;
  for await (const chunk of req) {
    size += chunk.length;
    if (size > limit) {
      const err = new Error('payload_too_large');
      err.status = 413;
      throw err;
    }
    chunks.push(chunk);
  }
  if (size === 0) return {};
  try {
    const value = JSON.parse(Buffer.concat(chunks).toString('utf8'));
    return value && typeof value === 'object' ? value : {};
  } catch {
    const err = new Error('invalid_json');
    err.status = 400;
    throw err;
  }
}

/** web/ altındaki bir dosyayı sunar (üst dizine çıkış yok). */
export function serveStatic(res, webDir, relPath) {
  const clean = path.normalize(relPath).replace(/^([/\\])+/, '');
  const full = path.join(webDir, clean);
  if (!full.startsWith(webDir + path.sep) && full !== webDir) return false;
  let data;
  try {
    data = fs.readFileSync(full);
  } catch {
    return false;
  }
  res.writeHead(200, securityHeaders({ 'Content-Type': TYPES[path.extname(full)] || 'application/octet-stream', 'Content-Length': data.length }));
  res.end(data);
  return true;
}

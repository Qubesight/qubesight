// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

package gateway

// maintenancePage is shown (HTTP 503) to browsers when no replica of the UI or API can be reached. It is fully
// self-contained (no external assets), bilingual, and reloads itself as soon as the application answers again.
const maintenancePage = `<!doctype html>
<html lang="tr">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>QubeSight</title>
<style>
  :root { color-scheme: light dark; --bg:#f6f7f9; --fg:#1d2430; --muted:#5b6678; --card:#ffffff; --line:#d9dee7; --accent:#2f6fed; }
  @media (prefers-color-scheme: dark) { :root { --bg:#10141b; --fg:#e8ecf3; --muted:#9aa5b8; --card:#171c25; --line:#2a3240; --accent:#6c9cff; } }
  html,body { height:100%; margin:0; }
  body { display:flex; align-items:center; justify-content:center; background:var(--bg); color:var(--fg); font:15px/1.5 system-ui,-apple-system,Segoe UI,Roboto,sans-serif; padding:16px; box-sizing:border-box; }
  .card { background:var(--card); border:1px solid var(--line); border-radius:14px; padding:28px 28px 22px; max-width:440px; width:100%; }
  h1 { font-size:18px; margin:0 0 6px; }
  p { margin:0 0 14px; color:var(--muted); }
  .bar { height:6px; border-radius:99px; background:var(--line); overflow:hidden; }
  .bar > i { display:block; height:100%; width:36%; background:var(--accent); border-radius:99px; animation:slide 1.4s ease-in-out infinite; }
  @keyframes slide { 0% { margin-left:-36%; } 100% { margin-left:100%; } }
  small { display:block; margin-top:12px; color:var(--muted); }
</style>
</head>
<body>
<div class="card" role="status" aria-live="polite">
  <h1 id="t">Sistem birkaç saniye içinde hazır olacak</h1>
  <p id="m">Hizmet yeniden başlatılıyor veya güncelleniyor. Bu sayfa kendiliğinden yenilenir.</p>
  <div class="bar"><i></i></div>
  <small id="s"></small>
</div>
<script>
(function () {
  var en = (navigator.language || '').toLowerCase().indexOf('tr') !== 0;
  if (en) {
    document.documentElement.lang = 'en';
    document.getElementById('t').textContent = 'The system will be ready in a few seconds';
    document.getElementById('m').textContent = 'The service is restarting or being updated. This page reloads by itself.';
  }
  function tick() {
    fetch('/_qs/status', { cache: 'no-store' }).then(function (r) { return r.json(); }).then(function (s) {
      if (s && s.state === 'running') {
        document.getElementById('s').textContent = (en ? 'Update in progress' : 'Güncelleme sürüyor') + (typeof s.pct === 'number' ? ' — %' + s.pct : '');
      }
    }).catch(function () {});
    fetch('/', { cache: 'no-store', headers: { Accept: 'text/html' } }).then(function (r) {
      if (r.status < 500) { location.reload(); }
    }).catch(function () {});
  }
  setInterval(tick, 3000);
})();
</script>
</body>
</html>`

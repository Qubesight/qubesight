// The source tree shipped to the customer (offline bundle, AWS AMI, Azure image): scripts/release/ship-filter.sh (2.0.108).
// 2.0.107 cloud test: the package.json in the bundle had developer scripts naming the lab ("dev:infra": ssh root@<lab IP> ...).
import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { describe as describeAll, it } from 'node:test';
import { MISSING, REPO } from './helpers.mjs';
const SKIP = MISSING('scripts/release/ship-filter.sh', 'scripts/release/make-offline-bundle.sh');
const describe = (name, fn) => describeAll(name, { skip: SKIP }, fn);

const LAB_PREFIX = ['192', '168', '11', ''].join('.');
const bash = (script, cwd = REPO) => spawnSync('bash', ['-c', script], { cwd, encoding: 'utf8', maxBuffer: 64 << 20 });

describe('müşteri kaynak ağacı (ship-filter.sh)', () => {
  it('bugünkü ağaç süzülünce laboratuvar adresi ve geliştirici betiği kalmaz; package.json yalnız "setup" taşır', () => {
    const stage = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-ship-'));
    try {
      const r = bash(`set -euo pipefail; . scripts/release/ship-filter.sh
        git ls-files -z | tr '\\0' '\\n' | qs_ship_kept_list | tr '\\n' '\\0' | tar --null -T - -cf - | tar -xf - -C "${stage}"
        qs_ship_package_json "${stage}"
        qs_ship_check "${stage}"`);
      assert.equal(r.status, 0, r.stderr);
      const pkg = JSON.parse(fs.readFileSync(path.join(stage, 'package.json'), 'utf8'));
      assert.deepEqual(Object.keys(pkg.scripts), ['setup']);
      assert.equal(pkg.scripts.setup, 'node scripts/installer/setup.cjs');
      for (const p of ['install.sh', 'setup.sh', 'uninstall.sh', 'docker-compose.yml', 'pipeline/clickhouse/qs-start.sh', 'scripts/installer/setup.cjs', 'scripts/loadtest/sizing.py', 'cmd/control-plane/main.go', 'ui/package.json',
        // 2.0.115: the database audit export jobs are in the installed tree (and the copy embedded in the control-plane is in the build context)
        'tools/audit-export/mssql/qs-mssql-audit-export.sh', 'tools/audit-export/mssql/qs-mssql-audit-export.ps1', 'tools/audit-export/oracle/qs-oracle-audit-export.sh',
        'tools/audit-export/oracle/qs-oracle-audit-purge.sh', 'tools/audit-export/clickhouse/qs-clickhouse-audit-export.sh', 'tools/audit-export/hana/qs-hana-audit-export.sh',
        'cmd/control-plane/internal/auditexport/files/mssql/qs-mssql-audit-export.ps1']) {
        assert.ok(fs.existsSync(path.join(stage, p)), `kurulum/derleme için gerekli dosya pakette olmalı: ${p}`);
      }
      for (const p of ['scripts/lab', 'scripts/dev.mjs', 'docs/testing', 'scripts/installer/test', 'docker-compose.local.yml']) {
        assert.ok(!fs.existsSync(path.join(stage, p)), `geliştirme/lab dosyası pakete girmemeli: ${p}`);
      }
      // If the (developer) package.json at the repo root had been left unfiltered the check should have stopped.
      fs.copyFileSync(path.join(REPO, 'package.json'), path.join(stage, 'package.json'));
      const dev = bash(`. scripts/release/ship-filter.sh; qs_ship_check "${stage}"`);
      assert.notEqual(dev.status, 0, 'geliştirici package.json denetimde yakalanmalı');
      assert.match(dev.stderr, /package\.json/);
    } finally {
      fs.rmSync(stage, { recursive: true, force: true });
    }
  });

  it('every file the UI image build needs (npm run build lifecycle: prebuild, build, postbuild, transitively) survives the filter, and nothing else of ui/scripts/ does', () => {
    const uiPkg = JSON.parse(fs.readFileSync(path.join(REPO, 'ui', 'package.json'), 'utf8'));
    // Files that `npm run build` executes: node scripts/X.cjs in prebuild/build/postbuild, then relative require()/import of those files, recursively.
    const required = new Set();
    const visit = (rel) => {
      if (required.has(rel)) return;
      const abs = path.join(REPO, rel);
      assert.ok(fs.existsSync(abs), `the UI build references ${rel} but it does not exist`);
      required.add(rel);
      const src = fs.readFileSync(abs, 'utf8');
      for (const m of src.matchAll(/(?:require\(|from\s+|import\()\s*['"](\.{1,2}\/[^'"]+)['"]/g)) {
        let target = path.posix.normalize(path.posix.join(path.posix.dirname(rel), m[1]));
        for (const ext of ['', '.cjs', '.js', '.mjs', '.json']) {
          if (fs.existsSync(path.join(REPO, target + ext)) && fs.statSync(path.join(REPO, target + ext)).isFile()) { visit(target + ext); break; }
        }
      }
    };
    for (const hook of ['prebuild', 'build', 'postbuild']) {
      for (const m of String(uiPkg.scripts[hook] || '').matchAll(/node\s+(scripts\/[^\s&;|]+)/g)) visit(`ui/${m[1]}`);
    }
    assert.ok(required.has('ui/scripts/sync-legal.cjs'), 'the extractor must see the prebuild script (parser regression)');
    assert.ok(required.has('ui/scripts/lib/monorepo.cjs'), 'the extractor must follow require() from sync-legal.cjs (parser regression)');
    const listed = spawnSync('git', ['ls-files', 'ui/scripts'], { cwd: REPO, encoding: 'utf8' }).stdout.trim().split('\n');
    const kept = bash(`. scripts/release/ship-filter.sh; git ls-files ui/scripts | qs_ship_kept_list`).stdout.trim().split('\n').filter(Boolean);
    for (const f of required) assert.ok(kept.includes(f), `the UI prebuild needs ${f} but the ship filter drops it (MODULE_NOT_FOUND in the image build)`);
    const extra = kept.filter((f) => !required.has(f));
    assert.deepEqual(extra, [], `ship filter keeps ui/scripts files the UI build does not need: ${extra.join(', ')}`);
    assert.ok(listed.length > kept.length, 'the UI test scripts must still be filtered out');
  });

  it('the AWS, Azure and bundle builders use the shared filter instead of their own copies of the rule', () => {
    const ami = fs.readFileSync(path.join(REPO, 'deploy/aws/scripts/build-ami.sh'), 'utf8');
    assert.ok(!/UI_BUILD_RE/.test(ami), 'build-ami.sh must not carry its own UI_BUILD_RE any more');
    assert.match(ami, /qs_ship_kept_list/);
    const az = fs.readFileSync(path.join(REPO, 'deploy/azure/scripts/build-image.sh'), 'utf8');
    assert.match(az, /qs_ship_excluded_list/);
    assert.ok(!/\$EXCLUDE_RE|\$QS_SHIP_EXCLUDE_RE/.test(az + ami), 'no consumer may apply QS_SHIP_EXCLUDE_RE directly (it would re-drop the UI build files)');
  });

  it('pakete laboratuvar adresi sızarsa denetim durur (negatif kontrol)', () => {
    const stage = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-ship-'));
    try {
      fs.mkdirSync(path.join(stage, 'docs'));
      fs.writeFileSync(path.join(stage, 'docs', 'x.md'), 'connect to ' + LAB_PREFIX + '10\n');
      const r = bash(`. scripts/release/ship-filter.sh; qs_ship_check "${stage}"`);
      assert.notEqual(r.status, 0);
      assert.match(r.stderr, /docs\/x\.md/);
    } finally {
      fs.rmSync(stage, { recursive: true, force: true });
    }
  });

  it('paket, AMI ve Azure imajı aynı kuralları kullanır', () => {
    for (const f of ['scripts/release/make-offline-bundle.sh', 'deploy/aws/scripts/build-ami.sh', 'deploy/azure/scripts/build-image.sh']) {
      const src = fs.readFileSync(path.join(REPO, f), 'utf8');
      assert.match(src, /\. scripts\/release\/ship-filter\.sh/, f);
      assert.match(src, /qs_ship_package_json/, f);
      assert.match(src, /qs_ship_check/, f);
    }
  });
});

describe('çevrimdışı paket: ürün kaynak kodu yok (plan B14)', () => {
  it('bugünkü ağaç izin listesiyle süzülünce .go/.tsx/go.mod kalmaz, kurulumun ihtiyacı olan dosyalar kalır', () => {
    const stage = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-bundle-'));
    try {
      const r = bash(`set -euo pipefail; . scripts/release/ship-filter.sh
        git ls-files -z | tr '\\0' '\\n' | grep -Ev '^(docs/testing/|docs/ux/|website/|rapor-ekranlari)' | while IFS= read -r f; do [ -e "$f" ] && printf '%s\\0' "$f"; done | tar --null -T - -cf - | tar -xf - -C "${stage}"
        qs_ship_prune "${stage}"
        qs_ship_bundle_allow "${stage}"
        qs_ship_package_json "${stage}"
        qs_ship_check "${stage}"
        qs_ship_assert_no_source "${stage}"`);
      assert.equal(r.status, 0, r.stderr);
      for (const p of ['install.sh', 'uninstall.sh', 'docker-compose.yml', '.env.example', 'LICENSE', 'THIRD_PARTY_NOTICES.md', 'scripts/installer/setup.cjs', 'scripts/installer/server.mjs',
        'deploy/minio/SOURCE-OFFER.txt', 'cmd/control-plane/Dockerfile', 'cmd/worker/Dockerfile', 'ui/Dockerfile', 'cmd/control-plane/third_party/licenses', 'pipeline/clickhouse/init.sql']) {
        assert.ok(fs.existsSync(path.join(stage, p)), `paket için gerekli: ${p}`);
      }
      for (const p of ['cmd/control-plane/main.go', 'cmd/control-plane/go.mod', 'cmd/control-plane/internal/api', 'ui/src', 'ui/package.json', 'scripts/installer/test', 'scripts/release', 'docs/testing', 'scripts/oss', 'ee']) {
        assert.ok(!fs.existsSync(path.join(stage, p)), `ürün kaynak kodu / iç dosya pakette olmamalı: ${p}`);
      }
      const walk = (d) => fs.readdirSync(d, { withFileTypes: true }).flatMap((e) => (e.isDirectory() ? walk(path.join(d, e.name)) : [path.join(d, e.name)]));
      const bad = walk(stage).filter((f) => /\.(go|tsx|jsx)$/.test(f) || /(^|\/)go\.(mod|sum)$/.test(f));
      assert.deepEqual(bad, []);
    } finally {
      fs.rmSync(stage, { recursive: true, force: true });
    }
  });

  it('pakette .go ya da .tsx kalırsa denetim durur ve dosyayı söyler (negatif kontrol)', () => {
    for (const rel of ['cmd/control-plane/internal/api/x.go', 'ui/src/app/page.tsx', 'cmd/control-plane/go.mod']) {
      const stage = fs.mkdtempSync(path.join(os.tmpdir(), 'qs-bundle-'));
      try {
        fs.mkdirSync(path.dirname(path.join(stage, rel)), { recursive: true });
        fs.writeFileSync(path.join(stage, rel), 'x\n');
        const r = bash(`. scripts/release/ship-filter.sh; qs_ship_assert_no_source "${stage}"`);
        assert.notEqual(r.status, 0, rel);
        assert.match(r.stderr, new RegExp(rel.replace(/[.]/g, '\\.').split('/').pop()));
      } finally {
        fs.rmSync(stage, { recursive: true, force: true });
      }
    }
  });

  it('make-offline-bundle.sh izin listesini uygular, .qs-no-source yazar ve kaynak denetimini çalıştırır', () => {
    const text = fs.readFileSync(path.join(REPO, 'scripts/release/make-offline-bundle.sh'), 'utf8');
    assert.match(text, /qs_ship_bundle_allow "\$bdir"/);
    assert.match(text, /\.qs-no-source/);
    assert.match(text, /qs_ship_assert_no_source "\$bdir" \|\| die/);
  });
});

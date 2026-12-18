#!/usr/bin/env node
// Generates the product-wide third-party notices and keeps them from going stale.
//
//   node scripts/third-party-notices.cjs            regenerate THIRD_PARTY_NOTICES.md, cmd/control-plane/third_party/licenses/go/
//                                                   and cmd/control-plane/third_party/NOTICE.txt
//   node scripts/third-party-notices.cjs --check    exit 1 when any of them is out of date, when a linked Go module has a licence
//                                                   that is not reviewed below, when a pinned image / build ref / model is new or
//                                                   changed without an entry in COMPONENTS, or when ui/THIRD_PARTY_NOTICES.md fails
//                                                   its own check (ui/scripts/third-party-notices.cjs --check), or when an image
//                                                   recipe (Dockerfile/Containerfile) lacks its licence-copy step (RECIPE_RULES)
//
// Inputs: the Go module graph of the shipped binaries (go list -deps, module cache for licence texts), the pinned images and refs in
// docker-compose.yml, the Dockerfiles/Containerfiles, the cluster image constants, install.sh (model, keepalived image), the AMI image
// list, and ui/THIRD_PARTY_NOTICES.md. Prose lives in scripts/third-party-notices.template.md.
// Needs: node, go (the toolchain pinned in cmd/control-plane/go.mod), the module cache or network access for `go mod download`.
'use strict';
const fs = require('fs');
const path = require('path');
const { execFileSync } = require('child_process');

const ROOT = path.resolve(__dirname, '..');
const GO_DIR = path.join(ROOT, 'cmd/control-plane');
const OUT_MD = path.join(ROOT, 'THIRD_PARTY_NOTICES.md');
const TEMPLATE = path.join(__dirname, 'third-party-notices.template.md');
const GO_LIC_DIR = path.join(GO_DIR, 'third_party/licenses/go');
const IMAGE_NOTICE = path.join(GO_DIR, 'third_party/NOTICE.txt'); // control-plane image: go/, llama.cpp/
const IMAGE_NOTICE_GO = path.join(GO_DIR, 'third_party/NOTICE-go.txt'); // worker, gateway, updater images: go/ only
const CHECK = process.argv.includes('--check');
if (!fs.existsSync(path.join(GO_DIR, 'ee'))) {
  // Community source tree: the full generator also pins the Enterprise image recipes, which are not part of this tree. The maintainers
  // regenerate THIRD_PARTY_NOTICES.md for each release; the web UI packages have their own check (cd ui && npm run check:notices).
  console.log('third-party-notices: this generator runs in the maintainers\' repository (it pins images that are not in this tree). For the web UI packages run: cd ui && npm run check:notices');
  process.exit(0);
}

// Binaries that reach customers (each is the entry point of one product image; see the Dockerfiles under cmd/).
const SHIPPED_BINARIES = [
  { pkg: '.', name: 'control-plane', image: 'qubesight/control-plane' },
  { pkg: './worker', name: 'worker', image: 'qubesight/worker (also runs the SNMP trap receiver)' },
  { pkg: './gateway', name: 'gateway', image: 'qubesight/gateway' },
  { pkg: './updater', name: 'updater', image: 'qubesight/updater' },
];
// The official images are built with the Enterprise tag (QUBESIGHT_BUILD=official), so their notices must cover the modules linked with it.
const GO_BUILD_TAGS = 'production,ee';
const GO_ARCHES = ['amd64', 'arm64'];

// Licence ids accepted for code linked into the BSL binaries without further review.
const PERMISSIVE = new Set(['MIT', 'ISC', 'Apache-2.0', 'BSD-2-Clause', 'BSD-3-Clause', '0BSD', 'Zlib', 'Unlicense', 'CC0-1.0']);
// Weak copyleft accepted after review, with the reason (rendered into the notices).
const REVIEWED = {
  'MPL-2.0': 'file-level copyleft: the MPL-covered files are used unmodified and their source is publicly available (module proxy); '
    + 'larger works that link them may be under other terms (MPL-2.0 section 3.3)',
};
// Manual overrides after reading the licence text, for files the classifier cannot name on its own. Key: module path.
const GO_LICENSE_OVERRIDES = {};
// Extra licence files inside a module that the file-name scan does not find (path relative to the module root). The Go fonts compiled
// into the PDF reports (golang.org/x/image/font/gofont/goregular, gobold) carry the Bigelow & Holmes copyright in this README.
const GO_EXTRA_LICENCE_FILES = { 'golang.org/x/image': ['font/gofont/ttfs/README'] };

// Pinned components outside the Go and npm graphs. Every pin the scanner finds must have an entry here (key = image repository
// or ref name); --check fails otherwise, so a new image cannot ship without a licence review.
const COMPONENTS = {
  'clickhouse/clickhouse-server': { name: 'ClickHouse server', licence: 'Apache-2.0', text: 'licenses/clickhouse/LICENSE', use: 'separate container, unmodified', source: 'https://github.com/ClickHouse/ClickHouse' },
  'clickhouse/clickhouse-keeper': { name: 'ClickHouse Keeper (cluster, Enterprise)', licence: 'Apache-2.0', text: 'licenses/clickhouse/LICENSE', use: 'separate container, unmodified', source: 'https://github.com/ClickHouse/ClickHouse' },
  postgres: { name: 'PostgreSQL (Docker official image, Alpine)', licence: 'PostgreSQL', text: 'deploy/cluster/patroni/licenses/postgresql/COPYRIGHT (upstream COPYRIGHT; the upstream image carries no copy; qubesight/patroni: /usr/share/licenses/postgresql/)', use: 'separate container, unmodified; base of qubesight/patroni', source: 'https://www.postgresql.org/ftp/source/' },
  'docker.redpanda.com/redpandadata/redpanda': { name: 'Redpanda', licence: 'BSL-1.1 (Redpanda, Additional Use Grant) + Redpanda Community License for Enterprise features', text: 'licenses/redpanda/bsl.md, licenses/redpanda/rcl.md', use: 'separate container, unmodified', source: 'https://github.com/redpanda-data/redpanda' },
  'timberio/vector': { name: 'Vector', licence: 'MPL-2.0', text: 'licenses/common/MPL-2.0.txt, licenses/vector/NOTICE', use: 'separate container, unmodified', source: 'https://github.com/vectordotdev/vector' },
  alpine: { name: 'Alpine Linux (data-init helper; base of the product images)', licence: 'various (see Alpine packages)', text: 'licenses/common/', use: 'separate container, unmodified', source: 'https://gitlab.alpinelinux.org/alpine/aports' },
  mysql: { name: 'MySQL Community Server (Guardium archive restore, optional "restore" profile)', licence: 'GPL-2.0-only WITH Universal-FOSS-exception-1.0', text: 'licenses/common/GPL-2.0.txt; full text in the image', use: 'separate container, unmodified', source: 'https://github.com/mysql/mysql-server' },
  'quay.io/coreos/etcd': { name: 'etcd (cluster, Enterprise)', licence: 'Apache-2.0', text: 'licenses/common/Apache-2.0.txt', use: 'separate container, unmodified', source: 'https://github.com/etcd-io/etcd' },
  'qubesight/minio': { name: 'MinIO server + mc client, built from source WITH QubeSight security patches', licence: 'AGPL-3.0-only', text: 'licenses/common/AGPL-3.0.txt; in the image: /usr/share/licenses/minio/', use: 'separate container, MODIFIED (deploy/minio/patches, dependency upgrades in deploy/minio/Containerfile)', source: 'https://github.com/minio/minio, https://github.com/minio/mc + deploy/minio (written offer below)' },
  'qubesight/metadata-db': { name: 'PostgreSQL 16 with Alpine packages upgraded (single-server metadata database), derived from the Docker official image', licence: 'PostgreSQL (PostgreSQL) + Alpine packages (see 1.3)', text: 'deploy/derived/postgres/licenses/COPYRIGHT; in the image: /usr/share/licenses/postgresql/COPYRIGHT, /usr/share/licenses/qubesight/NOTICE.txt', use: 'separate container built by deploy/derived/postgres/Containerfile: the vendor image by digest, packages upgraded, gosu replaced by su-exec (MIT); PostgreSQL itself unmodified', source: 'https://www.postgresql.org/ftp/source/' },
  'qubesight/restore-db': { name: 'MySQL Community Server 8.4 without MySQL Shell (Guardium archive restore), derived from the Docker official image', licence: 'GPL-2.0-only WITH Universal-FOSS-exception-1.0 (MySQL); Apache-2.0 (gosu)', text: 'licenses/common/GPL-2.0.txt, licenses/common/Apache-2.0.txt; in the image: /usr/share/licenses/qubesight/ (NOTICE.txt with the written offer, gosu/LICENSE)', use: 'separate container built by deploy/derived/mysql/Containerfile: the vendor image by digest, MySQL Shell removed, gosu rebuilt from source; mysqld unmodified', source: 'https://downloads.mysql.com/archives/community/, https://github.com/tianon/gosu' },
  'qubesight/log-db': { name: 'ClickHouse server with the glibc security update (log database), derived from the vendor image', licence: 'Apache-2.0 (ClickHouse); LGPL-2.1-or-later (GNU C Library) + Ubuntu packages (see 1.3)', text: 'licenses/clickhouse/LICENSE; in the image: /usr/share/licenses/qubesight/NOTICE.txt, /usr/share/doc/<package>/copyright', use: 'separate container built by deploy/derived/clickhouse/Containerfile: the vendor image with libc6/libc-bin updated, ClickHouse unmodified', source: 'https://github.com/ClickHouse/ClickHouse (ClickHouse); Ubuntu source package glibc at the version in os-packages.txt (written offer in the image NOTICE)' },
  'qubesight/patroni': { name: 'Patroni on PostgreSQL 16 (cluster, Enterprise)', licence: 'MIT (Patroni) + PostgreSQL + Python packages (see below)', text: 'licenses/patroni/LICENSE; in the image: /usr/share/licenses/python/, /usr/share/licenses/postgresql/', use: 'separate container built by deploy/cluster/patroni/Containerfile, Patroni unmodified', source: 'https://github.com/patroni/patroni' },
  'qubesight/keepalived': { name: 'keepalived (virtual IP)', licence: 'GPL-2.0-only (Alpine package)', text: 'licenses/common/GPL-2.0.txt; in the image: /usr/share/licenses/keepalived/, /usr/share/licenses/netcat-openbsd/', use: 'separate container built by deploy/cluster/keepalived/Containerfile, unmodified Alpine package', source: 'https://github.com/acassen/keepalived' },
  'node': { name: 'Node.js (UI image base, node:24-alpine)', licence: 'MIT (Node.js) + bundled third-party licences', text: 'ui/third_party/licenses/node/LICENSE (Node.js v24 LICENSE incl. bundled dependencies; image: /usr/share/licenses/qubesight-ui/node/)', use: 'runtime of the UI container, unmodified (npm/corepack removed)', source: 'https://github.com/nodejs/node' },
  golang: { name: 'Go toolchain (build stage only)', licence: 'BSD-3-Clause', text: 'cmd/control-plane/third_party/licenses/go/golang.org/go/', use: 'build-time; the Go standard library is linked into every Go binary', source: 'https://go.dev/dl/' },
  LLAMA_CPP_REF: { name: 'llama.cpp llama-server (assistant runtime)', licence: 'MIT (+ vendored MIT, MIT-0/public domain, Unlicense, BSD-2-Clause, public domain)', text: 'cmd/control-plane/third_party/licenses/llama.cpp/', use: 'built from the tag in cmd/control-plane/Dockerfile, unmodified, statically linked into llama-server; separate process', source: 'https://github.com/ggml-org/llama.cpp' },
  MINIO_REF: { name: 'MinIO server source tag', licence: 'AGPL-3.0-only', text: 'licenses/common/AGPL-3.0.txt', use: 'see qubesight/minio', source: 'https://github.com/minio/minio' },
  MC_REF: { name: 'MinIO client (mc) source tag', licence: 'AGPL-3.0-only', text: 'licenses/common/AGPL-3.0.txt', use: 'see qubesight/minio (dependency upgrades only, no code patch)', source: 'https://github.com/minio/mc' },
  PATRONI_VERSION: { name: 'Patroni (pip, hash-pinned with its dependencies in deploy/cluster/patroni/requirements.txt)', licence: 'MIT', text: 'licenses/patroni/LICENSE', use: 'see qubesight/patroni and 1.4', source: 'https://pypi.org/project/patroni/' },
};

function run(cmd, args, opts = {}) {
  return execFileSync(cmd, args, { encoding: 'utf8', maxBuffer: 256 << 20, stdio: ['ignore', 'pipe', 'pipe'], ...opts });
}
const rel = (p) => path.relative(ROOT, p).split(path.sep).join('/');
const read = (p) => fs.readFileSync(path.join(ROOT, p), 'utf8');

// ---------- Go modules ----------
function goModules() {
  const mods = new Map(); // path -> { path, version, binaries:Set, pkgDirs:Set }
  for (const arch of GO_ARCHES) {
    for (const b of SHIPPED_BINARIES) {
      const out = run('go', ['list', '-tags', GO_BUILD_TAGS, '-deps', '-f',
        '{{if .Module}}{{if not .Module.Main}}{{.Module.Path}}\t{{.Module.Version}}\t{{with .Module.Replace}}{{.Path}}@{{.Version}}{{end}}\t{{.Dir}}\t{{.Module.Dir}}{{end}}{{end}}', b.pkg],
      { cwd: GO_DIR, env: { ...process.env, CGO_ENABLED: '0', GOOS: 'linux', GOARCH: arch, GOFLAGS: '-mod=readonly' } });
      for (const line of out.split('\n').filter(Boolean)) {
        const [p, v, repl, pkgDir, modDir] = line.split('\t');
        if (repl) throw new Error(`module ${p} is replaced (${repl}): review its licence by hand and extend this script`);
        const m = mods.get(p) || { path: p, version: v, binaries: new Set(), pkgDirs: new Set(), modDir };
        if (m.version !== v) throw new Error(`module ${p} resolves to ${m.version} and ${v}`);
        m.binaries.add(b.name);
        if (pkgDir && pkgDir !== modDir) m.pkgDirs.add(pkgDir);
        mods.set(p, m);
      }
    }
  }
  return [...mods.values()].sort((a, b) => a.path.localeCompare(b.path));
}

const LICENSE_FILE = /^(licen[cs]e|copying|notice|patents|unlicense|third[-_ ]?party[-_ ]?notices?)([-._].*)?$/i;
function licenceFiles(dir) {
  if (!dir || !fs.existsSync(dir)) return [];
  return fs.readdirSync(dir).filter((f) => LICENSE_FILE.test(f) && !/\.(go|s|c|h|json|ya?ml)$/i.test(f)
    && fs.statSync(path.join(dir, f)).isFile()).sort();
}

// Names the licence(s) in one licence text. Returns a list of SPDX ids; empty when nothing is recognised.
function classify(text) {
  const t = text.replace(/\s+/g, ' ');
  const ids = [];
  if (/Apache License,? Version 2\.0/i.test(t) || /Licensed under the Apache License, Version 2\.0/i.test(t)) ids.push('Apache-2.0');
  if (/Mozilla Public License,? (version|v\.?) ?2\.0/i.test(t)) ids.push('MPL-2.0');
  if (/Permission is hereby granted, free of charge, to any person obtaining a copy/i.test(t)) ids.push('MIT');
  if (/Permission to use, copy, modify, and(\/or)? distribute this software for any purpose with or without fee is hereby granted/i.test(t)) ids.push('ISC');
  if (/Redistribution and use in source and binary forms, with or without modification, are permitted/i.test(t)) {
    ids.push(/(Neither the name|name of the copyright holder nor the names|names of its contributors may be used|The names? of the authors? may not be used)/i.test(t) ? 'BSD-3-Clause' : 'BSD-2-Clause');
  }
  if (/This is free and unencumbered software released into the public domain/i.test(t)) ids.push('Unlicense');
  // Upper-case headings only: the MPL-2.0 text names the GNU licences as "Secondary Licenses" in mixed case.
  if (/GNU AFFERO GENERAL PUBLIC LICENSE/.test(t)) ids.push('AGPL-3.0 (REVIEW)');
  else if (/GNU (LESSER|LIBRARY) GENERAL PUBLIC LICENSE/.test(t)) ids.push('LGPL (REVIEW)');
  else if (/GNU GENERAL PUBLIC LICENSE/.test(t)) ids.push('GPL (REVIEW)');
  if (/Server Side Public License|Business Source License|Commons Clause|Elastic License/i.test(t)) ids.push('source-available (REVIEW)');
  return [...new Set(ids)];
}

function goLicences(mods) {
  const goroot = run('go', ['env', 'GOROOT'], { cwd: GO_DIR }).trim();
  const goVersion = run('go', ['env', 'GOVERSION'], { cwd: GO_DIR }).trim();
  const rows = [];
  const files = new Map(); // destination (relative to GO_LIC_DIR) -> source path
  const problems = [];
  // The Go standard library and runtime are linked into every binary.
  rows.push({ path: 'Go standard library and runtime', version: goVersion, licence: 'BSD-3-Clause', binaries: SHIPPED_BINARIES.map((b) => b.name), dir: 'golang.org/go', notice: false });
  for (const f of ['LICENSE', 'PATENTS']) files.set(`golang.org/go/${f}`, path.join(goroot, f));
  for (const m of mods) {
    if (!m.modDir || !fs.existsSync(m.modDir)) {
      run('go', ['mod', 'download', `${m.path}@${m.version}`], { cwd: GO_DIR });
      m.modDir = run('go', ['list', '-m', '-f', '{{.Dir}}', m.path], { cwd: GO_DIR }).trim();
    }
    const top = licenceFiles(m.modDir);
    if (!top.length) problems.push(`no licence file in ${m.path}@${m.version} (${m.modDir})`);
    const ids = new Set();
    let notice = false;
    for (const f of top) {
      files.set(`${m.path}/${f}`, path.join(m.modDir, f));
      if (/^notice/i.test(f)) { notice = true; continue; }
      if (/^patents/i.test(f)) continue;
      for (const id of classify(fs.readFileSync(path.join(m.modDir, f), 'utf8'))) ids.add(id);
    }
    for (const f of GO_EXTRA_LICENCE_FILES[m.path] || []) {
      if (!fs.existsSync(path.join(m.modDir, f))) problems.push(`${m.path}@${m.version}: extra licence file ${f} is gone`);
      else files.set(`${m.path}/${f}`, path.join(m.modDir, f));
    }
    // Licence files of linked sub-packages that carry third-party code (e.g. snappy inside klauspost/compress).
    const extra = [];
    for (const pd of [...m.pkgDirs].sort()) {
      for (const f of licenceFiles(pd)) {
        const sub = path.relative(m.modDir, pd).split(path.sep).join('/');
        files.set(`${m.path}/${sub}/${f}`, path.join(pd, f));
        if (/^(licen|copying|unlicense)/i.test(f)) {
          const sids = classify(fs.readFileSync(path.join(pd, f), 'utf8'));
          extra.push(`${sub}: ${sids.join(' AND ') || '?'}`);
          for (const id of sids) ids.add(id);
        }
      }
    }
    let licence = GO_LICENSE_OVERRIDES[m.path] || [...ids].sort().join(' AND ');
    if (!licence) { problems.push(`licence of ${m.path}@${m.version} not recognised: read ${top.join(', ')} and add GO_LICENSE_OVERRIDES`); licence = 'UNKNOWN'; }
    for (const id of licence.split(' AND ')) {
      if (!PERMISSIVE.has(id) && !REVIEWED[id]) problems.push(`licence not reviewed: ${m.path}@${m.version} ${id}`);
    }
    rows.push({ path: m.path, version: m.version, licence, binaries: [...m.binaries].sort(), dir: m.path, notice, extra });
  }
  return { rows, files, problems };
}

// Python packages installed with pip in qubesight/patroni (deploy/cluster/patroni/requirements.txt, --require-hashes). Every pinned
// name==version must match an entry here exactly; --check fails on a new package or a changed version until it is reviewed.
// Licence = PyPI metadata / licence file of that exact release, checked 2026-12-06. "sdist" = built from source at image build time.
const PYTHON_PINS = {
  'certifi==2026.11.20': { licence: 'MPL-2.0', note: 'CA bundle data file; unmodified, source on PyPI (file-level copyleft, MPL-2.0 s. 3.3)' },
  'charset-normalizer==3.5.3': { licence: 'MIT' },
  'click==8.5.1': { licence: 'BSD-3-Clause' },
  'dnspython==2.9.2': { licence: 'ISC' },
  'idna==3.21': { licence: 'BSD-3-Clause' },
  'kazoo==2.11.0': { licence: 'Apache-2.0' },
  'patroni==4.1.6': { licence: 'MIT' },
  'prettytable==3.19.0': { licence: 'BSD-3-Clause' },
  'psutil==7.2.2': { licence: 'BSD-3-Clause' },
  'py-consul==1.8.0': { licence: 'MIT' },
  'python-dateutil==4.0.0': { licence: 'BSD-3-Clause' },
  'python-etcd==0.4.5': { licence: 'MIT', note: 'sdist' },
  'requests==2.34.2': { licence: 'Apache-2.0' },
  'tzdata==2026.6': { licence: 'Apache-2.0' },
  'urllib3==2.8.0': { licence: 'MIT' },
  'wcwidth==0.9.6': { licence: 'MIT' },
  'ydiff==1.4.2': { licence: 'BSD-3-Clause', note: 'sdist' },
};
const PYTHON_REQUIREMENTS = 'deploy/cluster/patroni/requirements.txt';

function pythonPins() {
  const rows = []; const problems = [];
  read(PYTHON_REQUIREMENTS).split('\n').forEach((line, i) => {
    const m = line.match(/^([A-Za-z0-9._-]+)==(\S+)/);
    if (!m) return;
    const key = `${m[1].toLowerCase().replace(/[._]/g, '-')}==${m[2]}`;
    if (!PYTHON_PINS[key]) problems.push(`Python package without a licence review: ${key} (${PYTHON_REQUIREMENTS}:${i + 1}); add it to PYTHON_PINS`);
    rows.push({ key, line: i + 1, ...(PYTHON_PINS[key] || { licence: 'NOT REVIEWED' }) });
  });
  if (!rows.length) problems.push(`no pins found in ${PYTHON_REQUIREMENTS}`);
  for (const k of Object.keys(PYTHON_PINS)) if (!rows.some((r) => r.key === k)) problems.push(`PYTHON_PINS has ${k}, which ${PYTHON_REQUIREMENTS} no longer pins: remove it`);
  return { rows, problems };
}

// ---------- pinned components ----------
function pins() {
  const found = []; // { key, ref, where }
  const add = (key, ref, where) => found.push({ key, ref, where });
  const imageKey = (img) => img.replace(/^docker\.io\/(library\/)?/, '').replace(/@sha256:[0-9a-f]+$/, '').replace(/:[^:/]+$/, '');
  const imageTag = (img) => img.replace(/^docker\.io\/(library\/)?/, '');
  // compose: image defaults, product images (qubesight/<x>:${QUBESIGHT_VERSION}) excluded except minio
  for (const f of ['docker-compose.yml']) {
    read(f).split('\n').forEach((line, i) => {
      const m = line.match(/^\s*image:\s*(.+?)\s*$/);
      if (!m) return;
      let img = m[1];
      while (/\$\{[A-Z0-9_]+:-/.test(img)) img = img.replace(/\$\{[A-Z0-9_]+:-((?:[^{}]|\{[^{}]*\})*)\}/, '$1');
      if (/^qubesight\/(control-plane|worker|ui|gateway|updater):/.test(img)) return;
      add(imageKey(img), imageTag(img), `${f}:${i + 1}`);
    });
  }
  const constant = (file, name) => {
    const lines = read(file).split('\n');
    const i = lines.findIndex((l) => new RegExp(`\\b${name}\\s*=\\s*"`).test(l));
    if (i < 0) throw new Error(`constant ${name} not found in ${file}`);
    return { value: lines[i].match(/=\s*"([^"]+)"/)[1], where: `${file}:${i + 1}` };
  };
  for (const [file, name] of [
    ['cmd/control-plane/ee/clusternode/spec.go', 'DefaultKeeperImage'],
    ['cmd/control-plane/internal/api/cluster_init_ee.go', 'defaultPatroniImage'],
    ['cmd/control-plane/internal/api/cluster_init_ee.go', 'defaultEtcdImage'],
    ['cmd/control-plane/internal/api/coldtier_vault_ee.go', 'coldVaultImage'],
    ['install.sh', 'VIP_IMAGE'],
  ]) { const c = constant(file, name); add(imageKey(c.value), imageTag(c.value), c.where); }
  // Dockerfiles / Containerfiles: FROM and pinned ARGs
  const dockerfiles = ['cmd/control-plane/Dockerfile', 'cmd/worker/Dockerfile', 'cmd/gateway/Dockerfile', 'cmd/updater/Dockerfile', 'ui/Dockerfile',
    'deploy/minio/Containerfile', 'deploy/cluster/patroni/Containerfile', 'deploy/cluster/keepalived/Containerfile'];
  const apk = [];
  for (const f of dockerfiles) {
    const lines = read(f).split('\n');
    const args = {};
    lines.forEach((line, i) => {
      let m = line.match(/^ARG\s+([A-Z0-9_]+)=(\S+)/);
      if (m) {
        args[m[1]] = m[2];
        if (['LLAMA_CPP_REF', 'MINIO_REF', 'MC_REF', 'PATRONI_VERSION'].includes(m[1])) add(m[1], m[2], `${f}:${i + 1}`);
      }
      m = line.match(/^FROM\s+(\S+)/);
      if (m) {
        const img = m[1].replace(/^\$\{([A-Z0-9_]+)\}$/, (_, k) => args[k] || _);
        add(imageKey(img), imageTag(img), `${f}:${i + 1}`);
      }
      m = line.match(/apk add --no-cache ([a-z0-9+_.\- ]+?)(\s*\\|\s*&&|$)/);
      if (m) apk.push({ file: f, line: i + 1, packages: m[1].trim().split(/\s+/) });
    });
  }
  // offline / cloud image third-party pins (digests)
  read('deploy/aws/packer/scripts/02-images.sh').split('\n').forEach((line, i) => {
    const m = line.match(/^pull_tag\s+(\S+)/);
    if (m) add(imageKey(m[1]), imageTag(m[1]), `deploy/aws/packer/scripts/02-images.sh:${i + 1}`);
  });
  // helm chart defaults (shipped in the source tree)
  const helm = read('deploy/helm/qubesight/values.yaml').split('\n');
  helm.forEach((line, i) => {
    const m = line.match(/^\s*repository:\s*(\S+)/);
    if (!m || /^qubesight\//.test(m[1])) return;
    const tag = (helm.slice(i + 1, i + 3).join('\n').match(/tag:\s*"?([^"\s]+)"?/) || [])[1];
    add(m[1], `${m[1]}:${tag}`, `deploy/helm/qubesight/values.yaml:${i + 1}`);
  });
  const problems = [];
  for (const p of found) if (!COMPONENTS[p.key]) problems.push(`pinned component without a licence review: ${p.ref} (${p.where}); add "${p.key}" to COMPONENTS`);
  return { found, apk, problems };
}

// ---------- image recipes: licence steps ----------
// Every shipped image recipe must put licence texts under /usr/share/licenses/ and record its OS package set; the Go images other than
// control-plane must not carry the llama.cpp texts (they contain none). Pattern lists are checked line by line.
const RECIPE_RULES = {
  'cmd/control-plane/Dockerfile': { need: [/^COPY third_party\/NOTICE\.txt \/usr\/share\/licenses\/qubesight\/NOTICE\.txt$/, /^COPY third_party\/licenses\/ \/usr\/share\/licenses\/qubesight\/$/] },
  'cmd/worker/Dockerfile': { go: true },
  'cmd/gateway/Dockerfile': { go: true },
  'cmd/updater/Dockerfile': { go: true },
  'ui/Dockerfile': { need: [/\/usr\/share\/licenses\/qubesight-ui/] },
  'deploy/minio/Containerfile': { need: [/\/usr\/share\/licenses\//] },
  'deploy/cluster/patroni/Containerfile': { need: [/^COPY licenses\/ /, /collect-licenses\.py/, /\/usr\/share\/licenses\/postgresql\/COPYRIGHT/, /\/usr\/share\/licenses\/qubesight\/NOTICE\.txt/],
    files: ['deploy/cluster/patroni/licenses/postgresql/COPYRIGHT', 'deploy/cluster/patroni/licenses/python/python-etcd/LICENSE.txt', 'deploy/cluster/patroni/licenses/NOTICE.txt', 'deploy/cluster/patroni/collect-licenses.py'] },
  'deploy/derived/postgres/Containerfile': { need: [/^COPY licenses\/COPYRIGHT \/usr\/share\/licenses\/postgresql\/COPYRIGHT$/, /^COPY NOTICE\.txt \/usr\/share\/licenses\/qubesight\/NOTICE\.txt$/],
    files: ['deploy/derived/postgres/licenses/COPYRIGHT', 'deploy/derived/postgres/NOTICE.txt'] },
  'deploy/derived/mysql/Containerfile': { need: [/^COPY licenses\/ \/usr\/share\/licenses\/qubesight\/$/, /^COPY NOTICE\.txt \/usr\/share\/licenses\/qubesight\/NOTICE\.txt$/],
    files: ['deploy/derived/mysql/licenses/gosu/LICENSE', 'deploy/derived/mysql/NOTICE.txt'] },
  'deploy/derived/clickhouse/Containerfile': { need: [/^COPY NOTICE\.txt \/usr\/share\/licenses\/qubesight\/NOTICE\.txt$/],
    files: ['deploy/derived/clickhouse/NOTICE.txt'] },
  'deploy/cluster/keepalived/Containerfile': { need: [/^COPY licenses\/ \/usr\/share\/licenses\/$/, /licenses\/keepalived\/AUTHOR/],
    files: ['deploy/cluster/keepalived/licenses/keepalived/COPYING', 'deploy/cluster/keepalived/licenses/keepalived/NOTICE', 'deploy/cluster/keepalived/licenses/netcat-openbsd/LICENSE', 'deploy/cluster/keepalived/licenses/NOTICE.txt'] },
};
const GO_ONLY_NEED = [/^COPY third_party\/NOTICE-go\.txt \/usr\/share\/licenses\/qubesight\/NOTICE\.txt$/, /^COPY third_party\/licenses\/go\/ \/usr\/share\/licenses\/qubesight\/go\/$/];
const GO_ONLY_FORBID = [/third_party\/licenses\/(\s|$)/, /third_party\/licenses\/llama\.cpp/, /third_party\/NOTICE\.txt/];
const OS_PACKAGES = /\/usr\/share\/doc\/qubesight-image\/os-packages\.txt/;

function recipeProblems() {
  const problems = [];
  const recipes = git(['ls-files']).split('\n').filter((f) => /(^|\/)(Dockerfile|Containerfile)(\.[\w-]+)?$/.test(f));
  for (const f of recipes) {
    // Lab-only recipes, test fixtures and the embedded copies the wizard ships (kept identical to their sources by Go tests).
    if (/^(deploy\/lab-product|scripts\/fixtures|cmd\/control-plane\/internal\/setup\/stack)\//.test(f) || /_test\.go$/.test(f)) continue;
    const rule = RECIPE_RULES[f];
    if (!rule) { problems.push(`image recipe without licence rules: ${f}; add it to RECIPE_RULES`); continue; }
    const lines = read(f).split('\n').map((l) => l.trim());
    const need = [...(rule.need || []), ...(rule.go ? GO_ONLY_NEED : [])];
    for (const re of need) if (!lines.some((l) => re.test(l))) problems.push(`${f}: licence step missing (${re})`);
    if (rule.go) for (const re of GO_ONLY_FORBID) { const l = lines.find((x) => !x.startsWith('#') && re.test(x)); if (l) problems.push(`${f}: copies licence texts of components it does not contain: ${l}`); }
    if (!lines.some((l) => OS_PACKAGES.test(l))) problems.push(`${f}: does not record /usr/share/doc/qubesight-image/os-packages.txt`);
    for (const p of rule.files || []) if (!fs.existsSync(path.join(ROOT, p)) || !fs.statSync(path.join(ROOT, p)).size) problems.push(`${f}: vendored licence file missing: ${p}`);
  }
  for (const f of Object.keys(RECIPE_RULES)) if (!recipes.includes(f)) problems.push(`RECIPE_RULES has ${f}, which is not in the repository`);
  return problems;
}
function git(args) { return run('git', args, { cwd: ROOT }); }

// ---------- UI ----------
function uiSummary() {
  const md = read('ui/THIRD_PARTY_NOTICES.md');
  const runtime = Number((md.match(/## Runtime packages \((\d+)\)/) || [])[1]);
  const dev = Number((md.match(/## Development-only packages \((\d+)\)/) || [])[1]);
  const section = md.split('## Runtime packages')[1].split('## Development-only packages')[0];
  const counts = {};
  for (const m of section.matchAll(/^\| .+? \| .+? \| (.+?) \|$/gm)) if (m[1] !== 'Licence' && m[1] !== '---') counts[m[1]] = (counts[m[1]] || 0) + 1;
  const flagged = (md.split('## Licences that are not plain permissive')[1] || '').split('## Runtime')[0].trim();
  return { runtime, dev, counts, flagged };
}

// ---------- render ----------
function tableRow(cells) { return `| ${cells.map((c) => String(c).replace(/\|/g, '\\|')).join(' | ')} |`; }

function render(go, pin, ui, py) {
  const byLicence = {};
  for (const r of go.rows) byLicence[r.licence] = (byLicence[r.licence] || 0) + 1;
  const goTable = [
    tableRow(['Module', 'Version', 'Licence (from the licence file)', 'Linked into', 'Licence files']),
    tableRow(['---', '---', '---', '---', '---']),
    ...go.rows.map((r) => tableRow([r.path, r.version, r.licence + (r.extra && r.extra.length ? ` (incl. ${r.extra.join('; ')})` : ''),
      r.binaries.join(', '), `[${r.dir}](cmd/control-plane/third_party/licenses/go/${r.dir}/)${r.notice ? ' (has NOTICE)' : ''}`])),
  ].join('\n');
  const goSummary = Object.entries(byLicence).sort((a, b) => b[1] - a[1]).map(([l, n]) => `${l}: ${n}`).join(', ');
  const reviewed = Object.keys(byLicence).flatMap((l) => l.split(' AND ')).filter((id) => REVIEWED[id]);
  const reviewedText = [...new Set(reviewed)].map((id) => `- **${id}** (${go.rows.filter((r) => r.licence.split(' AND ').includes(id)).map((r) => r.path).join(', ')}): ${REVIEWED[id]}.`).join('\n') || '- none';

  const seen = new Map();
  for (const p of pin.found) {
    const k = `${p.key}|${p.ref}`;
    if (!seen.has(k)) seen.set(k, { ...p, where: [p.where] }); else seen.get(k).where.push(p.where);
  }
  const pinTable = [
    tableRow(['Component', 'Pinned ref', 'Licence', 'How it is used', 'Licence text', 'Where pinned']),
    tableRow(['---', '---', '---', '---', '---', '---']),
    ...[...seen.values()].sort((a, b) => a.key.localeCompare(b.key) || a.ref.localeCompare(b.ref)).map((p) => {
      const c = COMPONENTS[p.key] || { name: p.key, licence: 'NOT REVIEWED', use: '', text: '' };
      return tableRow([c.name, `\`${p.ref}\``, c.licence, c.use, c.text, p.where.join(', ')]);
    }),
  ].join('\n');
  const apkTable = [
    tableRow(['Image recipe', 'Alpine packages added (apk add)']),
    tableRow(['---', '---']),
    ...pin.apk.map((a) => tableRow([`${a.file}:${a.line}`, a.packages.join(', ')])),
  ].join('\n');
  const uiCounts = Object.entries(ui.counts).sort((a, b) => b[1] - a[1]).map(([l, n]) => `${l}: ${n}`).join(', ');

  const vars = {
    GO_MODULE_COUNT: go.rows.length - 1,
    GO_LICENCE_SUMMARY: goSummary,
    GO_REVIEWED: reviewedText,
    GO_TABLE: goTable,
    GO_BINARIES: SHIPPED_BINARIES.map((b) => `\`${b.name}\` (${b.image})`).join(', '),
    PIN_TABLE: pinTable,
    APK_TABLE: apkTable,
    UI_RUNTIME: ui.runtime,
    UI_DEV: ui.dev,
    UI_COUNTS: uiCounts,
    UI_FLAGGED: ui.flagged,
    PY_TABLE: [
      tableRow(['Package', 'Version', 'Licence', 'Note']),
      tableRow(['---', '---', '---', '---']),
      ...py.rows.map((r) => { const [n, v] = r.key.split('=='); return tableRow([n, v, r.licence, r.note || '']); }),
    ].join('\n'),
  };
  let text = fs.readFileSync(TEMPLATE, 'utf8');
  text = text.replace(/\{\{([A-Z_]+)\}\}/g, (_, k) => {
    if (!(k in vars)) throw new Error(`template variable ${k} unknown`);
    return String(vars[k]);
  });
  return text;
}

function renderImageNotice(go, controlPlane) {
  const goLine = '- go/: licence, NOTICE and PATENTS files of every Go module linked into any QubeSight binary (control-plane, worker, gateway,';
  return [
    'QubeSight - third-party notices for this container image',
    '',
    'QubeSight is licensed under the Business Source License 1.1 by FK Labs LLC (see LICENSE in the product distribution).',
    'This image also contains third-party software under its own licences:',
    '',
    goLine,
    '  updater; the binary in this image links a subset of them) and of the Go standard library. Module list with versions, licences',
    `  and which binary links each: THIRD_PARTY_NOTICES.md (Go modules) in the product distribution. ${go.rows.length - 1} modules + the Go standard library.`,
    ...(controlPlane ? [
      '- llama.cpp/: licences of llama.cpp and the code it vendors (the assistant server in this image: /app/embed/llama-server).',
    ] : []),
    '- The Alpine Linux base and packages installed with apk keep their licence metadata in the apk database',
    '  (`apk info -L`, `apk info -a <package>`); licence texts: THIRD_PARTY_NOTICES.md and licenses/common/ in the product distribution.',
    '',
    'Written offer for GPL/LGPL components (BusyBox, apk-tools and every other GPL or LGPL package in this image, as listed with its',
    'licence in os-packages.txt; all unmodified): for at least three years after we last distribute this image, FK Labs LLC will give any third party, for a',
    'charge no more than the cost of physically performing source distribution, a complete machine-readable copy of the corresponding',
    'source code of those components, on request to support@fklabs.co (subject "Source code request", stating the image name and version).',
    'The exact package versions of this image were recorded when it was built (/usr/share/doc/qubesight-image/os-packages.txt and FK Labs\'',
    'release manifest); FK Labs fulfils a request by obtaining the source at exactly those versions from the Alpine Linux aports repository',
    'and package archive and sending it. FK Labs remains responsible for fulfilling the request (THIRD_PARTY_NOTICES.md, section 1.5).',
    '',
    'This file is generated by scripts/third-party-notices.cjs.',
    '',
  ].join('\n');
}

// ---------- main ----------
function syncTree(dir, files, check) {
  const want = new Map([...files].map(([k, src]) => [k, fs.readFileSync(src)]));
  const problems = [];
  const have = new Set();
  const walk = (d) => { if (!fs.existsSync(d)) return; for (const e of fs.readdirSync(d, { withFileTypes: true })) { const p = path.join(d, e.name); if (e.isDirectory()) walk(p); else have.add(path.relative(dir, p).split(path.sep).join('/')); } };
  walk(dir);
  for (const [k, buf] of want) {
    const p = path.join(dir, k);
    const same = fs.existsSync(p) && fs.readFileSync(p).equals(buf);
    if (!same) {
      if (check) problems.push(`${rel(p)} missing or out of date`);
      else { fs.mkdirSync(path.dirname(p), { recursive: true }); fs.writeFileSync(p, buf); }
    }
    have.delete(k);
  }
  for (const k of have) {
    if (check) problems.push(`${rel(path.join(dir, k))} is not a licence of a linked module any more`);
    else fs.unlinkSync(path.join(dir, k));
  }
  if (!check) { // drop empty directories
    const prune = (d) => { if (!fs.existsSync(d)) return; for (const e of fs.readdirSync(d, { withFileTypes: true })) if (e.isDirectory()) prune(path.join(d, e.name)); if (d !== dir && !fs.readdirSync(d).length) fs.rmdirSync(d); };
    prune(dir);
  }
  return problems;
}

function main() {
  const mods = goModules();
  const go = goLicences(mods);
  const pin = pins();
  const ui = uiSummary();
  const py = pythonPins();
  const problems = [...go.problems, ...pin.problems, ...py.problems];
  const md = render(go, pin, ui, py);
  const notice = renderImageNotice(go, true);
  const noticeGo = renderImageNotice(go, false);
  problems.push(...recipeProblems());
  if (CHECK) {
    problems.push(...syncTree(GO_LIC_DIR, go.files, true));
    if (!fs.existsSync(OUT_MD) || fs.readFileSync(OUT_MD, 'utf8') !== md) problems.push('THIRD_PARTY_NOTICES.md is out of date: run node scripts/third-party-notices.cjs and review the diff');
    if (!fs.existsSync(IMAGE_NOTICE) || fs.readFileSync(IMAGE_NOTICE, 'utf8') !== notice) problems.push(`${rel(IMAGE_NOTICE)} is out of date`);
    if (!fs.existsSync(IMAGE_NOTICE_GO) || fs.readFileSync(IMAGE_NOTICE_GO, 'utf8') !== noticeGo) problems.push(`${rel(IMAGE_NOTICE_GO)} is out of date`);
    try { run('node', ['scripts/third-party-notices.cjs', '--check'], { cwd: path.join(ROOT, 'ui') }); } catch (e) { problems.push(`ui: ${(e.stderr || e.message).trim()}`); }
    if (problems.length) { for (const p of problems) console.error(`FAIL ${p}`); process.exit(1); }
    console.log(`PASS third-party notices: ${go.rows.length - 1} Go modules, ${new Set(pin.found.map((p) => p.key + p.ref)).size} pinned components, ${py.rows.length} Python packages, UI ${ui.runtime}+${ui.dev} packages`);
    return;
  }
  syncTree(GO_LIC_DIR, go.files, false);
  fs.writeFileSync(OUT_MD, md);
  fs.writeFileSync(IMAGE_NOTICE, notice);
  fs.writeFileSync(IMAGE_NOTICE_GO, noticeGo);
  console.log(`THIRD_PARTY_NOTICES.md: ${go.rows.length - 1} Go modules, ${pin.found.length} pins`);
  if (problems.length) { for (const p of problems) console.error(`REVIEW ${p}`); process.exit(1); }
}

main();

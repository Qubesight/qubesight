// SPDX-License-Identifier: BUSL-1.1
// Copyright (c) FK Labs LLC. Licensed under the Business Source License 1.1; see LICENSE in the repository root.

/* CORE-04C UI contract smoke tests.
 *
 * The workspace has no browser runner installed and the managed sandbox does
 * not permit binding a local port. This executable therefore compiles and
 * executes the client components with ReactDOMServer. It exercises the
 * capability contract, route guard, Sidebar visibility decisions, and the
 * AuthProvider request handlers at runtime; it does not claim browser proof.
 */
const assert = require('node:assert/strict');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const { spawnSync } = require('node:child_process');
const Module = require('node:module');
const monorepo = require('./lib/monorepo.cjs');

const uiRoot = path.resolve(__dirname, '..');
process.env.NODE_PATH = path.join(uiRoot, 'node_modules');
Module._initPaths();
// The managed runtime may expose os.tmpdir() as a non-writable host path.
// Keep compiler artifacts in the workspace's writable temporary area instead.
function createTempDir(prefix) {
  const roots = [process.env.QUBESIGHT_TEST_TMPDIR, process.env.TMPDIR, os.tmpdir()]
    .filter(Boolean)
    .map((root) => path.resolve(root));
  let lastError;
  for (const root of [...new Set(roots)]) {
    try {
      fs.mkdirSync(root, { recursive: true });
      return fs.mkdtempSync(path.join(root, prefix));
    } catch (error) {
      lastError = error;
    }
  }
  throw new Error(`no writable temporary directory; tried ${roots.join(', ')}: ${lastError && lastError.message}`);
}

const outputDir = createTempDir('qubesight-core04c-');
const compileConfigPath = path.join(outputDir, 'tsconfig.json');
fs.writeFileSync(compileConfigPath, JSON.stringify({
  compilerOptions: {
    target: 'es2021',
    module: 'commonjs',
    moduleResolution: 'node',
    esModuleInterop: true,
    skipLibCheck: true,
    jsx: 'react-jsx',
    baseUrl: uiRoot,
    paths: { '@/*': ['src/*'] },
    outDir: outputDir,
  },
  files: [
    path.join(uiRoot, 'src/lib/capabilities.ts'),
    path.join(uiRoot, 'src/lib/api.ts'),
    path.join(uiRoot, 'src/lib/cache.ts'),
    path.join(uiRoot, 'src/components/CapabilityRouteGuard.tsx'),
    path.join(uiRoot, 'src/components/AppShell.tsx'),
    path.join(uiRoot, 'src/components/Sidebar.tsx'),
    path.join(uiRoot, 'src/components/shell/HubShell.tsx'),
    path.join(uiRoot, 'src/components/assistant/BriefingView.tsx'),
    path.join(uiRoot, 'src/lib/nav.ts'),
    path.join(uiRoot, 'src/lib/safeRedirect.ts'),
    path.join(uiRoot, 'src/lib/auth.tsx'),
    path.join(uiRoot, 'src/lib/mfaCode.ts'),
    // Real translation tables: app texts (error messages, menu names) come from the real dictionary, not a fake.
    path.join(uiRoot, 'src/i18n/index.tsx'),
  ],
}, null, 2));
const compile = spawnSync(
  path.join(uiRoot, 'node_modules/.bin/tsc'),
  ['--project', compileConfigPath],
  { cwd: uiRoot, encoding: 'utf8' },
);
assert.equal(compile.status, 0, compile.stderr || compile.stdout);

function findCompiled(name) {
  const stack = [outputDir];
  while (stack.length) {
    const current = stack.pop();
    for (const entry of fs.readdirSync(current, { withFileTypes: true })) {
      const entryPath = path.join(current, entry.name);
      if (entry.isDirectory()) stack.push(entryPath);
      if (entry.name === name) return entryPath;
    }
  }
  throw new Error(`Compiled ${name} not found`);
}

const React = require(path.join(uiRoot, 'node_modules/react'));
const ReactDOMServer = require(path.join(uiRoot, 'node_modules/react-dom/server'));
const originalLoad = Module._load;
let currentPathname = '/reports';
let currentSearch = '';
let routerPushes = [];
let mockedAuthModule = null;
let capabilities;
let authModule;
const i18nPath = path.join(outputDir, 'i18n', 'index.js');
// The components are real compiled code; only framework dependencies (next/*, lucide, theme) are fake.
// '@/...' requests resolve to the compiled output. The fake loader must be installed BEFORE any compiled module loads
// (lib/api, lib/auth and lib/capabilities import '@/i18n').
Module._load = function mockedLoad(request, parent, isMain) {
  if (request === '@/lib/capabilities') return capabilities;
  if (request === '@/components/ThemeProvider') {
    return { useTheme: () => ({ theme: 'dark', toggleTheme: () => {} }) };
  }
  if (request === '@/i18n') {
    const real = originalLoad.call(this, i18nPath, parent, isMain);
    return { ...real, useI18n: () => ({ locale: 'tr', setLocale: () => {}, t: real.translate }) };
  }
  if (request === '@/lib/auth') return mockedAuthModule || authModule;
  if (request === '@/components/Sidebar') {
    return { default: () => React.createElement('aside', null) };
  }
  if (request === '@/components/CapabilityRouteGuard') {
    // In AppShell tests the guard is pass-through; other exports such as CapabilityState are real.
    const real = originalLoad.call(this, path.join(outputDir, 'components', 'CapabilityRouteGuard'), parent, isMain);
    return { ...real, default: ({ children }) => React.createElement(React.Fragment, null, children) };
  }
  if (request === 'next/link') {
    return function Link({ children, ...props }) {
      return React.createElement('a', props, children);
    };
  }
  if (request === 'next/navigation') {
    return {
      usePathname: () => currentPathname,
      useSearchParams: () => new URLSearchParams(currentSearch),
      useRouter: () => ({ push: (target) => routerPushes.push(target), replace: (target) => routerPushes.push(target) }),
    };
  }
  if (request === 'lucide-react') {
    // createLucideIcon builds an icon component (the product's own icons use it), so the fake returns a component for it too.
    const fakeIcon = (props) => React.createElement('svg', props);
    return new Proxy({}, { get: (_t, name) => (name === 'createLucideIcon' ? () => fakeIcon : fakeIcon) });
  }
  if (request.startsWith('@/')) return originalLoad.call(this, path.join(outputDir, request.slice(2)), parent, isMain);
  return originalLoad.call(this, request, parent, isMain);
};
capabilities = require(findCompiled('capabilities.js'));
authModule = require(findCompiled('auth.js'));
const {
  CAPABILITY_IDS,
  parseCapabilities,
  hasCapability,
  isCapabilityAvailable,
  capabilityForPath,
  shouldPollWorkerStatus,
} = capabilities;
const allEnabled = Object.fromEntries(CAPABILITY_IDS.map((id) => [id, true]));
const modules = CAPABILITY_IDS.map((id) => ({
  id,
  name: id,
  description: id,
  category: id.startsWith('ingest_') ? 'ingest' : 'core',
  enabled: true,
  required: false,
}));
const validResponse = {
  schema_version: 1,
  edition: 'enterprise',
  capabilities: allEnabled,
  modules,
  has_guardium_live: true,
  has_guardium_archive: true,
  has_guardium: true,
  filebeat_enabled: true,
  eventhub_enabled: true,
  kinesis_enabled: true,
  timestamp: 1,
};

function responseWithCapabilities(capabilityOverrides = {}, extra = {}) {
  const mergedCapabilities = { ...allEnabled, ...capabilityOverrides };
  return {
    ...validResponse,
    ...extra,
    capabilities: mergedCapabilities,
    modules: validResponse.modules.map((module) => ({
      ...module,
      enabled: mergedCapabilities[module.id],
    })),
  };
}

const guardPath = findCompiled('CapabilityRouteGuard.js');
const CapabilityRouteGuard = require(guardPath).default;
const appShellPath = findCompiled('AppShell.js');
const Sidebar = require(findCompiled('Sidebar.js')).default;
const AppHeader = require(findCompiled('AppHeader.js')).default;
const nav = require(findCompiled('nav.js'));
const hubShell = require(findCompiled('HubShell.js'));
const BriefingView = require(findCompiled('BriefingView.js')).default;
const api = require(findCompiled('api.js'));

// AuthProvider's router is intentionally a runtime mock: the component and
// its async handlers remain real compiled application code.
routerPushes = [];

function renderGuard(value, pathname = '/reports', role = 'admin') {
  currentPathname = pathname;
  // The guard also reads the role: render with a signed-in admin.
  return withUser(role, () => ReactDOMServer.renderToStaticMarkup(
    React.createElement(
      capabilities.CapabilityContext.Provider,
      { value },
      React.createElement(CapabilityRouteGuard, null, React.createElement('p', null, 'protected page')),
    ),
  ));
}

function contextValue(overrides = {}) {
  const parsed = parseCapabilities(validResponse);
  return {
    capabilities: parsed,
    loading: false,
    error: null,
    hasCapability: (id) => isCapabilityAvailable(parsed, id),
    refresh: async () => {},
    ...overrides,
  };
}

function sidebarCapabilities(overrides = {}) {
  const { capabilities: capabilityOverrides = {}, role, pathname, ...extra } = overrides;
  void role;
  void pathname;
  return parseCapabilities(responseWithCapabilities(capabilityOverrides, extra));
}

/** Temporarily pins useAuth for the given role (Sidebar/useAccess read authModule.useAuth at call time). */
function withUser(role, fn) {
  const original = authModule.useAuth;
  const user = role ? { id: 'u-test', username: 'tester', role } : null;
  authModule.useAuth = () => ({
    user,
    loading: false,
    isAuthenticated: !!user,
    login: async () => ({ ok: true }),
    logout: async () => {},
    checkAuth: async () => {},
  });
  try {
    return fn();
  } finally {
    authModule.useAuth = original;
  }
}

function capabilityProviderValue(parsed) {
  return {
    capabilities: parsed,
    loading: false,
    error: null,
    hasCapability: (id) => isCapabilityAvailable(parsed, id),
    refresh: async () => {},
  };
}

/** Access context used by the sidebar/hub rules (same derivation as components/shell/useAccess.ts). */
function accessFor(overrides = {}) {
  const parsed = sidebarCapabilities(overrides);
  return {
    hasCapability: (id) => isCapabilityAvailable(parsed, id),
    hasGuardiumLive: parsed.has_guardium_live === true,
    hasGuardiumArchive: parsed.has_guardium_archive === true,
    role: nav.canonicalRole(overrides.role === undefined ? 'admin' : overrides.role),
  };
}

const tabIds = (hub, overrides) => nav.visibleTabs(nav.HUB_TABS[hub], accessFor(overrides)).map((tab) => tab.id);
const visibleLeafIds = (overrides) => nav.visibleNav(accessFor(overrides)).flatMap((group) => group.items.map((leaf) => leaf.id));

function renderSidebar(overrides = {}) {
  const parsed = sidebarCapabilities(overrides);
  currentPathname = overrides.pathname || '/';
  currentSearch = overrides.search || '';
  return withUser(overrides.role === undefined ? 'admin' : overrides.role, () => ReactDOMServer.renderToStaticMarkup(
    React.createElement(
      capabilities.CapabilityContext.Provider,
      { value: capabilityProviderValue(parsed) },
      // The header (search, Help, account) and the side menu kept open, as AppShell draws them.
      React.createElement(authModule.AuthProvider, null, React.createElement(AppHeader, { pinned: true, navOpen: false, onToggleNav() {}, onTogglePin() {} }), React.createElement(Sidebar, { pinned: true, mobileOpen: false, onMobileClose() {} })),
    ),
  ));
}

/** Renders a hub page skeleton (top bar + active tab body) with the given query string. */
function renderHub(hub, overrides = {}, search = '') {
  const parsed = sidebarCapabilities(overrides);
  currentPathname = `/${hub}`;
  currentSearch = search;
  const HubProbe = () => {
    const state = hubShell.useHub(hub);
    return React.createElement(
      hubShell.HubShell,
      { icon: () => null, title: `${hub} merkezi`, hub: state },
      React.createElement('p', { 'data-testid': 'tab-body' }, `etkin sekme: ${state.active}`),
    );
  };
  return withUser(overrides.role === undefined ? 'admin' : overrides.role, () => ReactDOMServer.renderToStaticMarkup(
    React.createElement(capabilities.CapabilityContext.Provider, { value: capabilityProviderValue(parsed) }, React.createElement(HubProbe)),
  ));
}

let capturedAuth;
function AuthProbe() {
  capturedAuth = authModule.useAuth();
  return React.createElement('span', { 'data-testid': 'auth-probe' }, capturedAuth.isAuthenticated ? 'authenticated' : 'anonymous');
}

function renderAuthProvider() {
  return ReactDOMServer.renderToStaticMarkup(
    React.createElement(authModule.AuthProvider, null, React.createElement(AuthProbe, null)),
  );
}

let appAuthState;
function renderAppShell(authState, pathname) {
  appAuthState = authState;
  currentPathname = pathname;
  routerPushes = [];
  const effects = [];
  const originalUseEffect = React.useEffect;
  React.useEffect = (effect) => effects.push(effect);
  const AppShell = require(appShellPath).default;
  const html = ReactDOMServer.renderToStaticMarkup(
    React.createElement(AppShell, null, React.createElement('p', null, 'protected page')),
  );
  React.useEffect = originalUseEffect;
  return { html, effects };
}

function installLocalStorage() {
  const values = new Map();
  global.localStorage = {
    getItem: (key) => values.get(key) || null,
    setItem: (key, value) => values.set(key, String(value)),
    removeItem: (key) => values.delete(key),
  };
  return values;
}

const tests = [
  ['enabled API capability is accepted', () => {
    const parsed = parseCapabilities(validResponse);
    assert.equal(parsed.schema_version, 1);
    assert.equal(hasCapability(parsed, 'reports'), true);
  }],
  ['disabled capability is fail-closed', () => {
    const parsed = parseCapabilities(responseWithCapabilities({ reports: false }));
    assert.equal(hasCapability(parsed, 'reports'), false);
  }],
  ['null/loading state cannot grant access', () => {
    assert.equal(hasCapability(null, 'analytics'), false);
    assert.equal(isCapabilityAvailable(undefined, 'analytics'), false);
  }],
  ['deep-link route maps to its backend capability', () => {
    assert.deepEqual([...capabilityForPath('/reports/run/123')].sort(), ['reports', 'scheduled_reports']);
    assert.equal(capabilityForPath('/dashboards'), 'analytics');
    // Hub pages: the capability of any one tab is enough (any-of).
    assert.deepEqual([...capabilityForPath('/pipeline')].sort(), ['analytics', 'policies']);
    assert.deepEqual([...capabilityForPath('/pipeline/anything')].sort(), ['analytics', 'policies']);
    // Stream Sources: Guardium integrations (guardium_management), Event Hub, Kinesis, Filebeat and Access allowlist (policies) tabs.
    assert.deepEqual([...capabilityForPath('/stream-sources')].sort(), ['guardium_management', 'ingest_eventhub', 'ingest_filebeat', 'ingest_kinesis', 'policies']);
    // Settings and license are open on every install; removed legacy addresses (/license, /log-sources) no longer define a capability.
    assert.equal(capabilityForPath('/settings'), undefined);
    assert.equal(capabilityForPath('/license'), undefined);
    assert.equal(capabilityForPath('/log-sources'), undefined);
    // System and Cluster (update/capacity) and Data and Backup (retention) carry a tab that needs no capability: no route rule, tabs are filtered.
    assert.equal(capabilityForPath('/system'), undefined);
    assert.equal(capabilityForPath('/data'), undefined);
    assert.equal(capabilityForPath('/sources/health'), 'dead_mans_switch');
    // Access allowlist is a tab of Stream Sources; the legacy address is redirected in next.config.mjs and has no route rule of its own.
    assert.equal(capabilityForPath('/sources/access'), undefined);
    assert.deepEqual(capabilityForPath('/assurance/sensitive'), ['audit_logs', 'sensitive_ai_review']);
  }],
  ['hub route guard rules stay in sync with the navigation model', () => {
    const hubRoutes = {
      dashboards: '/dashboards', pipeline: '/pipeline', streams: '/stream-sources', guardium: '/guardium', settings: '/settings',
      identity: '/assurance/identity', sensitive: '/assurance/sensitive', entitlements: '/assurance/entitlements', alerts: '/assurance/alerts', audit: '/assurance/audit',
      system: '/system', data: '/data', reports: '/reports',
    };
    assert.deepEqual(Object.keys(hubRoutes).sort(), Object.keys(nav.HUB_TABS).sort(), 'her merkez için bir rota tanımlı olmalı');
    for (const [hub, route] of Object.entries(hubRoutes)) {
      // The hub leaf in the menu must point at the same route (nav.ts is the single source).
      assert.ok(nav.NAV.some((g) => g.items.some((l) => l.hub === hub && l.href === route)), `${hub}: menüde ${route} yaprağı olmalı`);
      // If a tab needs no capability the page opens on every install (no route rule); otherwise the rule is the union of the tab capabilities.
      const open = nav.HUB_TABS[hub].some((tab) => !tab.capability);
      const fromTabs = open ? [] : [...new Set(nav.HUB_TABS[hub].flatMap((tab) => capabilities.capabilityRuleList(tab.capability)))].sort();
      const fromRoute = capabilities.capabilityRuleList(capabilityForPath(route)).sort();
      assert.deepEqual(fromRoute, fromTabs, `${route}: rota kuralı sekme yeteneklerinin birleşimi olmalı`);
    }
    // Every non-hub menu page must have the same route rule as its own capability.
    for (const group of nav.NAV) {
      for (const leaf of group.items) {
        if (leaf.hub) continue;
        assert.deepEqual(
          capabilities.capabilityRuleList(capabilityForPath(leaf.href)).sort(),
          capabilities.capabilityRuleList(leaf.capability).sort(),
          `${leaf.href}: menü kapısı ile rota kuralı aynı olmalı`,
        );
      }
    }
  }],
  ['pipeline hub link and route guard follow its tabs\' capabilities (any-of)', () => {
    const enabled = renderSidebar({ capabilities: { policies: true } });
    assert.match(enabled, /href="\/pipeline"/);
    assert.match(renderGuard(contextValue(), '/pipeline'), /protected page/);
    assert.match(renderGuard(contextValue(), '/pipeline/anything'), /protected page/);

    // Even with policy tabs off, the page stays visible if analytics is on; only the related tabs are hidden.
    assert.deepEqual(tabIds('pipeline', { capabilities: { policies: false } }), ['threat-rules', 'trace']);
    // Legacy addresses redirect to their new homes: stream -> rules, ops -> /system?tab=status,
    // allowlist -> /stream-sources?tab=access.
    assert.deepEqual(tabIds('pipeline', {}), ['flow', 'rules', 'ingest', 'noise', 'threat-rules', 'trace']);
    // Threat analytics rules depend on the analytics capability; without it the tab is absent.
    assert.deepEqual(tabIds('pipeline', { capabilities: { analytics: false } }), ['flow', 'rules', 'ingest', 'noise']);
    // Access allowlist (IP allowlist of log ingest endpoints) is a Stream Sources tab with no menu row of its own. Visible to admins only; its endpoints are
    // admin-only as well.
    assert.ok(!visibleLeafIds({}).includes('sources-access'), 'Erişim izni ayrı menü satırı olmamalı');
    assert.ok(tabIds('streams', {}).includes('access'));
    for (const role of ['analyst', 'dba', 'auditor', 'access_manager']) {
      assert.ok(!tabIds('streams', { role }).includes('access'), `${role} Erişim izni sekmesini görmemeli`);
    }
    assert.ok(!tabIds('streams', { capabilities: { policies: false } }).includes('access'));
    assert.match(renderSidebar({ capabilities: { policies: false } }), /href="\/pipeline"/);
    const noPolicies = parseCapabilities(responseWithCapabilities({ policies: false }));
    assert.match(
      renderGuard({ ...contextValue(), capabilities: noPolicies, hasCapability: (id) => isCapabilityAvailable(noPolicies, id) }, '/pipeline'),
      /protected page/,
    );

    // If no tab has a capability, both the menu entry disappears and direct addresses are rejected.
    const none = { policies: false, analytics: false };
    assert.doesNotMatch(renderSidebar({ capabilities: none }), /href="\/pipeline"/);
    const disabledCapabilities = parseCapabilities(responseWithCapabilities(none));
    assert.doesNotMatch(
      renderGuard({ ...contextValue(), capabilities: disabledCapabilities, hasCapability: (id) => isCapabilityAvailable(disabledCapabilities, id) }, '/pipeline'),
      /protected page/,
    );
  }],
  ['unconfigured Guardium deep-link is denied', () => {
    const parsed = parseCapabilities(responseWithCapabilities({}, { has_guardium_live: false }));
    assert.equal(isCapabilityAvailable(parsed, 'ingest_guardium_live'), false);
  }],
  ['API schema error is visible as a rejected contract', () => {
    assert.throws(() => parseCapabilities({ ...validResponse, schema_version: 99 }), /schema_version/);
  }],
  // Version skew: an old control-plane does not report a capability, a new control-plane reports one the UI does not know.
  // Neither may lock the UI: unknown ones are ignored, missing known ones count as off (fail-closed).
  ['older control-plane: a known capability missing from the response is treated as disabled', () => {
    const missing = CAPABILITY_IDS[CAPABILITY_IDS.length - 1];
    const parsed = parseCapabilities({
      ...validResponse,
      capabilities: Object.fromEntries(CAPABILITY_IDS.slice(0, -1).map((id) => [id, true])),
      modules: validResponse.modules.slice(0, -1),
    });
    assert.equal(hasCapability(parsed, missing), false);
    assert.equal(parsed.capabilities[missing], false);
    assert.equal(hasCapability(parsed, CAPABILITY_IDS[0]), true);
  }],
  ['newer control-plane: unknown capability and module IDs are ignored, not fatal', () => {
    const warnings = [];
    const warn = console.warn;
    console.warn = (...args) => warnings.push(args.join(' '));
    try {
      const parsed = parseCapabilities({
        ...validResponse,
        capabilities: { ...allEnabled, future_module: true },
        modules: [...validResponse.modules, { id: 'future_module', name: 'f', description: 'f', category: 'enterprise', enabled: true, required: false }],
      });
      assert.equal(Object.prototype.hasOwnProperty.call(parsed.capabilities, 'future_module'), false);
      assert.equal(parsed.modules.some((m) => m.id === 'future_module'), false);
      assert.equal(parsed.modules.length, CAPABILITY_IDS.length);
      assert.equal(hasCapability(parsed, 'reports'), true);
      assert.ok(warnings.some((w) => /future_module/.test(w)), 'bilinmeyen kimlik konsolda uyarılmalı');
    } finally {
      console.warn = warn;
    }
  }],
  ['malformed contracts are still rejected', () => {
    assert.throws(() => parseCapabilities({ ...validResponse, capabilities: { ...allEnabled, reports: 'yes' } }), /bilinmeyen|geçersiz/);
    assert.throws(() => parseCapabilities('not an object'), /geçersiz/);
    assert.throws(() => parseCapabilities({ ...validResponse, modules: 'x' }), /modules/);
    assert.throws(() => parseCapabilities({ ...validResponse, modules: [...validResponse.modules, validResponse.modules[0]] }), /tekrarlanan/);
    assert.throws(() => parseCapabilities({ ...validResponse, modules: validResponse.modules.map((m, i) => (i === 0 ? { ...m, name: 1 } : m)) }), /alanları eksik/);
    assert.throws(() => parseCapabilities({ ...validResponse, modules: validResponse.modules.map((m, i) => (i === 0 ? { ...m, enabled: false } : m)) }), /eşleşmiyor/);
  }],
  ['capability request declares forward compatibility so the control-plane sends new capabilities', () => {
    const src = fs.readFileSync(path.join(uiRoot, 'src/lib/capabilities.ts'), 'utf8');
    assert.match(src, /CAPABILITIES_REQUEST = `\$\{CAPABILITIES_ENDPOINT\}\?forward_compatible=1`/);
    assert.match(src, /fetchWithRetry<unknown>\(CAPABILITIES_REQUEST,/);
  }],
  ['stream sources hub hides disabled sources as tabs and disappears when none is enabled', () => {
    assert.deepEqual(tabIds('streams', {}), ['guardium', 'eventhub', 'kinesis', 'cloudwatch', 'filebeat', 'access', 'slowlogs']);
    assert.deepEqual(tabIds('streams', { capabilities: { ingest_eventhub: false } }), ['guardium', 'kinesis', 'cloudwatch', 'filebeat', 'access', 'slowlogs']);
    // Guardium integrations are visible even with no integration: that is where integrations are added.
    assert.deepEqual(tabIds('streams', { has_guardium_live: false, has_guardium_archive: false }), ['guardium', 'eventhub', 'kinesis', 'cloudwatch', 'filebeat', 'access', 'slowlogs']);
    assert.deepEqual(tabIds('streams', { role: 'analyst' }), ['guardium', 'eventhub', 'kinesis', 'cloudwatch', 'filebeat', 'slowlogs']);
    const html = renderSidebar({ capabilities: { ingest_eventhub: false } });
    assert.match(html, /data-testid="sidebar-nav-streams"/);
    assert.match(html, /href="\/stream-sources"/);
    assert.doesNotMatch(html, /href="\/eventhub"/);
    assert.doesNotMatch(html, /href="\/kinesis"/);

    const none = { ingest_eventhub: false, ingest_kinesis: false, ingest_filebeat: false, guardium_management: false, policies: false };
    assert.doesNotMatch(renderSidebar({ capabilities: none }), /href="\/stream-sources"/);
  }],
  ['Guardium live and restore tabs are independent of management', () => {
    const overrides = { capabilities: { guardium_management: false } };
    // Instant health comes with Guardium management (Enterprise); live stream and manual restore stay in Community.
    assert.deepEqual(tabIds('guardium', overrides), ['live', 'archive', 'accounts', 'backups']);
    const html = renderSidebar(overrides);
    assert.match(html, /data-testid="sidebar-nav-guardium"/);
    assert.doesNotMatch(html, /href="\/guardium-ingest"/);
    assert.doesNotMatch(html, /href="\/guardium-data-restore"/);
    assert.doesNotMatch(html, /href="\/policies"/);
    // With management off, explicitly requested policy and group tabs show the closed-tab state.
    for (const tab of ['policies', 'groups']) {
      const blocked = renderHub('guardium', overrides, `tab=${tab}`);
      assert.match(blocked, /capability-disabled/, `${tab}: kapalı sekme durumu`);
      assert.doesNotMatch(blocked, /data-testid="tab-body"/);
    }
  }],
  ['Guardium restore remains visible when live is disabled', () => {
    const overrides = {
      capabilities: { ingest_guardium_live: false, guardium_management: false },
      has_guardium_live: false,
      has_guardium_archive: true,
    };
    assert.deepEqual(tabIds('guardium', overrides), ['archive', 'accounts', 'backups']);
    assert.match(renderSidebar(overrides), /data-testid="sidebar-nav-guardium"/);
    const parsed = sidebarCapabilities(overrides);
    assert.equal(shouldPollWorkerStatus(parsed), false);
    assert.equal(isCapabilityAvailable(parsed, 'ingest_guardium_restore'), true);
  }],
  ['Guardium live remains visible when restore is disabled', () => {
    const overrides = {
      capabilities: { ingest_guardium_restore: false, guardium_management: false },
      has_guardium_live: true,
      has_guardium_archive: false,
    };
    assert.deepEqual(tabIds('guardium', overrides), ['live', 'accounts', 'backups']);
    assert.match(renderSidebar(overrides), /data-testid="sidebar-nav-guardium"/);
    const parsed = sidebarCapabilities(overrides);
    assert.equal(shouldPollWorkerStatus(parsed), true);
  }],
  ['Guardium tabs that need a configured integration stay hidden without one', () => {
    const overrides = { has_guardium_live: false, has_guardium_archive: false };
    assert.deepEqual(tabIds('guardium', overrides), ['health', 'groups', 'accounts', 'backups']);
    // With no integration the menu has no Guardium row (integrations are added from Stream Sources -> Guardium); one is enough.
    assert.ok(!visibleLeafIds(overrides).includes('guardium'), 'entegrasyon yokken Guardium menüde olmamalı');
    assert.doesNotMatch(renderSidebar(overrides), /data-testid="sidebar-nav-guardium"/);
    assert.ok(visibleLeafIds({ has_guardium_live: true, has_guardium_archive: false }).includes('guardium'));
    assert.ok(visibleLeafIds({ has_guardium_live: false, has_guardium_archive: true }).includes('guardium'));
    // Live stream and policies need a live integration, the archive needs an archive integration; when off, direct addresses are rejected.
    for (const tab of ['live', 'policies', 'archive']) {
      assert.match(renderHub('guardium', overrides, `tab=${tab}`), /capability-disabled/, `${tab}: yapılandırılmamış entegrasyon`);
    }
  }],
  ['Noise management lives under Pipeline (Guardium + QubeSight) and needs no Guardium integration', () => {
    // Noise management lives under Pipeline: it opens even without a Guardium integration (QubeSight "Summarize"); the Guardium target is conditional inside the screen.
    assert.ok(tabIds('pipeline', { has_guardium_live: false }).includes('noise'), 'Guardium yokken de sekme görünür');
    assert.ok(!tabIds('pipeline', { capabilities: { policies: false } }).includes('noise'), 'politika yeteneği kapalıyken gizli');
    assert.ok(!tabIds('guardium', { has_guardium_live: true }).includes('noise'), 'Guardium hub\'ında artık sekme yok (yönlendirme var)');
  }],
  ['Guardium accounts and backups keep the gates of their old assurance pages', () => {
    // Accounts (enterprise_auth + admin/auditor/access_manager) and backups (disaster_recovery + admin/auditor) need no live/archive
    // integration; with no data the tab shows its empty state.
    const both = ['accounts', 'backups'];
    for (const role of ['admin', 'auditor']) {
      for (const id of both) assert.ok(tabIds('guardium', { role }).includes(id), `${role}: ${id} görünmeli`);
    }
    for (const role of ['analyst', 'dba']) {
      for (const id of both) assert.ok(!tabIds('guardium', { role }).includes(id), `${role}: ${id} görünmemeli`);
    }
    assert.deepEqual(tabIds('guardium', { role: 'access_manager' }), ['accounts'], 'hesap yöneticisi yalnız Guardium hesaplarını görür');
    assert.ok(!tabIds('guardium', { capabilities: { enterprise_auth: false } }).includes('accounts'));
    assert.ok(!tabIds('guardium', { capabilities: { backup: false } }).includes('backups'));
    assert.ok(tabIds('guardium', { has_guardium_live: false, has_guardium_archive: false }).includes('accounts'));
    assert.match(renderHub('guardium', { role: 'analyst' }, 'tab=backups'), /capability-disabled/, 'analist doğrudan adreste kapalı-sekme durumunu görür');
  }],
  ['morning briefing items open in a new tab so the briefing stays open (2.0.98)', () => {
    // Items from "today's to-do" open in a new tab; the welcome dialog stays in this tab.
    const b = {
      status: 'ready', today: '2026-11-16', is_today: true, summary: { tr: 'özet', en: 'summary' }, more: 0, history: [], generating: false,
      can_generate: false, settings: {}, source: 'template',
      items: [
        { id: 'alerts', section: 'alerts', severity: 'high', text: { tr: 'açık alarmlar', en: 'open alerts' }, link: '/assurance/alerts?tab=alerts' },
        { id: 'stap', section: 'guardium', severity: 'high', text: { tr: 'S-TAP', en: 'S-TAP' }, link: '/guardium?tab=health' },
      ],
    };
    // Both items are high: the list opens on critical + high items first, so every item of this fixture is drawn.
    const html = ReactDOMServer.renderToStaticMarkup(React.createElement(BriefingView, { b, heading: 'Günaydın', onNavigate: () => { throw new Error('onNavigate must not be called'); } }));
    for (const it of b.items) {
      const a = html.match(new RegExp(`<a[^>]*data-testid="briefing-item-${it.id}"[^>]*>`))?.[0] || '';
      assert.ok(a, `${it.id}: bağlantı çizilmeli`);
      assert.match(a, new RegExp(`href="${it.link.replaceAll('/', '\\/').replace('?', '\\?')}"`), `${it.id}: hedef adres`);
      assert.match(a, /target="_blank"/, `${it.id}: yeni sekmede açılmalı`);
      assert.match(a, /rel="noopener noreferrer"/, `${it.id}: opener sızmamalı`);
    }
  }],
  ['sidebar lists pages only (no tab sub-menus); menu search finds the tabs and opens the page on that tab', () => {
    // Sub-menus in the sidebar would repeat the tabs at the top of the page and lengthen the menu, so there are none.
    // Tabs are found by menu search: "scope" -> Alerts and Notifications > Scope (/assurance/alerts?tab=coverage).
    for (const group of nav.NAV) {
      for (const leaf of group.items.filter((l) => l.hub)) {
        const html = renderSidebar({ pathname: leaf.href });
        assert.doesNotMatch(html, /data-testid="sidebar-(tab|sub|expand)-/, `${leaf.id}: kenar çubuğunda alt menü olmamalı`);
        assert.match(html, new RegExp(`data-testid="${leaf.testId || `sidebar-nav-${leaf.id}`}" aria-current="page"`), `${leaf.id}: etkin sayfa işaretli`);
      }
    }
    const home = renderSidebar({ pathname: '/' });
    for (const group of nav.NAV) assert.match(home, new RegExp(`data-testid="sidebar-group-${group.id}"`));
    const menuSearch = require(findCompiled('menuSearch.js'));
    const index = menuSearch.buildMenuIndex(accessFor({}));
    const hit = menuSearch.searchMenu(index, 'kapsam')[0];
    assert.ok(hit, '"kapsam" bir sonuç vermeli');
    assert.equal(hit.href, '/assurance/alerts?tab=coverage');
    const queue = menuSearch.searchMenu(index, 'gönderim kuyruğu').map((r) => r.href);
    assert.ok(queue.includes('/assurance/alerts?tab=notify'), '"gönderim kuyruğu" Alarmlar ve Bildirim › Bildirim sekmesini bulmalı');
    const analyst = menuSearch.buildMenuIndex(accessFor({ role: 'analyst' }));
    assert.ok(!menuSearch.searchMenu(analyst, 'kapasite').some((r) => r.href === '/system?tab=capacity'), 'analist Kapasite sekmesini aramada görmez');
  }],
  ['Reports has no Ask or Change-reconciliation tab; Change reconciliation is an Assurance page', () => {
    const ids = nav.HUB_TABS.reports.map((t) => t.id);
    assert.ok(!ids.includes('ask'), 'Soru sor sekmesi kalkmalı (Yeni rapor oluştur penceresinde)');
    assert.ok(!ids.includes('changes'), 'Değişiklik uyumu Raporlar sekmesi olmamalı');
    const leaf = nav.navLeaf('assurance-changes');
    assert.ok(leaf, 'Güvence Merkezi → Değişiklik uyumu yaprağı');
    assert.equal(leaf.href, '/assurance/changes');
    assert.ok(nav.NAV.find((g) => g.id === 'assurance').items.includes(leaf), 'Güvence Merkezi grubunda');
    assert.equal(capabilityForPath('/assurance/changes'), 'change_reconciliation');
    const reportsPage = fs.readFileSync(path.join(uiRoot, 'src', 'app', 'reports', 'page.tsx'), 'utf8');
    assert.match(reportsPage, /sp\.get\('tab'\) !== 'changes'[\s\S]{0,300}router\.replace\(`\/assurance\/changes/, '?tab=changes yeni sayfaya yönlenmeli');
    assert.match(reportsPage, /sp\.get\('tab'\) !== 'ask'/, '?tab=ask yönlendirmesi');
    assert.match(reportsPage, /data-testid="report-new-semantic"/, 'Yeni rapor penceresinde doğal dil seçeneği');
    assert.match(reportsPage, /onSemanticCreate && semanticAvailable &&/, 'seçenek yalnız model varsa');
    assert.match(reportsPage, /className="flex-1 min-w-0 h-[89][^"]*"\s*data-testid="report-new-base"/, 'seçim kutusu küçülebilmeli (taşma)');
    assert.match(reportsPage, /className="h-[89] px-3 shrink-0[^"]*"\s*data-testid="report-new-start"/, 'Başla düğmesi küçülmemeli');
  }],
  ['assistant page replaces Reports → Ask AI and the greeting popup (2.0.98)', () => {
    // Assistant: untitled group at the very top, single row; Reports has no ask-AI tab, the old link goes to Assistant.
    assert.equal(nav.NAV[0].flat, true);
    assert.deepEqual(nav.NAV[0].items.map((l) => l.href), ['/assistant', '/decisions', '/assistant/hub']); // Decision Center is the second row, Orchestration the third
    assert.ok(!nav.HUB_TABS.reports.some((tab) => tab.id === 'ai'), 'Raporlar → AI\'a sor sekmesi kalktı');
    const html = renderSidebar({ pathname: '/assistant' });
    const group = html.slice(html.indexOf('data-testid="sidebar-group-assistant"'), html.indexOf('data-testid="sidebar-group-monitor"'));
    assert.doesNotMatch(group, /aria-expanded/, 'Asistan grubunun aç/kapa başlığı yok');
    assert.match(group, /aria-current="page"[^>]*data-testid="sidebar-nav-assistant"|data-testid="sidebar-nav-assistant"[^>]*aria-current="page"/);
    const reports = fs.readFileSync(path.join(uiRoot, 'src/app/reports/page.tsx'), 'utf8');
    assert.match(reports, /sp\.get\('tab'\) === 'ai'\) router\.replace\('\/assistant'\)/, 'eski /reports?tab=ai Asistan sayfasına gider');
    const shell = fs.readFileSync(path.join(uiRoot, 'src/components/AppShell.tsx'), 'utf8');
    assert.doesNotMatch(shell, /BriefingGreeting/, 'açılır karşılama penceresi kalktı');
    assert.doesNotMatch(shell, /AssistantLanding/, 'giriş sonrası ilk açılış Asistan sayfasına yönlendirmez; açılış sayfası Aktivite Özeti (/)');
    assert.ok(!fs.existsSync(path.join(uiRoot, 'src/components/assistant/BriefingGreeting.tsx')));
    // Assistant page: session list, new chat, delete confirmation, a link to the briefing (now in the Decision Center) in an empty chat; chat in persist mode.
    const page = fs.readFileSync(path.join(uiRoot, 'src/components/assistant/AssistantPage.tsx'), 'utf8');
    for (const id of ['assistant-sessions', 'assistant-new', 'assistant-briefing-link']) {
      assert.match(page, new RegExp(`data-testid="${id}"`), id);
    }
    // Session delete lives in the row menu (RowActions testId -> "<id>-menu"); it is confirmed in the shared confirmation dialog,
    // which keeps the test ids of the earlier inline confirm.
    assert.match(page, /testIds: \{ dialog: 'assistant-delete-confirm', ok: 'assistant-delete-yes' \}/);
    assert.match(page, /testId="assistant-session-delete"/, 'assistant-session-delete');
    assert.match(page, /<AiChat[\s\S]*persist[\s\S]*empty=\{empty\}/);
    assert.ok(!fs.existsSync(path.join(uiRoot, 'src/components/assistant/AssistantLanding.tsx')), 'günün ilk açılışı yönlendirmesi kaldırıldı (2.0.115)');
    assert.doesNotMatch(fs.readFileSync(path.join(uiRoot, 'src/lib/briefing.ts'), 'utf8'), /takeAssistantLanding|qs-assistant-landing/);
  }],
  ['2.0.119 scaffolding: AI hub, Tickets page, Compliance and Account directory tabs are gated by the decided capabilities', () => {
    // Orchestration: Community (analytics), reading roles; Tickets: Enterprise ai_tickets; Compliance: audit_export (admin/auditor); Account directory: identity.
    assert.equal(nav.navLeaf('decisions').href, '/decisions');
    assert.equal(nav.navLeaf('decisions').capability, nav.navLeaf('ai-hub').capability, 'Karar Merkezi, Orkestrasyon ile aynı kapıyı kullanır');
    assert.ok(!('decisions' in nav.HUB_TABS), 'Karar Merkezi sekmesiz tek sayfa');
    assert.ok(visibleLeafIds({}).includes('decisions'));
    assert.ok(!visibleLeafIds({ role: 'access_manager' }).includes('decisions'));
    assert.equal(nav.navLeaf('ai-hub').href, '/assistant/hub');
    assert.ok(visibleLeafIds({}).includes('ai-hub'));
    assert.ok(!visibleLeafIds({ capabilities: { analytics: false } }).includes('ai-hub'));
    assert.equal(nav.navLeaf('assurance-tickets').href, '/assurance/tickets');
    assert.equal(nav.navLeaf('assurance-tickets').capability, 'ai_tickets');
    assert.ok(visibleLeafIds({}).includes('assurance-tickets'));
    assert.ok(!visibleLeafIds({ capabilities: { ai_tickets: false } }).includes('assurance-tickets'), 'lisans yoksa Biletler menüde yok');
    assert.ok(!visibleLeafIds({ role: 'access_manager' }).includes('assurance-tickets'));
    assert.deepEqual(capabilityForPath('/assurance/tickets'), 'ai_tickets');
    assert.deepEqual(capabilityForPath('/assurance/audit'), ['audit_logs', 'audit_export']);
    assert.deepEqual(tabIds('identity', { role: 'access_manager' }).includes('accounts'), true);
    assert.deepEqual(tabIds('identity', { capabilities: { identity: false } }).includes('accounts'), false);
    assert.ok(capabilities.CAPABILITY_IDS.includes('ai_tickets'), 'ai_tickets arayüz kimlik listesinde');
    for (const f of ['src/components/assistant/AIHub.tsx', 'src/components/tickets/TicketsPage.tsx', 'src/components/assurance/audit/ComplianceTab.tsx',
      'src/components/assurance/identity/AccountDirectoryTab.tsx', 'src/app/assistant/hub/page.tsx', 'src/app/assurance/tickets/page.tsx', 'src/app/r/[token]/page.tsx']) {
      assert.ok(fs.existsSync(path.join(uiRoot, f)), `${f} iskeleti var`);
    }
    // The public answer page (/r/<token>) opens without a session, like /a/.
    assert.match(fs.readFileSync(path.join(uiRoot, 'src/components/AppShell.tsx'), 'utf8'), /pathname\.startsWith\('\/r\/'\)/);
  }],
  ['sidebar is a group-to-page hierarchy that carries no merged legacy page', () => {
    const html = renderSidebar({});
    const groupIndex = (id) => html.indexOf(`data-testid="sidebar-group-${id}"`);
    const leafIndex = (leaf) => html.indexOf(`data-testid="${leaf.testId || `sidebar-nav-${leaf.id}`}"`);
    let previousGroup = -1;
    let leafCount = 0;
    for (const group of nav.NAV) {
      const at = groupIndex(group.id);
      assert.ok(at > previousGroup, `${group.id}: grup sırası NAV ile aynı olmalı`);
      const nextGroup = nav.NAV[nav.NAV.indexOf(group) + 1];
      const until = nextGroup ? groupIndex(nextGroup.id) : html.length;
      for (const leaf of group.items) {
        const inside = leafIndex(leaf);
        assert.ok(inside > at && inside < until, `${leaf.id}: sayfa kendi grubunun altında olmalı`);
        assert.match(html, new RegExp(`href="${leaf.href.replaceAll('/', '\\/')}"`));
        leafCount += 1;
      }
      previousGroup = at;
    }
    assert.equal((html.match(/data-testid="sidebar-nav-/g) || []).length, leafCount, 'menüde NAV dışında satır olmamalı');
    // Leaf count per group in the menu: untitled Assistant group on top (Assistant, Decision Center, Orchestration), then Monitoring, Assurance Center, Data Sources and Platform.
    // Enterprise-only entries (Tickets, Entitlement Inventory) are included in the total. The API doc is not in the menu; it is a small link in the user area.
    assert.equal(leafCount, 21);
    assert.equal(nav.NAV[0].id, 'assistant', 'Asistan menünün en üstünde');
    assert.doesNotMatch(html, /data-testid="nav-aichat"/, 'eski AI\'a sor alt düğmesi kalktı');
    assert.ok(!nav.NAV.some((g) => g.items.some((l) => l.href === '/apidocs')), 'API belgesi ana menüde olmamalı');
    assert.match(html, /data-testid="nav-footer-api"[^>]*>|href="\/apidocs"[^>]*data-testid="nav-footer-api"/);
    assert.doesNotMatch(renderSidebar({ role: 'access_manager' }), /nav-footer-api/, 'hesap yöneticisi API belgesini görmez (eskiden de görmezdi)');
    // API / Docs are short items on a single row; the theme toggle is not in the sidebar (it lives in Settings > General and My Account).
    // Help is a menu in the header (API docs, documentation).
    const dock = html.slice(html.lastIndexOf('<div', html.indexOf('data-testid="nav-help-menu"')));
    assert.match(dock, /data-testid="nav-help-menu"/, 'help menu');
    const dockEnd = dock.slice(0, dock.indexOf('</div>') + 6);
    for (const id of ['nav-footer-api', 'nav-footer-docs']) assert.ok(dockEnd.includes(`data-testid="${id}"`), id + ' tek satırda');
    assert.match(dockEnd, /href="https:\/\/qubesight\.io\/docs\/"[^>]*target="_blank"[^>]*rel="noopener"|target="_blank"[^>]*rel="noopener"[^>]*href="https:\/\/qubesight\.io\/docs\//, 'Doküman yeni sekmede, noopener');
    assert.match(dockEnd, /API/);
    assert.doesNotMatch(html, /nav-footer-tour|Ürün turu|Product tour/, 'the product tour is removed');
    assert.match(dockEnd, /Dokümantasyon/);
    assert.doesNotMatch(html, /sidebarX\.theme|Temayı değiştir|Toggle theme/, 'kenar çubuğunda tema düğmesi yok');
    assert.match(html, /data-testid="nav-appearance"/, 'kullanıcı kutusunda Dil ve görünüm öğesi');
    // Language + theme are one component: Settings > General and My Account shows the same one.
    const ui = (f) => fs.readFileSync(path.join(uiRoot, f), 'utf8');
    assert.match(ui('src/components/settings/GeneralSettingsView.tsx'), /<AppearanceSettings idPrefix="settings-appearance" \/>/);
    assert.match(ui('src/app/account/security/page.tsx'), /<AppearanceSettings idPrefix="account" \/>/);
    assert.match(ui('src/components/ui/AppearanceSettings.tsx'), /setLocale[\s\S]*setTheme/);
    assert.doesNotMatch(ui('src/components/Sidebar.tsx'), /toggleTheme|useTheme/);
    // The menu search box is in the header, before the menu.
    assert.ok(html.indexOf('data-testid="menu-search"') > -1 && html.indexOf('data-testid="menu-search"') < groupIndex(nav.NAV[0].id), 'arama kutusu menünün üstünde olmalı');
    for (const legacy of [
      '/dashboard-security', '/dashboard-optimization', '/dashboard-audit', '/log-sources', '/ingest-policies', '/system-policies',
      '/pipeline-trace', '/command-center', '/eventhub', '/kinesis', '/filebeat', '/health', '/integrations', '/guardium-ingest',
      '/guardium-data-restore', '/policies', '/groups', '/license', '/assurance/integrity', '/assurance/sources', '/assurance/continuity',
    ]) {
      assert.doesNotMatch(html, new RegExp(`href="${legacy.replaceAll('/', '\\/')}"`), `${legacy}: eski sayfa menüde olmamalı`);
    }
  }],
  ['sidebar pages follow the role: access manager sees identity, audit and the Guardium accounts tab only', () => {
    // The account manager sees only the Guardium accounts tab in Guardium; the menu row is visible for that tab.
    assert.deepEqual(visibleLeafIds({ role: 'access_manager' }), ['assurance-identity', 'assurance-audit', 'guardium']);
    assert.deepEqual(tabIds('guardium', { role: 'access_manager' }), ['accounts']);
    assert.ok(!visibleLeafIds({ role: 'access_manager', capabilities: { enterprise_auth: false } }).includes('guardium'));
    const analyst = visibleLeafIds({ role: 'analyst' });
    for (const hidden of ['assurance-identity', 'assurance-audit', 'data']) assert.ok(!analyst.includes(hidden), `${hidden}: analist görmemeli`);
    for (const shown of ['assistant', 'dashboards', 'reports', 'assurance-overview', 'assurance-sensitive', 'assurance-groups', 'guardium', 'streams', 'sources-health', 'system', 'pipeline', 'settings']) {
      assert.ok(analyst.includes(shown), `${shown}: analist görmeli`);
    }
    const auditor = visibleLeafIds({ role: 'auditor' });
    for (const shown of ['data', 'assurance-audit', 'system', 'sources-health']) assert.ok(auditor.includes(shown), `${shown}: denetçi görmeli`);
    // Legacy role aliases are mapped to the canonical role on the server.
    assert.equal(nav.canonicalRole('operator'), 'analyst');
    assert.equal(nav.canonicalRole('viewer'), 'auditor');
    assert.equal(visibleLeafIds({ role: 'viewer' }).includes('assurance-audit'), true);
  }],
  ['hub shell shows only permitted tabs and the disabled state for a blocked tab', () => {
    const open = renderHub('streams', { capabilities: { ingest_eventhub: false, guardium_management: false } });
    assert.match(open, /data-testid="hub-bar"/);
    assert.doesNotMatch(open, /data-testid="tab-eventhub"/);
    assert.match(open, /data-testid="tab-kinesis"/);
    assert.match(open, /data-testid="tab-filebeat"/);
    assert.match(open, /etkin sekme: kinesis/, 'istenen sekme yoksa ilk izinli sekme açılmalı');

    const requested = renderHub('streams', {}, 'tab=filebeat');
    assert.match(requested, /etkin sekme: filebeat/);
    assert.match(requested, /aria-selected="true"[^>]*data-testid="tab-filebeat"/);

    const blocked = renderHub('streams', { capabilities: { ingest_eventhub: false } }, 'tab=eventhub');
    assert.match(blocked, /capability-disabled/);
    assert.doesNotMatch(blocked, /data-testid="tab-body"/);
    // An unknown ?tab= value is not an error; it falls back to the first tab.
    assert.match(renderHub('streams', {}, 'tab=nope'), /etkin sekme: guardium/);
  }],
  ['legacy page routes and moved tab ids redirect to their new place', async () => {
    const { pathToFileURL } = require('node:url');
    const config = (await import(pathToFileURL(path.join(uiRoot, 'next.config.mjs')).href)).default;
    const redirects = await config.redirects();
    // Route -> hub id: from menu leaves (nav.ts is the single source).
    const hubOf = Object.fromEntries(nav.NAV.flatMap((g) => g.items).filter((l) => l.hub).map((l) => [l.href, l.hub]));
    const pageFile = (route) => path.join(uiRoot, 'src/app', route, 'page.tsx');
    const pageHasAlias = (route, id) => new RegExp(`\\b${id}: '`).test(fs.readFileSync(pageFile(route), 'utf8'));
    for (const redirect of redirects) {
      assert.equal(redirect.permanent, false);
      const target = new URL(redirect.destination, 'http://x');
      const tab = target.searchParams.get('tab');
      const hub = hubOf[target.pathname];
      assert.ok(fs.existsSync(pageFile(target.pathname)), `${redirect.destination}: hedef sayfa yok`);
      // Orchestration has tabs of its own (no HUB_TABS entry): its target tab must be one the page declares (Flows | Overview).
      if (tab && target.pathname === '/assistant/hub') assert.ok(['flows', 'overview'].includes(tab) && /id: 'flows'/.test(fs.readFileSync(pageFile('/assistant/hub'), 'utf8')), `${redirect.destination}: sayfada böyle bir sekme yok`);
      else if (tab) assert.ok(hub && nav.HUB_TABS[hub].some((t) => t.id === tab), `${redirect.source} → ${redirect.destination}: merkezde böyle bir sekme yok`);
      const oldTab = (redirect.has || []).find((h) => h.type === 'query' && h.key === 'tab');
      if (!oldTab) {
        assert.equal(fs.existsSync(pageFile(redirect.source)), false, `${redirect.source}: eski sayfa dosyası silinmeli`);
        continue;
      }
      // Moved tab: if the source page still exists, the old id is no longer a tab there, and an in-page alias also sends it to its new place.
      if (fs.existsSync(pageFile(redirect.source))) {
        const srcHub = hubOf[redirect.source];
        // A page with tabs of its own (Orchestration) has no HUB_TABS entry; it still needs the in-page alias.
        assert.ok(!srcHub || !nav.HUB_TABS[srcHub].some((t) => t.id === oldTab.value), `${redirect.source}?tab=${oldTab.value}: hâlâ sekme`);
        assert.ok(pageHasAlias(redirect.source, oldTab.value), `${redirect.source}?tab=${oldTab.value}: sayfa içi takma ad eksik`);
      }
      // A tabbed rule must come before the same source's tab-less rule (otherwise it never matches).
      const plain = redirects.findIndex((r) => r.source === redirect.source && !r.has);
      if (plain >= 0) assert.ok(redirects.indexOf(redirect) < plain, `${redirect.source}?tab=${oldTab.value}: sekmesiz kuraldan önce olmalı`);
    }
    const sources = new Set(redirects.map((r) => r.source));
    for (const legacy of [
      '/dashboard-security', '/dashboard-optimization', '/dashboard-audit', '/log-sources', '/ingest-policies', '/system-policies',
      '/pipeline-trace', '/command-center', '/eventhub', '/kinesis', '/filebeat', '/health', '/integrations', '/guardium-ingest',
      '/guardium-data-restore', '/policies', '/groups', '/license', '/assurance/integrity', '/assurance/sources', '/assurance/continuity',
    ]) assert.ok(sources.has(legacy), `${legacy}: yönlendirme eksik`);
    // Legacy ?tab= ids: each must have a rule.
    const tabRules = new Map(redirects.filter((r) => r.has).map((r) => [`${r.source}?tab=${r.has[0].value}`, r.destination]));
    const expected = {
      '/assurance/sources?tab=platform': '/system?tab=status',
      '/assurance/continuity?tab=backup': '/data?tab=backup',
      '/assurance/continuity?tab=config': '/data?tab=config',
      '/assurance/continuity?tab=dr': '/data?tab=dr',
      '/assurance/continuity?tab=drills': '/data?tab=dr&sec=drills',
      '/assurance/continuity?tab=topology': '/data?tab=dr&sec=topology',
      '/assurance/continuity?tab=cluster': '/system?tab=cluster',
      '/assurance/continuity?tab=guardium': '/guardium?tab=backups',
      '/settings?tab=patch': '/system?tab=patch',
      '/settings?tab=benchmark': '/system?tab=capacity',
      '/settings?tab=lifecycle': '/data?tab=retention',
      '/pipeline?tab=ops': '/system?tab=status',
      '/pipeline?tab=allowlist': '/stream-sources?tab=access',
      '/guardium?tab=integrations': '/stream-sources?tab=guardium',
      '/guardium?tab=noise': '/pipeline?tab=noise',
      '/pipeline?tab=stream': '/pipeline?tab=rules&section=unparsed',
      '/assurance/identity?tab=sso': '/assurance/identity?tab=directory&src=sso',
      '/assurance/identity?tab=ldap': '/assurance/identity?tab=directory&src=ldap',
      '/assurance/identity?tab=access': '/assurance/identity?tab=users',
      '/assurance/identity?tab=guardium': '/guardium?tab=accounts',
      '/assurance/sensitive?tab=scan': '/assurance/sensitive?tab=sources',
      '/assurance/sensitive?tab=log': '/assurance/sensitive?tab=discovery&sec=log',
      '/assurance/alerts?tab=channels': '/settings?tab=notify',
      '/threats?tab=rules': '/pipeline?tab=threat-rules',
      '/threats?tab=engine': '/settings?tab=assistant',
      '/assurance/alerts?tab=outbox': '/assurance/alerts?tab=notify',
      '/assurance/audit?tab=chain': '/assurance/audit?tab=events',
      '/assurance/audit?tab=forwarding': '/assurance/audit?tab=events',
    };
    for (const [from, to] of Object.entries(expected)) assert.equal(tabRules.get(from), to, `${from} → ${to}`);
    assert.equal(redirects.find((r) => r.source === '/assurance/sources' && !r.has).destination, '/sources/health');
    assert.equal(redirects.find((r) => r.source === '/assurance/continuity' && !r.has).destination, '/data');
    assert.equal(redirects.find((r) => r.source === '/command-center').destination, '/system?tab=status');
    assert.equal(redirects.find((r) => r.source === '/log-sources').destination, '/pipeline?tab=rules&section=unparsed');
    // Guardium integrations and Access allowlist are tabs of Stream Sources.
    assert.equal(redirects.find((r) => r.source === '/integrations').destination, '/stream-sources?tab=guardium');
    assert.equal(redirects.find((r) => r.source === '/sources/access').destination, '/stream-sources?tab=access');
    // Signals are a detection category under Dashboards -> Security.
    assert.equal(redirects.find((r) => r.source === '/threats' && !r.has).destination, '/dashboards?tab=security');
  }],
  ['system and data hubs keep the gates of the screens they took over', () => {
    // Status: source health (dead_mans_switch + reading roles); Cluster: backup and DR (disaster recovery + admin/auditor) and HA cluster
    // licence; map/logs: operations (analytics); update/capacity: admin only.
    assert.deepEqual(tabIds('system', {}), ['status', 'cluster', 'map', 'logs', 'aijobs', 'patch', 'capacity']);
    // Service logs: the server does not stream infrastructure logs to the auditor (logs.go denyAuditor); the tab is closed by the role lock.
    assert.deepEqual(tabIds('system', { role: 'auditor' }), ['status', 'cluster', 'map']);
    assert.deepEqual(tabIds('system', { role: 'analyst' }), ['status', 'map', 'logs']);
    assert.deepEqual(tabIds('system', { role: 'access_manager' }), []);
    assert.ok(!tabIds('system', { capabilities: { ha_cluster: false } }).includes('cluster'), 'HA kümesi lisansı yoksa Küme sekmesi yok');
    assert.ok(!tabIds('system', { capabilities: { disaster_recovery: false } }).includes('cluster'));
    // Status (component state) is in Community: same gate as the alarm infrastructure.
    assert.ok(!tabIds('system', { capabilities: { alerts: false } }).includes('status'));
    assert.ok(tabIds('system', { capabilities: { dead_mans_switch: false } }).includes('status'));
    assert.match(renderHub('system', { role: 'analyst' }, 'tab=patch'), /data-testid="capability-disabled"/);
    assert.match(renderHub('system', { capabilities: { ha_cluster: false } }, 'tab=cluster'), /data-testid="capability-disabled"/);
    // Data and Backup: backup/settings/DR disaster recovery + admin/auditor; retention admin only.
    assert.deepEqual(tabIds('data', {}), ['backup', 'config', 'dr', 'retention']);
    assert.deepEqual(tabIds('data', { role: 'auditor' }), ['backup', 'config', 'dr']);
    assert.deepEqual(tabIds('data', { role: 'analyst' }), []);
    // Backup is in Community (backup), DR in Enterprise (disaster_recovery).
    assert.deepEqual(tabIds('data', { capabilities: { disaster_recovery: false } }), ['backup', 'config', 'retention']);
    assert.deepEqual(tabIds('data', { capabilities: { backup: false, disaster_recovery: false } }), ['retention']);
    // Settings: general, license, web certificate, notifications (outgoing notification connections) and the Q&A assistant.
    assert.deepEqual(tabIds('settings', {}), ['general', 'license', 'tls', 'notify', 'assistant']);
    assert.deepEqual(tabIds('settings', { capabilities: { alerts: false, analytics: false } }), ['general', 'license', 'tls']);
    assert.deepEqual(tabIds('settings', { role: 'auditor' }), ['general', 'license', 'notify', 'assistant']);
    // Assurance page tabs are also in nav.ts: a page is visible only if it has a tab; the audit archive is admin/auditor only.
    assert.deepEqual(tabIds('audit', { role: 'access_manager' }), ['events']);
    assert.deepEqual(tabIds('audit', { role: 'auditor' }), ['events', 'archive', 'compliance']);
    // The Compliance tab is Enterprise: hidden without audit_export.
    assert.deepEqual(tabIds('audit', { role: 'auditor', capabilities: { audit_export: false } }), ['events', 'archive']);
    assert.deepEqual(tabIds('audit', { role: 'analyst' }), []);
    assert.deepEqual(tabIds('identity', { role: 'analyst' }), []);
    assert.deepEqual(tabIds('identity', {}), ['overview', 'users', 'policy', 'mfa', 'directory', 'accounts', 'sod']); // 'accounts' = Account directory
    assert.deepEqual(tabIds('sensitive', {}), ['overview', 'findings', 'catalog', 'discovery', 'sources', 'masking', 'ai', 'rules']);
    // Assistant analysis is Enterprise: no tab without sensitive_ai_review; other sensitive-data tabs stay in Community.
    assert.deepEqual(tabIds('sensitive', { capabilities: { sensitive_ai_review: false } }), ['overview', 'findings', 'catalog', 'discovery', 'sources', 'masking', 'rules']);
    assert.deepEqual(tabIds('alerts', {}), ['alerts', 'rules', 'report-alerts', 'coverage', 'notify']); // 'report-alerts' = Report alerts (Enterprise)
    assert.deepEqual(tabIds('alerts', { capabilities: { report_alerts: false } }), ['alerts', 'rules', 'coverage', 'notify']);
    for (const page of ['identity', 'sensitive', 'alerts', 'audit']) {
      const src = fs.readFileSync(path.join(uiRoot, 'src/app/assurance', page, 'page.tsx'), 'utf8');
      assert.match(src, new RegExp(`useHub\\('${page}', ALIASES\\)`), `${page}: sekmeler nav.ts'ten okunmalı`);
      assert.doesNotMatch(src, /useTab\(/, `${page}: sayfa kendi sekme listesini tutmamalı`);
    }
  }],
  ['component loading state withholds protected content', () => {
    const html = renderGuard(contextValue({ loading: true }));
    assert.match(html, /capability-loading/);
    assert.doesNotMatch(html, /protected page/);
  }],
  ['component API error state is visible', () => {
    const html = renderGuard(contextValue({ capabilities: null, error: 'fixture API error' }));
    assert.match(html, /capability-error/);
    assert.match(html, /fixture API error/);
    assert.doesNotMatch(html, /protected page/);
    // The update screen is reachable from a locked page (the patch that fixes version skew is applied there).
    assert.match(html, /href="\/system\?tab=patch"/);
  }],
  ['capability API failure never locks pages that need no capability (update, licence, data)', () => {
    for (const route of ['/system', '/settings', '/data']) {
      const html = renderGuard(contextValue({ capabilities: null, error: 'fixture API error' }), route);
      assert.match(html, /protected page/, `${route}: sayfa açılmalı`);
      assert.match(html, /capability-error-banner/, `${route}: hata şerit olarak görünmeli`);
      assert.match(html, /fixture API error/);
      assert.doesNotMatch(html, /data-testid="capability-error"/);
    }
  }],
  ['system hub keeps the patch tab for admins while module information is unavailable', () => {
    const ids = nav.visibleTabs(nav.HUB_TABS.system, { hasCapability: () => false, hasGuardiumLive: false, hasGuardiumArchive: false, role: 'admin' }).map((t) => t.id);
    assert.ok(ids.includes('patch'), `patch sekmesi görünmeli: ${ids.join(',')}`);
    assert.ok(!ids.includes('cluster') && !ids.includes('map'), 'yetenek isteyen sekmeler gizli kalmalı (fail-closed)');
  }],
  ['patch screen reloads by itself when a new console build is served', () => {
    const view = fs.readFileSync(path.join(uiRoot, 'src/components/settings/PatchManagementView.tsx'), 'utf8');
    assert.match(view, /process\.env\.NEXT_PUBLIC_QUBESIGHT_VERSION/);
    assert.match(view, /bootVersion\.current = BUNDLE_VERSION \|\| v\.version/);
    assert.match(view, /if \(!newBuild \|\| uploading\)/, 'yükleme sürerken yenilenmemeli');
    assert.match(view, /window\.location\.reload\(\)/);
    const dockerfile = fs.readFileSync(path.join(uiRoot, 'Dockerfile'), 'utf8');
    assert.match(dockerfile, /NEXT_PUBLIC_QUBESIGHT_VERSION="\$\{QUBESIGHT_VERSION\}" npm run build/);
  }],
  ['component disabled deep-link state withholds protected content', () => {
    const parsed = parseCapabilities(responseWithCapabilities({ reports: false, scheduled_reports: false, change_reconciliation: false }));
    const html = renderGuard({ ...contextValue(), capabilities: parsed, hasCapability: (id) => isCapabilityAvailable(parsed, id) });
    assert.match(html, /capability-disabled/);
    // The raw capability id (e.g. "reports") is not shown; Community says "Enterprise feature".
    assert.doesNotMatch(html, /“reports”|scheduled_reports/);
    assert.doesNotMatch(html, /protected page/);
  }],
  ['component enabled route renders protected content', () => {
    const html = renderGuard(contextValue());
    assert.match(html, /protected page/);
    assert.doesNotMatch(html, /capability-disabled/);
  }],
  ['AuthProvider login success updates the real request flow', async () => {
    const storage = installLocalStorage();
    const calls = [];
    global.fetch = async (url, init) => {
      calls.push({ url, init });
      return {
        ok: true,
        json: async () => ({
          csrf_token: 'csrf-login',
          user: { id: 'u-1', username: 'alice', role: 'admin' },
        }),
      };
    };
    renderAuthProvider();
    const result = await capturedAuth.login('alice', 'secret');
    assert.deepEqual(result, { ok: true });
    assert.equal(calls[0].url, '/api/v1/auth/login');
    assert.equal(calls[0].init.method, 'POST');
    assert.equal(JSON.parse(calls[0].init.body).username, 'alice');
    assert.equal(storage.get('qubesight_csrf'), 'csrf-login');
  }],
  ['AuthProvider login failure is surfaced without authenticating', async () => {
    global.fetch = async () => ({
      ok: false,
      status: 401,
      headers: new Headers(),
      json: async () => ({ message: 'invalid credentials' }),
    });
    renderAuthProvider();
    const result = await capturedAuth.login('alice', 'wrong');
    assert.deepEqual(result, { ok: false, error: 'invalid credentials', code: '', retryAfterSeconds: undefined });
  }],
  ['AuthProvider login lockout carries the retry delay in a localized message', async () => {
    global.fetch = async () => ({
      ok: false,
      status: 423,
      headers: new Headers({ 'Retry-After': '600' }),
      json: async () => ({ error: 'account_locked', message: 'locked' }),
    });
    renderAuthProvider();
    const result = await capturedAuth.login('alice', 'wrong');
    assert.equal(result.ok, false);
    assert.equal(result.code, 'account_locked');
    assert.equal(result.retryAfterSeconds, 600);
    assert.match(result.error, /10 dk/, 'kilit iletisi kalan süreyi dakika olarak içermeli');
  }],
  ['AuthProvider login with MFA returns a one-time challenge and opens no session', async () => {
    const storage = installLocalStorage();
    global.fetch = async () => ({
      ok: false,
      status: 401,
      headers: new Headers(),
      json: async () => ({ error: 'mfa_required', message: 'code required', mfa_token: 'mc_abc', expires_in: 300, methods: ['totp', 'recovery'] }),
    });
    renderAuthProvider();
    const result = await capturedAuth.login('alice', 'secret');
    assert.deepEqual(result, { ok: false, code: 'mfa_required', mfa: { token: 'mc_abc', expiresIn: 300 } });
    assert.equal(storage.get('qubesight_csrf'), undefined, 'ikinci adım bitmeden CSRF/oturum saklanmamalı');
    // an mfa_required without a token (malformed response) is not a second step: generic sign-in error
    global.fetch = async () => ({ ok: false, status: 401, headers: new Headers(), json: async () => ({ error: 'mfa_required' }) });
    const broken = await capturedAuth.login('alice', 'secret');
    assert.equal(broken.ok, false);
    assert.equal(broken.mfa, undefined);
  }],
  ['AuthProvider login success reports a mandatory MFA enrolment', async () => {
    installLocalStorage();
    global.fetch = async () => ({
      ok: true,
      json: async () => ({ csrf_token: 'c1', user: { id: 'u-1', username: 'alice', role: 'admin' }, mfa_enrollment_required: true }),
    });
    renderAuthProvider();
    assert.deepEqual(await capturedAuth.login('alice', 'secret'), { ok: true, mfaEnrollmentRequired: true });
  }],
  ['AuthProvider verifyMfa sends the one-time token and reports recovery-code use', async () => {
    const storage = installLocalStorage();
    const calls = [];
    global.fetch = async (url, init) => {
      calls.push({ url, init });
      return { ok: true, json: async () => ({ csrf_token: 'csrf-mfa', user: { id: 'u-1', username: 'alice', role: 'analyst' }, mfa_method: 'recovery', recovery_codes_remaining: 7 }) };
    };
    renderAuthProvider();
    const result = await capturedAuth.verifyMfa('mc_abc', 'abcde-fghjk');
    assert.deepEqual(result, { ok: true, recoveryCodesRemaining: 7 });
    assert.equal(calls[0].url, '/api/v1/auth/mfa/verify');
    assert.equal(calls[0].init.method, 'POST');
    assert.deepEqual(JSON.parse(calls[0].init.body), { mfa_token: 'mc_abc', code: 'abcde-fghjk' });
    assert.equal(storage.get('qubesight_csrf'), 'csrf-mfa');
  }],
  ['AuthProvider verifyMfa failures keep a localized, actionable message', async () => {
    installLocalStorage();
    renderAuthProvider();
    for (const [status, code, want] of [[401, 'mfa_invalid_code', /Kod yanlış/], [401, 'mfa_challenge_expired', /süresi doldu/], [503, 'mfa_unavailable', /kullanılamıyor/]]) {
      global.fetch = async () => ({ ok: false, status, headers: new Headers(), json: async () => ({ error: code, message: 'english server text' }) });
      const r = await capturedAuth.verifyMfa('mc_x', '000000');
      assert.equal(r.ok, false);
      assert.equal(r.code, code);
      assert.match(r.error, want, `${code} yerelleştirilmiş ileti`);
      assert.doesNotMatch(r.error, /english server text/);
    }
    global.fetch = async () => ({ ok: false, status: 423, headers: new Headers({ 'Retry-After': '600' }), json: async () => ({ error: 'account_locked' }) });
    const locked = await capturedAuth.verifyMfa('mc_x', '000000');
    assert.equal(locked.retryAfterSeconds, 600);
    assert.match(locked.error, /10 dk/);
  }],
  ['MFA code shape checks mirror the server rules (no attempt is wasted on a malformed code)', () => {
    const { isTotpShape, isRecoveryCodeShape, isSecondFactorShape } = require(findCompiled('mfaCode.js'));
    for (const ok of ['123456', '123 456', '123-456', ' 000000 ']) assert.equal(isTotpShape(ok), true, ok);
    for (const bad of ['', '12345', '1234567', '12345a', 'abcdef']) assert.equal(isTotpShape(bad), false, bad);
    for (const ok of ['ABCDE-FGHJK', 'abcdefghjk', 'abcde fghjk', 'XHSHX-74Z9W']) assert.equal(isRecoveryCodeShape(ok), true, ok);
    // not in the alphabet: 0, O, 1, I, L, U; length must be 10
    for (const bad of ['ABCDE-FGHJ', 'ABCDE-FGHJKM', 'ABCD0-FGHJK', 'ABCDO-FGHJK', 'ABCD1-FGHJK', 'ABCDI-FGHJK', 'ABCDL-FGHJK', 'ABCDU-FGHJK']) assert.equal(isRecoveryCodeShape(bad), false, bad);
    assert.equal(isSecondFactorShape('123456') && isSecondFactorShape('ABCDE-FGHJK') && !isSecondFactorShape('12345'), true);
    // must match the server's alphabet (Go: recoveryAlphabet)
    if (!monorepo.available) return monorepo.skip('MFA recovery alphabet equals the server alphabet');
    const goSrc = fs.readFileSync(path.resolve(uiRoot, '../cmd/control-plane/internal/auth/mfa_codes.go'), 'utf8');
    const alphabet = goSrc.match(/recoveryAlphabet\s*=\s*"([A-Z0-9]+)"/)[1];
    assert.equal(require(findCompiled('mfaCode.js')).RECOVERY_ALPHABET, alphabet, 'istemci ve sunucu kurtarma kodu alfabesi aynı olmalı');
  }],
  ['compiled AppShell sends an account that must enrol in MFA to the security page and shows nothing else', () => {
    const gated = { user: { id: 'u', username: 'alice', role: 'admin', mfa_enrollment_required: true }, loading: false, isAuthenticated: true };
    mockedAuthModule = { ...authModule, useAuth: () => appAuthState };
    // another page: content is not shown, redirects to the registration page (remembering the target)
    let result = renderAppShell(gated, '/assurance/identity');
    result.effects.forEach((effect) => effect());
    assert.doesNotMatch(result.html, /protected page/);
    assert.deepEqual(routerPushes, ['/account/security?required=1&redirect=%2Fassurance%2Fidentity']);
    // home page: no target
    result = renderAppShell(gated, '/');
    result.effects.forEach((effect) => effect());
    assert.deepEqual(routerPushes, ['/account/security?required=1']);
    // registration page: content shown (narrow shell), no redirect, no sidebar
    result = renderAppShell(gated, '/account/security');
    result.effects.forEach((effect) => effect());
    assert.match(result.html, /protected page/);
    assert.doesNotMatch(result.html, /<aside/);
    assert.deepEqual(routerPushes, []);
    // password change takes priority: it completes first
    result = renderAppShell({ ...gated, user: { ...gated.user, must_change_password: true } }, '/reports');
    result.effects.forEach((effect) => effect());
    assert.deepEqual(routerPushes, ['/change-password?redirect=%2Freports']);
    mockedAuthModule = null;
  }],
  ['AuthProvider logout sends CSRF and redirects to login', async () => {
    installLocalStorage();
    global.document = { cookie: 'qubesight_csrf=cookie-token' };
    const calls = [];
    global.fetch = async (url, init) => {
      calls.push({ url, init });
      return { ok: true, json: async () => ({}) };
    };
    routerPushes = [];
    renderAuthProvider();
    await capturedAuth.logout();
    assert.equal(calls[0].url, '/api/v1/auth/logout');
    assert.equal(calls[0].init.method, 'POST');
    assert.equal(calls[0].init.headers['X-CSRF-Token'], 'cookie-token');
    assert.deepEqual(routerPushes, ['/login']);
  }],
  ['compiled AppShell redirects anonymous deep-links and withholds protected content', () => {
    mockedAuthModule = { ...authModule, useAuth: () => appAuthState };
    const result = renderAppShell(
      { user: null, loading: false, isAuthenticated: false },
      '/reports/run/123',
    );
    result.effects.forEach((effect) => effect());
    assert.equal(result.html, '');
    assert.deepEqual(routerPushes, ['/login?redirect=%2Freports%2Frun%2F123']);
    mockedAuthModule = null;
  }],
  ['compiled AppShell keeps the login route renderable for anonymous users', () => {
    mockedAuthModule = { ...authModule, useAuth: () => appAuthState };
    const result = renderAppShell(
      { user: null, loading: false, isAuthenticated: false },
      '/login',
    );
    result.effects.forEach((effect) => effect());
    assert.match(result.html, /protected page/);
    assert.deepEqual(routerPushes, []);
    mockedAuthModule = null;
  }],
  ['fetchWithRetry keeps an active timeout with a caller-provided signal', async () => {
    const originalFetch = global.fetch;
    global.fetch = (_url, init) => new Promise((_resolve, reject) => {
      init.signal.addEventListener('abort', () => reject(init.signal.reason || new Error('aborted')), { once: true });
    });
    try {
      const result = await api.fetchWithRetry('/api/v1/system/capabilities', {
        bypassCache: true,
        signal: new AbortController().signal,
        timeoutMs: 10,
        maxRetries: 0,
      });
      assert.equal(result.ok, false);
      assert.match(result.error, /zaman aşım|abort|timeout/i);
    } finally {
      global.fetch = originalFetch;
    }
  }],
  ['reports mutations use the CSRF-aware request path', async () => {
    const reportsPage = fs.readFileSync(path.join(uiRoot, 'src/app/reports/page.tsx'), 'utf8');
    const inlineReport = fs.readFileSync(path.join(uiRoot, 'src/components/reports/InlineCreateReport.tsx'), 'utf8');
    for (const endpoint of [
      '/api/v1/guardium/reports/execute',
      '/api/v1/guardium/reports/params',
      '/api/v1/system/reports',
    ]) {
      assert.match(reportsPage + inlineReport, new RegExp(`fetchWithRetry(?:<[^>]+>)?\\('${endpoint.replaceAll('/', '\\/')}`));
    }
    assert.doesNotMatch(reportsPage + inlineReport, /fetch\([^)]*\)[\s\S]{0,160}method:\s*['"](?:POST|PUT|PATCH|DELETE)['"]/);

    const originalFetch = global.fetch;
    global.document = { cookie: 'qubesight_csrf=reports-csrf-token' };
    const calls = [];
    global.fetch = async (url, init) => {
      calls.push({ url, init });
      return {
        ok: true,
        status: 200,
        headers: new Headers(),
        json: async () => ({ status: 'ok' }),
      };
    };
    try {
      const result = await api.fetchWithRetry('/api/v1/guardium/reports/execute', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}',
      });
      assert.equal(result.ok, true);
      assert.equal(calls.length, 1);
      assert.equal(calls[0].init.credentials, 'include');
      assert.equal(calls[0].init.headers.get('X-CSRF-Token'), 'reports-csrf-token');
    } finally {
      global.fetch = originalFetch;
      delete global.document;
    }
  }],
  ['same-origin API mutations carry the CSRF header even from bare fetch() calls', async () => {
    // The server rejects cookie-authenticated POST/PUT/DELETE without X-CSRF-Token with 403 csrf_invalid; old pages use bare fetch().
    const csrf = require(findCompiled('csrf.js'));
    global.document = { cookie: 'a=1; qubesight_csrf=tok%2B1; b=2' };
    const calls = [];
    const host = {
      fetch: async (input, init) => { calls.push({ input, init }); return { ok: true }; },
      location: { origin: 'http://localhost:3000' },
    };
    try {
      csrf.installCsrfFetch(host);
      const patched = host.fetch;
      csrf.installCsrfFetch(host);
      assert.equal(host.fetch, patched, 'ikinci kurulum fetch\'i yeniden sarmamalı');

      await host.fetch('/api/v1/filebeat/settings', { method: 'POST', body: '{}' });
      assert.equal(new Headers(calls[0].init.headers).get('X-CSRF-Token'), 'tok+1');
      assert.equal(calls[0].init.body, '{}', 'gövde korunmalı');

      await host.fetch('/api/v1/guardium/recheck', { method: 'post' });
      assert.equal(new Headers(calls[1].init.headers).get('X-CSRF-Token'), 'tok+1', 'yöntem büyük/küçük harfe duyarsız');

      await host.fetch('/api/v1/system/reports', { method: 'DELETE', headers: { 'X-CSRF-Token': 'own', 'Content-Type': 'application/json' } });
      const own = new Headers(calls[2].init.headers);
      assert.equal(own.get('X-CSRF-Token'), 'own', 'çağıranın belirteci ezilmemeli');
      assert.equal(own.get('Content-Type'), 'application/json');

      await host.fetch('/api/v1/system/capabilities');
      assert.equal(calls[3].init, undefined, 'GET istekleri değişmemeli');
      await host.fetch('https://example.com/api/v1/x', { method: 'POST' });
      assert.equal(calls[4].init.headers, undefined, 'başka kaynağa belirteç sızmamalı');
      await host.fetch('/login', { method: 'POST' });
      assert.equal(calls[5].init.headers, undefined, '/api/ dışındaki yollara dokunulmamalı');
    } finally {
      delete global.document;
    }
    // Without a token the request goes out as is.
    const bare = { fetch: async (input, init) => ({ input, init }), location: { origin: 'http://localhost:3000' } };
    csrf.installCsrfFetch(bare);
    const sent = await bare.fetch('/api/v1/x', { method: 'POST' });
    assert.equal(sent.init.headers, undefined);
  }],
  ['the app shell installs the CSRF fetch and no page builds its own token header', () => {
    const shell = fs.readFileSync(path.join(uiRoot, 'src/components/AppShell.tsx'), 'utf8');
    assert.match(shell, /import \{ installCsrfFetch \} from '@\/lib\/csrf'/);
    assert.match(shell, /^installCsrfFetch\(\);$/m);
    const stack = [path.join(uiRoot, 'src')];
    const offenders = [];
    while (stack.length) {
      const dir = stack.pop();
      for (const entry of fs.readdirSync(dir, { withFileTypes: true })) {
        const full = path.join(dir, entry.name);
        if (entry.isDirectory()) { if (entry.name !== 'dictionaries') stack.push(full); continue; }
        if (!/\.tsx?$/.test(entry.name) || full.endsWith(path.join('lib', 'csrf.ts'))) continue;
        if (/document\.cookie\.match\([^)]*csrf/i.test(fs.readFileSync(full, 'utf8'))) offenders.push(path.relative(uiRoot, full));
      }
    }
    assert.deepEqual(offenders, [], 'CSRF belirteci yalnızca lib/csrf.ts içinden okunmalı');
  }],
  ['patch management tab is visible to administrators only and never to other roles', () => {
    // Update lives in the System and Cluster hub.
    const tabsFor = (role) => /data-testid="tab-patch"/.test(renderHub('system', { role }));
    assert.equal(tabsFor('admin'), true, 'yönetici Güncelleme sekmesini görmeli');
    for (const role of ['analyst', 'dba', 'auditor', 'viewer', 'operator', 'access_manager']) assert.equal(tabsFor(role), false, `${role}: Güncelleme sekmesini görmemeli`);
    // General and License tabs are unaffected.
    const analyst = renderHub('settings', { role: 'analyst' });
    assert.match(analyst, /data-testid="tab-general"/);
    assert.match(analyst, /data-testid="tab-license"/);
    // If a non-admin opens ?tab=patch directly, the closed state is shown (not the tab content).
    assert.match(renderHub('system', { role: 'analyst' }, 'tab=patch'), /data-testid="capability-disabled"/);
    const page = fs.readFileSync(path.join(uiRoot, 'src/app/system/page.tsx'), 'utf8');
    assert.match(page, /hub\.active === 'patch' && <PatchManagementView \/>/);
  }],
  ['patch management uses the shared CSRF path and the update service contract', () => {
    const view = fs.readFileSync(path.join(uiRoot, 'src/components/settings/PatchManagementView.tsx'), 'utf8');
    // Uploading is the job of the shell's upload manager, not the page (it survives leaving the page); the manager sends the parts via XHR.
    const manager = fs.readFileSync(path.join(uiRoot, 'src/lib/patchUpload.tsx'), 'utf8');
    assert.match(view, /usePatchUpload\(\)/, 'Yama Yönetimi yüklemeyi kabuktaki yükleme yöneticisiyle yapmalı');
    assert.doesNotMatch(view, /new XMLHttpRequest/, 'yükleme sayfa bileşeninde yapılmamalı (sayfa değişince kesilir)');
    assert.match(manager, /import \{ CSRF_HEADER, readCsrfToken \} from '@\/lib\/csrf'/, 'yükleme (XHR) CSRF belirtecini lib/csrf üzerinden okumalı');
    assert.match(manager, /beforeunload/, 'yükleme sürerken sekme kapanırsa tarayıcı uyarmalı');
    assert.match(fs.readFileSync(path.join(uiRoot, 'src/app/layout.tsx'), 'utf8'), /<PatchUploadProvider>/, 'yükleme yöneticisi kök yerleşimde yaşamalı');
    assert.doesNotMatch(view + manager, /document\.cookie/, 'belirteç çerezden elle okunmamalı');
    for (const route of ['/status', '/history', '/uploads', '/rollback']) assert.ok(view.includes(route), `${route} çağrılmalı`);
    for (const route of ['/uploads', '/complete']) assert.ok(manager.includes(route), `${route} çağrılmalı`);
    // An update service without the upload API does not know /v1/uploads: an admin must still be able to upload the package (single-request fallback).
    assert.match(manager, /updater_outdated/, 'eski güncelleme servisinde (updater_outdated) eski yola düşülmeli');
    assert.ok(manager.includes('`${PATCH_API}/upload${'), 'eski tek istekli yükleme yolu (POST /upload) korunmalı');
    assert.match(view, /\/_qs\/status/, 'CP geçişte erişilemezse ön kapının kaba durumu kullanılmalı');
    // Admin-only endpoints live under /api/v1/admin/.
    assert.match(view, /const BASE = '\/api\/v1\/admin\/patches'/);
  }],
  ['benchmark tab is visible to administrators only and talks to the administrator-only benchmark API', () => {
    // Capacity lives in the System and Cluster hub.
    const tabsFor = (role) => /data-testid="tab-capacity"/.test(renderHub('system', { role }));
    assert.equal(tabsFor('admin'), true, 'yönetici Kapasite sekmesini görmeli');
    for (const role of ['analyst', 'dba', 'auditor', 'viewer', 'operator']) assert.equal(tabsFor(role), false, `${role}: Kapasite sekmesini görmemeli`);
    assert.match(renderHub('system', { role: 'analyst' }, 'tab=capacity'), /data-testid="capability-disabled"/);
    const view = fs.readFileSync(path.join(uiRoot, 'src/components/settings/BenchmarkView.tsx'), 'utf8');
    assert.match(view, /const BASE = '\/api\/v1\/admin\/benchmark'/);
    assert.doesNotMatch(view, /document\.cookie/, 'CSRF belirteci elle okunmamalı; ortak fetch yolu ekler');
    for (const route of ['/status', '/start', '/cancel', '/history', '/recommend', '/settings']) assert.ok(view.includes(route), `${route} çağrılmalı`);
    // The user's SQL text goes out only in the start request; it is never written to local storage or the URL.
    assert.doesNotMatch(view, /localStorage|sessionStorage/, 'SQL örnekleri tarayıcı depolamasına yazılmamalı');
  }],
  ['GUI certificate tab is visible to administrators only and talks to the administrator-only TLS API', () => {
    const tabsFor = (role) => /data-testid="tab-tls"/.test(renderHub('settings', { role }));
    assert.equal(tabsFor('admin'), true, 'yönetici GUI Sertifikası sekmesini görmeli');
    for (const role of ['analyst', 'dba', 'auditor', 'viewer', 'operator', 'access_manager']) assert.equal(tabsFor(role), false, `${role}: GUI Sertifikası sekmesini görmemeli`);
    assert.match(renderHub('settings', { role: 'analyst' }, 'tab=tls'), /data-testid="capability-disabled"/);
    const view = fs.readFileSync(path.join(uiRoot, 'src/components/settings/TlsCertificateView.tsx'), 'utf8');
    assert.match(view, /const BASE = '\/api\/v1\/admin\/tls'/);
    for (const route of ['/validate', '/apply', '/rollback', '/regenerate', '/csr', '/certificate']) assert.ok(view.includes(route), `${route} çağrılmalı`);
    // The private key is kept in memory only and sent in the request body: it never enters storage, a cookie-derived token, the console or the URL.
    assert.doesNotMatch(view, /localStorage|sessionStorage|indexedDB/, 'özel anahtar tarayıcı depolamasına yazılmamalı');
    assert.doesNotMatch(view, /document\.cookie/, 'CSRF belirteci elle okunmamalı; ortak fetch yolu ekler');
    assert.doesNotMatch(view, /console\.(log|debug|info|warn|error)/, 'özel anahtar konsola yazılmamalı');
    assert.doesNotMatch(view, /\?(?:key|private_key|certificate)=|private_key=/, 'anahtar/sertifika URL\'ye konmamalı');
    assert.match(view, /autoComplete="off"/, 'anahtar alanı tarayıcı otomatik doldurmasına kapalı olmalı');
    const page = fs.readFileSync(path.join(uiRoot, 'src/app/settings/page.tsx'), 'utf8');
    assert.match(page, /lazyTab\(\(\) => import\('@\/components\/settings\/TlsCertificateView'\)\)/);
    assert.match(page, /hub\.active === 'tls' && <TlsCertificateView \/>/);
  }],
  ['every finding code and error code the certificate stack can emit has a Turkish and an English text', monorepo.serverCheck(() => {
    const goRoot = path.resolve(uiRoot, '../cmd/control-plane');
    const read = (p) => fs.readFileSync(path.join(goRoot, p), 'utf8');
    // Stable finding codes of the validator (internal/tlsmgr).
    const findingCodes = new Set();
    for (const src of [read('internal/tlsmgr/inspect.go'), read('internal/tlsmgr/manager.go')]) {
      for (const m of src.matchAll(/(?:Code:\s*|rep\.add\(Level\w+,\s*)"([a-z_]+)"/g)) findingCodes.add(m[1]);
    }
    assert.ok(findingCodes.size >= 30, `bulgu kodları okunamadı: ${findingCodes.size}`);
    // Error codes: front gate (writeErr) and control-plane (tlsError / unavailable).
    const errorCodes = new Set();
    for (const m of read('internal/gateway/tls.go').matchAll(/writeErr\(w,\s*http\.\w+,\s*"([a-z_]+)"/g)) errorCodes.add(m[1]);
    for (const m of read('internal/api/tls_admin.go').matchAll(/(?:Code:\s*|code, msg :?= )"([a-z_]+)"/g)) errorCodes.add(m[1]);
    // Codes that never reach the UI: an unauthorized call is mapped to control-plane tls_service_rejected; method errors cannot occur in the UI.
    for (const c of ['unauthorized', 'method_not_allowed']) errorCodes.delete(c);
    assert.ok(errorCodes.size >= 12, `hata kodları okunamadı: ${[...errorCodes]}`);

    const ts = require('typescript');
    const load = (lang) => {
      const text = fs.readFileSync(path.join(uiRoot, `src/i18n/dictionaries/tls.${lang}.ts`), 'utf8');
      const js = ts.transpileModule(text, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
      const mod = { exports: {} };
      new Function('module', 'exports', js)(mod, mod.exports);
      return mod.exports.default.tls;
    };
    for (const lang of ['tr', 'en']) {
      const dict = load(lang);
      for (const c of findingCodes) assert.equal(typeof dict.finding[c], 'string', `tls.finding.${c} (${lang}) eksik`);
      for (const c of errorCodes) assert.equal(typeof dict.err[c], 'string', `tls.err.${c} (${lang}) eksik`);
      for (const c of Object.keys(dict.finding)) assert.ok(findingCodes.has(c), `tls.finding.${c} (${lang}) sunucuda yok: ölü metin`);
    }
    const types = fs.readFileSync(path.join(uiRoot, 'src/components/settings/tlsTypes.ts'), 'utf8');
    for (const c of errorCodes) assert.ok(types.includes(`'${c}'`), `${c} tlsTypes.KNOWN_ERRORS içinde olmalı (yoksa "internal" gösterilir)`);
  })],
  ['mindmap tab sits under Panolar for the roles that may read analytics and follows the analytics capability', () => {
    const hasTab = (role, overrides = {}) => /data-testid="tab-mindmap"/.test(renderHub('dashboards', { role, ...overrides }));
    for (const role of ['admin', 'analyst', 'dba', 'auditor', 'viewer', 'operator']) assert.equal(hasTab(role), true, `${role}: Mindmap sekmesini görmeli`);
    // The account manager (access_manager) never sees data dashboards; if analytics is off the tab is closed too.
    assert.equal(hasTab('access_manager'), false, 'hesap yöneticisi Mindmap göremez');
    assert.equal(hasTab('admin', { capabilities: { analytics: false } }), false, 'analytics yeteneği kapalıyken Mindmap gizlenir');
    assert.match(renderHub('dashboards', { role: 'admin' }, 'tab=mindmap'), /etkin sekme: mindmap/, '?tab=mindmap doğrudan açılır');
    // The other three dashboard tabs are unaffected.
    const tabs = renderHub('dashboards', { role: 'analyst' });
    for (const id of ['security', 'optimization', 'audit']) assert.match(tabs, new RegExp(`data-testid="tab-${id}"`));
  }],
  ['mindmap talks to the three read-only analytics endpoints and never builds its own CSRF header', () => {
    const dir = path.join(uiRoot, 'src/components/dashboards/mindmap');
    const src = fs.readdirSync(dir).filter((f) => /\.(ts|tsx)$/.test(f)).map((f) => fs.readFileSync(path.join(dir, f), 'utf8')).join('\n');
    for (const route of ['/api/v1/analytics/mindmap/users', '/api/v1/analytics/mindmap/user?', '/api/v1/analytics/mindmap/events']) assert.ok(src.includes(route), `${route} çağrılmalı`);
    assert.doesNotMatch(src, /X-CSRF-Token|document\.cookie/, 'yalnızca okuma uçları kullanılır; CSRF belirteci elle okunmamalı');
    assert.doesNotMatch(src, /method:\s*['"](POST|PUT|PATCH|DELETE)/i, 'mindmap veri değiştirmez');
    // The page loads the tab lazily and supplies the shared time window.
    const page = fs.readFileSync(path.join(uiRoot, 'src/app/dashboards/page.tsx'), 'utf8');
    assert.match(page, /lazyTab<\{ range: DashRangeState \}>\(\(\) => import\('@\/components\/dashboards\/mindmap\/UserMindmap'\)\)/);
    assert.match(page, /hub\.active === 'mindmap' && <UserMindmap range=\{range\} \/>/);
  }],
  ['every step title and journal event the update service emits has a Turkish and an English text', monorepo.serverCheck(() => {
    const goDir = path.resolve(uiRoot, '../cmd/control-plane/internal/updater');
    const sources = ['engine.go', 'steps.go', 'rollout.go'].map((f) => fs.readFileSync(path.join(goDir, f), 'utf8')).join('\n');
    // Step titles: add("...") ids in planSteps and per-service action lists.
    const planBody = sources.slice(sources.indexOf('func planSteps'), sources.indexOf('func servicesFromManifest'));
    const stepKeys = new Set();
    for (const m of planBody.matchAll(/add\("([a-z_]+)", ""\)/g)) stepKeys.add(m[1]);
    for (const m of planBody.matchAll(/add\(ps\.Name\+"\.([a-z_]+)", ps\.Name\)/g)) stepKeys.add(m[1]);
    for (const m of planBody.matchAll(/\[\]string\{((?:"[a-z_]+",?\s*)+)\}/g)) for (const a of m[1].matchAll(/"([a-z_]+)"/g)) stepKeys.add(a[1]);
    assert.ok(stepKeys.size >= 14, `adım kimlikleri okunamadı: ${[...stepKeys]}`);
    // Event keys: logEvent(rr, level, step, KEY, ...) and info/warn(rr, step, KEY, ...).
    const eventKeys = new Set(['run.succeeded', 'run.rolled_back', 'run.failed']);
    for (const m of sources.matchAll(/e\.logEvent\(rr, "[a-z]+", [^,]+, "([a-z_.]+)"/g)) eventKeys.add(m[1]);
    for (const m of sources.matchAll(/e\.(?:info|warn)\(rr, [^,]+, "([a-z_.]+)"/g)) eventKeys.add(m[1]);
    assert.ok(eventKeys.size >= 30, `olay anahtarları okunamadı: ${eventKeys.size}`);

    const ts = require('typescript');
    const load = (lang) => {
      const text = fs.readFileSync(path.join(uiRoot, `src/i18n/dictionaries/patch.${lang}.ts`), 'utf8');
      const js = ts.transpileModule(text, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
      const mod = { exports: {} };
      new Function('module', 'exports', js)(mod, mod.exports);
      return mod.exports.default.patch;
    };
    const lookup = (dict, dotted) => dotted.split('.').reduce((n, p) => (n && typeof n === 'object' ? n[p] : undefined), dict);
    for (const lang of ['tr', 'en']) {
      const dict = load(lang);
      for (const k of stepKeys) assert.equal(typeof lookup(dict.step, k), 'string', `patch.step.${k} (${lang}) eksik`);
      for (const k of eventKeys) assert.equal(typeof lookup(dict.ev, k), 'string', `patch.ev.${k} (${lang}) eksik`);
    }
  })],
  ['every sign-in error code the server can return has a localized message on the login page', monorepo.serverCheck(() => {
    const goSrc = fs.readFileSync(path.resolve(uiRoot, '../cmd/control-plane/internal/auth/handlers.go'), 'utf8');
    const body = goSrc.slice(goSrc.indexOf('func (h *AuthHandler) loginFailure'), goSrc.indexOf('func isSecureRequest'));
    const codes = new Set([...body.matchAll(/writeJSONError\(w, http\.Status[A-Za-z]+, "([a-z_]+)"/g)].map((m) => m[1]));
    assert.ok(codes.size >= 6 && codes.has('local_login_disabled'), `giriş hata kodları okunamadı: ${[...codes]}`);
    const authTsx = fs.readFileSync(path.join(uiRoot, 'src/lib/auth.tsx'), 'utf8');
    const known = authTsx.slice(authTsx.indexOf('const known: Record<string, string>'), authTsx.indexOf('let error: string'));
    const ts = require('typescript');
    // The first part of the mapped key is the name of the dictionary part (assurance.* -> assurance.<lang>.ts, mfa.* -> mfa.<lang>.ts).
    const loadFragment = (root, lang) => {
      const text = fs.readFileSync(path.join(uiRoot, `src/i18n/dictionaries/${root}.${lang}.ts`), 'utf8');
      const js = ts.transpileModule(text, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
      const mod = { exports: {} };
      new Function('module', 'exports', js)(mod, mod.exports);
      return mod.exports.default[root];
    };
    const lookup = (dict, dotted) => dotted.split('.').reduce((n, p) => (n && typeof n === 'object' ? n[p] : undefined), dict);
    for (const code of codes) {
      if (code === 'invalid_credentials') continue; // generic error: server message/default text
      const m = known.match(new RegExp(`\\b${code}: '([A-Za-z._]+)'`)) || (code === 'account_locked' ? ['', 'assurance.auth.errors.locked'] : null);
      assert.ok(m, `${code} için arayüz eşlemesi yok (lib/auth.tsx)`);
      const root = m[1].split('.')[0];
      for (const lang of ['tr', 'en']) assert.equal(typeof lookup({ [root]: loadFragment(root, lang) }, m[1]), 'string', `${m[1]} (${lang}) eksik`);
    }
    assert.ok(codes.has('mfa_invalid_code') && codes.has('mfa_challenge_expired'), 'ikinci adım hata kodları loginFailure içinde okunamadı');
  })],
  ['every MFA self-service error code the server returns has a localized message on the account security page', monorepo.serverCheck(() => {
    const goSrc = fs.readFileSync(path.resolve(uiRoot, '../cmd/control-plane/internal/auth/mfa_handlers.go'), 'utf8');
    const body = goSrc.slice(goSrc.indexOf('func (h *AuthHandler) mfaError'), goSrc.indexOf('// MFAStatusHandler'));
    const codes = new Set([...body.matchAll(/http\.Status[A-Za-z]+, "([a-z_]+)"/g)].map((m) => m[1]));
    assert.ok(codes.size >= 10 && codes.has('mfa_invalid_code') && codes.has('mfa_required_for_account'), `MFA hata kodları okunamadı: ${[...codes]}`);
    const ts = require('typescript');
    const load = (lang) => {
      const text = fs.readFileSync(path.join(uiRoot, `src/i18n/dictionaries/mfa.${lang}.ts`), 'utf8');
      const js = ts.transpileModule(text, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
      const mod = { exports: {} };
      new Function('module', 'exports', js)(mod, mod.exports);
      return mod.exports.default.mfa.account.errors;
    };
    // The server's generic/technical codes are shown to the user with the "generic error" message (server messages are English).
    const generic = new Set(['internal_error', 'not_found', 'bad_request', 'method_not_allowed', 'unauthorized']);
    for (const code of codes) {
      if (generic.has(code)) continue;
      for (const lang of ['tr', 'en']) assert.equal(typeof load(lang)[code], 'string', `mfa.account.errors.${code} (${lang}) eksik`);
    }
    for (const lang of ['tr', 'en']) assert.equal(typeof load(lang).generic, 'string', `mfa.account.errors.generic (${lang}) eksik`);
  })],
  ['every SSO sign-in error code the server redirects with has a localized message and is known to the login page', monorepo.eeServerCheck(() => {
    const goSrc = fs.readFileSync(path.resolve(uiRoot, '../cmd/control-plane/internal/auth/sso_handlers_ee.go'), 'utf8');
    const codes = new Set([
      ...goSrc.matchAll(/loginRedirect\(w, r, "([a-z_]+)"\)/g),
      ...goSrc.matchAll(/ssoFailure\(w, r, [^,]+, "([a-z_]+)"/g),
      ...goSrc.matchAll(/\bcode :?= "([a-z_]+)"/g),
      ...goSrc.matchAll(/\bc :?= "([a-z_]+)"/g),
    ].map((m) => m[1]));
    assert.ok(codes.size >= 12 && codes.has('no_role') && codes.has('state_mismatch') && codes.has('provider_unreachable'), `SSO hata kodları okunamadı: ${[...codes]}`);
    const loginTsx = fs.readFileSync(path.join(uiRoot, 'src/app/login/page.tsx'), 'utf8');
    const known = new Set([...loginTsx.slice(loginTsx.indexOf('const SSO_ERROR_CODES'), loginTsx.indexOf('function LoginForm')).matchAll(/'([a-z_]+)'/g)].map((m) => m[1]));
    const ts = require('typescript');
    const loadDict = (lang) => {
      const text = fs.readFileSync(path.join(uiRoot, `src/i18n/dictionaries/sso.${lang}.ts`), 'utf8');
      const js = ts.transpileModule(text, { compilerOptions: { module: ts.ModuleKind.CommonJS, target: ts.ScriptTarget.ES2019 } }).outputText;
      const mod = { exports: {} };
      new Function('module', 'exports', js)(mod, mod.exports);
      return mod.exports.default.sso.login.errors;
    };
    for (const code of codes) {
      assert.ok(known.has(code), `${code} giriş sayfasının SSO_ERROR_CODES kümesinde yok`);
      for (const lang of ['tr', 'en']) assert.equal(typeof loadDict(lang)[code], 'string', `sso.login.errors.${code} (${lang}) eksik`);
    }
    for (const lang of ['tr', 'en']) assert.equal(typeof loadDict(lang).generic, 'string', `sso.login.errors.generic (${lang}) eksik`);
  })],
  ['the login page only follows in-app redirect paths (no open redirect after sign-in)', () => {
    const { safeRedirect } = require(findCompiled('safeRedirect.js'));
    for (const [input, want] of [
      [null, '/'], [undefined, '/'], ['', '/'], ['/', '/'], ['/reports', '/reports'], ['/assurance/identity?tab=sso', '/assurance/identity?tab=sso'],
      ['//evil.example', '/'], ['/\\evil.example', '/'], ['https://evil.example', '/'], ['http://evil.example/', '/'], ['javascript:alert(1)', '/'], ['evil', '/'],
      ['/login', '/'], ['/login?x=1', '/'], ['/login/', '/'], ['/api/v1/auth/me', '/'], ['/ok\r\nSet-Cookie: x=1', '/'], ['/ok\u0000', '/'], ['/ok\u0085x', '/'],
      ['/' + 'a'.repeat(600), '/'], ['  /reports  ', '/reports'],
    ]) assert.equal(safeRedirect(input), want, `safeRedirect(${JSON.stringify(input)})`);
    const loginTsx = fs.readFileSync(path.join(uiRoot, 'src/app/login/page.tsx'), 'utf8');
    assert.match(loginTsx, /safeRedirect\(searchParams\.get\('redirect'\)\)/);
    assert.doesNotMatch(loginTsx, /router\.push\(searchParams/);
  }],
  ['the change-password page follows only safe redirects (no "/\\host" or "/<tab>/host" open redirect)', () => {
    const { safeRedirect } = require(findCompiled('safeRedirect.js'));
    for (const input of ['/\\evil.example', '/\t/evil.example', '/\n/evil.example', '/\r\n//evil.example', '//evil.example', 'https://evil.example', 'javascript:alert(1)']) {
      assert.equal(safeRedirect(input), '/', `safeRedirect(${JSON.stringify(input)})`);
    }
    const page = fs.readFileSync(path.join(uiRoot, 'src/app/change-password/page.tsx'), 'utf8');
    assert.match(page, /import \{ safeRedirect \} from '@\/lib\/safeRedirect'/);
    assert.match(page, /safeRedirect\(search\.get\('redirect'\)\)/);
    assert.doesNotMatch(page, /back\.startsWith\('\/'\)/, 'eski, eksik denetim geri gelmemeli');
  }],
  ['the client cache is purged when the session changes (logout, 401, login) and deep links never put free text into API paths', () => {
    const auth = fs.readFileSync(path.join(uiRoot, 'src/lib/auth.tsx'), 'utf8');
    assert.ok((auth.match(/invalidateCache\(\);/g) || []).length >= 3, 'invalidateCache() çıkışta, 401\'de ve girişte çağrılmalı');
    assert.doesNotMatch(auth, /invalidateCache\('\/api\/v1\/system\/capabilities'\);\s*\n\s*setUser\(null\)/, 'çıkışta yalnız yetenek önbelleği temizlenmemeli');
    const alerts = fs.readFileSync(path.join(uiRoot, 'src/components/assurance/alerts/AlertsTab.tsx'), 'utf8');
    assert.match(alerts, /\/\^\[0-9\]\{1,18\}\$\/\.test\(deepRaw\)/, '?alert= yalnız sayısal kimlik olmalı');
    const overview = fs.readFileSync(path.join(uiRoot, 'src/components/health/GuardiumHealthOverview.tsx'), 'utf8');
    assert.match(overview, /alert=\$\{encodeURIComponent\(String\(issue\.alert_id\)\)\}/);
  }],
  ['the UI sends hardening headers that close <base>, form, plugin and framing injection paths', () => {
    const cfg = fs.readFileSync(path.join(uiRoot, 'next.config.mjs'), 'utf8');
    for (const must of ["base-uri 'self'", "form-action 'self'", "object-src 'none'", "frame-ancestors 'none'", 'poweredByHeader: false', "key: 'Referrer-Policy'", "key: 'Permissions-Policy'", "key: 'X-Content-Type-Options'"]) {
      assert.ok(cfg.includes(must), `next.config.mjs içinde ${must} yok`);
    }
    assert.match(cfg, /connect-src \$\{isProd \? "'self'" : "'self' \*"\}/, 'üretimde connect-src yalnız aynı kaynak olmalı');
  }],
  ['license mutations use the CSRF-aware request path', () => {
    const licensePage = fs.readFileSync(path.join(uiRoot, 'src/components/settings/LicenseView.tsx'), 'utf8');
    assert.match(licensePage, /import\s*\{\s*fetchWithRetry\s*\}\s*from\s*['"]@\/lib\/api['"]/);
    for (const endpoint of [
      '/api/v1/license',
      '/api/v1/license/marketplace',
      '/api/v1/license/metering/flush',
    ]) {
      assert.match(licensePage, new RegExp(`fetchWithRetry(?:<[^>]+>)?\\('${endpoint.replaceAll('/', '\\/')}`));
    }
    assert.doesNotMatch(licensePage, /fetch\([^)]*\)[\s\S]{0,160}method:\s*['"](?:POST|PUT|PATCH|DELETE)['"]/);
  }],
];

async function main() {
  try {
    let skipped = 0;
    for (const [name, test] of tests) {
      if ((await test()) === monorepo.SKIPPED) {
        skipped++;
        monorepo.skip(name);
      } else {
        console.log(`PASS ${name}`);
      }
    }
    console.log(`SUMMARY PASS=${tests.length - skipped} FAIL=0 SKIP=${skipped}`);
  } finally {
    fs.rmSync(outputDir, { recursive: true, force: true });
  }
}

main().catch((error) => {
  console.error(error);
  process.exitCode = 1;
});

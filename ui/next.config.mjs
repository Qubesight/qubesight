/** @type {import('next').NextConfig} */
const isProd = process.env.NODE_ENV === 'production';

const nextConfig = {
  output: 'standalone',
  // The X-Powered-By header that reveals the server version is disabled.
  poweredByHeader: false,
  // Guardium CLI provisioning can exceed Next's 30-second rewrite proxy limit.
  experimental: { proxyTimeout: 600_000 },
  // CORE-04D builds one production UI per backend profile so each rewrite
  // manifest points at that profile's real TCP control-plane listener.
  // Never let Next dev and a production build share the same webpack output.
  // A concurrent `next dev` + `next build` can otherwise leave webpack-runtime
  // referring to a chunk that the other process has already removed.
  distDir: process.env.NEXT_DIST_DIR || (process.env.NODE_ENV === 'development' ? '.next-dev' : '.next'),
  async rewrites() {
    const backendTarget = process.env.BACKEND_URL || 'http://control-plane:8080';
    return [
      {
        source: '/api/v1/:path*',
        destination: `${backendTarget}/api/v1/:path*`, // Proxy to Backend
      },
    ]
  },
  // Similar pages were gathered as tabs in hub pages; old URLs (bookmarks, external links) redirect to the matching tab.
  // Incoming query parameters (e.g. ?device=, ?edit=, ?search=, ?probe=) are passed to the target; the target's own parameters (including tab) win.
  // Old ?tab= ids of moved tabs are redirected via the `has` query mapping; a source's tabbed rules come before its tab-less rule.
  // The same mapping exists inside the page (useHub/useTab aliases): on a client-side transition the old id also goes to its new place.
  async redirects() {
    const to = (source, destination) => ({ source, destination, permanent: false });
    const tab = (source, id, destination) => ({ source, has: [{ type: 'query', key: 'tab', value: id }], destination, permanent: false });
    return [
      // Orchestration's Decisions tab moved to the Decision Center (?source= is kept; the page drops the carried ?tab=).
      tab('/assistant/hub', 'decisions', '/decisions'),
      // The needs-mapping list lives on the Tickets page (?view=mapping); the old automations&sub=mapping link lands there (flows&view=mapping / flows&sub=mapping are redirected by the Flows screen itself).
      { source: '/assistant/hub', has: [{ type: 'query', key: 'tab', value: 'automations' }, { type: 'query', key: 'sub', value: 'mapping' }], destination: '/assurance/tickets?view=mapping', permanent: false },
      // Orchestration's Agents / Automations / Runs tabs are one Flows screen now (?agent=, ?rule= are kept).
      tab('/assistant/hub', 'agents', '/assistant/hub?tab=flows&view=agents'),
      tab('/assistant/hub', 'automations', '/assistant/hub?tab=flows'),
      tab('/assistant/hub', 'runs', '/assistant/hub?tab=flows&runs=1'),
      // /account has no page of its own: the account menu's only screen is Security.
      to('/account', '/account/security'),
      to('/dashboard-security', '/dashboards?tab=security'),
      to('/dashboard-optimization', '/dashboards?tab=optimization'),
      to('/dashboard-audit', '/dashboards?tab=audit'),
      to('/log-sources', '/pipeline?tab=rules&section=unparsed'),
      to('/ingest-policies', '/pipeline?tab=ingest'),
      to('/system-policies', '/pipeline?tab=rules'),
      to('/pipeline-trace', '/pipeline?tab=trace'),
      to('/command-center', '/system?tab=status'),
      to('/eventhub', '/stream-sources?tab=eventhub'),
      to('/kinesis', '/stream-sources?tab=kinesis'),
      to('/filebeat', '/stream-sources?tab=filebeat'),
      to('/health', '/guardium?tab=health'),
      // Guardium integrations (connection settings) are in the Flow Sources -> Guardium tab; the Access permission page is also a Flow Sources tab.
      to('/integrations', '/stream-sources?tab=guardium'),
      tab('/guardium', 'integrations', '/stream-sources?tab=guardium'),
      // Noise management lives in Pipeline (a screen shared by Guardium + QubeSight).
      tab('/guardium', 'noise', '/pipeline?tab=noise'),
      to('/sources/access', '/stream-sources?tab=access'),
      to('/guardium-ingest', '/guardium?tab=live'),
      to('/guardium-data-restore', '/guardium?tab=archive'),
      to('/policies', '/guardium?tab=policies'),
      to('/groups', '/guardium?tab=groups'),
      to('/license', '/settings?tab=license'),
      // The old immutability page: now the Audit and Integrity -> Immutable Archive tab.
      to('/assurance/integrity', '/assurance/audit?tab=archive'),
      // Old Assurance -> Resource Health: log sources are in Data Sources -> Resource Health, platform components in System and Cluster -> Status.
      tab('/assurance/sources', 'platform', '/system?tab=status'),
      to('/assurance/sources', '/sources/health'),
      // Old Assurance -> Backup and DR: backup/settings/DR (drill and topology are sections in DR) are in Data and Backup, cluster in System and Cluster,
      // Guardium backups in the Guardium hub.
      tab('/assurance/continuity', 'backup', '/data?tab=backup'),
      tab('/assurance/continuity', 'config', '/data?tab=config'),
      tab('/assurance/continuity', 'dr', '/data?tab=dr'),
      tab('/assurance/continuity', 'drills', '/data?tab=dr&sec=drills'),
      tab('/assurance/continuity', 'topology', '/data?tab=dr&sec=topology'),
      tab('/assurance/continuity', 'cluster', '/system?tab=cluster'),
      tab('/assurance/continuity', 'guardium', '/guardium?tab=backups'),
      to('/assurance/continuity', '/data'),
      // Identity: LDAP and SSO in "Directory and SSO", sessions in Accounts, Guardium accounts in the Guardium hub.
      tab('/assurance/identity', 'ldap', '/assurance/identity?tab=directory&src=ldap'),
      tab('/assurance/identity', 'sso', '/assurance/identity?tab=directory&src=sso'),
      tab('/assurance/identity', 'access', '/assurance/identity?tab=users'),
      tab('/assurance/identity', 'guardium', '/guardium?tab=accounts'),
      // Sensitive data: scan and log discovery in the "Discovery" tab.
      tab('/assurance/sensitive', 'scan', '/assurance/sensitive?tab=sources'),
      tab('/assurance/sensitive', 'log', '/assurance/sensitive?tab=discovery&sec=log'),
      // Alerts: channels (connection settings) in Settings -> Notifications, delivery queue in the Alerts "Delivery queue" tab.
      tab('/assurance/alerts', 'channels', '/settings?tab=notify'),
      tab('/assurance/alerts', 'outbox', '/assurance/alerts?tab=notify'),
      // Audit: chain verification and external copy status in the "Events" tab.
      tab('/assurance/audit', 'chain', '/assurance/audit?tab=events'),
      tab('/assurance/audit', 'forwarding', '/assurance/audit?tab=events'),
      // Pipeline: Log Flow section in parsing rules, Operations in System and Cluster, Ingest Sources in Flow Sources -> Access permission.
      tab('/pipeline', 'stream', '/pipeline?tab=rules&section=unparsed'),
      tab('/pipeline', 'ops', '/system?tab=status'),
      tab('/pipeline', 'allowlist', '/stream-sources?tab=access'),
      // Settings: patch and capacity measurement in System and Cluster, data lifecycle in Data and Backup -> Retention.
      tab('/settings', 'patch', '/system?tab=patch'),
      tab('/settings', 'benchmark', '/system?tab=capacity'),
      tab('/settings', 'lifecycle', '/data?tab=retention'),
      // Old Threat Analysis: signals in Dashboards -> Security as detection categories (New Behaviour, Threat Rule Hit), rules in Pipeline; only the assistant
      // remains of the engine tab.
      tab('/threats', 'rules', '/pipeline?tab=threat-rules'),
      tab('/threats', 'engine', '/settings?tab=assistant'),
      to('/threats', '/dashboards?tab=security'),
    ];
  },
  async headers() {
    return [
      {
        source: '/(.*)',
        headers: [
          {
            key: 'Content-Security-Policy',
            // In production connections are allowed only to the same origin (the UI calls the API at /api/v1 on the same origin); the dev server (HMR WebSocket) stays open. base-uri, form-action,
            // object-src and frame-ancestors close the <base>, form submission, plugin and framing paths even in case of injection.
            // Inline Next bootstrap scripts are supported; eval is open in development only.
            value: `default-src 'self'; script-src 'self' 'unsafe-inline'${isProd ? '' : " 'unsafe-eval'"}; style-src 'self' 'unsafe-inline'; img-src 'self' blob: data:; font-src 'self'; connect-src ${isProd ? "'self'" : "'self' *"}; base-uri 'self'; form-action 'self'; object-src 'none'; frame-ancestors 'none'`
          },
          { key: 'Referrer-Policy', value: 'strict-origin-when-cross-origin' },
          { key: 'Permissions-Policy', value: 'camera=(), microphone=(), geolocation=(), payment=()' },
          {
            key: 'X-Content-Type-Options',
            value: 'nosniff'
          },
          {
            key: 'X-Frame-Options',
            value: 'DENY'
          },
          {
            key: 'X-XSS-Protection',
            value: '1; mode=block'
          },
          {
            key: 'Strict-Transport-Security',
            value: 'max-age=31536000; includeSubDomains; preload'
          }
        ],
      },
      {
        // Mail action link (/a/<one-time token>): the token is in the address bar; the page sends no Referer and is not cached.
        source: '/a/:path*',
        headers: [
          { key: 'Referrer-Policy', value: 'no-referrer' },
          { key: 'Cache-Control', value: 'no-store' },
        ],
      },
    ]
  },
};

export default nextConfig;

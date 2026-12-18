# QubeSight UI

The web interface of QubeSight, a data activity monitoring and audit platform. It is a Next.js
(App Router) application written in TypeScript with React and Tailwind CSS. Every page is a client component;
all data comes from the QubeSight control-plane REST API under `/api/v1`, which the Next.js server proxies.

The UI contains every screen of both editions. Which screens are available is decided by the server: the UI
asks `/api/v1/system/capabilities` and shows Enterprise-only pages and tabs only when the matching capability is
enabled (see "Editions" below). The UI holds no licence keys and does no licence verification.

## Requirements

- Node.js 24 LTS (22.18 or newer also works; a few tests load `.ts` files with Node's built-in type stripping and
  skip themselves on older versions).
- npm (the lock file is `package-lock.json`; all packages come from the public npm registry).
- A running QubeSight control-plane to talk to. Without one the UI starts, but every page shows an API error.

## Quick start

```bash
npm ci
cp .env.example .env.local          # set BACKEND_URL to your control-plane
npm run dev                         # http://localhost:3000
```

Sign in with an account of that QubeSight installation. Session cookies and the CSRF token are issued by the API
through the proxy, so the browser only ever talks to the UI origin.

### Running against an API

The Next.js server rewrites `/api/v1/:path*` to `${BACKEND_URL}/api/v1/:path*` (`next.config.mjs`).

| Variable | Default | Purpose |
| --- | --- | --- |
| `BACKEND_URL` | `http://control-plane:8080` | Base URL of the control-plane API. `npm run dev` reads it at start; `next build` fixes it in the rewrite table, so a production build must be made with the right value. |
| `NEXT_DIST_DIR` | `.next-dev` in development, `.next` otherwise | Build output directory, so `next dev` and `next build` never share one. |
| `NEXT_PUBLIC_QUBESIGHT_VERSION` | unset | Version string shown in the UI; the container build sets it. |
| `PORT`, `HOSTNAME` | `3000`, `0.0.0.0` in the container | Listening address of the production server. |

If the API uses a self-signed certificate, the proxy refuses it; either point `BACKEND_URL` at the plain HTTP
listener inside a trusted network or trust the certificate authority with `NODE_EXTRA_CA_CERTS`.

### Production build and container

```bash
BACKEND_URL=http://api.example.com:8080 npm run build      # standalone server in .next/standalone
cp -r .next/static .next/standalone/.next/ && node .next/standalone/server.js
docker build --build-arg QUBESIGHT_VERSION=1.2.3 --build-arg BACKEND_URL=http://api.example.com:8080 -t qubesight-ui .
docker run -p 3000:3000 qubesight-ui
```

The container writes `public/version.json` at build time; the update service and open browser tabs use it to
detect a new version. The runtime image contains only Node.js and the standalone server (npm and corepack are
removed).

## Scripts

| Command | What it does |
| --- | --- |
| `npm run dev` / `build` / `start` | Next.js development server, production build, production server. |
| `npm run check` | Type check (`tsc --noEmit`). |
| `npm run lint` | ESLint (Next.js core-web-vitals + TypeScript rules). |
| `npm test` | Every static test in `scripts/*.test.cjs` (no backend, no browser). |
| `npm run check:i18n` | Every user-visible text goes through `t()`, and the TR and EN dictionaries have the same keys. |
| `npm run check:design` | Design-language rules (colours, spacing, components) for files already brought into scope. |
| `npm run test:text-budget` | Always-visible description text per screen stays within budget. |
| `npm run check:tailwind` | Finds Tailwind classes that silently generate no CSS. |
| `npm run check:oss` | Publication hygiene: no private addresses, internal names, personal e-mail addresses or secrets; English comments. |
| `npm run notices` / `check:notices` | Regenerate / verify `THIRD_PARTY_NOTICES.md`. |

## Tests

- **Static tests** (`scripts/*.test.cjs`): plain Node scripts that read the source, transpile single modules with
  the TypeScript compiler, or render components on the server. Run one with `node scripts/<name>.test.cjs` or all
  with `npm test`.
- **Contract tests against the server sources**: some static tests also compare the UI with the control-plane
  sources (Go code, OpenAPI files, CI workflow) that live next to `ui/` in the QubeSight monorepo. Outside the
  monorepo those checks print `SKIP ... (server sources not present: standalone UI checkout)` and the rest of the
  test still runs (`scripts/lib/monorepo.cjs`).
- **Browser smoke scripts** (`scripts/*-smoke.cjs`, `overflow-audit.cjs`, `text-budget-browser-audit.cjs`): drive a
  real browser with `puppeteer-core` against a running UI and API. They need a local Chrome/Chromium
  (`BROWSER_EXECUTABLE_PATH`), `QS_UI_URL`, `QS_API_URL` and a test account (`QS_SMOKE_USER`,
  `QS_SMOKE_PASSWORD`). Some of them change data (they say so in their header); run them only against a test
  installation. `setup02d-browser-smoke.cjs` and `tls-ui-smoke.cjs` also need the monorepo (setup binary, Go
  tooling) and do not work in a standalone checkout.

## Project layout

```
src/app/            routes (App Router); hub pages group related screens as tabs
src/components/     screens and shared UI, one folder per area (assurance, guardium, pipeline, reports, ...)
src/components/ui/  shared building blocks (cards, tables, dialogs, form fields, hints)
src/lib/            API client, auth/session, capabilities, navigation model, formatting helpers
src/i18n/           translation core; dictionaries/ holds one <area>.tr.ts and <area>.en.ts pair per area
scripts/            checks, static tests, browser smoke scripts, generators
```

The navigation (sidebar, hub tabs and route guards) is derived from one model in `src/lib/nav.ts`. Old page
addresses are redirected to their current hub tab in `next.config.mjs`, so bookmarks keep working.

## Editions

Capabilities come from `/api/v1/system/capabilities` (`src/lib/capabilities.ts`). Routes are guarded by
`CAPABILITY_ROUTE_MATRIX` and `src/components/CapabilityRouteGuard.tsx`, tabs and menu entries by the gates in
`src/lib/nav.ts`, and Enterprise-only panels show `src/components/edition/EnterpriseLock.tsx` instead of their
content. Unknown or missing capabilities count as disabled. These checks only shape the interface: the server
enforces the edition on every API call.

## Internationalisation

- The UI ships in Turkish (`tr`) and English (`en`). The language is the user's choice in the browser, otherwise
  the installation's default language, otherwise Turkish (`src/i18n/resolveLocale.ts`).
- No user-visible text in components: use `t('area.key')` and add the key to both `<area>.tr.ts` and
  `<area>.en.ts`. `npm run check:i18n` fails on a missing key or a bare string.
- Turkish texts follow the term standard checked by `scripts/tr-terms.test.cjs`.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md). Third-party packages and their licences are listed in
[THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).

## Licence

The licence of this code has not been chosen yet. Until a `LICENSE` file is added, no licence is granted.

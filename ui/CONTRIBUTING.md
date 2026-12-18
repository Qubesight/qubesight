# Contributing to the QubeSight UI

Thank you for helping. This page lists the rules a change must follow; most of them are enforced by the check
scripts, so run the checks before opening a pull request.

## Before you push

```bash
npx tsc --noEmit --incremental false
npm run lint
npm run check:i18n
npm run check:design
npm run check:tailwind     # classes that generate no CSS
npm run test:text-budget
npm run check:oss
npm run check:notices      # only when package-lock.json changed
npm test                   # every scripts/*.test.cjs
```

All of them must pass. A change in behaviour comes with a test in `scripts/` (a static `*.test.cjs` that needs no
backend, or a browser smoke script when the behaviour can only be seen in a real browser).

## Code

- TypeScript, React function components, Tailwind CSS. Every page is a client component and talks to the API only
  through the helpers in `src/lib/api.ts` (they add the CSRF header, retry, cache and translate API errors).
- Use the shared components in `src/components/ui/` (cards, panels, tables, dialogs, form fields, hints) instead of
  hand-rolled markup.
- No `any` where the type is known, no unused exports, no commented-out code.
- Comments are in English, plain ASCII, and explain why the code is the way it is. History ("fixed in version X",
  "found in test round Y") belongs in the commit message, not in the code.
- No real environment data anywhere, including tests and placeholders: use `example.com`, `db01.example.com`,
  `192.0.2.x` / `198.51.100.x` addresses and "Acme" as an organisation name. `npm run check:oss` rejects private
  addresses, personal e-mail addresses, home-directory paths and secrets.

## Editions and permissions

- A screen that belongs to an Enterprise capability stays behind the capability checks (`src/lib/capabilities.ts`,
  `src/lib/nav.ts`, `CapabilityRouteGuard`, `EnterpriseLock`). Never weaken or bypass them in the UI; the server
  enforces editions and roles, the UI only mirrors that.
- Navigation entries, hub tabs and route guards come from the single model in `src/lib/nav.ts`; add new screens
  there, not by hand in the sidebar.

## Texts and languages

- Every user-visible string goes through `t('area.key')`. Add the key to both `src/i18n/dictionaries/<area>.tr.ts`
  and `<area>.en.ts`; the key sets must be identical (`npm run check:i18n`).
- Turkish texts follow the term standard (`scripts/tr-terms.test.cjs`): for example the standard words for
  enabled/disabled, column and collector. Deliberate exceptions are listed in that script with a reason.
- Keep always-visible text short: a screen has one subtitle and at most two short description lines; longer
  explanations go into an info hint (`npm run test:text-budget`, ratchet file `scripts/text-budget.allow.json`).

## Design language

`npm run check:design` rejects, in every file under `src/`: blur backdrops, pulsing animations, gradients, extra
large radii, coloured left-border accents, shadows other than the overlay shadow, text smaller than 12 px, raw
colour values (use the theme tokens), emoji, tertiary ink on data values and panels nested in panels. Justified
exceptions go into `scripts/check-design.allow.json` with a reason.

## Allow lists only shrink

`scripts/text-budget.allow.json`, `scripts/check-design.allow.json` and `scripts/oss-hygiene.allow.json` record
known exceptions. A change may remove entries or lower numbers (`--update` where the script offers it), never add
new ones without a reason the reviewer agrees with.

## Third-party packages

Add a dependency only when it is needed, prefer permissive licences (MIT, ISC, BSD, Apache-2.0), and regenerate
the notices with `npm run notices`. `npm run check:notices` fails on a licence that has not been reviewed.

## Licence of contributions

The project licence has not been chosen yet; contribution terms will be added together with it.
Source files carry no licence header today. Do not add one: when the licence is chosen, the header policy (for
example a one-line `SPDX-License-Identifier` comment per file) will be applied to all files at once.

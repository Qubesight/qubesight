# Node 24 (LTS).
FROM node:24-alpine AS builder

WORKDIR /app
COPY package*.json ./
# The post-install analytics call of the swagger-ui-dist (API docs) dependency is disabled: the install makes no requests outside the network.
ENV SCARF_ANALYTICS=false
# 2.0.141: `next build` sends anonymous usage events to telemetry.nextjs.org unless this is set (docs/plans/REDPANDA_UPGRADE_2_0_141.md, "Other components"); a build on the
# customer's server (install from source) must not call out. The running server (node server.js) never sends them.
ENV NEXT_TELEMETRY_DISABLED=1
RUN npm ci

COPY . .
# Version stamp: the update service verifies from /version.json that the new copy is really running the expected version,
# and the UI notices from it that the version changed while a page is open (the package's own version is embedded via NEXT_PUBLIC_QUBESIGHT_VERSION).
ARG QUBESIGHT_VERSION=dev
# (QUBESIGHT_BUILD=official|source is the edition label the release scripts pass to every image, not a build stamp: it is not written.)
# Build stamp of NON-release builds (e.g. "dev-1581eaf8e"): reported by the running UI in /version.json so the cluster table shows what really runs.
ARG QUBESIGHT_BUILD=
# API the production server proxies /api/v1 to; Next.js fixes the rewrite target at build time.
ARG BACKEND_URL=http://control-plane:8080
RUN case "${QUBESIGHT_VERSION}" in *[!0-9A-Za-z._+-]*) echo "QUBESIGHT_VERSION may only contain letters, digits and . _ + -" >&2; exit 1;; esac && mkdir -p public && case "${QUBESIGHT_BUILD}" in *[!0-9A-Za-z._+-]*) echo "QUBESIGHT_BUILD may only contain letters, digits and . _ + -" >&2; exit 1;; esac && case "${QUBESIGHT_BUILD}" in official|source) QUBESIGHT_BUILD="" ;; esac && if [ -n "${QUBESIGHT_BUILD}" ]; then printf '{"version":"%s","build":"%s"}' "${QUBESIGHT_VERSION}" "${QUBESIGHT_BUILD}"; else printf '{"version":"%s"}' "${QUBESIGHT_VERSION}"; fi > public/version.json && NEXT_PUBLIC_QUBESIGHT_VERSION="${QUBESIGHT_VERSION}" npm run build
# Third-party licence texts for the runtime image: the build strips licence comments from the bundles and the standalone output copies
# no LICENSE files, so the texts of every runtime npm package (and of every package the standalone trace copies, e.g. typescript, sharp
# and its libvips build) are collected here. Name/version/licence list: THIRD_PARTY_NOTICES.md (scripts/third-party-notices.cjs).
RUN set -e; out=/app/third-party-licenses/npm; mkdir -p "$out"; \
    { npm ls --omit=dev --all --parseable 2>/dev/null || true; \
      find .next/standalone/node_modules -maxdepth 3 -name package.json | sed 's#/package.json$##; s#^\.next/standalone/#/app/#'; } \
    | grep '/node_modules/' | sort -u | while read -r d; do \
        [ -d "$d" ] || continue; n="${d##*/node_modules/}"; \
        for f in "$d"/*; do case "${f##*/}" in [Ll][Ii][Cc][Ee][Nn][CcSs][Ee]*|[Cc][Oo][Pp][Yy][Ii][Nn][Gg]*|[Nn][Oo][Tt][Ii][Cc][Ee]*|ThirdPartyNotice*|THIRD-PARTY*) mkdir -p "$out/$n"; cp "$f" "$out/$n/";; esac; done; \
        case "$n" in @img/sharp-libvips-*) mkdir -p "$out/$n"; cp "$d/README.md" "$d/versions.json" "$out/$n/";; esac; \
      done; \
    if [ -d node_modules/next/dist/compiled ]; then (cd node_modules/next/dist/compiled && find . -maxdepth 3 -type f \( -iname 'license*' -o -iname 'notice*' \) \
      | while read -r f; do mkdir -p "$out/next/dist/compiled/$(dirname "$f")"; cp "$f" "$out/next/dist/compiled/$f"; done); fi; \
    cp THIRD_PARTY_NOTICES.md /app/third-party-licenses/ && cp -R third_party/licenses/. /app/third-party-licenses/

FROM node:24-alpine AS runner
# The runtime image only runs "node server.js": the npm/npx/corepack/yarn shipped with the image are not used and their own dependencies
# (tar, glob, minimatch, cross-spawn...) produce findings in CVE scans; they are removed. "apk upgrade": fixes released after the base.
RUN apk upgrade --no-cache \
 && rm -rf /usr/local/lib/node_modules/npm /usr/local/lib/node_modules/corepack /usr/local/bin/npm /usr/local/bin/npx \
      /usr/local/bin/corepack /usr/local/bin/yarn /usr/local/bin/yarnpkg /opt/yarn-* /root/.npm
# Exact OS package set as installed (name-version, origin, licence) for the corresponding-source archive and the written offer
# (scripts/release/make-source-archive.sh reads it back from the shipped image).
RUN mkdir -p /usr/share/doc/qubesight-image && cp /etc/alpine-release /usr/share/doc/qubesight-image/alpine-release \
 && apk list --installed 2>/dev/null | sort > /usr/share/doc/qubesight-image/os-packages.txt && test -s /usr/share/doc/qubesight-image/os-packages.txt \
 && node --version > /usr/share/doc/qubesight-image/node-version
ARG QUBESIGHT_VERSION=dev
LABEL org.opencontainers.image.title="qubesight-ui" org.opencontainers.image.version="${QUBESIGHT_VERSION}"
WORKDIR /app

ENV NODE_ENV=production
ENV NEXT_TELEMETRY_DISABLED=1
# The Next standalone server binds to the HOSTNAME environment variable; since Docker sets it to the container id it
# does not listen on 127.0.0.1 and the healthcheck would fail. Listen on all interfaces.
ENV HOSTNAME=0.0.0.0
ENV PORT=3000

COPY --from=builder /app/public ./public
COPY --from=builder /app/.next/standalone ./
COPY --from=builder /app/.next/static ./.next/static
COPY --from=builder /app/third-party-licenses /usr/share/licenses/qubesight-ui

EXPOSE 3000
HEALTHCHECK --interval=5s --timeout=3s --retries=3 CMD wget -q -O - http://127.0.0.1:3000/ || exit 1

CMD ["node", "server.js"]

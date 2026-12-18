FROM golang:1.27.5-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG QUBESIGHT_VERSION=dev
# 2.0.140: "official" is given only in the official release build (make-release-patch.sh, make-offline-bundle.sh); the default is "source". It is a label, not a trust boundary (internal/buildinfo).
ARG QUBESIGHT_BUILD=source
# 2.0.140 OSS phase B: "official" = Enterprise code compiled in (-tags ee); "source" = Community code only. An official build whose binary lacks the ee tag fails here.
RUN case "${QUBESIGHT_BUILD}" in official|source) ;; *) echo "QUBESIGHT_BUILD official ya da source olmalı" >&2; exit 1;; esac && case "${QUBESIGHT_VERSION}" in *[!0-9A-Za-z._+-]*) echo "QUBESIGHT_VERSION yalnız harf, rakam ve . _ + - içerebilir" >&2; exit 1;; esac && CGO_ENABLED=0 GOOS=linux go build -tags "production$([ "${QUBESIGHT_BUILD}" = official ] && echo ,ee)" -ldflags "-X main.buildVersion=${QUBESIGHT_VERSION} -X github.com/qubesight/control-plane/internal/buildinfo.Type=${QUBESIGHT_BUILD}" -o /bin/qubesight-worker ./worker && { [ "${QUBESIGHT_BUILD}" != official ] || go version -m /bin/qubesight-worker | grep -Eq 'build[[:space:]]+-tags=.*(^|,)ee($|,)' || { echo "official build without the ee tag" >&2; exit 1; }; }

FROM alpine:3.24 AS runtime
# The package layer is independent of the version: QUBESIGHT_VERSION is defined after it, so it comes from the cache and is not shipped in a delta patch (the control-plane Dockerfile).
# "apk upgrade": security fixes released after the base tag (scripts/security/cve-scan.sh).
RUN apk upgrade --no-cache && apk add --no-cache gnupg tzdata ca-certificates bash curl
# Exact OS package set as installed (name-version, origin, licence) for the corresponding-source archive and the written offer
# (scripts/release/make-source-archive.sh reads it back from the shipped image).
RUN mkdir -p /usr/share/doc/qubesight-image && cp /etc/alpine-release /usr/share/doc/qubesight-image/alpine-release \
 && apk list --installed 2>/dev/null | sort > /usr/share/doc/qubesight-image/os-packages.txt && test -s /usr/share/doc/qubesight-image/os-packages.txt
ENV TZ=Europe/Istanbul
# Third-party notices: licence/NOTICE files of the linked Go modules, plus the written source offer for the GPL/LGPL packages of the
# base image (scripts/third-party-notices.cjs keeps them current; THIRD_PARTY_NOTICES.md lists them). Only go/: this image contains
# neither llama.cpp nor a language model, so their texts stay in the control-plane image.
COPY third_party/NOTICE-go.txt /usr/share/licenses/qubesight/NOTICE.txt
COPY third_party/licenses/go/ /usr/share/licenses/qubesight/go/
ARG QUBESIGHT_VERSION=dev
LABEL org.opencontainers.image.title="qubesight-worker" org.opencontainers.image.version="${QUBESIGHT_VERSION}"
# The image's version (QUBESIGHT_VERSION) in the container's environment too: compose/.env does not supply it (on a patch the version in .env may not be this image's).
ENV QUBESIGHT_VERSION=${QUBESIGHT_VERSION}
COPY --from=builder /bin/qubesight-worker /usr/local/bin/qubesight-worker
RUN chmod +x /usr/local/bin/qubesight-worker
EXPOSE 8088 162/udp
HEALTHCHECK --interval=5s --timeout=3s --retries=3 CMD curl -f http://localhost:8088/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/qubesight-worker"]

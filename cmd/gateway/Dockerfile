# Front gateway: publishes the UI and API, moves traffic between copies during an update (internal/gateway).
FROM golang:1.27.5-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG QUBESIGHT_VERSION=dev
RUN case "${QUBESIGHT_VERSION}" in *[!0-9A-Za-z._+-]*) echo "QUBESIGHT_VERSION yalnız harf, rakam ve . _ + - içerebilir" >&2; exit 1;; esac && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w -X main.Version=${QUBESIGHT_VERSION}" -o /bin/qubesight-gateway ./gateway

FROM alpine:3.24 AS runtime
# "apk upgrade": security fixes released after the base tag (scripts/security/cve-scan.sh).
RUN apk upgrade --no-cache
# Exact OS package set as installed (name-version, origin, licence) for the corresponding-source archive and the written offer
# (scripts/release/make-source-archive.sh reads it back from the shipped image).
RUN mkdir -p /usr/share/doc/qubesight-image && cp /etc/alpine-release /usr/share/doc/qubesight-image/alpine-release \
 && apk list --installed 2>/dev/null | sort > /usr/share/doc/qubesight-image/os-packages.txt && test -s /usr/share/doc/qubesight-image/os-packages.txt
# Third-party notices: licence/NOTICE files of the linked Go modules, plus the written source offer for the GPL/LGPL packages of the
# base image (scripts/third-party-notices.cjs keeps them current; THIRD_PARTY_NOTICES.md lists them). Only go/: this image contains
# neither llama.cpp nor a language model, so their texts stay in the control-plane image.
COPY third_party/NOTICE-go.txt /usr/share/licenses/qubesight/NOTICE.txt
COPY third_party/licenses/go/ /usr/share/licenses/qubesight/go/
ARG QUBESIGHT_VERSION=dev
LABEL org.opencontainers.image.title="qubesight-gateway" org.opencontainers.image.version="${QUBESIGHT_VERSION}"
COPY --from=builder /bin/qubesight-gateway /usr/local/bin/qubesight-gateway
# HTTPS certificate store: an empty named volume takes over ownership of this directory the first time it is attached (the gateway runs unprivileged).
# /seed is the read-only mount point of the initial certificate (secrets/tls) left by the installation.
RUN mkdir -p /tls /seed && chown 65534:65534 /tls && chmod 700 /tls
# Unprivileged user: ports 8080/8081/9091 are above 1024.
USER 65534:65534
EXPOSE 8080 8081 9091
HEALTHCHECK --interval=5s --timeout=3s --retries=5 CMD ["/usr/local/bin/qubesight-gateway", "-healthcheck"]
ENTRYPOINT ["/usr/local/bin/qubesight-gateway"]

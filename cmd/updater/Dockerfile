# Update service: verifies signed patch packages and applies them to the stack (internal/updater).
# This image contains the Docker CLI + Compose plugin; only the `updater` service in compose runs it, with the Docker socket.
# Runtime base (an ARG used in FROM must be declared before the first FROM; see the comment above the runtime stage).
ARG UPDATER_BASE=alpine:3.24
FROM golang:1.27.5-alpine AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG QUBESIGHT_VERSION=dev
RUN case "${QUBESIGHT_VERSION}" in *[!0-9A-Za-z._+-]*) echo "QUBESIGHT_VERSION yalnız harf, rakam ve . _ + - içerebilir" >&2; exit 1;; esac && CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags "-s -w -X github.com/qubesight/control-plane/internal/updater.Version=${QUBESIGHT_VERSION}" -o /bin/qubesight-updater ./updater

# Base: Alpine 3.24 like every other product image (3.20 reached end of life on 2026-04-01 and shipped docker-cli 26.1.5 / compose 2.27.0, both unsupported upstream).
# The earlier reason to stay on 3.20 was that docker-cli 29 / compose 5 had not been tried against customers' older Docker and podman APIs. That check is now a lab gate
# of the 2.0.141 release (docs/plans/VENDOR_IMAGES_2_0_141.md 4.7: Docker 20.10/24/25/28/29 and podman 4/5 hosts, a real patch apply and rollback, and "compose up" must not recreate
# services that a 2.0.140 updater created). If a host family fails it, the fallback needs no code change: build with --build-arg UPDATER_BASE=alpine:3.22
# (docker-cli 28.3.3, compose 2.36.2; end of life 2027-05-01) or alpine:3.23 (29.5.2 / 2.40.3). Security fixes arrive with "apk upgrade".
FROM ${UPDATER_BASE} AS runtime
ARG QUBESIGHT_VERSION=dev
LABEL org.opencontainers.image.title="qubesight-updater" org.opencontainers.image.version="${QUBESIGHT_VERSION}"
RUN apk upgrade --no-cache && apk add --no-cache docker-cli docker-cli-compose ca-certificates tzdata curl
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
COPY --from=builder /bin/qubesight-updater /usr/local/bin/qubesight-updater
EXPOSE 9090
HEALTHCHECK --interval=10s --timeout=3s --retries=5 CMD curl -fsS http://127.0.0.1:9090/healthz || exit 1
ENTRYPOINT ["/usr/local/bin/qubesight-updater"]
CMD ["serve"]

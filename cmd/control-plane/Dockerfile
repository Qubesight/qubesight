FROM golang:1.27.5-alpine AS builder
WORKDIR /app
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG QUBESIGHT_VERSION=dev
# 2.0.140: "official" is given only in the official release build (make-release-patch.sh, make-offline-bundle.sh); the default is "source". It is a label, not a trust boundary (internal/buildinfo).
ARG QUBESIGHT_BUILD=source
# 2.0.140 OSS phase B: "official" = Enterprise code compiled in (-tags ee); "source" = Community code only. An official build whose binary lacks the ee tag fails here.
RUN case "${QUBESIGHT_BUILD}" in official|source) ;; *) echo "QUBESIGHT_BUILD official ya da source olmalı" >&2; exit 1;; esac && case "${QUBESIGHT_VERSION}" in *[!0-9A-Za-z._+-]*) echo "QUBESIGHT_VERSION yalnız harf, rakam ve . _ + - içerebilir" >&2; exit 1;; esac && CGO_ENABLED=0 GOOS=linux go build -tags "production$([ "${QUBESIGHT_BUILD}" = official ] && echo ,ee)" -ldflags "-X main.buildVersion=${QUBESIGHT_VERSION} -X github.com/qubesight/control-plane/internal/buildinfo.Type=${QUBESIGHT_BUILD}" -o /bin/control-plane . && { [ "${QUBESIGHT_BUILD}" != official ] || go version -m /bin/control-plane | grep -Eq 'build[[:space:]]+-tags=.*(^|,)ee($|,)' || { echo "official build without the ee tag" >&2; exit 1; }; }

# llama.cpp server: the optional question-answer assistant (compose "assistant" profile) runs the binary in this image on the GGUF model the customer
# puts in the models volume. No model goes into the image and none is downloaded. Until 2.0.80 an embedding model for Threat Analysis was here too; it was removed.
# On x86-64 it is built with AVX2/FMA/F16C (the GGML_NATIVE=OFF default).
FROM alpine:3.24 AS embed-builder
RUN apk add --no-cache build-base cmake git linux-headers
ARG LLAMA_CPP_REF=b13263
RUN git clone --depth 1 --branch "${LLAMA_CPP_REF}" https://github.com/ggml-org/llama.cpp /src
WORKDIR /src
# The web UI is not built/downloaded (LLAMA_USE_PREBUILT_UI=OFF, LLAMA_BUILD_UI=OFF): the server already runs with --no-webui. When enabled, the build
# downloaded the UI package from Hugging Face; in a shallow clone the version "b1" was resolved and fell back to "latest", and when the latest package did not match the
# files the pinned ref expects (workbox[hash].js) the clean build had been failing since 18.11.2026 (2.0.101 AMI build). The build now needs no external download.
RUN cmake -B build -DCMAKE_BUILD_TYPE=Release -DBUILD_SHARED_LIBS=OFF -DGGML_NATIVE=OFF -DGGML_OPENMP=OFF \
      -DLLAMA_CURL=OFF -DLLAMA_OPENSSL=OFF -DLLAMA_BUILD_TESTS=OFF -DLLAMA_BUILD_EXAMPLES=OFF -DLLAMA_BUILD_SERVER=ON \
      -DLLAMA_USE_PREBUILT_UI=OFF -DLLAMA_BUILD_UI=OFF \
 && cmake --build build --target llama-server -j"$(nproc)" \
 && strip build/bin/llama-server

# Runtime base: Alpine 3.20 support ended in April 2026; 3.24 and "apk upgrade" at build time (so that security fixes released after the base image's tag
# are included too). Scanning is done by scripts/security/cve-scan.sh (docs/RELEASING.md -> CVE gate).
FROM alpine:3.24 AS runtime
WORKDIR /app
# Large layers that do not change from version to version come first: packages and the server. QUBESIGHT_VERSION is defined AFTER them: if it were defined first
# it would enter the RUN step's environment, break the cache on every version, and these layers would be regenerated and shipped with every patch (delta patch,
# docs/RELEASING.md). To refresh the Alpine packages: docker buildx build --no-cache-filter <last stage> or clear the cache and build.
RUN apk upgrade --no-cache && apk add --no-cache curl ca-certificates tzdata postgresql16-client libstdc++
# Exact OS package set as installed (name-version, origin, licence) for the corresponding-source archive and the written offer
# (scripts/release/make-source-archive.sh reads it back from the shipped image).
RUN mkdir -p /usr/share/doc/qubesight-image && cp /etc/alpine-release /usr/share/doc/qubesight-image/alpine-release \
 && apk list --installed 2>/dev/null | sort > /usr/share/doc/qubesight-image/os-packages.txt && test -s /usr/share/doc/qubesight-image/os-packages.txt
ENV TZ=Europe/Istanbul
COPY --from=embed-builder /src/build/bin/llama-server /app/embed/llama-server
COPY third_party/embed/NOTICE /app/embed/NOTICE
# Third-party notices: licence/NOTICE files of the linked Go modules, and of llama.cpp, plus the written source offer for the GPL/LGPL packages of the base image (scripts/third-party-notices.cjs keeps them current; THIRD_PARTY_NOTICES.md lists them).
COPY third_party/NOTICE.txt /usr/share/licenses/qubesight/NOTICE.txt
COPY third_party/licenses/ /usr/share/licenses/qubesight/
ARG QUBESIGHT_VERSION=dev
LABEL org.opencontainers.image.title="qubesight-control-plane" org.opencontainers.image.version="${QUBESIGHT_VERSION}"
# The image's version (QUBESIGHT_VERSION) in the container's environment too: compose/.env does not supply it (on a patch the version in .env may not be this image's).
ENV QUBESIGHT_VERSION=${QUBESIGHT_VERSION}
COPY --from=builder /bin/control-plane .
EXPOSE 8080
HEALTHCHECK --interval=5s --timeout=3s --retries=3 CMD curl -f http://localhost:8080/healthz || exit 1
CMD ["./control-plane"]

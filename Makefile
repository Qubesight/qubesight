.PHONY: help install setup-web test-installer build build-backend build-worker build-setup build-updater build-gateway build-ui check test test-unit test-ui clean

QUBESIGHT_GO_CACHE ?= /tmp/qubesight-go-cache
# Go build tags. This source tree builds the Community edition (no Enterprise code is in it). The official packages are built
# from a larger private tree; building from source is for people who want to inspect or change the code.
QUBESIGHT_GO_TAGS ?= production

help:
	@echo "QubeSight make targets (Community source tree):"
	@echo "  make install        - clean install with ./install.sh (generates secrets, builds the images, starts docker compose, verifies health)"
	@echo "  make setup-web      - install from the browser (same as npm run setup)"
	@echo "  make build          - build control-plane, worker, setup wizard and UI"
	@echo "  make build-backend  - control-plane only        (output: bin/control-plane)"
	@echo "  make build-worker   - worker only               (output: bin/qubesight-worker)"
	@echo "  make build-setup    - setup wizard only         (output: bin/qubesight-setup)"
	@echo "  make build-updater  - update service only"
	@echo "  make build-gateway  - front door only"
	@echo "  make build-ui       - web UI only (next build)"
	@echo "  make check          - go vet and the UI type check"
	@echo "  make test-unit      - Go tests (the integration tests need PostgreSQL and ClickHouse: scripts/ci/test-services.sh up)"
	@echo "  make test-ui        - UI unit tests"
	@echo "  make test-installer - web installer tests (fake docker)"
	@echo "  make clean          - remove build output"

install:
	./install.sh

setup-web:
	node scripts/installer/server.mjs

test-installer:
	node --test scripts/installer/test/*.test.mjs

build: build-backend build-worker build-setup build-ui

build-backend:
	mkdir -p bin
	cd cmd/control-plane && GOCACHE="$(QUBESIGHT_GO_CACHE)" go build -tags "$(QUBESIGHT_GO_TAGS)" -v -o ../../bin/control-plane .

build-worker:
	mkdir -p bin
	cd cmd/control-plane && GOCACHE="$(QUBESIGHT_GO_CACHE)" go build -tags "$(QUBESIGHT_GO_TAGS)" -v -o ../../bin/qubesight-worker ./worker

build-setup:
	mkdir -p bin
	cd cmd/control-plane && GOCACHE="$(QUBESIGHT_GO_CACHE)" go build -tags "$(QUBESIGHT_GO_TAGS)" -v -o ../../bin/qubesight-setup ./setup

build-updater:
	mkdir -p bin
	cd cmd/control-plane && GOCACHE="$(QUBESIGHT_GO_CACHE)" go build -v -o ../../bin/qubesight-updater ./updater

build-gateway:
	mkdir -p bin
	cd cmd/control-plane && GOCACHE="$(QUBESIGHT_GO_CACHE)" go build -v -o ../../bin/qubesight-gateway ./gateway

build-ui:
	cd ui && npm ci && npm run build

check:
	cd cmd/control-plane && GOCACHE="$(QUBESIGHT_GO_CACHE)" go vet ./...
	cd ui && npm run check

test: test-unit test-ui

test-unit:
	cd cmd/control-plane && GOCACHE="$(QUBESIGHT_GO_CACHE)" go test -count=1 -p 1 ./...

test-ui:
	cd ui && npm test

clean:
	rm -rf bin/

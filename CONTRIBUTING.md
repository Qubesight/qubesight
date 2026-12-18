# Contributing to QubeSight

Thank you for your interest. QubeSight is source-available under the [Business Source License 1.1](LICENSE);
this repository holds the Community edition. The official builds also contain Enterprise features that a licence key
turns on; those are developed in a private repository and are not part of this one.

## Issues first

- **Bug reports, questions and feature requests are welcome from day one.** Use the issue templates. A good bug report
  names the version, how it was installed, what you did, what you expected and what happened (logs with secrets removed).
- **Security problems are not public issues.** Follow [SECURITY.md](SECURITY.md).
- **Code contributions:** open an issue and wait for a maintainer to agree on the approach before you write code.
  Pull requests are reviewed only after you have signed the contributor licence agreement (CLA). Small documentation
  fixes are the exception.

**The CLA.** Every release converts to the Apache License 2.0 after four years and the project also publishes an Enterprise
edition; both need broad rights from contributors (you keep your copyright). Read [docs/cla/INDIVIDUAL.md](docs/cla/INDIVIDUAL.md).
The CLA check on your first pull request asks you to comment one sentence; that signs it for all later pull requests. If you
contribute for your employer, the [corporate CLA](docs/cla/CORPORATE.md) is needed as well (send it to cla@qubesight.io).
Maintainers switch the check on after the CLA text has been reviewed by counsel (`.github/workflows/cla.yml`, repository
variable `CLA_ENABLED`); until then pull requests are not merged.

## Setting up

Requirements: Go (see `cmd/control-plane/go.mod`), Node.js 20+, Docker with Compose v2.

```bash
make check       # go vet and the UI type check
make build       # control plane, worker, setup wizard and UI
make test-unit   # Go tests; the integration tests need PostgreSQL and ClickHouse (scripts/ci/test-services.sh up)
cd ui && npm ci && npm test   # UI tests (see ui/CONTRIBUTING.md for the full list of checks)
```

`scripts/ci/test-services.sh up` starts disposable PostgreSQL, ClickHouse and MinIO containers and prints the environment
variables the Go tests read. Run Go tests with `go test -count=1 -p 1 ./...` from `cmd/control-plane`: the packages share
those services.

## What a change must satisfy

- **Tests.** A fix comes with a test that fails on the old code. A new endpoint is documented in the OpenAPI files under
  `cmd/control-plane/internal/apidocs/openapi`.
- **Editions.** A feature that belongs to Enterprise is gated by a capability on the server (`internal/capabilities`);
  hiding a menu is not enough. `TestEditionRouteManifest` lists every route and its edition and fails when a new route is
  not classified. Community must keep working without any licence.
- **No real environment data.** Use `example.com`, `db01.example.com`, `192.0.2.x` / `198.51.100.x` addresses and "Acme"
  as an organisation name. Maintainers reject private addresses, personal e-mail addresses, home paths, secrets
  and names of other vendors in pull requests.
- **Language.** User-visible text exists in English and Turkish. Code comments are in English.
- **Licence header.** New source files start with the SPDX header (`node scripts/oss/license-header.cjs --apply` adds it).
- **Third-party code.** Do not copy code from projects whose licence forbids it. New dependencies must be listed in
  `THIRD_PARTY_NOTICES.md` (maintainers run `node scripts/third-party-notices.cjs --check` in the private repository; for web UI packages run `npm run check:notices` in `ui/`).

## Conduct

Everyone taking part follows the [Code of Conduct](CODE_OF_CONDUCT.md). The names and logos of the project are covered by
[TRADEMARKS.md](TRADEMARKS.md).

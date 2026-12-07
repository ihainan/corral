**English** | [简体中文](zh-CN/development.md)

# Development

This document covers setting up a local development environment, building binaries and container images, and running Corral's test and validation suites.

See [CONTRIBUTING.md](../CONTRIBUTING.md) before opening a pull request, and [CHANGELOG.md](../CHANGELOG.md) for version history.

## Prerequisites

- Go (version specified in [`go.mod`](../go.mod))
- Node.js 22 with `corepack` enabled (`pnpm` version pinned in [`web/package.json`](../web/package.json))
- Python 3 (for third-party notice verification and Codex validation scripts)
- Docker (for the local test SSH server)

## Running locally

Start the test SSH server, build the web interface once, and run the gateway:

```sh
docker build -t corral-test-sshd test/sshd && docker run -d -p 127.0.0.1:2222:22 corral-test-sshd
make web
export CORRAL_PUBLIC_URL=http://127.0.0.1:8080 \
  CORRAL_ALLOWED_NETWORKS=127.0.0.1/32 \
  CORRAL_MASTER_KEY="$(go run ./cmd/corral genkey)"
go run ./cmd/corral serve
```

The startup log prints the one-time setup link to create the first administrator account. Add the test SSH server as host `127.0.0.1`, port `2222`, user `alice`, password `alice-pass`.

For frontend iteration without rebuilding the Go binary, point `CORRAL_STATIC_DIR` to the built web assets directory (for example `web/dist`).

To test the optional `corrald` host helper daemon locally, build its Linux binaries and point `CORRAL_CORRALD_DIR` to `dist/corrald`:

```sh
make corrald
```

## Building

Build the standalone `corral` binary (which builds and embeds the web UI):

```sh
make build
```

Build the `corrald` host helper binaries (`dist/corrald/linux-amd64/corrald` and `dist/corrald/linux-arm64/corrald`):

```sh
make corrald
```

Build the container image (the `Dockerfile` requires a positive integer `RELEASE` build argument):

```sh
docker build \
  --build-arg VERSION="$(git describe --tags --always --dirty)" \
  --build-arg RELEASE="$(git log -1 --format=%ct)" \
  --build-arg COMMIT="$(git rev-parse --short=12 HEAD)" \
  -t corral .
```

## Checks and tests

Run the full verification suite before submitting a change:

```sh
make check    # go vet, staticcheck, Go tests (incl. security suite), web typecheck, web tests, notices, style checks
make test     # go vet and Go tests only
make lint     # run staticcheck on all Go packages
make notices  # regenerate web/public/THIRD-PARTY-NOTICES.txt after changing dependencies
```

For changes affecting Codex chat mode, run the Codex validation targets as well:

```sh
make codex-check  # automated Codex regression checks
make codex-bench  # synthetic Codex log-parsing benchmarks
```

The [Codex chat validation plan](internal/codex-chat-validation.md) describes the isolated real-CLI contract tests (`make codex-contract`), browser component regressions (`make codex-browser`), and performance measurements, and distinguishes them from physical-device and real-provider testing.

## Documentation and translations

User-facing documentation is maintained in English (`README.md` and `docs/*.md`, excluding `docs/internal/`) with Simplified Chinese translations (`README.zh-CN.md` and `docs/zh-CN/<name>.md`). Each Chinese document begins with an `i18n-source` comment recording the first 12 hex characters of the SHA-256 digest of its English source file.

Whenever you edit an English document:

1. Update the matching Simplified Chinese document to keep both versions in sync.
2. Refresh the source fingerprint in the Chinese document:
   ```sh
   python3 scripts/check-docs-i18n.py --update-hash <zh-CN-file>
   ```
3. Run `python3 scripts/check-docs-i18n.py` (also enforced in CI) to verify bilingual file parity, fingerprint freshness, language switchers, relative links, and `CORRAL_*` environment variable coverage in `docs/configuration.md`.

## Third-party notices

Third-party licenses are listed in [`web/public/THIRD-PARTY-NOTICES.txt`](../web/public/THIRD-PARTY-NOTICES.txt), which is also served by the web interface. Run `make notices` whenever Go or npm dependencies change and commit the updated file.

## Releases and CI Go toolchain

`go.mod` specifies the minimum Go version (`1.26.0`), while CI and release workflows (`.github/workflows/ci.yml` and `.github/workflows/release.yml`) install the latest patch release in that minor line via `actions/setup-go` (`go-version: '1.26.x'`, `check-latest: true`) rather than pinning to `go.mod`. Release builds run `govulncheck ./...` before compiling release binaries and fail if any reachable vulnerability is detected, generate `SHA256SUMS`, and publish SLSA build provenance attestations via `actions/attest-build-provenance`.

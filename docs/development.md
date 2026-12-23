**English** | [简体中文](zh-CN/development.md)

# Development

This document covers setting up a local development environment, building binaries and container images, and running Corral's test and validation suites.

See [CONTRIBUTING.md](../CONTRIBUTING.md) before opening a pull request, and [CHANGELOG.md](../CHANGELOG.md) for version history.

## Prerequisites

- Go (version specified in [`go.mod`](../go.mod))
- Node.js 24 with `corepack` enabled (`pnpm` version pinned in [`web/package.json`](../web/package.json))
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

Brand vector source files live in `docs/brand/`, and the app and PWA icons live in `web/public/icons/`.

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

## Agent screen recognition and shared fixtures

Corral reads terminal snapshots from Claude Code, Codex, Antigravity CLI, and Devin across multiple implementations—frontend (`web/src/terminal/askScreen.ts`, `menu.ts`, `noticeDialog.ts`), Go parsers (`internal/convo/prompt_semantic.go`, `menu_enter.go`, `ask_bounds.go`), gateway steady-screen Go and POSIX `awk` paths (`internal/web/convo_panel.go`), `corrald` (`internal/corrald/agent/screen_helpers.go`), and waiting notifications (`internal/web/notify_text.go`).

### Recognition policy: lenient on decoration, strict on content

All parsers share a single decorative-line definition—[`web/src/terminal/screenDecor.ts`](../web/src/terminal/screenDecor.ts) on the frontend and [`internal/convo/screen_decor.go`](../internal/convo/screen_decor.go) in Go (kept in parity with `steadyAwk` via shared fixtures):

- **Decorative lines** (accepted before a dialog title or after a menu): blank lines; pure horizontal rules (`─━╌┄┈▔`, ≥ 8 characters); titled horizontal borders embedding arbitrary text such as a session name between rule characters (excluding `❯` and `✂`); box-drawing lines (`│╭╮╰╯┌┐└┘├┤` and framed titled borders); scroll indicators (`↑ N more line(s)` / `↓ N more line(s)`, treating `U+00A0` non-breaking space consistently as whitespace across web, Go, and POSIX `awk`); known key-hint lines (including wrapped key hints joined across up to 3 lines across web, Go, and POSIX `awk`); and known Claude Code bottom status/mode footer rows (such as `⏵⏵ auto mode on · …` and `│ Ctx …`).
- **Intentional solid-only & unindented header boundary**: tool permission header boundary scanning (`web/src/terminal/menu.ts` `promptBlock` and `internal/convo/prompt_semantic.go` `findPromptHeaderStart`) requires unindented pure solid rules (`─━▔`, excluding dashed `╌┄┈`, titled rules, and indented lines) so dashed command/diff separators or heredoc bodies containing horizontal rules and `"Bash command"` lines never truncate the displayed or verified command.
- **Strict content validation**: question text, review Q&A lines, option numbers, and option labels must parse cleanly; option numbers must be contiguous with exactly one cursor; screens containing two cursor-marked numbered menus (such as an earlier menu quoted inside question text) are rejected back to the live terminal across all parsers; any horizontal rule between `Review your answers` and the menu still rejects a stale review; pre-Enter option-text verification stays unchanged; and any line that is neither decorative nor valid content still causes recognition to fail (no silent ignoring of unknown lines).

### Shared fixture suite and variant generator

Shared fixtures live in [`testdata/screens/`](../testdata/screens/):

- Handcrafted fixtures sit directly in `testdata/screens/<name>.txt` (captured terminal text) and `testdata/screens/<name>.json` (expected `kind`, `answers`, `question`, `prompt_head`, `prompt_body`, `tabs`, `options`, `cursor`, `notice`, `notify_kind`, and optional explicit `skip` + `skip_reasons`—every skipped implementation must state a reason; silent skips fail the tests).
- Auto-generated variants live in `testdata/screens/generated/` and are produced deterministically by [`internal/testutil/screen_gen.go`](../internal/testutil/screen_gen.go) across widths 40 / 60 / 80 / 120 columns (CJK width = 2), five bottom borders (none, thin pure rule, thick `━` rule, Chinese session title, English session title), short vs. multi-line answers (continuation lines without `→`), with/without `│` gutter, with/without `↑ 1 more line`, and narrow-pane 3-line wrapped key-hint footers.

To add a new fixture:

1. Save the plain terminal text as `testdata/screens/<name>.txt` and the expected outcome as `testdata/screens/<name>.json`.
2. If an implementation intentionally does not handle that screen class, add it to `"skip"` with a clear explanation in `"skip_reasons"`.
3. If you update the variant generator in `internal/testutil/screen_gen.go`, regenerate committed variants and verify sync:
   ```sh
   go test ./internal/testutil -run TestGeneratedScreenFixturesSync -update-screen-fixtures
   go test ./internal/testutil -run TestGeneratedScreenFixturesSync
   ```
4. Run all shared fixture and cross-implementation consistency tests:
   ```sh
   node web/scripts/test-screen-fixtures.mjs
   go test ./internal/convo ./internal/web ./internal/corrald/agent -run TestScreenFixtures
   ```

## Documentation and translations

User-facing documentation is maintained in English (`README.md`, `CHANGELOG.md`, and `docs/*.md`, excluding `docs/internal/`) with Simplified Chinese translations (`README.zh-CN.md`, `CHANGELOG.zh-CN.md`, and `docs/zh-CN/<name>.md`). Each Chinese document begins with an `i18n-source` comment recording the first 12 hex characters of the SHA-256 digest of its English source file.

Every user-facing change must add its changelog entry to both `CHANGELOG.md` and `CHANGELOG.zh-CN.md` (and refresh the fingerprint in `CHANGELOG.zh-CN.md`).

Whenever you edit an English document (including `CHANGELOG.md`):

1. Update the matching Simplified Chinese document to keep both versions in sync.
2. Refresh the source fingerprint in the Chinese document:
   ```sh
   python3 scripts/check-docs-i18n.py --update-hash <zh-CN-file>
   ```
3. Run `python3 scripts/check-docs-i18n.py` (also enforced in CI and `make precheck`) to verify bilingual file parity, fingerprint freshness, language switchers, relative links, and `CORRAL_*` environment variable coverage in `docs/configuration.md`.

## Third-party notices

Third-party licenses are listed in [`web/public/THIRD-PARTY-NOTICES.txt`](../web/public/THIRD-PARTY-NOTICES.txt), which is also served by the web interface. Run `make notices` whenever Go or npm dependencies change and commit the updated file.

## Releases and CI Go toolchain

`go.mod` specifies the minimum Go version (`1.26.0`), while CI and release workflows (`.github/workflows/ci.yml` and `.github/workflows/release.yml`) install the latest patch release in that minor line via `actions/setup-go` (`go-version: '1.27.x'`, `check-latest: true`) rather than pinning to `go.mod`. Release builds run `govulncheck ./...` before compiling release binaries and fail if any reachable vulnerability is detected, generate `SHA256SUMS`, and publish SLSA build provenance attestations via `actions/attest-build-provenance`.

In `.github/workflows/ci.yml`, `internal/web` Go tests and `-race` tests are each split across four parallel shard jobs (`test-web-0` through `test-web-3` and `race-web-0` through `race-web-3`, driven by `scripts/ci-web-shard.sh`), while the remaining Go packages and non-`internal/web` checks run in `test-rest` (`make check-rest`) and `race-rest` (`scripts/ci-go-rest.sh`) alongside `lint` and `vulncheck`. Aggregator jobs keep the required status check names (`test`, `race`, and `vulncheck`) unchanged, fail if any dependency does not succeed, and verify that all four shards of each suite enumerated the same test list digest. Local contributors continue to run `make check`, `make test`, and `make race` as before.

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
RELEASE ?= $(shell git log -1 --format=%ct 2>/dev/null || echo 0)
COMMIT ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null || echo unknown)

.PHONY: precheck build corralctl corrald herdr web web-deps test race lint check check-rest notices clean codex-check codex-bench codex-contract codex-browser

build: web corralctl
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)" -o corral ./cmd/corral

corralctl:
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION) -X main.commit=$(COMMIT)" -o corralctl ./cmd/corralctl

corrald:
	rm -rf dist/corrald
	mkdir -p dist/corrald/linux-amd64 dist/corrald/linux-arm64
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION) -X main.release=$(RELEASE) -X main.commit=$(COMMIT)" -o dist/corrald/linux-amd64/corrald ./cmd/corrald
	CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags "-s -w -X main.version=$(VERSION) -X main.release=$(RELEASE) -X main.commit=$(COMMIT)" -o dist/corrald/linux-arm64/corrald ./cmd/corrald
	go run ./cmd/corrald manifest --bind-dir dist/corrald > dist/corrald/manifest.json

herdr:
	sh scripts/fetch-herdr.sh --out dist/herdr

web-deps:
	cd web && pnpm install --frozen-lockfile

web: web-deps
	cd web && pnpm run build

test:
	go vet ./...
	go test -timeout 25m ./...

race:
	go test -race -timeout 60m ./...

lint:
	@out=$$(gofmt -l $$(git ls-files '*.go')); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi
	go run honnef.co/go/tools/cmd/staticcheck@v0.8.2 ./...

# What CI checks, minus the full test run: a couple of minutes, before every
# push (scripts/pre-push.sh). The guard tests are the ones a change most
# often trips (an unregistered remote command, a workflow pin, a manifest).
precheck: lint web-deps
	go vet ./...
	go test -count=1 -run 'TestRemoteExecCallSitesAreReviewed|TestSecurity|Static|SupplyChain|Manifest|Changelog' ./cmd/... ./internal/web ./internal/corrald/...
	python3 scripts/check-docs-i18n.py
	python3 scripts/gen-notices.py --check
	cd web && pnpm run typecheck
	cd web && pnpm run test
	cd web && node scripts/check-styles.mjs

check: test lint web-deps
	cd web && pnpm run typecheck
	cd web && pnpm run test
	python3 scripts/gen-notices.py --check
	cd web && node scripts/check-styles.mjs

check-rest: web-deps
	go vet ./...
	scripts/ci-go-rest.sh -timeout 25m
	cd web && pnpm run typecheck
	cd web && pnpm run test
	python3 scripts/gen-notices.py --check
	cd web && node scripts/check-styles.mjs

codex-check:
	python3 -B -m unittest discover -s scripts -p 'test_codex_*.py'
	python3 -B scripts/codex_checks.py

codex-bench:
	go test ./internal/convo -run '^$$' -bench '^BenchmarkCodexFeed$$' -benchmem -count=5

codex-contract:
	python3 -B scripts/codex_contract.py --output "$${CORRAL_CONTRACT_OUTPUT:?set CORRAL_CONTRACT_OUTPUT to a new output directory}"

codex-browser:
	python3 -B scripts/codex_browser.py --output "$${CORRAL_BROWSER_OUTPUT:?set CORRAL_BROWSER_OUTPUT to a new output directory}"

# Regenerate the third-party notices after changing dependencies.
notices: web-deps
	python3 scripts/gen-notices.py

clean:
	rm -f corral corralctl
	find web/dist -mindepth 1 ! -name .gitkeep -delete

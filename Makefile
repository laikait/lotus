# LOTUS — Laika Optimized Transport & Unified Server
# A next-generation, cross-platform web server.
# Requires GNU make, Go (see go.mod) and, for lint/vuln, network access to install tools.

MODULE   := github.com/laikait/lotus
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo 0.0.0-dev)
COMMIT   ?= $(shell git rev-parse --short HEAD 2>/dev/null || echo unknown)
DATE     ?= $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS  := -s -w \
	-X $(MODULE)/pkg/version.Version=$(VERSION) \
	-X $(MODULE)/pkg/version.Commit=$(COMMIT) \
	-X $(MODULE)/pkg/version.Date=$(DATE)

STATICCHECK_VERSION := v0.8.2
GOVULNCHECK_VERSION := v1.10.0

PLATFORMS := linux/amd64 linux/arm64 freebsd/amd64 windows/amd64 darwin/arm64

.PHONY: all build test race vet fmt fmt-check lint vuln cross dist docs bench bench-vs check clean security reload-stress soak

all: check build

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o bin/lotus ./cmd/lotus

test:
	go test ./...

race:
	go test -race ./...

vet:
	go vet ./...

fmt:
	gofmt -s -w .

fmt-check:
	@out=$$(gofmt -s -l .); if [ -n "$$out" ]; then echo "gofmt needed:"; echo "$$out"; exit 1; fi

lint:
	go run honnef.co/go/tools/cmd/staticcheck@$(STATICCHECK_VERSION) ./...

vuln:
	go run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

cross:
	@for p in $(PLATFORMS); do \
		os=$${p%/*}; arch=$${p#*/}; ext=; [ $$os = windows ] && ext=.exe; \
		echo "building $$os/$$arch"; \
		GOOS=$$os GOARCH=$$arch CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' \
			-o bin/lotus-$$os-$$arch$$ext ./cmd/lotus || exit 1; \
	done

docs:
	go run ./tools/docgen docs/configuration/directives

bench: build
	go run ./tools/bench -lotus bin/lotus

# LOTUS next to Nginx and Apache on this machine (docs/benchmarks.md, "Comparing with Nginx and Apache"). Servers that
# are not installed are skipped; give a program with NGINX=/path or APACHE=/path.
bench-vs: build
	go run ./tools/bench -lotus bin/lotus -vs nginx,apache $(if $(NGINX),-nginx $(NGINX)) $(if $(APACHE),-apache $(APACHE))

# The Linux .deb/.rpm packages and SHA256SUMS (needs nfpm); the other installers: scripts/build-installer.ps1, build-macos-pkg.sh, build-freebsd-pkg.sh.
dist:
	bash scripts/release.sh $(VERSION)

# The named security suite: every test whose name starts with TestSecurity, in every package (docs/security-tests.md).
security:
	go test -count=1 -run "^TestSecurity" ./...

# Benchmark regression gate: the current tree against the newest tag (or REF=...) on this machine (scripts/bench-gate.sh).
bench-gate:
	bash scripts/bench-gate.sh $(REF)

# Every Fuzz target for FUZZTIME each (default 30s); crashing inputs land in testdata/fuzz/ of the package: commit them (scripts/fuzz.sh).
FUZZTIME ?= 30s
fuzz:
	bash scripts/fuzz.sh $(FUZZTIME)

# 1,000 configuration reloads under load (checklist row 14); skipped by plain `go test` (needs LOTUS_RELOAD_STRESS=1).
reload-stress: export LOTUS_RELOAD_STRESS = 1
reload-stress:
	go test -count=1 -timeout=5m -run "^TestReload1000UnderLoad$$" ./internal/server

# The 72-hour soak test (checklist row 20, spec §15.5): `make soak` runs 72 hours; `make soak SOAK_DURATION=3h SOAK_INTERVAL=30s` a shorter one (docs/soak-test.md).
SOAK_DURATION ?= 72h
SOAK_INTERVAL ?= 1m
# The runner is built and started directly (not with `go run`) so that a signal reaches it and its exit code (0 pass, 2 fail, 3 inconclusive) is not lost; make itself reports any failure as 2.
soak: build
	go build -o bin/soak ./tools/soak
	bin/soak -lotus bin/lotus -duration $(SOAK_DURATION) -interval $(SOAK_INTERVAL) -json soak-result.json

check: fmt-check vet test

clean:
	rm -rf bin dist

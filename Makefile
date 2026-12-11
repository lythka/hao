# Unified development entrypoint for the hao monorepo.
# Native C/C++/ObjC/Swift targets are declared in release/build/targets.json (release/build/build)
# and runtime/Makefile.

PYTHON ?= python3.14
GO     ?= go

.PHONY: build test ci check-specs boundaries help

help:
	@printf "Targets:\n"
	@printf "  make build        Cross-compile Go CLIs (darwin/arm64 + darwin/amd64)\n"
	@printf "  make test         Run Go unit tests with -race (without disk-image tests)\n"
	@printf "  make boundaries   Run Go package dependency boundary checks\n"
	@printf "  make check-specs  Validate all patch specs with Go hao-patch\n"
	@printf "  make ci           Run full ci/ci --here\n"

build:
	@mkdir -p build/bin/arm64 build/bin/amd64
	CGO_ENABLED=0 GOOS=darwin GOARCH=arm64 GOFLAGS=-mod=readonly $(GO) build -trimpath -buildvcs=false -o build/bin/arm64/ ./cmd/...
	CGO_ENABLED=0 GOOS=darwin GOARCH=amd64 GOFLAGS=-mod=readonly $(GO) build -trimpath -buildvcs=false -o build/bin/amd64/ ./cmd/...

test:
	GOFLAGS=-mod=readonly $(GO) vet ./core/... ./disk/... ./producers/... ./plan/... ./screens/... ./...
	GOFLAGS=-mod=readonly $(GO) test -race -count=1 ./core/... ./disk/... ./producers/... ./plan/... ./screens/... ./...

boundaries:
	GOFLAGS=-mod=readonly $(GO) test -v -count=1 ./ci/...

check-specs:
	CGO_ENABLED=0 GOFLAGS=-mod=readonly $(GO) run ./cmd/hao-patch check-specs --top .

ci:
	$(PYTHON) -I ci/ci --here

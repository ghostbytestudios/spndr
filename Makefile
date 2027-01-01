OUT ?= bin
EXE := $(shell go env GOEXE)

.PHONY: build web engine app test lint e2e quickstart clean check

build: web engine app

web:
	cd web && pnpm install --frozen-lockfile && pnpm build

engine:
	cargo build --locked --release --manifest-path engine/Cargo.toml
	mkdir -p $(OUT)
	cp engine/target/release/spndr-engine$(EXE) $(OUT)/

app:
	mkdir -p $(OUT)
	CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o $(OUT)/spndr$(EXE) ./cmd/spndr

test:
	go test -race ./...
	cargo test --locked --workspace --manifest-path engine/Cargo.toml
	cd web && pnpm test
	node --test scripts/*.test.mjs

lint:
	test -z "$$(gofmt -l cmd internal)"
	go vet ./...
	cargo fmt --check --manifest-path engine/Cargo.toml
	cargo clippy --locked --workspace --all-targets --manifest-path engine/Cargo.toml -- -D warnings
	cd web && pnpm format:check && pnpm lint && pnpm typecheck

e2e: build
	SPNDR_REQUIRE_ENGINE=1 SPNDR_E2E_BIN=$(abspath $(OUT)) go test -count=1 ./internal/e2e ./internal/switchyard

quickstart: build
	bash examples/quickstart.sh

check: lint build test e2e quickstart

clean:
	cargo clean --manifest-path engine/Cargo.toml
	go clean ./...

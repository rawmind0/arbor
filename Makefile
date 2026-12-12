.PHONY: ci fmt fmt-check tidy-check vet lint lint-fix test test-unit test-integration test-coverage test-coverage-html \
        build build-all build-linux-amd64 build-linux-arm64 build-darwin-arm64 run \
        example-validate example-plan example-build \
        release release-snapshot clean deps install help

# Variables
BINARY_NAME=arbor

# Example use cases, auto-discovered from examples/*/config.yaml.
EXAMPLES := $(patsubst examples/%/config.yaml,%,$(wildcard examples/*/config.yaml))
# Set EXAMPLE=<name> to act on a single use case; default is all of them.
EXAMPLE ?=
# The list the example-* targets iterate (one if EXAMPLE is set, else all).
example_list = $(if $(EXAMPLE),$(EXAMPLE),$(EXAMPLES))
# Set DRY=1 to simulate builds instead of running real docker.
DRY ?=

# Every check a change (and a release tag) should pass, in one go:
# formatting, go.mod, vet, lint, every test, and every example validated and
# built as a dry run.
ci: fmt-check tidy-check vet lint test example-validate
	@$(MAKE) --no-print-directory example-build DRY=1

# Development commands
fmt:
	go fmt ./...

# Fail (listing the files) when gofmt would change something.
fmt-check:
	@files=$$(gofmt -l .); if [ -n "$$files" ]; then \
		echo "gofmt would change (run make fmt):"; echo "$$files"; exit 1; fi

# Fail (showing the diff) when go.mod/go.sum are not tidy.
tidy-check:
	go mod tidy -diff

vet:
	go vet ./...

# Lint with golangci-lint (config in .golangci.yml). Install:
#   https://golangci-lint.run/welcome/install/
lint:
	golangci-lint run

lint-fix:
	golangci-lint run --fix

# Test commands
# Every test (unit and integration), with the race detector: builds run in
# parallel. Add -v with TESTFLAGS=-v.
test:
	go test -race $(TESTFLAGS) ./...

# One half of the suite.
test-unit:
	go test -race $(TESTFLAGS) ./internal/... ./cmd/...

test-integration:
	go test -race $(TESTFLAGS) ./test/integration/...

test-coverage:
	go test -cover -coverprofile=coverage.out ./internal/... ./cmd/...

test-coverage-html: test-coverage
	go tool cover -html=coverage.out

# Build commands using goreleaser
build:
	goreleaser build --single-target --clean --snapshot

build-all:
	goreleaser build --clean --snapshot

build-linux-amd64:
	GOOS=linux GOARCH=amd64 goreleaser build --single-target --clean --snapshot

build-linux-arm64:
	GOOS=linux GOARCH=arm64 goreleaser build --single-target --clean --snapshot

build-darwin-arm64:
	GOOS=darwin GOARCH=arm64 goreleaser build --single-target --clean --snapshot

# Run commands
run:
	go run . --help

# Example workflow — validate, plan, then build the examples. By default every
# example is processed; pass EXAMPLE=<name> to scope to one. Each folder's extra
# source files are auto-loaded via --sources (a no-op for single-config examples,
# and the second stack for multisource). build runs real docker by default
# (needs Docker; multiarch also needs a registry + creds); add DRY=1 to simulate.
#   make example-validate                 # all examples
#   make example-plan EXAMPLE=multiarch   # just one
#   make example-build EXAMPLE=hierarchy DRY=1
example-validate:
	@for ex in $(example_list); do \
		echo "==> validate $$ex"; \
		go run . validate --config examples/$$ex/config.yaml --sources "examples/$$ex/*.yaml" || exit 1; \
	done

example-plan:
	@for ex in $(example_list); do \
		echo "==> plan $$ex"; \
		go run . plan --config examples/$$ex/config.yaml --sources "examples/$$ex/*.yaml" || exit 1; \
	done

example-build:
	@for ex in $(example_list); do \
		echo "==> build $$ex"; \
		go run . build --config examples/$$ex/config.yaml --sources "examples/$$ex/*.yaml" $(if $(DRY),--dry-run,) || exit 1; \
	done

# Release
release:
	goreleaser release --clean

release-snapshot:
	goreleaser release --snapshot --clean

# Cleanup
clean:
	rm -rf bin/ dist/ coverage.out

# Install dependencies
deps:
	go mod download
	go mod tidy

# Install binary
install: build
	cp dist/$(BINARY_NAME)_*/$(BINARY_NAME) $$(go env GOPATH)/bin/

# Help
help:
	@echo "Available commands:"
	@echo "  ci                 - Every check: fmt-check, tidy-check, vet, lint, test, examples"
	@echo "  fmt                - Format Go code"
	@echo "  fmt-check          - Fail when gofmt would change a file"
	@echo "  tidy-check         - Fail when go.mod/go.sum are not tidy"
	@echo "  vet                - Run go vet"
	@echo "  lint               - Run golangci-lint"
	@echo ""
	@echo "Testing:"
	@echo "  test               - Run every test, with the race detector (TESTFLAGS=-v for verbose)"
	@echo "  test-unit          - Run the unit tests only"
	@echo "  test-integration   - Run the integration tests only"
	@echo "  test-coverage      - Run tests with coverage (terminal)"
	@echo "  test-coverage-html - Run tests with coverage (HTML)"
	@echo ""
	@echo "Build & Run:"
	@echo "  build              - Build binary for current platform"
	@echo "  build-all          - Build binaries for all platforms"
	@echo "  build-*            - Build for a platform (linux-amd64, linux-arm64, darwin-arm64)"
	@echo "  run                - Show CLI help"
	@echo "  release            - Create a release with goreleaser"
	@echo "  release-snapshot   - Create a snapshot release"
	@echo ""
	@echo "Examples (all by default; EXAMPLE=<use-case> for one; DRY=1 simulates):"
	@echo "  example-validate   - Validate the examples' configs, Dockerfiles and versions"
	@echo "  example-plan       - Show the examples' build plans"
	@echo "  example-build      - Build the examples (real docker; DRY=1 to simulate)"
	@echo ""
	@echo "Utilities:"
	@echo "  clean              - Clean build artifacts"
	@echo "  deps               - Download and tidy dependencies"
	@echo "  install            - Build and install binary to GOPATH"

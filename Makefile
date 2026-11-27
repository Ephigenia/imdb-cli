.DEFAULT_GOAL := help

GO ?= go
GOOS ?= $(shell $(GO) env GOOS)
GOARCH ?= $(shell $(GO) env GOARCH)
VERSION ?= dev
EXE := $(if $(filter windows,$(GOOS)),.exe,)
ARCHIVE := imdb_$(VERSION)_$(GOOS)_$(GOARCH)
VERSION_LDFLAGS := -X github.com/Ephigenia/imdb-cli/internal/cli.version=$(VERSION)
GOVULNCHECK_VERSION ?= v1.10.0

.PHONY: help build install run test test-race benchmark coverage fmt fmt-check vet lint workflow-lint vuln check tidy dist clean

help:
	@printf '%s\n' \
		'build       Build the local binary without CGO' \
		'install     Install imdb into GOBIN (or GOPATH/bin)' \
		'run         Run imdb (pass ARGS="search ...")' \
		'test        Run the test suite' \
		'test-race   Run tests with the race detector' \
		'benchmark   Benchmark indexed search on a synthetic dataset' \
		'coverage    Run race-enabled tests and write coverage.out' \
		'fmt         Format Go source files' \
		'lint        Check formatting, go vet, and golangci-lint' \
		'workflow-lint Run GitHub Actions workflows through actionlint' \
		'vuln        Scan dependencies and code with govulncheck' \
		'check       Run lint, race-enabled tests, and build' \
		'tidy        Tidy Go module dependencies' \
		'dist        Package one release target (VERSION, GOOS, GOARCH)' \
		'clean       Remove generated binaries, coverage, and dist/'

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags="$(VERSION_LDFLAGS)" -o imdb$(EXE) ./cmd/imdb

install:
	CGO_ENABLED=0 $(GO) install -trimpath -ldflags="$(VERSION_LDFLAGS)" ./cmd/imdb

run:
	$(GO) run ./cmd/imdb $(ARGS)

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

benchmark:
	$(GO) test ./internal/cli -run '^$$' -bench '^BenchmarkSearch$$' -benchmem

coverage:
	$(GO) test -race -coverpkg=./... -coverprofile=coverage.out -covermode=atomic ./...

fmt:
	gofmt -w cmd internal

fmt-check:
	@files="$$(gofmt -l cmd internal)" || exit $$?; \
	if [ -n "$$files" ]; then \
		printf 'Run make fmt to format:\n%s\n' "$$files"; \
		exit 1; \
	fi

vet:
	$(GO) vet ./...

lint: fmt-check vet
	golangci-lint run ./...

workflow-lint:
	actionlint .github/workflows/*.yml

vuln:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION) ./...

check: lint test-race build

tidy:
	$(GO) mod tidy

dist:
	@case "$(GOOS)/$(GOARCH)" in \
		linux/amd64|linux/arm64|darwin/amd64|darwin/arm64|windows/amd64|windows/arm64) ;; \
		*) printf 'Unsupported release target: %s/%s\n' "$(GOOS)" "$(GOARCH)" >&2; exit 1 ;; \
	esac
	mkdir -p "dist/$(ARCHIVE)"
	CGO_ENABLED=0 GOOS=$(GOOS) GOARCH=$(GOARCH) $(GO) build -trimpath -ldflags="-s -w $(VERSION_LDFLAGS)" \
		-o "dist/$(ARCHIVE)/imdb$(EXE)" ./cmd/imdb
	cp README.md "dist/$(ARCHIVE)/README.md"
	@if [ "$(GOOS)" = windows ]; then \
		cd "dist/$(ARCHIVE)" && zip -q "../$(ARCHIVE).zip" imdb.exe README.md; \
	else \
		tar -czf "dist/$(ARCHIVE).tar.gz" -C "dist/$(ARCHIVE)" imdb README.md; \
	fi

clean:
	rm -f imdb imdb.exe coverage.out
	rm -rf dist

BINARY     := lemmings
BIN_DIR    := bin
PLATFORMS  := linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64
MODULE     := github.com/andreimerlescu/lemmings/v2
CMD_PKG    := ./cmd/lemmings
VERSION    := $(shell cat VERSION)
GO         := go
GOFLAGS    := -race
BENCHTIME  ?= 5s
FUZZTIME   ?= 10s
COVEROUT   := coverage.out
DEMO_ADDR      ?= 127.0.0.1:8080
DEMO_GRPC_ADDR ?= 127.0.0.1:9095
GO_BUILD_FLAGS := -trimpath
GO_LDFLAGS     := -s -w -X $(MODULE)/internal/version.Build=$(VERSION)

.DEFAULT_GOAL := all

os   = $(word 1,$(subst /, ,$1))
arch = $(word 2,$(subst /, ,$1))
ext  = $(if $(filter windows,$(call os,$1)),.exe,)

# ── Build ─────────────────────────────────────────────────────────────────────

.PHONY: all
all: lint test build

.PHONY: build
build: $(PLATFORMS)

.PHONY: build-local
build-local:
	@mkdir -p $(BIN_DIR)
	$(GO) build $(GO_BUILD_FLAGS) -ldflags "$(GO_LDFLAGS)" -o $(BIN_DIR)/$(BINARY) $(CMD_PKG)

.PHONY: build-check
build-check: vet fmt-check
	$(GO) build ./...

.PHONY: install
install:
	$(GO) install $(GO_BUILD_FLAGS) -ldflags "$(GO_LDFLAGS)" $(CMD_PKG)

# ── Test ──────────────────────────────────────────────────────────────────────

.PHONY: test
test:
	$(GO) test $(GOFLAGS) -count=1 ./...

.PHONY: test-short
test-short:
	$(GO) test $(GOFLAGS) -count=1 -short ./...

.PHONY: test-e2e
test-e2e:
	$(GO) test -count=1 -run '^TestE2E' -v $(CMD_PKG)

.PHONY: test-fuzz
test-fuzz:
	@echo "── discovery fuzz targets"
	@for t in FuzzSHA512Hex FuzzExtractSitemapLocs FuzzExtractHTMLLinks FuzzResolveURL; do \
		echo "   $$t"; \
		$(GO) test $(GOFLAGS) -run='^$$' -fuzz="^$$t$$" -fuzztime=$(FUZZTIME) ./internal/discovery || exit 1; \
	done
	@echo "── secrets fuzz targets"
	@$(GO) test $(GOFLAGS) -run='^$$' -fuzz="^FuzzScrubText$$" -fuzztime=$(FUZZTIME) ./internal/secrets
	@echo "── plan fuzz targets"
	@for t in FuzzParsePlan FuzzExtractErrorBody FuzzExtractAssets FuzzLookupJSONPath FuzzParseFeeder FuzzEvalTemplate FuzzEvalExpr; do \
		echo "   $$t"; \
		$(GO) test $(GOFLAGS) -run='^$$' -fuzz="^$$t$$" -fuzztime=$(FUZZTIME) ./internal/plan || exit 1; \
	done
	@echo "── importer fuzz targets"
	@for t in FuzzImportCurl FuzzImportHAR FuzzImportOpenAPI; do \
		echo "   $$t"; \
		$(GO) test $(GOFLAGS) -run='^$$' -fuzz="^$$t$$" -fuzztime=$(FUZZTIME) ./internal/importer || exit 1; \
	done
	@echo "── protocol fuzz targets"
	@for t in FuzzParseSSEFrame FuzzSynthesizeMCPArgs FuzzSplitCommand; do \
		echo "   $$t"; \
		$(GO) test $(GOFLAGS) -run='^$$' -fuzz="^$$t$$" -fuzztime=$(FUZZTIME) ./internal/protocol || exit 1; \
	done
	@echo "── swarm fuzz targets"
	@$(GO) test $(GOFLAGS) -run='^$$' -fuzz="^FuzzDetectWaitingRoom$$" -fuzztime=$(FUZZTIME) ./internal/swarm
	@echo "── report fuzz targets"
	@for t in FuzzFormatInt FuzzFormatBytes; do \
		echo "   $$t"; \
		$(GO) test $(GOFLAGS) -run='^$$' -fuzz="^$$t$$" -fuzztime=$(FUZZTIME) ./internal/report || exit 1; \
	done
	@echo "── dashboard fuzz targets"
	@for t in FuzzHandleAuth FuzzDashboardHTML; do \
		echo "   $$t"; \
		$(GO) test $(GOFLAGS) -run='^$$' -fuzz="^$$t$$" -fuzztime=$(FUZZTIME) ./internal/dashboard || exit 1; \
	done

.PHONY: test-bench
test-bench:
	$(GO) test -run='^$$' -bench=. -benchmem -benchtime=$(BENCHTIME) ./...

.PHONY: test-all
test-all: test test-fuzz test-bench

.PHONY: test-cover
test-cover:
	$(GO) test $(GOFLAGS) -coverprofile=$(COVEROUT) ./...
	$(GO) tool cover -html=$(COVEROUT)

# ── Lint ──────────────────────────────────────────────────────────────────────

.PHONY: lint
lint: vet fmt

.PHONY: vet
vet:
	$(GO) vet ./...

.PHONY: fmt
fmt:
	gofmt -l -w .

.PHONY: fmt-check
fmt-check:
	@if [ -n "$$(gofmt -l .)" ]; then \
		echo "the following files need formatting:"; \
		gofmt -l .; \
		exit 1; \
	fi

.PHONY: www-check
www-check:
	node --check www/app.js && node --check internal/dashboard/web/app.js && node --check internal/dashboard/web/theme.js

# ── Supply Chain & Security ──────────────────────────────────────────────────

.PHONY: vulncheck
vulncheck:
	@GOVULN=$$(command -v govulncheck || true); \
	if [ -z "$$GOVULN" ]; then \
		GOPATH_BIN="$$($(GO) env GOPATH)/bin/govulncheck"; \
		if [ -x "$$GOPATH_BIN" ]; then GOVULN="$$GOPATH_BIN"; fi; \
	fi; \
	if [ -z "$$GOVULN" ]; then \
		echo "govulncheck not found on PATH or \$$(go env GOPATH)/bin — install with: go install golang.org/x/vuln/cmd/govulncheck@latest"; \
		exit 1; \
	fi; \
	"$$GOVULN" ./...

.PHONY: sbom
sbom:
	@mkdir -p $(BIN_DIR)
	python3 scripts/generate-sbom.py -o $(BIN_DIR)/sbom.cdx.json

.PHONY: checksums
checksums:
	@mkdir -p $(BIN_DIR)
	@cd $(BIN_DIR) && files=$$(find . -maxdepth 1 -type f ! -name 'SHA256SUMS' ! -name '.keep' | sed 's|^\./||' | LC_ALL=C sort); \
	if [ -z "$$files" ]; then \
		echo "no artifacts found in $(BIN_DIR)/ — run 'make build-local' or 'make build' first"; \
		exit 1; \
	fi; \
	if command -v sha256sum >/dev/null 2>&1; then \
		sha256sum $$files > SHA256SUMS; \
	else \
		shasum -a 256 $$files > SHA256SUMS; \
	fi
	@echo "Wrote $(BIN_DIR)/SHA256SUMS"

.PHONY: homebrew-formula
homebrew-formula:
	@if [ -f "$(BIN_DIR)/SHA256SUMS" ]; then \
		python3 scripts/render-homebrew-formula.py -o packaging/homebrew/lemmings.rb --checksums "$(BIN_DIR)/SHA256SUMS"; \
	else \
		python3 scripts/render-homebrew-formula.py -o packaging/homebrew/lemmings.rb; \
	fi

# ── Clean ─────────────────────────────────────────────────────────────────────

.PHONY: clean
clean:
	$(GO) clean ./...
	rm -rf $(BIN_DIR)
	rm -f $(COVEROUT)

# ── Tidy ──────────────────────────────────────────────────────────────────────

.PHONY: tidy
tidy:
	$(GO) mod tidy
	$(GO) mod verify

# ── Play ──────────────────────────────────────────────────────────────────────

.PHONY: demo
demo:
	$(GO) run ./examples/demo -addr $(DEMO_ADDR)

.PHONY: demo-grpc
demo-grpc:
	$(GO) run ./examples/demo -addr $(DEMO_ADDR) -grpc-addr $(DEMO_GRPC_ADDR)

.PHONY: run
run:
	$(GO) run $(CMD_PKG) \
		-hit http://$(DEMO_ADDR)/ \
		-terrain 6 \
		-pack 12 \
		-limit 60 \
		-until 45s \
		-ramp 10s \
		-save-to bin/reports

.PHONY: run-forensics
run-forensics:
	$(GO) run $(CMD_PKG) \
		-hit http://$(DEMO_ADDR)/ \
		-terrain 4 \
		-pack 6 \
		-limit 24 \
		-until 30s \
		-ramp 5s \
		-plan examples/plans/forensics-demo.yaml \
		-scouts 1 \
		-review \
		-unique-report \
		-save-to bin/reports

.PHONY: run-plan
run-plan:
	$(GO) run $(CMD_PKG) \
		-hit http://$(DEMO_ADDR)/ \
		-terrain 4 \
		-pack 10 \
		-until 60s \
		-ramp 5s \
		-plan examples/plans/neon-arcade-auth.yaml \
		-min-plan-pass-rate 0.95 \
		-max-failure-rate 0.05 \
		-p95-budget 750ms \
		-save-to bin/reports

.PHONY: run-mcp
run-mcp:
	$(GO) run $(CMD_PKG) \
		-hit http://$(DEMO_ADDR)/mcp \
		-protocol mcp \
		-terrain 2 \
		-pack 6 \
		-until 20s \
		-ramp 2s \
		-lb-header X-Served-By \
		-capture=false \
		-save-to bin/reports

.PHONY: run-capacity
run-capacity:
	$(GO) run $(CMD_PKG) capacity \
		-hit http://$(DEMO_ADDR)/mcp \
		-protocol mcp \
		-capacity-start 1 \
		-capacity-max 32 \
		-capacity-level 5s \
		-capacity-cooldown 1s \
		-p95-budget 150ms \
		-max-failure-rate 0.01 \
		-lb-header X-Served-By \
		-capture=false \
		-save-to bin/reports

.PHONY: run-rpc
run-rpc:
	$(GO) run $(CMD_PKG) \
		-hit http://$(DEMO_ADDR)/rpc \
		-protocol jsonrpc \
		-plan examples/plans/rpc-loadbalancer.yaml \
		-conn-mode fresh \
		-lb-header X-Served-By \
		-terrain 2 \
		-pack 6 \
		-until 20s \
		-ramp 2s \
		-capture=false \
		-save-to bin/reports

.PHONY: run-ws
run-ws:
	$(GO) run $(CMD_PKG) \
		-hit ws://$(DEMO_ADDR)/ws \
		-protocol ws \
		-plan examples/plans/websocket-arcade.yaml \
		-lb-header X-Served-By \
		-terrain 2 \
		-pack 6 \
		-until 20s \
		-ramp 2s \
		-capture=false \
		-save-to bin/reports

.PHONY: run-grpc
run-grpc:
	$(GO) run $(CMD_PKG) \
		-hit grpc://$(DEMO_GRPC_ADDR) \
		-protocol grpc \
		-grpc-plaintext \
		-plan examples/plans/grpc-arcade.yaml \
		-lb-header x-served-by \
		-terrain 2 \
		-pack 6 \
		-until 20s \
		-ramp 2s \
		-capture=false \
		-save-to bin/reports

.PHONY: run-rate
run-rate:
	$(GO) run $(CMD_PKG) \
		-hit http://$(DEMO_ADDR)/ \
		-rate 50/s \
		-until 20s \
		-lb-header X-Served-By \
		-capture=false \
		-save-to bin/reports

$(PLATFORMS):
	@mkdir -p $(BIN_DIR)
	CGO_ENABLED=0 GOOS=$(call os,$@) GOARCH=$(call arch,$@) \
		$(GO) build $(GO_BUILD_FLAGS) -ldflags "$(GO_LDFLAGS)" \
		-o $(BIN_DIR)/$(BINARY)-$(call os,$@)-$(call arch,$@)$(call ext,$@) $(CMD_PKG)

# ── Help ──────────────────────────────────────────────────────────────────────

.PHONY: help
help:
	@echo ""
	@echo "  lemmings $(VERSION) — available targets"
	@echo ""
	@echo "  Build"
	@echo "    make all            lint + test + cross-platform build"
	@echo "    make build-local    compile bin/lemmings for current OS/arch"
	@echo "    make build          compile cross-platform release binaries into bin/"
	@echo "    make build-check    vet + fmt-check + build"
	@echo "    make install        go install ./cmd/lemmings to GOPATH/bin"
	@echo ""
	@echo "  Test"
	@echo "    make test             every test, race detector on, no cache"
	@echo "    make test-short       skip end-to-end tests"
	@echo "    make test-e2e         end-to-end binary tests"
	@echo "    make test-fuzz        fuzz all 23 targets for FUZZTIME each"
	@echo "    make test-bench       benchmarks"
	@echo "    make test-all         unit + fuzz + bench"
	@echo "    make test-cover       tests with HTML coverage report"
	@echo "    make www-check        syntax-check www/app.js and dashboard JS with node"
	@echo ""
	@echo "  Supply Chain & Packaging"
	@echo "    make vulncheck        run govulncheck ./... across module dependencies"
	@echo "    make sbom             generate CycloneDX 1.5 SBOM into bin/sbom.cdx.json"
	@echo "    make checksums        write SHA-256 manifest into bin/SHA256SUMS"
	@echo "    make homebrew-formula render packaging/homebrew/lemmings.rb from VERSION (+ SHA256SUMS)"
	@echo ""
	@echo "  Play"
	@echo "    make demo             start Neon Arcade demo target on $(DEMO_ADDR)"
	@echo "    make demo-grpc        start Neon Arcade with HTTP ($(DEMO_ADDR)) + gRPC ($(DEMO_GRPC_ADDR))"
	@echo "    make run              send 72 lemmings to Neon Arcade and open the portal"
	@echo "    make run-forensics    run forensics plan with browser Scout & -review hold"
	@echo "    make run-plan         walk the Neon Arcade auth plan with CI gates"
	@echo "    make run-rate         run open-model arrival-rate test (50/s) against Neon Arcade"
	@echo "    make run-grpc         run native gRPC + Server Reflection plan against $(DEMO_GRPC_ADDR)"
	@echo "    make run-mcp          run auto-discovered MCP benchmark against /mcp"
	@echo "    make run-capacity     discover sustainable MCP concurrency against /mcp"
	@echo "    make run-rpc          run JSON-RPC 2.0 + LB diagnostics plan against /rpc"
	@echo "    make run-ws           run stateful WebSocket plan against /ws"
	@echo ""

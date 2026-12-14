GO ?= go
DOCKER ?= docker
IMAGE ?= obs-ext-proc:e2e
E2E_PACKAGES ?= ./e2e/...
FUZZ_TIME ?= 10s
FUZZ_PARALLEL ?= 2

.PHONY: fmt lint build image-build test test-race test-fuzz vuln test-integration test-e2e

fmt:
	gofmt -w cmd e2e internal pkg

lint:
	test -z "$$(gofmt -l cmd e2e internal pkg)"
	$(GO) vet -tags=integration ./...

build:
	mkdir -p bin
	$(GO) build -o bin/obs-ext-proc ./cmd/obs-ext-proc

image-build:
	$(DOCKER) build -t $(IMAGE) .

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

test-fuzz:
	$(GO) test ./pkg/api -run='^$$' -fuzz='^FuzzDecode$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PARALLEL)
	$(GO) test ./internal/pkg/alertmanager -run='^$$' -fuzz='^FuzzAlertLabels$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PARALLEL)
	$(GO) test ./internal/pkg/alertmanager -run='^$$' -fuzz='^FuzzSilenceMatchers$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PARALLEL)
	$(GO) test ./internal/pkg/alertmanager -run='^$$' -fuzz='^FuzzFilterPath$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PARALLEL)
	$(GO) test ./internal/pkg/prometheus -run='^$$' -fuzz='^FuzzQueryPolicy$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PARALLEL)
	$(GO) test ./internal/pkg/prometheus -run='^$$' -fuzz='^FuzzFormPolicy$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PARALLEL)
	$(GO) test ./internal/pkg/loki -run='^$$' -fuzz='^FuzzQueryPolicy$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PARALLEL)
	$(GO) test ./internal/pkg/loki -run='^$$' -fuzz='^FuzzFormPolicy$$' -fuzztime=$(FUZZ_TIME) -parallel=$(FUZZ_PARALLEL)

vuln:
	$(GO) tool govulncheck ./cmd/obs-ext-proc

test-integration: test-e2e

test-e2e: image-build
	OBS_EXT_PROC_IMAGE=$(IMAGE) $(GO) test -tags=integration -count=1 -timeout=15m -v $(E2E_PACKAGES)

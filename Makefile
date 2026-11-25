GO ?= go
DOCKER ?= docker
IMAGE ?= obs-ext-proc:e2e

.PHONY: fmt lint build image-build test test-race test-integration test-e2e

fmt:
	$(GO) fmt ./...

lint:
	test -z "$$(gofmt -l cmd internal pkg)"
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

test-integration:
	$(GO) test -tags=integration -count=1 -v ./internal/pkg/server

test-e2e: image-build
	OBS_EXT_PROC_IMAGE=$(IMAGE) $(GO) test -tags=integration -count=1 -timeout=15m -v ./internal/pkg/e2e

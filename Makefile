GO ?= go
DOCKER ?= docker
IMAGE ?= obs-ext-proc:e2e

.PHONY: fmt lint build image-build test test-race test-integration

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
	$(GO) test -tags=integration -count=1 -v ./...

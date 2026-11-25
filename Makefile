GO ?= go

.PHONY: fmt lint build test test-race test-integration

fmt:
	$(GO) fmt ./...

lint:
	test -z "$$(gofmt -l cmd internal pkg)"
	$(GO) vet -tags=integration ./...

build:
	mkdir -p bin
	$(GO) build -o bin/obs-ext-proc ./cmd/obs-ext-proc

test:
	$(GO) test ./...

test-race:
	$(GO) test -race ./...

test-integration:
	$(GO) test -tags=integration -count=1 -v ./...

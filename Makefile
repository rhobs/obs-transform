GO ?= go
DOCKER ?= docker
IMAGE ?= obs-ext-proc:e2e
COMPOSE ?= $(DOCKER) compose
PLAYGROUND_IMAGE ?= obs-ext-proc:playground
PLAYGROUND_PORT ?= 8443
JAEGER_HOST_PORT ?= 16686

.PHONY: fmt lint build image-build test test-race test-integration test-e2e test-playground
.PHONY: playground-prepare playground-up playground-down playground-reset playground-seed playground-logs

fmt:
	$(GO) fmt ./...

lint:
	test -z "$$(gofmt -l cmd internal pkg playground)"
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

test-playground: image-build
	OBS_EXT_PROC_IMAGE=$(IMAGE) $(GO) test -tags=integration -count=1 -timeout=15m -v ./playground

playground-prepare:
	$(GO) run ./playground/cmd/setup -port=$(PLAYGROUND_PORT)

playground-up:
	$(MAKE) image-build IMAGE=$(PLAYGROUND_IMAGE)
	$(MAKE) playground-prepare
	PLAYGROUND_IMAGE=$(PLAYGROUND_IMAGE) PLAYGROUND_PORT=$(PLAYGROUND_PORT) JAEGER_HOST_PORT=$(JAEGER_HOST_PORT) $(COMPOSE) -f playground/compose.yaml up -d --force-recreate
	$(MAKE) playground-seed
	@printf '%s\n' 'Jaeger: http://127.0.0.1:$(JAEGER_HOST_PORT) (services: envoy, obs-ext-proc)'

playground-down:
	$(COMPOSE) -f playground/compose.yaml down

playground-reset:
	$(COMPOSE) -f playground/compose.yaml down -v
	$(MAKE) playground-up

playground-seed:
	$(GO) run ./playground/cmd/setup -port=$(PLAYGROUND_PORT) -seed

playground-logs:
	$(COMPOSE) -f playground/compose.yaml logs --follow

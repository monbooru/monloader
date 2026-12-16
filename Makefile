.PHONY: build lint test test-live coverage plugins-check

LDFLAGS := -ldflags="$(shell . ./packaging/release-env.sh && echo "$$LDFLAGS")"

build:
	go build $(LDFLAGS) ./cmd/monloader

lint:
	golangci-lint run

test:
	go test -race ./...

# The live cases reach the real sites.
test-live:
	go test -tags live -race -run Live ./...

coverage:
	go test -coverprofile=coverage.out $(shell go list ./... | grep -v '/cmd/')
	go tool cover -html=coverage.out -o coverage.html

MONBOORU_PLUGINS ?= ../monbooru-plugins
REGISTRY_REF ?= refs/heads/main
REGISTRY := web/plugins
REGISTRY_PATHS := registry.json sites rules themes taggers plugins apps

plugins-check:
	@tmp=$$(mktemp -d); git -C $(MONBOORU_PLUGINS) archive -o $$tmp/r.tar $(REGISTRY_REF) $(REGISTRY_PATHS) && mkdir $$tmp/r && tar -x -C $$tmp/r -f $$tmp/r.tar && diff -r $$tmp/r $(REGISTRY); s=$$?; rm -rf $$tmp; exit $$s

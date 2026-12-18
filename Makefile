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

REGISTRY_REPO ?= ../registry
REGISTRY_REF ?= refs/heads/main
REGISTRY := web/plugins
REGISTRY_PATHS := registry.json sites rules themes taggers upscalers plugins apps
# git archive refuses a path the ref lacks: a kind not published yet.
REGISTRY_HELD = $$(git -C $(REGISTRY_REPO) ls-tree --name-only $(REGISTRY_REF) $(REGISTRY_PATHS))

plugins-check:
	@tmp=$$(mktemp -d); git -C $(REGISTRY_REPO) archive -o $$tmp/r.tar $(REGISTRY_REF) $(REGISTRY_HELD) && mkdir $$tmp/r && tar -x -C $$tmp/r -f $$tmp/r.tar && diff -r $$tmp/r $(REGISTRY); s=$$?; rm -rf $$tmp; exit $$s

SHELL := /bin/bash

.PHONY: help
help: ## Show the available targets
	@grep -hE '^[a-zA-Z_-]+:.*?## ' $(MAKEFILE_LIST) | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "  \033[36m%-10s\033[0m %s\n", $$1, $$2}'

.PHONY: build
build: ## Build the binaries into bin/
	go build -o bin/ ./cmd/...

.PHONY: test
test: ## Run the unit tests with the race detector
	go test -race ./...

.PHONY: fmt
fmt: ## Format the Go sources
	gofmt -w $$(go list -f "{{.Dir}}" ./...)

.PHONY: vet
vet: ## Run go vet
	go vet ./...

.PHONY: check
check: ## Everything CI runs: formatting, vet and tests
	@unformatted="$$(gofmt -l $$(go list -f "{{.Dir}}" ./...))"; \
	if [ -n "$$unformatted" ]; then echo "Not gofmt-formatted:"; echo "$$unformatted"; exit 1; fi
	go vet ./...
	go test -race ./...

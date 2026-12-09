# acr-promoter build targets. Run `make help` for a list.

BINARY        ?= acr-promoter
IMAGE         ?= ghcr.io/walkerrandolphsmith/acr-promoter
VERSION       ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
COMMIT        ?= $(shell git rev-parse --short=12 HEAD 2>/dev/null)
PLATFORMS     ?= linux/amd64,linux/arm64
GOLANGCI_LINT ?= golangci-lint
GOLANGCI_LINT_VERSION ?= v2.15.0
COMPOSE       ?= docker compose -f test/e2e/compose.yaml

PKG     := github.com/walkerrandolphsmith/acr-promoter
LDFLAGS := -s -w -X $(PKG)/internal/version.Version=$(VERSION) -X $(PKG)/internal/version.Commit=$(COMMIT)

.DEFAULT_GOAL := build
.PHONY: help build test lint fmt image image-push e2e e2e-up e2e-down helm-lint helm-test crossplane-kind tf-validate tools clean

help: ## Show this help
	@awk 'BEGIN {FS = ":.*##"} /^[a-zA-Z0-9_-]+:.*##/ {printf "  %-12s %s\n", $$1, $$2}' $(MAKEFILE_LIST)

build: ## Build a static binary into bin/
	CGO_ENABLED=0 go build -trimpath -ldflags '$(LDFLAGS)' -o bin/$(BINARY) ./cmd/acr-promoter

test: ## Run unit tests with the race detector
	go test -race -count=1 ./...

lint: ## Run golangci-lint (install it with `make tools`)
	$(GOLANGCI_LINT) run ./...

fmt: ## Format the code
	$(GOLANGCI_LINT) fmt ./...

tools: ## Install golangci-lint into bin/
	GOBIN=$(CURDIR)/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

image: ## Build the container image for the local platform
	docker build --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t $(IMAGE):$(VERSION) .

image-push: ## Build and push a multi-platform image
	docker buildx build --platform $(PLATFORMS) --build-arg VERSION=$(VERSION) --build-arg COMMIT=$(COMMIT) -t $(IMAGE):$(VERSION) --push .

e2e-up: ## Start the two local registries used by the end-to-end test
	$(COMPOSE) up -d

e2e-down: ## Stop the local registries
	$(COMPOSE) down -v

e2e: e2e-up ## Run the end-to-end test against local zot registries
	go test -tags e2e -count=1 ./test/e2e/; status=$$?; $(COMPOSE) down -v; exit $$status

IDENTITY_CHART := charts/acr-promoter-identity-crossplane

helm-lint: ## Lint and render the Helm charts
	helm lint charts/acr-promoter -f charts/acr-promoter/ci/test-values.yaml
	helm template acr-promoter charts/acr-promoter -f charts/acr-promoter/ci/test-values.yaml >/dev/null
	@for values in $(IDENTITY_CHART)/ci/*.yaml; do \
		echo "helm lint $(IDENTITY_CHART) -f $$values"; \
		helm lint --quiet $(IDENTITY_CHART) -f $$values || exit 1; \
		helm template acr-promoter-identity $(IDENTITY_CHART) -f $$values >/dev/null || exit 1; \
	done

helm-test: ## Render tests for the Crossplane identity chart (needs helm)
	go test -tags helm -count=1 ./test/helm/

crossplane-kind: ## Check the Crossplane chart against the provider CRDs in a throwaway kind cluster
	test/helm/crossplane-kind.sh

tf-validate: ## Validate the Terraform modules
	cd terraform/modules/destination && terraform init -backend=false -input=false >/dev/null && terraform validate
	cd terraform/modules/source && terraform init -backend=false -input=false >/dev/null && terraform validate
	cd terraform/examples/complete && terraform init -backend=false -input=false >/dev/null && terraform validate

clean: ## Remove build output
	rm -rf bin dist coverage.out

REGISTRY ?= ghcr.io/your-org
VERSION  ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")

SERVICES = orchestrator auth-gateway storage-sync

.PHONY: all build test lint clean docker-build docker-push help

all: build ## Build all services

build: $(addprefix build-,$(SERVICES)) ## Build all service binaries

build-%: ## Build a specific service (e.g., make build-orchestrator)
	@echo "Building $*..."
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -ldflags="-s -w -X main.version=$(VERSION)" \
		-o bin/$* ./services/$*/

test: ## Run all tests
	go test -race -coverprofile=coverage.out ./...

test-security: ## Run security validation tests
	@echo "Running security validation..."
	bash tests/security/validate_isolation.sh

test-integration: ## Run integration tests (requires running cluster)
	go test -tags=integration -v ./tests/integration/...

lint: ## Run linter
	golangci-lint run ./...

clean: ## Remove build artifacts
	rm -rf bin/ coverage.out

docker-build: $(addprefix docker-build-,$(SERVICES)) ## Build all Docker images

docker-build-%: ## Build Docker image for a specific service
	docker build -t $(REGISTRY)/sandbox-$*:$(VERSION) \
		-f services/$*/Dockerfile .

docker-push: $(addprefix docker-push-,$(SERVICES)) ## Push all Docker images

docker-push-%: ## Push Docker image for a specific service
	docker push $(REGISTRY)/sandbox-$*:$(VERSION)

helm-template: ## Render Helm chart templates (dry-run)
	helm template agent-sandbox-kit charts/agent-sandbox-kit/

helm-install-gcp: ## Install Helm chart with GCP values
	helm upgrade --install agent-sandbox-kit charts/agent-sandbox-kit/ \
		-f charts/agent-sandbox-kit/values-gcp.yaml

helm-install-azure: ## Install Helm chart with Azure values
	helm upgrade --install agent-sandbox-kit charts/agent-sandbox-kit/ \
		-f charts/agent-sandbox-kit/values-azure.yaml

manifests-apply: ## Apply raw Kubernetes manifests
	kubectl apply -f manifests/

tidy: ## Tidy Go modules
	go mod tidy

help: ## Show this help
	@grep -E '^[a-zA-Z_-]+:.*?## .*$$' $(MAKEFILE_LIST) | sort | \
		awk 'BEGIN {FS = ":.*?## "}; {printf "\033[36m%-20s\033[0m %s\n", $$1, $$2}'

##@ Development

BINARY := giantswarm-platform-manager
CHART_DIR := helm/$(BINARY)

.PHONY: build-linux-amd64
build-linux-amd64: ## Build the linux/amd64 binary the Dockerfile expects.
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w" -o $(BINARY)-linux-amd64 .

.PHONY: build-platformctl
build-platformctl: ## Build platformctl for this machine (CI cross-compiles it and attaches the binaries to the release).
	CGO_ENABLED=0 go build -trimpath -o platformctl ./cmd/platformctl

.PHONY: docker-build
docker-build: build-linux-amd64 ## Build a local dev image (TAG=giantswarm-platform-manager:dev).
	docker build --build-arg TARGETOS=linux --build-arg TARGETARCH=amd64 -t $(or $(TAG),$(BINARY):dev) .

# CI's no-output limit is 10 minutes. The generated test recipe's `go test ./...`
# takes its per-package timeout from GOFLAGS: a hung test ends with go test's
# dump naming it before CI kills the step silently. internal/e2e runs only with
# E2E=1, in test-e2e: verbose, so the no-output limit does not end it, and with
# a timeout of its own (its command-line -timeout wins over GOFLAGS). CI splits
# it over the containers of the e2e job (test-e2e-split).
UNIT_TEST_TIMEOUT ?= 5m
E2E_TEST_TIMEOUT ?= 30m
E2E_SPLIT_TIMEOUT ?= 15m

test: export GOFLAGS += -timeout=$(UNIT_TEST_TIMEOUT)

.PHONY: test-e2e
test-e2e: ## The identity-chain proofs against the fake GitHub (internal/e2e); minutes long, so `make test` leaves them out.
	E2E=1 go test -count=1 -v -timeout $(E2E_TEST_TIMEOUT) ./internal/e2e/...

.PHONY: test-e2e-split
test-e2e-split: ## This CircleCI container's share of test-e2e (needs the circleci CLI of a CI job).
	@bash -euo pipefail -c '\
		all=$$(E2E=1 go test -list . ./internal/e2e | grep "^Test"); \
		mine=$$(circleci tests split <<<"$$all" | paste -sd "|" -); \
		test -n "$$mine"; \
		E2E=1 go test -count=1 -v -timeout $(E2E_SPLIT_TIMEOUT) -run "^($$mine)\$$" ./internal/e2e'

MUSTER_TEST_FLAGS ?= --base-port 18000 --parallel 1 --readiness-timeout 60s --fail-fast

.PHONY: scenario-test
scenario-test: ## Run the muster scenarios in tests/scenarios (needs the muster binary on PATH).
	muster test --config tests/scenarios $(MUSTER_TEST_FLAGS)

##@ Helm

.PHONY: helm-lint
helm-lint: ## Lint the chart with the default, the oauth and the lab values.
	helm lint $(CHART_DIR)
	helm lint $(CHART_DIR) -f tests/test-values.yaml -f tests/oauth-values.yaml
	helm lint $(CHART_DIR) -f tests/test-values.yaml -f tests/lab-oauth-values.yaml

.PHONY: helm-template
helm-template: ## Render the chart with defaults.
	helm template $(BINARY) $(CHART_DIR)

.PHONY: test-chart
test-chart: ## The chart's render proofs over the test values (internal/chart; needs helm on PATH, skipped without it).
	go test -count=1 -v ./internal/chart/...

.PHONY: helm-schema
helm-schema: ## Regenerate values.schema.json (needs helm-values-schema-json and schemalint on PATH; the pre-commit hook checks the result).
	helm-values-schema-json --config $(CHART_DIR)/.schema.yaml
	python3 -c 'import json,sys; h=lambda o: {**{k:v for k,v in o.items() if k!="additionalProperties"},"unevaluatedProperties":False} if ("$$ref" in o and o.get("additionalProperties") is False) else o; p=sys.argv[1]; f=open(p,encoding="utf-8"); d=json.load(f,object_hook=h); f.close(); f=open(p,"w",encoding="utf-8"); json.dump(d,f); f.close()' $(CHART_DIR)/values.schema.json
	schemalint normalize $(CHART_DIR)/values.schema.json -o $(CHART_DIR)/values.schema.json --force

##@ Render

.PHONY: test-render-consumption
test-render-consumption: ## Render the charts that consume the definitions' files at their pins (render/agentplatform/testdata/consumption): every emitted Secret checked against what they read, the portal's live pod selector and its Secrets' data against the backstage chart. Needs helm, kustomize and the network.
	RENDER_CONSUMPTION=1 go test -count=1 -run TestRenderConsumption ./render/...

.PHONY: tools-doc
tools-doc: ## Regenerate docs/tools.md from the registered tools (the test TestToolsDocIsCurrent keeps it current).
	TOOLS_DOC_UPDATE=1 go test -count=1 -run TestToolsDocIsCurrent ./internal/tools

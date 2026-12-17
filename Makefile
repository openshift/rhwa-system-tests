
# CI uses a non-writable home dir, make sure .cache is writable
ifeq ("${HOME}", "/")
HOME=/tmp
endif

BASE_IMG ?= system-tests
BASE_TAG ?= latest

## Tool Versions
GINKGO_VERSION ?= $(shell grep 'github.com/onsi/ginkgo/v2 ' go.mod | awk '{print $$2}')

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p $(LOCALBIN)

## Tool Binaries
GINKGO_DIR ?= $(LOCALBIN)/ginkgo
GINKGO = $(GINKGO_DIR)/$(GINKGO_VERSION)/ginkgo

GO_PACKAGES=$(shell go list ./... | grep -v vendor)
.PHONY: lint \
        lint-blanklines \
        fmt \
        deps-download \
        deps-update \
        new-testcase \
        check-testcase \
        check-testcase-jira \
        vet \
        run-dast
vet:
	go vet ${GO_PACKAGES}

# JIRA: the ticket the test case belongs to, e.g. make new-testcase JIRA=RHWA-1834
# SLUG: optional kebab-case suffix for the shared-ticket exception,
# e.g. make new-testcase JIRA=RHWA-2453 SLUG=worker-boundary
JIRA ?=
SLUG ?=
new-testcase:
	scripts/new-testcase.sh $(JIRA) $(SLUG)

# Structural check of docs/TESTCASES/; pass files to check only those.
# e.g. make check-testcase TESTCASE=docs/TESTCASES/rhwa-1834.md
TESTCASE ?=
check-testcase:
	scripts/check-testcase.sh $(TESTCASE)

# Checks each test case's Jira ticket is a Task or Sub-task titled "TEST: ..."
# and labelled rhwa-test. Needs network. Pass a ticket or document to check it.
# e.g. make check-testcase-jira TESTCASE=RHWA-1834
check-testcase-jira:
	scripts/check-testcase-jira.sh $(TESTCASE)

lint: lint-blanklines
	@echo "Running go lint"
	scripts/golangci-lint.sh

lint-blanklines:
	go run ./internal/tools/blanklines ./...

fmt:
	scripts/golangci-lint.sh fmt
	go run ./internal/tools/blanklines --fix ./...

deps-download:
	go mod download
	go mod verify

deps-update:
	go mod tidy && \
	go mod vendor

# ECO_GOINFRA_BRANCH: optional ref on the medik8s fork (e.g. main). Empty = main.
# Import path stays github.com/rh-ecosystem-edge/eco-goinfra; content comes from the fork via replace.
ECO_GOINFRA_BRANCH ?=
ECO_GOINFRA_MODULE ?= github.com/rh-ecosystem-edge/eco-goinfra
ECO_GOINFRA_FORK ?= github.com/medik8s/eco-goinfra
sync-eco-goinfra:
	go mod edit -replace $(ECO_GOINFRA_MODULE)=$(ECO_GOINFRA_FORK)@$(if $(ECO_GOINFRA_BRANCH),$(ECO_GOINFRA_BRANCH),main)
	go mod tidy
	go mod vendor

.PHONY: ginkgo
ginkgo: $(LOCALBIN) ## Download ginkgo locally if necessary.
	$(call go-install-tool,$(GINKGO),$(GINKGO_DIR),github.com/onsi/ginkgo/v2/ginkgo@${GINKGO_VERSION})

# go-install-tool will delete old package $2, then 'go install' any package $3 to $1.
define go-install-tool
@[ -f $(1) ] || { \
	set -e; \
	rm -rf $(2); \
	TMP_DIR=$$(mktemp -d); \
	cd $$TMP_DIR; \
	go mod init tmp; \
	BIN_DIR=$$(dirname $(1)); \
	mkdir -p $$BIN_DIR; \
	echo "Downloading $(3)"; \
	GOBIN=$$BIN_DIR GOFLAGS='' go install $(3); \
	rm -rf $$TMP_DIR; \
}
endef

## DAST scanning
TRIVY_IMAGE    ?= docker.io/aquasec/trivy:0.76.1
DAST_NAMESPACE ?= openshift-workload-availability

run-dast: ## Run DAST scan against all RHWA pods in DAST_NAMESPACE
	@if [ -z "$$KUBECONFIG" ]; then echo "Error: KUBECONFIG must be set"; exit 1; fi
	@command -v kubectl >/dev/null 2>&1 || { echo "Error: kubectl is required"; exit 1; }
	@pods=$$(kubectl --kubeconfig="$$KUBECONFIG" get pods -n $(DAST_NAMESPACE) -o name 2>/dev/null) || \
	    { echo "Error: cannot list pods in $(DAST_NAMESPACE) — check kubeconfig RBAC"; exit 1; }; \
	[ -n "$$pods" ] || { echo "Error: no pods in $(DAST_NAMESPACE) — nothing to scan"; exit 1; }
	@flat=$$(mktemp) && \
	kubectl --kubeconfig="$$KUBECONFIG" config view --flatten --raw > "$$flat" && \
	podman run --rm \
	  -e KUBECONFIG=/kubeconfig \
	  -v "$$flat":/kubeconfig:Z \
	  $(TRIVY_IMAGE) k8s \
	  --include-namespaces $(DAST_NAMESPACE) \
	  --include-kinds Pod \
	  --disable-node-collector \
	  --severity=HIGH,CRITICAL \
	  --scanners=misconfig \
	  --report all \
	  --format json \
	  --exit-code 1 ; \
	rc=$$? ; rm -f "$$flat" ; exit $$rc

build-docker-image:
	@echo "Building docker image"
	podman build -t "${BASE_IMG}:${BASE_TAG}" -f Dockerfile

install: deps-update ginkgo
	@echo "Installing needed dependencies"

run-tests: ginkgo
	@echo "Executing test-runner script"
	GINKGO=$(GINKGO) scripts/test-runner.sh

.PHONY: setup-local-bastion
export SSH_KEY
setup-local-bastion: override SSH_KEY := $(value SSH_KEY)
setup-local-bastion: ## Configure SSH access through the currently logged-in OpenShift cluster.
	@bash scripts/setup-local-bastion.sh "$${SSH_KEY:-}"

run-internal-pkg-unit-tests:
	@echo "Executing internal package unit tests"
	UNIT_TEST=true WORKLOAD_IMAGE=unused go test -v ./tests/internal/...

# Note: To add more unit tests for more packages, add corresponding targets here
test: run-internal-pkg-unit-tests run-nhc-upgrade-unit-tests run-sbr-upgrade-unit-tests run-snr-upgrade-unit-tests run-far-upgrade-unit-tests run-mdr-upgrade-unit-tests run-nmo-upgrade-unit-tests run-blanklines-unit-tests

.PHONY: run-blanklines-unit-tests
run-blanklines-unit-tests:
	go test ./internal/tools/blanklines

.PHONY: run-nhc-upgrade-unit-tests
run-nhc-upgrade-unit-tests:
	UNIT_TEST=true WORKLOAD_IMAGE=unused go test ./tests/nhc-operator/internal/...

.PHONY: run-sbr-upgrade-unit-tests
run-sbr-upgrade-unit-tests:
	UNIT_TEST=true WORKLOAD_IMAGE=unused go test ./tests/sbr-operator/internal/... ./tests/sbr-operator/tests

.PHONY: run-snr-upgrade-unit-tests
run-snr-upgrade-unit-tests:
	UNIT_TEST=true WORKLOAD_IMAGE=unused go test ./tests/snr-operator/internal/...

.PHONY: run-far-upgrade-unit-tests
run-far-upgrade-unit-tests:
	UNIT_TEST=true WORKLOAD_IMAGE=unused go test ./tests/far-operator/internal/...

.PHONY: run-mdr-upgrade-unit-tests
run-mdr-upgrade-unit-tests:
	UNIT_TEST=true WORKLOAD_IMAGE=unused go test ./tests/mdr-operator/internal/...

.PHONY: run-nmo-upgrade-unit-tests
run-nmo-upgrade-unit-tests:
	UNIT_TEST=true WORKLOAD_IMAGE=unused go test ./tests/nmo-operator/internal/...

coverage-html: test
	go tool cover -html cover.out

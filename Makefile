# Image URL to use all building/pushing image targets
IMG ?= controller:latest

# The release this build is of, stamped into the binaries so the dashboard can
# show it. Releases come from release-please (CONTRIBUTING.md) and are passed
# in by the publish workflow; a working copy describes itself from git, which
# is what makes a locally built image identifiable. No leading "v": the UI adds
# one, and `git describe` output keeps whatever suffix it earned.
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null | sed 's/^v//')
ifeq ($(strip $(VERSION)),)
VERSION := dev
endif
LDFLAGS ?= -X github.com/Bermos/Kitchen/internal/version.Version=$(VERSION)

# Get the currently used golang install path (in GOPATH/bin, unless GOBIN is set)
ifeq (,$(shell go env GOBIN))
GOBIN=$(shell go env GOPATH)/bin
else
GOBIN=$(shell go env GOBIN)
endif

# CONTAINER_TOOL defines the container tool to be used for building images.
# Be aware that the target commands are only tested with Docker which is
# scaffolded by default. However, you might want to replace it to use other
# tools. (i.e. podman)
CONTAINER_TOOL ?= docker

# Setting SHELL to bash allows bash commands to be executed by recipes.
# Options are set to exit when a recipe line exits non-zero or a piped command fails.
SHELL = /usr/bin/env bash -o pipefail
.SHELLFLAGS = -ec

.PHONY: all
all: build

##@ General

# The help target prints out all targets with their descriptions organized
# beneath their categories. The categories are represented by '##@' and the
# target descriptions by '##'. The awk command is responsible for reading the
# entire set of makefiles included in this invocation, looking for lines of the
# file as xyz: ## something, and then pretty-format the target and help. Then,
# if there's a line with ##@ something, that gets pretty-printed as a category.
# More info on the usage of ANSI control characters for terminal formatting:
# https://en.wikipedia.org/wiki/ANSI_escape_code#SGR_parameters
# More info on the awk command:
# http://linuxcommand.org/lc3_adv_awk.php

.PHONY: help
help: ## Display this help.
	@awk 'BEGIN {FS = ":.*##"; printf "\nUsage:\n  make \033[36m<target>\033[0m\n"} /^[a-zA-Z_0-9-]+:.*?##/ { printf "  \033[36m%-15s\033[0m %s\n", $$1, $$2 } /^##@/ { printf "\n\033[1m%s\033[0m\n", substr($$0, 5) } ' $(MAKEFILE_LIST)

##@ Development

# The dashboard's generated copy of the enforcement table, named once so the
# generate and verify targets cannot disagree about where it lives.
UI_POLICY ?= ui/src/lib/policy.generated.ts

# CRDs are generated without field descriptions. The chart ships them as
# templates, so each one is stored twice in Helm's release record (once as the
# template, once in the rendered manifest), and that record is a single Secret
# Kubernetes caps at 1 MiB. With descriptions it had reached 1.04 MB and the
# next chart change failed `helm install` outright ("data: Too long"). Nothing
# reads the descriptions: the API and the dashboard are the interface, and the
# Go types under api/ remain the documentation of every field.
.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	$(CONTROLLER_GEN) rbac:roleName=manager-role crd:maxDescLen=0 webhook paths="./..." output:crd:artifacts:config=config/crd/bases

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	$(CONTROLLER_GEN) object:headerFile="hack/boilerplate.go.txt" paths="./..."

# The dashboard's copy of the API's enforcement table. The Go table in
# internal/api/policy.go decides what the API permits; the dashboard needs the
# same knowledge to decide which controls to render, and a second hand-written
# copy of a permission model is how a UI ends up hiding something the API
# allows. It is generated from the table itself for that reason, and this
# target runs wherever `manifests` runs so a route whose role changes cannot be
# committed without the dashboard's copy moving with it.
.PHONY: ui-policy
ui-policy: ## Regenerate the dashboard's copy of the API's enforcement table.
	go run ./hack/gen-ui-policy -o $(UI_POLICY)

.PHONY: ui-policy-verify
ui-policy-verify: ui-policy ## Fail if the dashboard's generated policy is out of date.
	@git diff --exit-code -- $(UI_POLICY) || { \
		echo "$(UI_POLICY) is out of date. Run 'make ui-policy' and commit the result."; \
		exit 1; \
	}

# The matrix of what every claim provider declares about previews, idling
# and deploys, in docs/api/claims.md. The declarations are Go values next to
# the provisioners (internal/provider/declarations); the page carries a
# generated block between markers, and this target rewrites only that block.
# The package's own test fails when the page and a fresh render differ, so
# it runs wherever `manifests` runs.
CLAIM_MATRIX ?= docs/api/claims.md

.PHONY: claim-matrix
claim-matrix: ## Regenerate the claim provider matrix in docs/api/claims.md.
	go run ./hack/gen-claim-matrix -o $(CLAIM_MATRIX)

.PHONY: claim-matrix-verify
claim-matrix-verify: claim-matrix ## Fail if the generated claim matrix is out of date.
	@git diff --exit-code -- $(CLAIM_MATRIX) || { \
		echo "$(CLAIM_MATRIX) is out of date. Run 'make claim-matrix' and commit the result."; \
		exit 1; \
	}

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: manifests generate ui-policy claim-matrix fmt vet setup-envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

# TODO(user): To use a different vendor for e2e tests, modify the setup under 'tests/e2e'.
# The default setup assumes Kind is pre-installed and builds/loads the Manager Docker image locally.
# CertManager is installed by default; skip with:
# - CERT_MANAGER_INSTALL_SKIP=true
.PHONY: test-e2e
test-e2e: manifests generate fmt vet ## Run the e2e tests. Expected an isolated environment using Kind.
	@command -v $(KIND) >/dev/null 2>&1 || { \
		echo "Kind is not installed. Please install Kind manually."; \
		exit 1; \
	}
	@$(KIND) get clusters | grep -q 'kind' || { \
		echo "No Kind cluster is running. Please start a Kind cluster before running the e2e tests."; \
		exit 1; \
	}
	go test ./test/e2e/ -v -ginkgo.v

# GOTOOLCHAIN is set on all three so the linter type-checks the tree with the
# Go go.mod names rather than whatever is on PATH. See GO_TOOLCHAIN below for
# what goes wrong without it.
.PHONY: lint
lint: golangci-lint ## Run golangci-lint linter
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GOLANGCI_LINT) run

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GOLANGCI_LINT) run --fix

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	GOTOOLCHAIN=$(GO_TOOLCHAIN) $(GOLANGCI_LINT) config verify

.PHONY: hooks
hooks: ## Install the git hooks and the generated-file merge driver.
	git config core.hooksPath hack/hooks
	git config merge.kitchen-generated.name "regenerate rather than merge (see .gitattributes)"
	git config merge.kitchen-generated.driver "./hack/merge-generated.sh %O %A %B %P"
	@echo "core.hooksPath -> hack/hooks. Undo with: git config --unset core.hooksPath"
	@# The driver is named by .gitattributes and defined here. A clone that has
	@# not run this merges those files as text, which is what git did before the
	@# driver existed — so the attribute is inert rather than broken.
	@echo "merge.kitchen-generated -> hack/merge-generated.sh. Undo with:"
	@echo "  git config --remove-section merge.kitchen-generated"

.PHONY: check-commits
check-commits: ## Check the commit messages this branch adds to origin/main (BASE overrides).
	@# origin/main, not main: a stale local branch ref makes this walk history
	@# that is already merged and drown the real answer in it. This is also the
	@# range CI checks.
	@failed=0; \
	for sha in $$(git rev-list $${BASE:-origin/main}..HEAD); do \
		git log -1 --format=%B "$$sha" \
			| ./hack/check-commit-message.sh - --label "commit $${sha:0:8}" || failed=1; \
	done; \
	exit $$failed

##@ Build

.PHONY: build
build: manifests generate ui-policy claim-matrix fmt vet ## Build the manager, preview-gate, backup and restore binaries.
	go build -ldflags "$(LDFLAGS)" -o bin/manager cmd/main.go
	go build -ldflags "$(LDFLAGS)" -o bin/gate cmd/gate/main.go
	go build -ldflags "$(LDFLAGS)" -o bin/backup cmd/backup/main.go
	go build -ldflags "$(LDFLAGS)" -o bin/restore cmd/restore/main.go

# The CLI is not in `build`: it goes on a developer's machine rather than into
# the operator's image, so building it is a thing somebody asks for. It takes
# the same LDFLAGS, so `kitchen version` reports the release the platform is on
# — one tag versions the chart, both images and this.
.PHONY: cli
cli: ## Build the kitchen CLI into bin/kitchen.
	go build -ldflags "$(LDFLAGS)" -o bin/kitchen ./cmd/kitchen

.PHONY: cli-install
cli-install: ## Install the kitchen CLI into GOBIN.
	go install -ldflags "$(LDFLAGS)" ./cmd/kitchen

.PHONY: run
run: manifests generate ui-policy claim-matrix fmt vet ## Run a controller from your host.
	go run ./cmd/main.go

.PHONY: ui-build
ui-build: ## Build the dashboard and stage it for embedding into the manager.
	cd ui && npm ci --no-audit --no-fund && npm run build
	rm -rf internal/ui/dist && mkdir -p internal/ui/dist
	cp -r ui/dist/. internal/ui/dist/
	touch internal/ui/dist/.gitkeep

# If you wish to build the manager image targeting other platforms you can use the --platform flag.
# (i.e. docker build --platform linux/arm64). However, you must enable docker buildKit for it.
# More info: https://docs.docker.com/develop/develop-images/build_enhancements/
.PHONY: docker-build
docker-build: ## Build docker image with the manager.
	$(CONTAINER_TOOL) build --build-arg VERSION=$(VERSION) -t ${IMG} .

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

# PLATFORMS defines the target platforms for the manager image be built to provide support to multiple
# architectures. (i.e. make docker-buildx IMG=myregistry/mypoperator:0.0.1). To use this option you need to:
# - be able to use docker buildx. More info: https://docs.docker.com/build/buildx/
# - have enabled BuildKit. More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# - be able to push the image to your registry (i.e. if you do not set a valid value via IMG=<myregistry/image:<tag>> then the export will fail)
# To adequately provide solutions that are compatible with multiple platforms, you should consider using this option.
PLATFORMS ?= linux/arm64,linux/amd64,linux/s390x,linux/ppc64le
.PHONY: docker-buildx
docker-buildx: ## Build and push docker image for the manager for cross-platform support
	# The Dockerfile pins its build stages to $$BUILDPLATFORM itself, so this
	# builds it directly. It used to be copied to a Dockerfile.cross with that
	# flag patched into the first FROM by sed, which reached only one of the two
	# stages that need it and left the rest to run under emulation.
	- $(CONTAINER_TOOL) buildx create --name kitchen-builder
	$(CONTAINER_TOOL) buildx use kitchen-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) --build-arg VERSION=$(VERSION) --tag ${IMG} .
	- $(CONTAINER_TOOL) buildx rm kitchen-builder

.PHONY: build-installer
build-installer: manifests generate kustomize ## Generate a consolidated YAML with CRDs and deployment.
	mkdir -p dist
	cd config/manager && $(KUSTOMIZE) edit set image controller=${IMG}
	$(KUSTOMIZE) build config/default > dist/install.yaml

##@ Deployment

ifndef ignore-not-found
  ignore-not-found = false
endif

.PHONY: install
install: manifests kustomize ## Install CRDs into the K8s cluster specified in ~/.kube/config.
	$(KUSTOMIZE) build config/crd | $(KUBECTL) apply -f -

.PHONY: uninstall
uninstall: manifests kustomize ## Uninstall CRDs from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	$(KUSTOMIZE) build config/crd | $(KUBECTL) delete --ignore-not-found=$(ignore-not-found) -f -

.PHONY: deploy
deploy: manifests kustomize ## Deploy controller to the K8s cluster specified in ~/.kube/config.
	cd config/manager && $(KUSTOMIZE) edit set image controller=${IMG}
	$(KUSTOMIZE) build config/default | $(KUBECTL) apply -f -

.PHONY: undeploy
undeploy: kustomize ## Undeploy controller from the K8s cluster specified in ~/.kube/config. Call with ignore-not-found=true to ignore resource not found errors during deletion.
	$(KUSTOMIZE) build config/default | $(KUBECTL) delete --ignore-not-found=$(ignore-not-found) -f -

##@ Helm

CHART_DIR ?= charts/kitchen
# Base domain for the Helm targets: generated URLs are <slug>.$(BASE_DOMAIN).
BASE_DOMAIN ?= apps.example.com
# Extra flags passed to helm install/upgrade, e.g. HELM_ARGS="--set replicaCount=2".
HELM_ARGS ?=

.PHONY: helm-manifests
helm-manifests: manifests ## Regenerate the chart's CRD and manager ClusterRole templates from config/.
	./hack/gen-helm-manifests.sh

.PHONY: helm-lint
helm-lint: helm ## Lint the Helm chart.
	$(HELM) lint $(CHART_DIR) --namespace kitchen-system --set kitchen.baseDomain=$(BASE_DOMAIN)

.PHONY: helm-template
helm-template: helm ## Render the Helm chart locally.
	$(HELM) template kitchen $(CHART_DIR) --namespace kitchen-system --set kitchen.baseDomain=$(BASE_DOMAIN) $(HELM_ARGS)

.PHONY: helm-verify
helm-verify: helm-manifests helm-lint ## Fail if the generated chart templates are out of date.
	@git diff --exit-code -- $(CHART_DIR) || { \
		echo "Chart templates are out of date. Run 'make helm-manifests' and commit the result."; \
		exit 1; \
	}

.PHONY: helm-package
helm-package: helm ## Package the chart into dist/.
	mkdir -p dist
	$(HELM) package $(CHART_DIR) --destination dist

.PHONY: helm-install
helm-install: helm ## Install or upgrade the chart in the current kubecontext. Set BASE_DOMAIN and IMG.
	$(HELM) upgrade --install kitchen $(CHART_DIR) \
		--namespace kitchen-system --create-namespace \
		--set kitchen.baseDomain=$(BASE_DOMAIN) \
		--set image.repository=$(firstword $(subst :, ,$(IMG))) \
		--set image.tag=$(word 2,$(subst :, ,$(IMG))) \
		$(HELM_ARGS)

.PHONY: helm-uninstall
helm-uninstall: helm ## Uninstall the chart. CRDs and the Kitchen object are left behind by design.
	$(HELM) uninstall kitchen --namespace kitchen-system

##@ Dependencies

## Location to install dependencies to
LOCALBIN ?= $(shell pwd)/bin
$(LOCALBIN):
	mkdir -p $(LOCALBIN)

## Tool Binaries
KUBECTL ?= kubectl
KIND ?= kind
KUSTOMIZE ?= $(LOCALBIN)/kustomize
CONTROLLER_GEN ?= $(LOCALBIN)/controller-gen
ENVTEST ?= $(LOCALBIN)/setup-envtest
GOLANGCI_LINT = $(LOCALBIN)/golangci-lint
HELM ?= $(LOCALBIN)/helm

## Tool Versions
KUSTOMIZE_VERSION ?= v5.6.0
CONTROLLER_TOOLS_VERSION ?= v0.20.1
#ENVTEST_VERSION is the version of controller-runtime release branch to fetch the envtest setup script (i.e. release-0.20)
ENVTEST_VERSION ?= $(shell go list -m -f "{{ .Version }}" sigs.k8s.io/controller-runtime | awk -F'[v.]' '{printf "release-%d.%d", $$2, $$3}')
#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell go list -m -f "{{ .Version }}" k8s.io/api | awk -F'[v.]' '{printf "1.%d", $$3}')
GOLANGCI_LINT_VERSION ?= v1.63.4
HELM_VERSION ?= v3.16.4

.PHONY: kustomize
kustomize: $(KUSTOMIZE) ## Download kustomize locally if necessary.
$(KUSTOMIZE): $(LOCALBIN)
	$(call go-install-tool,$(KUSTOMIZE),sigs.k8s.io/kustomize/kustomize/v5,$(KUSTOMIZE_VERSION))

.PHONY: controller-gen
controller-gen: $(CONTROLLER_GEN) ## Download controller-gen locally if necessary.
$(CONTROLLER_GEN): $(LOCALBIN)
	$(call go-install-tool,$(CONTROLLER_GEN),sigs.k8s.io/controller-tools/cmd/controller-gen,$(CONTROLLER_TOOLS_VERSION))

.PHONY: setup-envtest
setup-envtest: envtest ## Download the binaries required for ENVTEST in the local bin directory.
	@echo "Setting up envtest binaries for Kubernetes version $(ENVTEST_K8S_VERSION)..."
	@$(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path || { \
		echo "Error: Failed to set up envtest binaries for version $(ENVTEST_K8S_VERSION)."; \
		exit 1; \
	}

.PHONY: envtest
envtest: $(ENVTEST) ## Download setup-envtest locally if necessary.
$(ENVTEST): $(LOCALBIN)
	$(call go-install-tool,$(ENVTEST),sigs.k8s.io/controller-runtime/tools/setup-envtest,$(ENVTEST_VERSION))

.PHONY: golangci-lint
golangci-lint: $(GOLANGCI_LINT) ## Download golangci-lint locally if necessary.
$(GOLANGCI_LINT): $(LOCALBIN)
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))

.PHONY: helm
helm: $(HELM) ## Download helm locally if necessary.
$(HELM): $(LOCALBIN)
	@{ test -x $(HELM) && $(HELM) version --short | grep -q $(HELM_VERSION); } || { \
		set -e ;\
		OS=$$(go env GOOS); ARCH=$$(go env GOARCH) ;\
		echo "Downloading helm $(HELM_VERSION) for $${OS}/$${ARCH}" ;\
		TMPDIR=$$(mktemp -d) ;\
		curl -fsSL https://get.helm.sh/helm-$(HELM_VERSION)-$${OS}-$${ARCH}.tar.gz | tar -xz -C $${TMPDIR} ;\
		mv $${TMPDIR}/$${OS}-$${ARCH}/helm $(HELM) ;\
		rm -rf $${TMPDIR} ;\
	}

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
# The toolchain go.mod pins. Tools are built with it rather than whatever go
# happens to be on PATH: `go install pkg@version` ignores the surrounding
# module, and golangci-lint refuses to analyze code targeting a newer Go than
# the one it was built with — so a PATH toolchain older than the pin would
# produce a linter that rejects the repo.
#
# The linter is also *run* under it, which is a separate problem with the same
# answer. golangci-lint type-checks through `go list -export`, so the export
# data it reads is written by the go on PATH, while the decoder that reads it
# is the golang.org/x/tools the pinned golangci-lint vendored. A newer
# toolchain writes a newer export data format — go1.27 writes version 4, and
# v1.63.4 tops out at version 2 — and the linter then resolves nothing and
# reports every identifier in the tree as undefined, which reads as "the
# repository does not compile" rather than as a version mismatch.
#
# GOTOOLCHAIN=auto does not save us: it upgrades to satisfy the `toolchain`
# line and never downgrades, so a machine on go1.27 stays on go1.27. Naming
# the version forces the downgrade, at the cost of one toolchain download on a
# machine that has not got it — which building the tools already required.
# Being set in the recipe, it also wins over a GOTOOLCHAIN in the environment,
# so there is no combination of local Go and local settings left for this to
# fail under. That is why there is no "your Go is too new" diagnostic here:
# with the pin in place nothing can reach the condition it would report.
GO_TOOLCHAIN = $(shell awk '/^toolchain /{print $$2}' go.mod)

define go-install-tool
@[ -f "$(1)-$(3)" ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f $(1) || true ;\
GOBIN=$(LOCALBIN) GOTOOLCHAIN=$(GO_TOOLCHAIN) go install $${package} ;\
mv $(1) $(1)-$(3) ;\
} ;\
ln -sf $(1)-$(3) $(1)
endef

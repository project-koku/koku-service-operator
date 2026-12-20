# VERSION defines the project version for the bundle.
# Update this value when you upgrade the version of your project.
# To re-generate a bundle for another specific version without changing the standard setup, you can:
# - use the VERSION as arg of the bundle target (e.g make bundle VERSION=0.9.1)
# - use environment variables to overwrite this value (e.g export VERSION=0.9.1)
VERSION ?= 0.9.1

# CHANNELS define the bundle channels used in the bundle.
# Beta is the pre-GA stream; add stable at GA (e.g. CHANNELS = "beta,stable").
# Override per invocation: make bundle CHANNELS=beta,stable
CHANNELS ?= beta
ifneq ($(origin CHANNELS), undefined)
BUNDLE_CHANNELS := --channels=$(CHANNELS)
endif

# DEFAULT_CHANNEL defines the default channel used in the bundle.
# Override per invocation: make bundle DEFAULT_CHANNEL=beta
DEFAULT_CHANNEL ?= beta
ifneq ($(origin DEFAULT_CHANNEL), undefined)
BUNDLE_DEFAULT_CHANNEL := --default-channel=$(DEFAULT_CHANNEL)
endif
BUNDLE_METADATA_OPTS ?= $(BUNDLE_CHANNELS) $(BUNDLE_DEFAULT_CHANNEL)

# IMAGE_TAG_BASE defines the docker.io namespace and part of the image name for remote images.
# This variable is used to construct full image tags for bundle and catalog images.
#
# For example, running 'make bundle-build bundle-push catalog-build catalog-push' will build and push both
# openshift.io/koku-service-operator-bundle:$VERSION and openshift.io/koku-service-operator-catalog:$VERSION.
OPERATOR_REPO := quay.io/project-koku/koku-service-operator
IMAGE_TAG_BASE ?= $(OPERATOR_REPO)

# BUNDLE_IMG defines the image:tag used for the bundle.
# You can use it as an arg. (E.g make bundle-build BUNDLE_IMG=<some-registry>/<project-name-bundle>:<tag>)
BUNDLE_IMG ?= $(IMAGE_TAG_BASE)-bundle:v$(VERSION)

# BUNDLE_GEN_FLAGS are the flags passed to the operator-sdk generate bundle command
BUNDLE_GEN_FLAGS ?= -q --overwrite --version $(VERSION) $(BUNDLE_METADATA_OPTS)

# USE_IMAGE_DIGESTS defines if images are resolved via tags or digests
# You can enable this value if you would like to use SHA Based Digests
# To enable set flag to true
USE_IMAGE_DIGESTS ?= false
ifeq ($(USE_IMAGE_DIGESTS), true)
	BUNDLE_GEN_FLAGS += --use-image-digests
endif

# Set the Operator SDK version to use. By default, what is installed on the system is used.
# This is useful for CI or a project to utilize a specific version of the operator-sdk toolkit.
OPERATOR_SDK_VERSION ?= v1.42.3
# Local runs and installs can precede publication of the next version.
# Custom registries retain the versioned development build convention.
VERSIONED_IMG = $(IMAGE_TAG_BASE):v$(VERSION)
ifeq ($(origin IMAGE_TAG_BASE),file)
IMG ?= $(IMAGE_TAG_BASE):main
else
IMG ?= $(VERSIONED_IMG)
endif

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

.PHONY: manifests
manifests: controller-gen ## Generate WebhookConfiguration, ClusterRole and CustomResourceDefinition objects.
	$(CONTROLLER_GEN) rbac:roleName=manager-role crd webhook \
	  "paths=./api/...;./internal/...;./cmd/...;./test/..." \
	  output:crd:artifacts:config=config/crd/bases \
	  output:webhook:artifacts:config=config/webhook

.PHONY: generate
generate: controller-gen ## Generate code containing DeepCopy, DeepCopyInto, and DeepCopyObject method implementations.
	$(CONTROLLER_GEN) object:headerFile="scripts/boilerplate.go.txt" \
	  "paths=./api/...;./internal/...;./cmd/...;./test/..."

.PHONY: fmt
fmt: ## Run go fmt against code.
	go fmt ./...

.PHONY: vet
vet: ## Run go vet against code.
	go vet ./...

.PHONY: test
test: manifests generate fmt vet setup-envtest ## Run tests.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" go test $$(go list ./... | grep -v /e2e) -coverprofile cover.out

.PHONY: test-scripts
test-scripts: yq ## Run no-cluster script tests (pre-prod demos, deploy-test-operator).
	YQ="$(YQ)" ./scripts/demo-preprod_test.sh
	./scripts/deploy-test-operator_test.sh
	./scripts/ci/e2e_test.sh
	./scripts/pytest_markexpr_test.sh
	./scripts/deploy-rhbk_test.sh
	./scripts/deploy-s4-test_test.sh
	./scripts/perf-testing_test.sh
	YQ="$(YQ)" ./scripts/must-gather_test.sh

# Statement coverage across internal/controller + internal/resources (coverpkg),
# not make test's per-package cover.out. Override: make coverage-gate COVERAGE_MIN=84.0
COVERAGE_PKG ?= ./internal/...
COVERAGE_MIN ?= 85.0

.PHONY: coverage-gate
coverage-gate: setup-envtest ## Fail if ./internal/... statement coverage is below COVERAGE_MIN.
	KUBEBUILDER_ASSETS="$(shell $(ENVTEST) use $(ENVTEST_K8S_VERSION) --bin-dir $(LOCALBIN) -p path)" go test $(COVERAGE_PKG) -coverprofile cover.internal.out -coverpkg=$(COVERAGE_PKG)
	@go tool cover -func=cover.internal.out | awk -v min="$(COVERAGE_MIN)" '\
	  /^total:/ {\
	    found=1;\
	    pct=$$NF; gsub(/%/,"",pct);\
	    if (pct+0 < min+0) { printf "FAIL: internal coverage %.1f%% is below minimum %.1f%%\n", pct, min; exit 1 }\
	    printf "OK: internal coverage %.1f%% (minimum %.1f%%)\n", pct, min\
	  }\
	  END { if (!found) { print "FAIL: no total coverage line in cover.internal.out"; exit 1 } }'

# TODO(user): To use a different vendor for e2e tests, modify the setup under 'tests/e2e'.
# The default setup assumes Kind is pre-installed and builds/loads the Manager Docker image locally.
# CertManager is installed by default; skip with:
# - CERT_MANAGER_INSTALL_SKIP=true
KIND_CLUSTER ?= koku-service-operator-test-e2e

.PHONY: setup-test-e2e
setup-test-e2e: ## Set up a Kind cluster for e2e tests if it does not exist
	@command -v $(KIND) >/dev/null 2>&1 || { \
		echo "Kind is not installed. Please install Kind manually."; \
		exit 1; \
	}
	@case "$$($(KIND) get clusters)" in \
		*"$(KIND_CLUSTER)"*) \
			echo "Kind cluster '$(KIND_CLUSTER)' already exists. Skipping creation." ;; \
		*) \
			echo "Creating Kind cluster '$(KIND_CLUSTER)'..."; \
			$(KIND) create cluster --name $(KIND_CLUSTER) ;; \
	esac

.PHONY: test-e2e
test-e2e: setup-test-e2e manifests generate fmt vet ## Run the e2e tests. Expected an isolated environment using Kind.
	KIND_CLUSTER=$(KIND_CLUSTER) go test ./test/e2e/ -v -ginkgo.v
	$(MAKE) cleanup-test-e2e

.PHONY: cleanup-test-e2e
cleanup-test-e2e: ## Tear down the Kind cluster used for e2e tests
	@$(KIND) delete cluster --name $(KIND_CLUSTER)

.PHONY: test-e2e-cmsc
test-e2e-cmsc: ## Run COST-7698 operator lifecycle e2e (requires E2E_CLUSTER=1 and reconciled stack)
	@if [ "$${E2E_CLUSTER:-}" != "1" ]; then \
		echo "Set E2E_CLUSTER=1 (see docs/development/cmsc-e2e.md)"; \
		exit 1; \
	fi
	go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E -v -ginkgo.v -timeout 2h -ginkgo.timeout 2h

.PHONY: lint
lint: golangci-lint ## Run golangci-lint linter
	$(GOLANGCI_LINT) run

.PHONY: lint-fix
lint-fix: golangci-lint ## Run golangci-lint linter and perform fixes
	$(GOLANGCI_LINT) run --fix

.PHONY: lint-config
lint-config: golangci-lint ## Verify golangci-lint linter configuration
	$(GOLANGCI_LINT) config verify

##@ Build

.PHONY: build
build: manifests generate fmt vet ## Build manager binary.
	go build -o bin/manager cmd/main.go

.PHONY: run
run: manifests generate fmt vet ## Run a controller from your host (pins cache via NAMESPACE or WATCH_NAMESPACE).
	@if [ -z "$${NAMESPACE}" ] && [ -z "$${WATCH_NAMESPACE}" ]; then \
		echo "NAMESPACE (or WATCH_NAMESPACE) is required for out-of-cluster runs (pins the informer cache)."; \
		echo "In-cluster / OLM AllNamespaces watches every namespace; local dev make run does not."; \
		echo "Example: NAMESPACE=cost-onprem IMG=default-route-openshift-image-registry.apps-crc.testing/cost-onprem/koku-service-operator:dev make run"; \
		exit 1; \
	fi
	# IMG always has a Makefile default (IMAGE_TAG_BASE:vVERSION); override for your registry.
	# --dev skips admission webhook registration (no TLS certs for local dev).
	# Pass both pins through; resolveWatchNamespace() accepts either (WATCH_NAMESPACE wins).
	NAMESPACE=$(NAMESPACE) WATCH_NAMESPACE=$(WATCH_NAMESPACE) go run ./cmd/main.go --dev --operator-image=$(IMG)

# If you wish to build the manager image targeting other platforms you can use the --platform flag.
# (i.e. docker build --platform linux/arm64). However, you must enable docker buildKit for it.
# More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# Optional path to a local rbac-mini checkout. When set, docker-build stages it
# into rbac-mini-src/ for the Dockerfile to build.
# Example: make docker-build RBAC_MINI_LOCAL_DIR=../rbac-mini
# Leave empty to use the Dockerfile RBAC_MINI_REF.
RBAC_MINI_LOCAL_DIR ?=

.PHONY: prepare-rbac-mini-src
prepare-rbac-mini-src: ## Stage an optional local Mini checkout for the image build.
	@mkdir -p rbac-mini-src
	@# Keep tracked .gitkeep; remove any previously staged Mini sources.
	@find rbac-mini-src -mindepth 1 ! -name '.gitkeep' -exec rm -rf {} +
	@if [ -n "$(RBAC_MINI_LOCAL_DIR)" ]; then \
		if [ ! -f "$(RBAC_MINI_LOCAL_DIR)/go.mod" ]; then \
			echo "RBAC_MINI_LOCAL_DIR=$(RBAC_MINI_LOCAL_DIR): go.mod not found" >&2; \
			exit 1; \
		fi; \
		echo "Staging local rbac-mini from $(RBAC_MINI_LOCAL_DIR)"; \
		rsync -a \
			--exclude .git --exclude rbac.db --exclude coverage.out --exclude bin/ \
			"$(RBAC_MINI_LOCAL_DIR)/" rbac-mini-src/; \
	else \
		echo "Using the Dockerfile RBAC_MINI_REF"; \
	fi

.PHONY: docker-build
docker-build: prepare-rbac-mini-src ## Build docker image with the manager.
	$(CONTAINER_TOOL) build -t ${IMG} .

.PHONY: verify-fips
verify-fips: ## Verify native FIPS activation and strict startup in an already-built IMG.
	CONTAINER_TOOL=$(CONTAINER_TOOL) bash ./scripts/verify-fips.sh $(IMG)

.PHONY: verify-envoy-config
verify-envoy-config: ## Validate rendered gateway and UI auth Envoy configs in the gateway images (ENVOY_IMAGES overrides).
	CONTAINER_TOOL=$(CONTAINER_TOOL) bash ./scripts/verify-envoy-config.sh $(ENVOY_IMAGES)

# Reserve the shared development and version tags for verified CI builds.
ifneq ($(filter docker-push docker-buildx,$(MAKECMDGOALS)),)
ifneq ($(filter $(OPERATOR_REPO):main $(OPERATOR_REPO):latest $(OPERATOR_REPO):v%,$(IMG)),)
$(error CI owns $(IMG). Set IMG or IMAGE_TAG_BASE to a development destination)
endif
endif

.PHONY: docker-push
docker-push: ## Push docker image with the manager.
	$(CONTAINER_TOOL) push ${IMG}

CRC_NAMESPACE ?= cost-onprem
CRC_REGISTRY_HOST ?= default-route-openshift-image-registry.apps-crc.testing
CRC_OPERATOR_IMG ?= $(CRC_REGISTRY_HOST)/$(CRC_NAMESPACE)/koku-service-operator:dev

.PHONY: crc-dev
crc-dev: ## Install CRDs and RBAC on CRC (namespace=$(CRC_NAMESPACE)).
	./scripts/deploy-crc.sh $(CRC_NAMESPACE)

.PHONY: crc-operator-image
crc-operator-image: ## Build and push operator image to the CRC internal registry.
	$(MAKE) docker-build IMG=$(CRC_OPERATOR_IMG) RBAC_MINI_LOCAL_DIR="$(RBAC_MINI_LOCAL_DIR)"
	./scripts/push-image-crc.sh $(CRC_OPERATOR_IMG)

# PLATFORMS defines the target platforms for the manager image be built to provide support to multiple
# architectures. (i.e. make docker-buildx IMG=myregistry/mypoperator:0.0.1). To use this option you need to:
# - be able to use docker buildx. More info: https://docs.docker.com/build/buildx/
# - have enabled BuildKit. More info: https://docs.docker.com/develop/develop-images/build_enhancements/
# - be able to push the image to your registry (i.e. if you do not set a valid value via IMG=<myregistry/image:<tag>> then the export will fail)
# To adequately provide solutions that are compatible with multiple platforms, you should consider using this option.
PLATFORMS ?= linux/arm64,linux/amd64,linux/s390x,linux/ppc64le
.PHONY: docker-buildx
docker-buildx: prepare-rbac-mini-src ## Build and push docker image for the manager for cross-platform support
	- $(CONTAINER_TOOL) buildx create --name koku-service-operator-builder
	$(CONTAINER_TOOL) buildx use koku-service-operator-builder
	- $(CONTAINER_TOOL) buildx build --push --platform=$(PLATFORMS) --tag ${IMG} -f Dockerfile .
	- $(CONTAINER_TOOL) buildx rm koku-service-operator-builder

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

## Tool Versions
KUSTOMIZE_VERSION ?= v5.6.0
CONTROLLER_TOOLS_VERSION ?= v0.23.0
#ENVTEST_VERSION is the version of controller-runtime release branch to fetch the envtest setup script (i.e. release-0.20)
ENVTEST_VERSION ?= $(shell go list -m -f "{{ .Version }}" sigs.k8s.io/controller-runtime | awk -F'[v.]' '{printf "release-%d.%d", $$2, $$3}')
#ENVTEST_K8S_VERSION is the version of Kubernetes to use for setting up ENVTEST binaries (i.e. 1.31)
ENVTEST_K8S_VERSION ?= $(shell go list -m -f "{{ .Version }}" k8s.io/api | awk -F'[v.]' '{printf "1.%d", $$3}')
GOLANGCI_LINT_VERSION ?= v2.15.0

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
	$(call go-install-tool,$(GOLANGCI_LINT),github.com/golangci/golangci-lint/v2/cmd/golangci-lint,$(GOLANGCI_LINT_VERSION))

# go-install-tool will 'go install' any package with custom target and name of binary, if it doesn't exist
# $1 - target path with name of binary
# $2 - package url which can be installed
# $3 - specific version of package
define go-install-tool
@[ -f "$(1)-$(3)" ] || { \
set -e; \
package=$(2)@$(3) ;\
echo "Downloading $${package}" ;\
rm -f $(1) || true ;\
GOBIN=$(LOCALBIN) go install $${package} ;\
mv $(1) $(1)-$(3) ;\
} ;\
ln -sf $(1)-$(3) $(1)
endef

.PHONY: operator-sdk
OPERATOR_SDK ?= $(LOCALBIN)/operator-sdk
operator-sdk: ## Download operator-sdk locally if necessary.
ifeq (,$(wildcard $(OPERATOR_SDK)))
ifeq (, $(shell which operator-sdk 2>/dev/null))
	@{ \
	set -e ;\
	mkdir -p $(dir $(OPERATOR_SDK)) ;\
	OS=$(shell go env GOOS) && ARCH=$(shell go env GOARCH) && \
	curl -sSLo $(OPERATOR_SDK) https://github.com/operator-framework/operator-sdk/releases/download/$(OPERATOR_SDK_VERSION)/operator-sdk_$${OS}_$${ARCH} ;\
	chmod +x $(OPERATOR_SDK) ;\
	}
else
OPERATOR_SDK = $(shell which operator-sdk)
endif
endif


YQ_VERSION ?= v4.53.6
# Explicit development builds keep tagged operands and require no registry lookup.
ifneq ($(filter-out file,$(origin IMG) $(origin IMAGE_TAG_BASE)),)
DEVELOPMENT_BUNDLE := true
endif
OCP_VERSION ?= v4.22
MIN_KUBE_VERSION = 1.25.0

YQ ?= $(LOCALBIN)/yq

.PHONY: yq
yq: ## Download yq locally into bin/ if necessary.
ifeq (,$(wildcard $(YQ)))
	@{ \
	set -e ;\
	mkdir -p $(dir $(YQ)) ;\
	OS=$$(go env GOOS) && ARCH=$$(go env GOARCH) && \
	curl -sSLo $(YQ) https://github.com/mikefarah/yq/releases/download/$(YQ_VERSION)/yq_$${OS}_$${ARCH} && chmod +x $(YQ) ;\
	}
endif

# Resolve the raw multi-arch index, never a host-specific manifest.
define resolve_index
resolve_index() { \
	local ref="$$1" digest; \
	[[ "$$ref" =~ ^(quay\.io|docker\.io)/[a-z0-9._/-]+:[A-Za-z0-9_][A-Za-z0-9_.-]{0,127}$$ ]] || \
		{ echo "Expected a public Quay or Docker Hub tag: $$ref" >&2; return 1; }; \
	echo "Resolving $$ref" >&2; \
	skopeo inspect --no-creds --raw "docker://$$ref" > "$$tmp/index.json" || return 1; \
	jq -e '[.manifests[].platform | select(.os == "linux") | .architecture] | index("amd64") != null and index("arm64") != null' "$$tmp/index.json" >/dev/null || \
		{ echo "Expected linux/amd64 and linux/arm64 in $$ref" >&2; return 1; }; \
	digest=$$(skopeo manifest-digest "$$tmp/index.json") || return 1; \
	[[ "$$digest" =~ ^sha256:[a-f0-9]{64}$$ ]] || return 1; \
	echo "$${ref%:*}@$$digest"; \
}
endef

.PHONY: bundle
bundle: manifests kustomize operator-sdk yq ## Generate bundle manifests and metadata, then validate generated files.
	$(OPERATOR_SDK) generate kustomize manifests -q
	# Kustomize propagates the image into --operator-image for /wait-for.
	# Keep the release digest out of the development manager overlay.
	@set -e; tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	operator="$(IMAGE_SHA)"; \
	images=internal/release/images.json; \
	if [[ "$(DEVELOPMENT_BUNDLE)" == true ]]; then \
		[[ -z "$$operator" ]] || { echo "Use IMG or IMAGE_TAG_BASE for development, or IMAGE_SHA for release preparation." >&2; exit 1; }; \
		operator="$(IMG)"; \
	else \
		[[ -z "$$operator" || "$$operator" =~ ^[^[:space:]@]+@sha256:[a-f0-9]{64}$$ ]] || \
			{ echo "IMAGE_SHA must be a full operator image reference pinned by digest." >&2; exit 1; }; \
		$(resolve_index); \
		jq -e 'keys == ["gateway","koku","ui"] and all(.[]; type == "string" and (test("[[:cntrl:]]") | not))' "$$images" >/dev/null; \
		for key in gateway koku ui; do \
			ref=$$(jq -r --arg key "$$key" '.[$$key]' "$$images"); \
			pin=$$(resolve_index "$$ref"); \
			jq --arg key "$$key" --arg pin "$$pin" '.[$$key] = $$pin' "$$images" > "$$tmp/$$key.json"; \
			images="$$tmp/$$key.json"; \
		done; \
		if [[ -z "$$operator" ]]; then \
			operator=$$(resolve_index "$(VERSIONED_IMG)"); \
			$(YQ) -o=json '.spec.relatedImages' bundle/manifests/koku-service-operator.clusterserviceversion.yaml | \
				jq -e --slurpfile pins "$$images" 'map(select(.name != "koku-service-operator")) | map({key:.name,value:.image}) | from_entries == $$pins[0]' >/dev/null || \
				{ echo "Operand tags differ from the reviewed CSV. Regenerate with IMAGE_SHA and review before release." >&2; exit 1; }; \
		fi; \
	fi; \
	cp -R config "$$tmp/config"; \
	(cd "$$tmp/config/manager" && $(KUSTOMIZE) edit set image "controller=$$operator"); \
	$(KUSTOMIZE) build "$$tmp/config/manifests" | $(OPERATOR_SDK) generate bundle $(BUNDLE_GEN_FLAGS); \
	csv=bundle/manifests/koku-service-operator.clusterserviceversion.yaml; \
	OPERATOR="$$operator" $(YQ) -i '.metadata.annotations.containerImage = strenv(OPERATOR)' "$$csv"; \
	$(YQ) -i '.spec.minKubeVersion = "$(MIN_KUBE_VERSION)"' "$$csv"; \
	IMAGES="$$images" OPERATOR="$$operator" $(YQ) -i --from-file hack/bundle/images.yq "$$csv"
	$(YQ) -i '.annotations."com.redhat.openshift.versions" = "$(OCP_VERSION)"' bundle/metadata/annotations.yaml
	$(YQ) -i '(.annotations."com.redhat.openshift.versions" | key) head_comment="OpenShift specific annotations."' bundle/metadata/annotations.yaml
	$(YQ) -i '.metadata.labels["operatorframework.io/arch.amd64"] = "supported"' bundle/manifests/koku-service-operator.clusterserviceversion.yaml
	$(YQ) -i '.metadata.labels["operatorframework.io/arch.arm64"] = "supported"' bundle/manifests/koku-service-operator.clusterserviceversion.yaml
	$(YQ) -i '.metadata.labels["operatorframework.io/os.linux"] = "supported"' bundle/manifests/koku-service-operator.clusterserviceversion.yaml
	$(YQ) -i '.spec.description |= load_str("docs/csv-description.md")' bundle/manifests/koku-service-operator.clusterserviceversion.yaml
	$(OPERATOR_SDK) bundle validate ./bundle

.PHONY: bundle-build
bundle-build: ## Build the bundle image.
	$(CONTAINER_TOOL) build -f bundle.Dockerfile -t $(BUNDLE_IMG) .

.PHONY: bundle-push
bundle-push: ## Push the bundle image.
	$(MAKE) docker-push IMG=$(BUNDLE_IMG)

.PHONY: bundle-run
bundle-run: operator-sdk ## Install the operator from BUNDLE_IMG via OLM (local/dev).
	$(OPERATOR_SDK) run bundle $(BUNDLE_IMG)

.PHONY: bundle-cleanup
bundle-cleanup: operator-sdk ## Remove the operator installed by bundle-run.
	$(OPERATOR_SDK) cleanup koku-service-operator


.PHONY: opm
OPM = $(LOCALBIN)/opm
opm: ## Download opm locally if necessary.
ifeq (,$(wildcard $(OPM)))
ifeq (,$(shell which opm 2>/dev/null))
	@{ \
	set -e ;\
	mkdir -p $(dir $(OPM)) ;\
	OS=$(shell go env GOOS) && ARCH=$(shell go env GOARCH) && \
	curl -sSLo $(OPM) https://github.com/operator-framework/operator-registry/releases/download/v1.55.0/$${OS}-$${ARCH}-opm ;\
	chmod +x $(OPM) ;\
	}
else
OPM = $(shell which opm)
endif
endif

# The image tag given to the resulting catalog image (e.g. make catalog-build CATALOG_IMG=example.com/operator-catalog:v0.2.0).
CATALOG_IMG ?= $(IMAGE_TAG_BASE)-catalog:v$(VERSION)

# Build a File-Based Catalog (FBC) image from the bundle image, BUNDLE_IMG.
CATALOG_DIR ?= catalog

.PHONY: catalog-render
catalog-render: opm yq ## Render bundle images into an FBC catalog directory.
	rm -rf $(CATALOG_DIR) $(CATALOG_DIR).Dockerfile
	mkdir -p $(CATALOG_DIR)
	# Use the CSV in the requested bundle image, even when it differs from the local checkout.
	@set -eo pipefail; tmp=$$(mktemp -d); trap 'rm -rf "$$tmp"' EXIT; \
	$(OPM) render "$(BUNDLE_IMG)" -o yaml > "$$tmp/bundle.yaml"; \
	objects='.properties[] | select(.type == "olm.bundle.object") | .value.data | @base64d | from_json'; \
	icon='select(.kind == "ClusterServiceVersion") | .spec.icon[0] | select(.mediatype == "image/svg+xml") | .base64data'; \
	$(YQ) -er "$$objects | $$icon" "$$tmp/bundle.yaml" | base64 -d > "$$tmp/icon.svg" || \
		{ echo "Cannot extract the SVG icon from the bundle CSV" >&2; exit 1; }; \
	$(OPM) init koku-service-operator --default-channel=$(DEFAULT_CHANNEL) --icon "$$tmp/icon.svg" -o yaml > $(CATALOG_DIR)/index.yaml; \
	cat "$$tmp/bundle.yaml" >> $(CATALOG_DIR)/index.yaml; \
	BUNDLE_NAME=$$($(YQ) -er 'select(.schema == "olm.bundle") | .name' "$$tmp/bundle.yaml"); \
	echo "Detected Bundle Entry: $$BUNDLE_NAME" ; \
	echo "---"                                                        >> $(CATALOG_DIR)/index.yaml ; \
	echo "schema: olm.channel"                                        >> $(CATALOG_DIR)/index.yaml ; \
	echo "package: koku-service-operator"                            >> $(CATALOG_DIR)/index.yaml ; \
	echo "name: $(DEFAULT_CHANNEL)"                                   >> $(CATALOG_DIR)/index.yaml ; \
	echo "entries:"                                                   >> $(CATALOG_DIR)/index.yaml ; \
	echo "  - name: $$BUNDLE_NAME"                                     >> $(CATALOG_DIR)/index.yaml
	$(OPM) validate $(CATALOG_DIR)
	$(OPM) generate dockerfile $(CATALOG_DIR)

.PHONY: catalog-build
catalog-build: catalog-render ## Build an FBC catalog image.
	$(CONTAINER_TOOL) build -f $(CATALOG_DIR).Dockerfile -t $(CATALOG_IMG) .

.PHONY: catalog-build-amd64
catalog-build-amd64: catalog-render ## Build a linux/amd64 FBC catalog image (Mac ARM → remote amd64 cluster).
	$(CONTAINER_TOOL) build --platform linux/amd64 -f $(CATALOG_DIR).Dockerfile -t $(CATALOG_IMG) .

# Push the catalog image.
.PHONY: catalog-push
catalog-push: ## Push a catalog image.
	$(MAKE) docker-push IMG=$(CATALOG_IMG)

.PHONY: catalog-build-multiplatform
catalog-build-multiplatform: catalog-render ## Buildx-push a multiplatform FBC catalog image (CI/publish target).
	$(CONTAINER_TOOL) buildx build --platform linux/amd64,linux/arm64 --push -f $(CATALOG_DIR).Dockerfile -t $(CATALOG_IMG) .

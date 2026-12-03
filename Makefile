.DEFAULT_GOAL := build

GO ?= go
LOCALBIN ?= $(CURDIR)/bin
LINTER_VERSION ?= v2.14.0
GOVULNCHECK_VERSION ?= v1.8.0
GOIMPORTS_VERSION ?= v0.50.0
CONTROLLER_TOOLS_VERSION ?= v0.19.0
LINTER := $(LOCALBIN)/golangci-lint-$(LINTER_VERSION)
GOVULNCHECK := $(LOCALBIN)/govulncheck-$(GOVULNCHECK_VERSION)
GOIMPORT := $(LOCALBIN)/goimports-$(GOIMPORTS_VERSION)
CONTROLLER_GEN := $(LOCALBIN)/controller-gen-$(CONTROLLER_TOOLS_VERSION)
HELM ?= helm
HELM_CHART ?= charts/rhaf-portal-operator
HELM_RELEASE ?= rhaf-portal-operator
HELM_NAMESPACE ?= rhaf-system
HELM_IMAGE ?= quay.io/rhaf-ai/rhaf-portal-operator:dev
HELM_IMAGE_PULL_POLICY ?= IfNotPresent
LINT_GOGC ?= 20
LINT_DEADLINE ?= 10m

VERSION ?= 0.1.0-dev
PLATFORM ?= $(shell $(GO) env GOOS)-$(shell $(GO) env GOARCH)
CONTAINER_TOOL ?= podman
CONTAINER_REGISTRY ?= quay.io
CONTAINER_GROUP ?= rhaf-ai
IMAGE_TAG ?= $(CONTAINER_REGISTRY)/$(CONTAINER_GROUP)/rhaf-portal-operator:$(VERSION)
PUSH ?= false
OPENSHIFT_REGISTRY ?=
OPENSHIFT_INTERNAL_REGISTRY ?= image-registry.openshift-image-registry.svc:5000
OPENSHIFT_IMAGE_TAG ?= dev
OPENSHIFT_TLS_VERIFY ?= auto
OPENSHIFT_PLATFORM ?=
# Earlier versions deployed HELM_IMAGE on OpenShift. deploy-openshift-local keeps a command-line HELM_IMAGE working.
ifeq ($(origin HELM_IMAGE),command line)
OPENSHIFT_HELM_IMAGE ?= $(HELM_IMAGE)
endif
OPENSHIFT_HELM_IMAGE ?= $(OPENSHIFT_BUILT_IMAGE)
CORE_DIR ?= ../rhaf-portal-core
KUBECTL ?= kubectl
OC ?= oc
# dev-openshift-local always deploys the image that image-openshift pushes.
OPENSHIFT_BUILT_IMAGE = $(OPENSHIFT_INTERNAL_REGISTRY)/$(HELM_NAMESPACE)/rhaf-portal-operator:$(OPENSHIFT_IMAGE_TAG)

# helm_deploy installs or upgrades the chart. Arguments: image, pull policy.
helm_deploy = $(HELM) upgrade --install $(HELM_RELEASE) $(HELM_CHART) --namespace $(HELM_NAMESPACE) --create-namespace \
	--set image='$(1)' --set imagePullPolicy=$(2)
# A rebuilt image with the same tag does not change the Deployment. Restart it so the pod uses the new image.
# Argument: kubectl or oc.
restart_operator = $(1) rollout restart deployment --namespace $(HELM_NAMESPACE) \
	-l app.kubernetes.io/name=rhaf-portal-operator,app.kubernetes.io/instance=$(HELM_RELEASE)
openshift_push = CONTAINER_TOOL='$(CONTAINER_TOOL)' OPENSHIFT_NAMESPACE='$(HELM_NAMESPACE)' OPENSHIFT_REGISTRY='$(OPENSHIFT_REGISTRY)' \
	OPENSHIFT_IMAGE_TAG='$(OPENSHIFT_IMAGE_TAG)' OPENSHIFT_TLS_VERIFY='$(OPENSHIFT_TLS_VERIFY)' OPENSHIFT_PLATFORM='$(OPENSHIFT_PLATFORM)' \
	IMAGE_NAME='$(1)' BUILD_CONTEXT='$(2)' CONTAINERFILE='$(2)/Containerfile' ./scripts/push-image-openshift.sh

.PHONY: build run test fmt goimport fmt-check lint lint-fix vuln check generate manifests helm-lint image-local image-minikube image-openshift image-openshift-core dev-minikube dev-openshift-local deploy-openshift-local check-openshift-image clean build-image build-image-manifest test-image-manifest release-archive

build:
	mkdir -p build
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags='-s -w' -o build/rhaf-portal-operator ./cmd/rhaf-portal-operator

run:
	$(GO) run ./cmd/rhaf-portal-operator

test:
	$(GO) test ./...
	$(GO) vet ./...

fmt goimport: $(GOIMPORT)
	$(GOIMPORT) -w .

fmt-check: $(GOIMPORT)
	@files=$$($(GOIMPORT) -l .) && test -z "$$files" || { echo 'Run make fmt to format Go files.' >&2; exit 1; }

lint: $(LINTER)
	GOGC=$(LINT_GOGC) $(LINTER) run --config .golangci.yml --timeout $(LINT_DEADLINE)

lint-fix: $(LINTER)
	GOGC=$(LINT_GOGC) $(LINTER) run --config .golangci.yml --timeout $(LINT_DEADLINE) --fix

vuln: $(GOVULNCHECK)
	$(GOVULNCHECK) ./...

check: lint vuln

# generate creates DeepCopy implementations for the API types.
generate: $(CONTROLLER_GEN) $(GOIMPORT)
	$(CONTROLLER_GEN) object:headerFile="" paths="./api/..."
	$(GOIMPORT) -w ./api

# manifests generates CRDs and RBAC manifests from Kubebuilder markers.
manifests: $(CONTROLLER_GEN)
	$(CONTROLLER_GEN) crd paths="./api/..." output:crd:artifacts:config=config/crd/bases
	$(CONTROLLER_GEN) rbac:roleName=manager-role paths="./controllers/..." output:rbac:artifacts:config=config/rbac
	# Helm installs files in crds/ verbatim. Add its label only to the chart copies.
	for crd in config/crd/bases/*.yaml; do \
		awk '{print} /^  labels:$$/ {print "    app.kubernetes.io/managed-by: Helm"}' "$$crd" > "$(HELM_CHART)/crds/$${crd##*/}" || exit 1; \
	done

helm-lint:
	$(HELM) lint $(HELM_CHART)

# image-local builds a single-architecture image in the local Podman or Docker store.
image-local:
	$(CONTAINER_TOOL) build -f Containerfile -t $(HELM_IMAGE) .

# image-minikube builds the image inside the Minikube container runtime.
image-minikube:
	minikube image build -t $(HELM_IMAGE) -f Containerfile .

# image-openshift builds the image and pushes it to the OpenShift integrated registry.
image-openshift:
	$(call openshift_push,rhaf-portal-operator,.)

# image-openshift-core builds the Core image from CORE_DIR and pushes it to the OpenShift integrated registry.
image-openshift-core:
	$(call openshift_push,rhaf-portal-core,$(CORE_DIR))

dev-minikube: image-minikube
	$(call helm_deploy,$(HELM_IMAGE),$(HELM_IMAGE_PULL_POLICY))
	$(call restart_operator,$(KUBECTL))

# Fail before the build if the caller asks for an image that this target does not build.
dev-openshift-local: check-openshift-image image-openshift
	$(call helm_deploy,$(OPENSHIFT_BUILT_IMAGE),Always)
	$(call restart_operator,$(OC))

check-openshift-image:
	@if [ '$(origin HELM_IMAGE)' = 'command line' ] || [ '$(origin OPENSHIFT_HELM_IMAGE)' != 'file' ]; then \
		echo 'dev-openshift-local deploys the image that it builds: $(OPENSHIFT_BUILT_IMAGE).' >&2; \
		echo 'To deploy another image, use make deploy-openshift-local OPENSHIFT_HELM_IMAGE=<image>.' >&2; \
		exit 1; \
	fi

# deploy-openshift-local deploys the chart without a build. Use it for images that are already in a registry.
deploy-openshift-local:
	$(call helm_deploy,$(OPENSHIFT_HELM_IMAGE),Always)
	$(call restart_operator,$(OC))

$(LINTER):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) $(GO) install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(LINTER_VERSION)
	mv $(LOCALBIN)/golangci-lint $@

$(GOVULNCHECK):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) $(GO) install golang.org/x/vuln/cmd/govulncheck@$(GOVULNCHECK_VERSION)
	mv $(LOCALBIN)/govulncheck $@

$(GOIMPORT):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) $(GO) install golang.org/x/tools/cmd/goimports@$(GOIMPORTS_VERSION)
	mv $(LOCALBIN)/goimports $@

$(CONTROLLER_GEN):
	mkdir -p $(LOCALBIN)
	GOBIN=$(LOCALBIN) $(GO) install sigs.k8s.io/controller-tools/cmd/controller-gen@$(CONTROLLER_TOOLS_VERSION)
	mv $(LOCALBIN)/controller-gen $@

# Native builds use the same architecture suffixes as the published manifest.
build-image:
	CONTAINER_TOOL='$(CONTAINER_TOOL)' IMAGE_TAG='$(IMAGE_TAG)' PUSH='$(PUSH)' ./scripts/build-image.sh

build-image-manifest:
	CONTAINER_TOOL='$(CONTAINER_TOOL)' IMAGE_TAG='$(IMAGE_TAG)' ./scripts/build-image-manifest.sh

test-image-manifest:
	./scripts/test-build-image-manifest.sh

release-archive:
	GO='$(GO)' VERSION='$(VERSION)' PLATFORM='$(PLATFORM)' ./scripts/release-archive.sh

clean:
	rm -rf build dist

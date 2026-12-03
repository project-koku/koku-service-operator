# Build the manager binary
FROM registry.access.redhat.com/ubi9/go-toolset:1.26.10-1792592174 AS builder

# Pin the validated native Go module and retain the Red Hat toolchain. The
# no_openssl build tag below selects native crypto instead of the legacy backend.
# Both main packages bake in fips140=auto; strict mode rejects disabling it on
# a FIPS host. CGO is unnecessary for the native module.
# Write outputs under /tmp so rootless Podman / OpenShift random-UID builders
# can create the binaries (WORKDIR may not be writable).
ENV CGO_ENABLED=0 \
    GOFIPS140=v1.0.0 \
    GOEXPERIMENT=strictfipsruntime \
    GOTOOLCHAIN=local

ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace
# Copy the Go Modules manifests
COPY go.mod go.mod
COPY go.sum go.sum
# cache deps before building and copying source so that we don't need to re-download as much
# and so that source changes don't invalidate our downloaded layer
RUN go mod download

# Copy the go source
COPY cmd/ cmd/
COPY api/ api/
COPY internal/ internal/

# Build operator manager and wait-for helper (both shipped in the same image).
# wait-for is used by init containers in managed pods so they don't need a
# separate image — they reuse the operator image itself.
RUN GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -a -tags=no_openssl,nativefips -o /tmp/manager ./cmd
RUN GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -a -tags=no_openssl,nativefips -o /tmp/wait-for ./cmd/wait-for/
RUN go version -m /tmp/manager /tmp/wait-for

# Build rbac-mini for spec.rbac.backend: go in both operator images (COST-8610).
# Upstream Go builds download the version pinned in build/rbac-mini/go.mod and
# verify it against go.sum. Konflux provides those same modules from prefetch.
# Keep Mini compatible with the Red Hat toolchain and native FIPS settings below.
# See docs/development/rbac-backend-go.md when updating the pin.
FROM registry.access.redhat.com/ubi9/go-toolset:1.26.10-1792592174 AS rbac-mini-build

ENV CGO_ENABLED=0 \
    GOFIPS140=v1.0.0 \
    GOEXPERIMENT=strictfipsruntime \
    GOTOOLCHAIN=local

ARG TARGETOS
ARG TARGETARCH

WORKDIR /workspace/rbac-mini
COPY build/rbac-mini/go.mod build/rbac-mini/go.sum ./
# `make docker-build RBAC_MINI_LOCAL_DIR=../rbac-mini` stages a local checkout.
# Release builds use the tracked .gitkeep placeholder and select the module pin.
COPY rbac-mini-src/ /tmp/rbac-mini-context/
RUN package=rbac-go/cmd/rbac-go \
 && if [ -f /tmp/rbac-mini-context/go.mod ]; then \
      cd /tmp/rbac-mini-context && package=./cmd/rbac-go; \
    fi \
 && GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -buildvcs=false -a -tags=no_openssl,nativefips -o /tmp/rbac-mini "$package" \
 && go version -m /tmp/rbac-mini

# Use Red Hat UBI Micro as the minimal supported runtime image.
FROM registry.access.redhat.com/ubi9/ubi-micro:9.8-1791895366

WORKDIR /
COPY --from=builder /tmp/manager /manager
COPY --from=builder /tmp/wait-for /wait-for
COPY --from=rbac-mini-build /tmp/rbac-mini /usr/local/bin/rbac-mini
USER 65532:65532

ENTRYPOINT ["/manager"]

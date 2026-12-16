# Build the manager binary
FROM registry.access.redhat.com/ubi9/go-toolset:1.27-1796287627 AS builder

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

# Build rbac-mini at a pinned commit for the operator-managed RBAC service.
# Same FIPS contract as manager/wait-for (RH go-toolset 1.27 + GOTOOLCHAIN=local).
# Mini go.mod must be <= builder Go (1.27.x) and include native FIPS
# (cmd/rbac-go/fips.go). How to bump: docs/development/rbac-mini.md.
#
# Optional local override: `make docker-build RBAC_MINI_LOCAL_DIR=../rbac-mini`
# stages sources into rbac-mini-src/ and skips git clone.
FROM registry.access.redhat.com/ubi9/go-toolset:1.27-1796287627 AS rbac-mini-build

ENV CGO_ENABLED=0 \
    GOFIPS140=v1.0.0 \
    GOEXPERIMENT=strictfipsruntime \
    GOTOOLCHAIN=local

ARG TARGETOS
ARG TARGETARCH
ARG RBAC_MINI_REPO=https://github.com/project-koku/rbac-mini
# rbac-mini main after PR #26 (squash-merged): service-account group
# membership (PR #23), upstream membership parity and principal type matching
# the identity type (PR #24), RBAC Administrator for org admins and upstream's
# group member body (PR #26).
ARG RBAC_MINI_REF=d5a9b6a565c84235514c9d7c93902056daab52c1

# Makefile always creates rbac-mini-src/ (local tree or .gitkeep placeholder).
# Local tree has go.mod → build that. Otherwise fetch only the pinned commit
# into a fresh directory. Fetching by SHA also works for an unmerged PR head,
# which a clone of the branches does not contain.
COPY rbac-mini-src/ /tmp/rbac-mini-context/
# -buildvcs=false: tree may lack a usable .git identity inside the builder.
# Outputs stay under /tmp (writable by the go-toolset non-root UID).
RUN if [ -f /tmp/rbac-mini-context/go.mod ]; then \
      SRC=/tmp/rbac-mini-context; \
      if [ -f "$SRC/.konflux-staged" ]; then \
        staged_ref=$(git -C "$SRC" -c safe.directory="$SRC" rev-parse HEAD) \
        && staged_repo=$(git -C "$SRC" -c safe.directory="$SRC" config --local --get remote.origin.url) \
        && [ "$RBAC_MINI_REF" = "$staged_ref" ] \
        && [ "$RBAC_MINI_REPO" = "$staged_repo" ] \
        || { echo "Konflux Mini checkout does not match RBAC_MINI_REF and RBAC_MINI_REPO. Set the Mini pin in the Dockerfile." >&2; exit 1; }; \
      fi; \
      echo "Building rbac-mini from build-context rbac-mini-src/"; \
    else \
      echo "Fetching rbac-mini @$RBAC_MINI_REF" \
      && git init /tmp/rbac-mini-src \
      && git -C /tmp/rbac-mini-src fetch --no-tags --depth=1 "$RBAC_MINI_REPO" "$RBAC_MINI_REF" \
      && git -C /tmp/rbac-mini-src checkout --detach FETCH_HEAD \
      && SRC=/tmp/rbac-mini-src; \
    fi \
 && cd "$SRC" \
 && GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -mod=readonly -buildvcs=false -a -tags=no_openssl,nativefips -o /tmp/rbac-mini ./cmd/rbac-go \
 && go version -m /tmp/rbac-mini

# Use Red Hat UBI Micro as the minimal supported runtime image.
FROM registry.access.redhat.com/ubi9/ubi-micro:9.9-1794478307

WORKDIR /
COPY --from=builder /tmp/manager /manager
COPY --from=builder /tmp/wait-for /wait-for
COPY --from=rbac-mini-build /tmp/rbac-mini /usr/local/bin/rbac-mini
USER 65532:65532

ENTRYPOINT ["/manager"]

#!/usr/bin/env bash
# AllNamespaces CRD + RBAC bootstrap for local / lab clusters (CRC, Cluster Bot, …).
# Does NOT deploy the manager — use make run (laptop) or scripts/deploy-incluster.sh.
#
# Usage: ./scripts/deploy-dev.sh [namespace]
#
# Run this ONCE. AllNamespaces means one operator (one SA) watches every
# namespace, so a single bootstrap is enough — a CMSC in any namespace is
# reconcilable. The ClusterRoleBindings below (koku-operator-dev,
# koku-operator-dev-cluster) are cluster-scoped with fixed names, so a second
# `./scripts/deploy-dev.sh other-ns` does not add a namespace — it overwrites the
# subject, repointing the grant to other-ns's SA and breaking the first NS.
# If you truly need two operator SAs, give the bindings distinct names.
#
# Alias: ./scripts/deploy-crc.sh still works and calls this script.
set -euo pipefail

NS="${1:-cost-onprem}"

echo "=== Dev deploy (AllNamespaces CRD + RBAC) ==="
echo "Namespace: $NS"
echo "Cluster:   $(oc whoami --show-server 2>/dev/null || echo unknown)"
echo ""

# Create namespace
oc get namespace "$NS" &>/dev/null || oc create namespace "$NS"

# Install CRDs via kustomize (only the resources listed in config/crd/kustomization.yaml).
# Do not `oc apply -f config/crd/bases/` — that directory is a generator output and
# may contain leftover files from prior API-group renames.
# NOTE: deliberately NOT `make install` — that target depends on `manifests`
# (controller-gen), which requires a Go toolchain on the client. The local
# demo path builds the operator in-cluster precisely so no local toolchain is
# needed; the committed, generated CRDs are applied as-is via kustomize alone
# (pinned to the Makefile's KUSTOMIZE_VERSION; the release binary is
# downloaded when bin/ does not already provide one).
KUSTOMIZE_VERSION="v5.6.0"
KUSTOMIZE_BIN="bin/kustomize"
if [[ ! -x "$KUSTOMIZE_BIN" ]]; then
  # Select the release asset by client OS AND architecture (review: the
  # download used to hardcode linux, so a macOS client fetched a binary it
  # could not run).
  case "$(uname -s)" in
    Linux) KOS=linux ;;
    Darwin) KOS=darwin ;;
    *) echo "error: unsupported client OS for the kustomize download: $(uname -s)" >&2; exit 1 ;;
  esac
  case "$(uname -m)" in
    aarch64|arm64) KARCH=arm64 ;;
    x86_64|amd64) KARCH=amd64 ;;
    *) echo "error: unsupported client architecture for the kustomize download: $(uname -m)" >&2; exit 1 ;;
  esac
  echo "Downloading kustomize ${KUSTOMIZE_VERSION} (${KOS}/${KARCH})..."
  mkdir -p bin
  if ! curl -sL "https://github.com/kubernetes-sigs/kustomize/releases/download/kustomize%2F${KUSTOMIZE_VERSION}/kustomize_${KUSTOMIZE_VERSION}_${KOS}_${KARCH}.tar.gz" \
      | tar -xz -C bin kustomize; then
    echo "error: kustomize download failed — or place a kustomize binary at ${KUSTOMIZE_BIN}" >&2
    exit 1
  fi
  chmod +x "$KUSTOMIZE_BIN"
fi
echo "[1/4] Installing CRDs..."
"$KUSTOMIZE_BIN" build config/crd | oc apply -f -

# Apply RBAC needed by the operator (AllNamespaces).
echo "[2/4] Applying RBAC..."
oc apply -f config/rbac/role.yaml
oc apply -f config/rbac/cluster_access_role.yaml
# Leader-election Role is namespaced — apply into the operator NS and bind default SA.
oc apply -n "$NS" -f config/rbac/leader_election_role.yaml

# Namespaced kinds (Secrets, Jobs, CMSC, …) cluster-wide so a CMSC outside
# this NS is still reconcilable. Drop leftover OwnNamespace RoleBinding.
oc delete rolebinding koku-operator-dev -n "$NS" 2>/dev/null || true
# Do not apply config/rbac/cluster_access_role_binding.yaml here — that
# kustomize binding targets SA controller-manager in namespace "system".
# Lab make run / deploy-incluster uses the default SA in $NS.

oc apply -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: koku-operator-dev
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: manager-role
subjects:
- kind: ServiceAccount
  name: default
  namespace: $NS
EOF

oc apply -n "$NS" -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: koku-operator-dev-leader-election
  namespace: $NS
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: Role
  name: leader-election-role
subjects:
- kind: ServiceAccount
  name: default
  namespace: $NS
EOF

# Cluster-scoped + NooBaa admin Secret get.
oc apply -f - <<EOF
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRoleBinding
metadata:
  name: koku-operator-dev-cluster
roleRef:
  apiGroup: rbac.authorization.k8s.io
  kind: ClusterRole
  name: manager-cluster-role
subjects:
- kind: ServiceAccount
  name: default
  namespace: $NS
EOF

# Grant anyuid SCC so bundled PostgreSQL/Valkey pods can run with their
# required UIDs (postgres=999, valkey=999). Skip if not on OpenShift.
echo "[3/4] Granting anyuid SCC (bundled DB/Cache mode)..."
oc adm policy add-scc-to-user anyuid -z default -n "$NS" 2>/dev/null || true

echo "[4/4] Ready."
echo ""
REGISTRY_HOST="$(oc registry info 2>/dev/null || echo default-route-openshift-image-registry.apps-crc.testing)"
OPERATOR_IMG="${REGISTRY_HOST}/${NS}/koku-service-operator:dev"
echo "Kubeconfig (if oc cannot find a cluster):"
echo "  export KUBECONFIG=\${HOME}/.crc/machines/crc/kubeconfig"
echo ""
echo "Build and push the operator image (required for wait-for init containers):"
echo "  make docker-build IMG=${OPERATOR_IMG}"
echo "  ./scripts/push-image-crc.sh ${OPERATOR_IMG}"
echo ""
echo "Next — pick ONE run mode:"
echo ""
echo "  # Laptop / CRC only (BYOI *.svc hosts are NOT resolvable from a laptop):"
echo "  NAMESPACE=$NS IMG=${OPERATOR_IMG} make run"
echo "  # or: NAMESPACE=$NS go run ./cmd/main.go --dev --operator-image=\$IMG"
echo ""
echo "  # Cluster Bot / any remote OpenShift (in-cluster manager):"
echo "  IMG=<registry>/koku-service-operator:<tag> ./scripts/deploy-incluster.sh $NS"
echo ""
echo "Then apply a sample CR:"
echo "  # Minimal koku-only dev (no UI/Kafka/Keycloak):"
echo "  oc apply -n $NS -f config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig_crc_minimal.yaml"
echo "  # Full bundled sample:"
echo "  oc apply -n $NS -f config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig.yaml"
echo "  # BYOI smoke:"
echo "  oc apply -n $NS -f config/samples/byoi/app/costmanagementserviceconfig-smoke.yaml"
echo ""
echo "Watch status:"
echo "  oc get costmanagementserviceconfig -n $NS -w"
echo "  oc describe costmanagementserviceconfig -n $NS"
echo ""
echo "CRC troubleshooting: docs/development/crc-testing.md"
echo "Day-one Cluster Bot path: docs/development/clusterbot.md"

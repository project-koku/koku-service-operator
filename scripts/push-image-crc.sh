#!/usr/bin/env bash
# Push a local container image to the CRC/OpenShift internal registry.
#
# The registry Route often fails TLS verification from Docker/Podman on macOS.
# This script uses a temporary port-forward and skopeo with --dest-tls-verify=false.
#
# Usage:
#   ./scripts/push-image-crc.sh <full-image-ref>
#
# Example:
#   make docker-build IMG=default-route-openshift-image-registry.apps-crc.testing/cost-onprem/koku-service-operator:dev
#   ./scripts/push-image-crc.sh default-route-openshift-image-registry.apps-crc.testing/cost-onprem/koku-service-operator:dev
#
# Prerequisites:
#   - CRC running; oc logged in
#   - skopeo installed (brew install skopeo)
#   - image present in local Docker (Rancher Desktop) or passable via docker-archive
#   - a token-based oc login, or REGISTRY_CREDS="user:token" for
#     certificate-based sessions (the kubeadmin kubeconfig CRC ships is
#     certificate-based and has no `oc whoami -t` token)
set -euo pipefail

IMG="${1:?Usage: $0 <registry-host/namespace/image:tag>}"
PORT="${CRC_REGISTRY_PORT:-5001}"

export KUBECONFIG="${KUBECONFIG:-${HOME}/.crc/machines/crc/kubeconfig}"

TAR_OWNED=false
if [[ -n "${CRC_IMAGE_TAR:-}" ]]; then
  TAR="$CRC_IMAGE_TAR"
else
  TAR="$(mktemp "${TMPDIR:-/tmp}/crc-image-push.XXXXXX")"
  chmod 0600 "$TAR"
  TAR_OWNED=true
fi

if ! command -v skopeo >/dev/null 2>&1; then
  echo "skopeo is required (brew install skopeo)" >&2
  exit 1
fi

if [[ "$IMG" != */*/*:* ]]; then
  echo "Expected image ref like <host>/<namespace>/<name>:<tag>, got: $IMG" >&2
  exit 1
fi

REPO_TAG="${IMG#*/}"  # namespace/name:tag

echo "=== Push to CRC registry via localhost:${PORT} ==="
echo "Image:  $IMG"
echo "Target: localhost:${PORT}/${REPO_TAG}"
echo ""

PF_LOG="$(mktemp "${TMPDIR:-/tmp}/crc-registry-pf.XXXXXX")"
chmod 0600 "$PF_LOG"
oc port-forward -n openshift-image-registry "svc/image-registry" "${PORT}:5000" >"$PF_LOG" 2>&1 &
PF_PID=$!

pf_alive() {
  kill -0 "${PF_PID}" 2>/dev/null
}

fail_pf() {
  echo "Registry port-forward failed (pid=${PF_PID}):" >&2
  cat "$PF_LOG" >&2 || true
  exit 1
}

cleanup() {
  kill "${PF_PID}" 2>/dev/null || true
  rm -f "$PF_LOG"
  if [[ "$TAR_OWNED" == true && -f "$TAR" ]]; then
    rm -f "$TAR"
  fi
}
trap cleanup EXIT

ready=false
for _ in $(seq 1 30); do
  if ! pf_alive; then
    fail_pf
  fi
  # The integrated registry serves TLS on 5000 (self-signed cluster cert), so
  # probe HTTPS without cert verification. GET /v2/ answers 401 when auth is
  # required — that is the registry being up, not a failure: plain -f would
  # treat 401 as an error and the loop would never see readiness.
  registry_code="$(curl -sk -o /dev/null -w '%{http_code}' "https://localhost:${PORT}/v2/" 2>/dev/null || true)"
  if [[ "$registry_code" == "200" || "$registry_code" == "401" ]]; then
    ready=true
    break
  fi
  sleep 1
done

if [[ "$ready" != true ]]; then
  echo "Registry port-forward did not become ready on localhost:${PORT}" >&2
  fail_pf
fi

if command -v docker >/dev/null 2>&1 && docker image inspect "$IMG" >/dev/null 2>&1; then
  echo "Saving from Docker..."
  docker save "$IMG" -o "$TAR"
elif command -v podman >/dev/null 2>&1 && podman image exists "$IMG" 2>/dev/null; then
  echo "Saving from Podman..."
  podman save "$IMG" -o "$TAR"
elif [[ -f "$TAR" ]]; then
  echo "Using existing archive: $TAR"
else
  echo "Image not found locally and no archive at $TAR" >&2
  exit 1
fi

if ! pf_alive; then
  fail_pf
fi

# Registry auth: `oc whoami -t` is empty for certificate-based sessions (the
# kubeadmin kubeconfig ships certificate-based), whose pushes then fail with
# only skopeo's bare "authentication required". REGISTRY_CREDS="user:token"
# overrides; for a cert-based session mint a ServiceAccount token with
# system:image-builder on the target namespace and pass it via REGISTRY_CREDS.
REGISTRY_TOKEN="$(oc whoami -t 2>/dev/null || true)"
if [[ -z "${REGISTRY_TOKEN}" && -z "${REGISTRY_CREDS:-}" ]]; then
  echo "No oc token in this session (certificate-based kubeconfig?) and REGISTRY_CREDS is unset." >&2
  echo "Create a push ServiceAccount with system:image-builder on the target namespace" >&2
  echo "and export REGISTRY_CREDS=\"<user>:<token>\", or log in with a token-based session." >&2
  exit 1
fi
skopeo copy \
  --dest-creds "${REGISTRY_CREDS:-$(oc whoami 2>/dev/null || echo user):${REGISTRY_TOKEN}}" \
  --dest-tls-verify=false \
  "docker-archive:${TAR}" \
  "docker://localhost:${PORT}/${REPO_TAG}"

if ! pf_alive; then
  echo "Registry port-forward exited during image push" >&2
  fail_pf
fi

echo ""
echo "Pushed. Cluster pull ref:"
echo "  image-registry.openshift-image-registry.svc:5000/${REPO_TAG}"
echo "  ${IMG}"

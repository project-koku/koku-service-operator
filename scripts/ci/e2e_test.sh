#!/usr/bin/env bash
# No-cluster tests for scripts/ci CMSC issuer injection (Prow e2e-pytest 401s).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
SAMPLE="${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml"
INJECT="${ROOT}/scripts/ci/inject_cmsc_issuer.py"

fail=0
assert_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if [[ "$haystack" != *"$needle"* ]]; then
    echo "FAIL: ${msg}" >&2
    echo "  missing: ${needle}" >&2
    fail=1
  fi
}

assert_not_contains() {
  local haystack="$1" needle="$2" msg="$3"
  if [[ "$haystack" == *"$needle"* ]]; then
    echo "FAIL: ${msg}" >&2
    echo "  unexpectedly present: ${needle}" >&2
    fail=1
  fi
}

tmp="$(mktemp)"
cp "$SAMPLE" "$tmp"
python3 "$INJECT" "$tmp" "https://keycloak-keycloak.apps.ci-op-example.ci.aws.devcluster.openshift.com"
cr="$(cat "$tmp")"
assert_contains "$cr" 'url: "http://keycloak-service.keycloak.svc.cluster.local:8080"' \
  "JWKS url stays in-cluster"
assert_contains "$cr" \
  'issuerURL: "https://keycloak-keycloak.apps.ci-op-example.ci.aws.devcluster.openshift.com"' \
  "issuerURL set to public Route"
assert_not_contains "$cr" '# issuerURL:' "commented placeholder removed"
assert_contains "$cr" "insecureSkipVerify: true" "UI auth-proxy skip-verify for claimed-cluster router cert"
assert_not_contains "$cr" "#   insecureSkipVerify" "commented skip-verify removed"

# Idempotent overwrite of a stale issuer.
python3 "$INJECT" "$tmp" "https://keycloak-keycloak.apps.other.example.com"
cr="$(cat "$tmp")"
assert_contains "$cr" 'issuerURL: "https://keycloak-keycloak.apps.other.example.com"' \
  "re-inject replaces issuerURL"
assert_not_contains "$cr" "ci-op-example" "old issuer gone"
rm -f "$tmp"

if ! python3 "$INJECT" /dev/null "http://insecure.example.com" 2>/dev/null; then
  :
else
  echo "FAIL: http issuer must be rejected (CEL requires https)" >&2
  fail=1
fi

# The Keycloak principal sync runs after the CR is Ready and before pytest, and
# a missing run fails the stack instead of surfacing as 403s in the smoke step.
e2e="$(cat "${ROOT}/scripts/ci/e2e.sh")"
ready_line="$(grep -n 'for=jsonpath=.{.status.phase}.=Ready' "${ROOT}/scripts/ci/e2e.sh" | head -1 | cut -d: -f1 || true)"
sync_line="$(grep -n 'run_keycloak_sync_once "\$KUBECTL"' "${ROOT}/scripts/ci/e2e.sh" | head -1 | cut -d: -f1 || true)"
pytest_line="$(grep -n 'SKIP_PYTEST" == "1"' "${ROOT}/scripts/ci/e2e.sh" | tail -1 | cut -d: -f1 || true)"
if [[ -z "$ready_line" || -z "$sync_line" || -z "$pytest_line" ]] || (( ready_line >= sync_line || sync_line >= pytest_line )); then
  echo "FAIL: e2e.sh must run the Keycloak sync after the Ready wait and before pytest (ready=${ready_line} sync=${sync_line} pytest=${pytest_line})" >&2
  fail=1
fi
assert_contains "$e2e" 'ensure_live_keycloak_sync "$KUBECTL" "$NAMESPACE" "$CR_NAME"' "sync is enabled on the live CR"
assert_contains "$e2e" 'if [[ "$sync_result" != completed* ]]; then' "a skipped sync fails the stack"

# Koku turns on constant-currency report conversion on-prem only when the
# serving process has IQE_TEST_RUN. Without it on koku-api, reports convert
# with dynamic rates and the IQE tests that lock a static exchange rate fail.
api_env="$(awk '/^    api:$/{f=1;next} /^    [a-z][A-Za-z]*:$/{f=0} f' "$SAMPLE")"
assert_contains "$api_env" 'IQE_TEST_RUN: "True"' "sample koku-api env sets IQE_TEST_RUN"
masu_env="$(awk '/^    masu:$/{f=1;next} /^    [a-z][A-Za-z]*:$/{f=0} f' "$SAMPLE")"
assert_contains "$masu_env" 'IQE_TEST_RUN: "True"' "sample masu env sets IQE_TEST_RUN"

if [[ "$fail" -ne 0 ]]; then
  echo "scripts/ci/e2e_test.sh: FAILED" >&2
  exit 1
fi
echo "scripts/ci/e2e_test.sh: ok"

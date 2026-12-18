#!/usr/bin/env bash
# Unit tests for the RBAC setup in scripts/run-iqe-tests.sh (no cluster required).
# Runs the "Grant the IQE identities their test roles" block against stub
# kubectl and curl commands.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="${ROOT}/scripts/run-iqe-tests.sh"
fail=0
pass() { echo "ok: $1"; }
bad() { echo "FAIL: $1" >&2; fail=1; }

tmp="$(mktemp -d "${TMPDIR:-/tmp}/run-iqe-tests-test.XXXXXX")"
trap 'rm -rf "$tmp"' EXIT
mkdir -p "${tmp}/bin"

awk '/^# Grant the IQE identities their test roles\./{f=1} f{print} /^echo "✓ RBAC group/{exit}' \
  "$SCRIPT" >"${tmp}/block.sh"
[[ -s "${tmp}/block.sh" ]] || { echo "FAIL: grant block not found in ${SCRIPT}" >&2; exit 1; }

cat >"${tmp}/bin/kubectl" <<'STUB'
#!/usr/bin/env bash
case "$*" in
  *realm-admin*) exit 1 ;;
  *keycloak-client-secret-cost-management-ui*) printf 'dWktc2VjcmV0' ;;
esac
STUB
# curl stub: logs "<METHOD> <URL> <data>" and answers like rbac-mini.
# GROUP_EXISTS=1 lists the IQE group; FAIL_ON=<substring> answers 403 for it.
cat >"${tmp}/bin/curl" <<'STUB'
#!/usr/bin/env bash
url="" method=GET data="" prev=""
for a in "$@"; do
  case "$prev" in -X) method="$a" ;; -d|--data-urlencode) data="${data} $(tr -s '\n ' '  ' <<<"$a")" ;; esac
  case "$a" in https://*) url="$a" ;; esac
  prev="$a"
done
echo "${method} ${url} ${data}" >>"$CURL_LOG"
if [[ "$url" == */token ]]; then echo '{"access_token":"tok"}'; exit 0; fi
if [[ -n "${FAIL_ON:-}" && "$url" == *"$FAIL_ON"* ]]; then printf '{"errors":[{"detail":"denied"}]}\n403'; exit 0; fi
case "${method} ${url}" in
  "GET "*/groups/*)
    if [[ "${GROUP_EXISTS:-0}" == 1 ]]; then echo '{"data":[{"name":"IQE test administrators","uuid":"g9"}]}'
    else echo '{"data":[{"name":"other","uuid":"g0"}]}'; fi
    printf '200' ;;
  "POST "*/groups/) echo '{"uuid":"g1"}'; printf '201' ;;
  "GET "*/roles/*)
    echo '{"data":[{"name":"Cost Administrator","uuid":"r1"},{"name":"Sources administrator","uuid":"r2"},{"name":"RBAC Administrator","uuid":"r3"},{"name":"Other","uuid":"r4"}]}'
    printf '200' ;;
  "POST "*) echo '{}'; printf '200' ;;
  *) printf '{}\n404' ;;
esac
STUB
chmod +x "${tmp}/bin/"*

run_block() {
  : >"${tmp}/curl.log"
  env PATH="${tmp}/bin:${PATH}" CURL_LOG="${tmp}/curl.log" \
    HELM_RELEASE_NAME=cost-onprem NAMESPACE=cost-onprem KEYCLOAK_SECRET_NS=keycloak \
    OAUTH_URL=https://kc.example/realms/kubernetes/protocol/openid-connect KOKU_ROUTE_HOST=gw.example \
    IQE_SA_PRINCIPAL=service-account-cost-management-operator "$@" \
    bash -c 'set -euo pipefail; source "$1"' _ "${tmp}/block.sh" >"${tmp}/out" 2>&1
}

# New group: create it, add exactly the three roles and both members.
if run_block; then pass "create path exits 0"; else bad "create path failed: $(cat "${tmp}/out")"; fi
log="$(cat "${tmp}/curl.log")"
grep -q '^POST https://gw.example/api/rbac/v1/groups/ .*"name": "IQE test administrators"' <<<"$log" && pass "group is created" || bad "group not created"
grep -q '^POST https://gw.example/api/rbac/v1/groups/g1/roles/ *{"roles": \["r1","r2","r3"\]}' <<<"$log" \
  && pass "Cost, Sources and RBAC administrator added" || bad "unexpected roles: $(grep '/roles/ ' <<<"$log")"
grep -q 'principals/?principal_type=service-account .*service-account-cost-management-operator' <<<"$log" \
  && pass "service account added by username" || bad "service account not added"
grep -q 'principals/ .*"username": "admin"' <<<"$log" && pass "realm admin added" || bad "realm admin not added"
grep -q 'password=admin' <<<"$log" && pass "password defaults to deploy-rhbk.sh's admin" || bad "unexpected default password"

# Existing group: reused, not created again.
if run_block GROUP_EXISTS=1; then pass "existing group exits 0"; else bad "existing group failed: $(cat "${tmp}/out")"; fi
log="$(cat "${tmp}/curl.log")"
grep -q '^POST https://gw.example/api/rbac/v1/groups/ ' <<<"$log" && bad "group created twice" || pass "existing group is reused"
grep -q '^POST https://gw.example/api/rbac/v1/groups/g9/roles/' <<<"$log" && pass "roles go to the existing group" || bad "roles not added to g9"

# A refused write aborts with the HTTP status instead of starting IQE.
if run_block FAIL_ON='principal_type=service-account'; then bad "refusal did not abort"
else grep -q 'HTTP 403' "${tmp}/out" && pass "refusal aborts with HTTP 403" || bad "refusal message: $(cat "${tmp}/out")"; fi

# Bootstrap lists only the service account: listing the realm admin would
# store it as a service-account principal and deny its User identity.
grep -q -- '--users "${IQE_SA_PRINCIPAL}"' "$SCRIPT" && pass "bootstrap lists only the service account" \
  || bad "bootstrap --users is not the service account alone"
grep -q 'IQE_RBAC_USERS=.*,admin' "$SCRIPT" && bad "bootstrap still lists admin" || pass "admin not bootstrapped"

# The IQE pod marks the run as on-prem: the plugin's is_onprem_run() reads
# ONPREM, and without it the masu client never gets the Masu admin Bearer.
grep -A1 -E '^    - name: ONPREM$' "$SCRIPT" | grep -q 'value: "True"' \
  && pass "IQE pod sets ONPREM=True" || bad "IQE pod does not set ONPREM=True"

if [[ "$fail" -ne 0 ]]; then echo "scripts/run-iqe-tests_test.sh: FAILED" >&2; exit 1; fi
echo "scripts/run-iqe-tests_test.sh: ok"

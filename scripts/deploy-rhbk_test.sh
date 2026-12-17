#!/usr/bin/env bash
# Unit tests for scripts/deploy-rhbk.sh helpers: safe_curl and the
# reporting-client mapper step (no cluster required).
#
# Prow e2e-pytest failed in assign_sync_client_realm_roles: curl exit 6
# (Could not resolve host) under `set -e` aborted the script with no log
# after the section header.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# Stub curl is expected to fail; keep retry warnings off the test-scripts log.
export LOG_LEVEL=ERROR
original_path="$PATH"
# shellcheck disable=SC1091
source "${ROOT}/scripts/deploy-rhbk.sh"

fail=0
assert_eq() {
  local got="$1" want="$2" msg="$3"
  if [[ "$got" != "$want" ]]; then
    echo "FAIL: ${msg}" >&2
    echo "  got:  ${got}" >&2
    echo "  want: ${want}" >&2
    fail=1
  fi
}

stub_dir="$(mktemp -d "${TMPDIR:-/tmp}/safe-curl-test.XXXXXX")"
trap 'rm -rf "$stub_dir"' EXIT
attempts_file="${stub_dir}/attempts"
echo 0 >"$attempts_file"

cat >"${stub_dir}/curl" <<EOF
#!/usr/bin/env bash
n=\$(cat "$attempts_file")
n=\$((n + 1))
echo "\$n" >"$attempts_file"
if [[ "\$n" -lt 3 ]]; then
  echo "curl: (6) Could not resolve host: keycloak.example" >&2
  exit 6
fi
printf '{"access_token":"ok"}'
exit 0
EOF
chmod +x "${stub_dir}/curl"

export PATH="${stub_dir}:${PATH}"
export SAFE_CURL_RETRIES=5
export SAFE_CURL_RETRY_DELAY=0

body=""
status=0
set +e
body="$(safe_curl -X POST https://keycloak.example/token)"
status=$?
set -e

assert_eq "$status" "0" "safe_curl returns 0 after retries (set -e safe)"
assert_eq "$body" '{"access_token":"ok"}' "safe_curl returns body after two DNS failures"
assert_eq "$(cat "$attempts_file")" "3" "safe_curl retried curl exit 6 twice then succeeded"

echo 0 >"$attempts_file"
cat >"${stub_dir}/curl" <<EOF
#!/usr/bin/env bash
n=\$(cat "$attempts_file")
n=\$((n + 1))
echo "\$n" >"$attempts_file"
echo "curl: (6) Could not resolve host" >&2
exit 6
EOF
chmod +x "${stub_dir}/curl"

export SAFE_CURL_RETRIES=3
body=""
status=0
set +e
body="$(safe_curl https://keycloak.example/token)"
status=$?
set -e

assert_eq "$status" "0" "safe_curl returns 0 after exhausted retries"
assert_eq "$body" "" "safe_curl body is empty after exhausted retries"
assert_eq "$(cat "$attempts_file")" "3" "safe_curl used all retries"

echo 0 >"$attempts_file"
cat >"${stub_dir}/curl" <<EOF
#!/usr/bin/env bash
n=\$(cat "$attempts_file")
n=\$((n + 1))
echo "\$n" >"$attempts_file"
if [[ "\$n" -lt 3 ]]; then
  echo "curl: (6) Could not resolve host: keycloak.example" >&2
  exit 6
fi
printf '{"access_token":"renewed"}'
exit 0
EOF
chmod +x "${stub_dir}/curl"
export SAFE_CURL_RETRIES=5

token=""
status=0
set +e
token="$(_obtain_admin_token https://keycloak.example admin secret)"
status=$?
set -e
assert_eq "$status" "0" "_obtain_admin_token is set -e safe after DNS retries"
assert_eq "$token" "renewed" "_obtain_admin_token returns token after two DNS failures"
assert_eq "$(cat "$attempts_file")" "3" "_obtain_admin_token retried via safe_curl"

echo 0 >"$attempts_file"
cat >"${stub_dir}/curl" <<EOF
#!/usr/bin/env bash
n=\$(cat "$attempts_file")
n=\$((n + 1))
echo "\$n" >"$attempts_file"
echo "curl: (6) Could not resolve host" >&2
exit 6
EOF
chmod +x "${stub_dir}/curl"
export SAFE_CURL_RETRIES=3

token=""
status=0
set +e
token="$(_obtain_admin_token https://keycloak.example admin secret)"
status=$?
set -e
assert_eq "$status" "0" "_obtain_admin_token returns 0 when DNS never recovers"
assert_eq "$token" "" "_obtain_admin_token is empty after exhausted retries"

export KEYCLOAK_ADMIN_BASE="http://127.0.0.1:18080"
assert_eq "$(keycloak_admin_base)" "http://127.0.0.1:18080" \
  "keycloak_admin_base honors KEYCLOAK_ADMIN_BASE (port-forward)"
unset KEYCLOAK_ADMIN_BASE

# --- ensure_keycloak_admin_base self-healing (Prow port-forward) ------------
# CI: oc port-forward to keycloak-service died after the Keycloak pod restarted
# (realm import). ensure_keycloak_admin_base early-returned on the cached-but-
# dead http://127.0.0.1:18080, so every later admin phase hit curl exit 7 and
# auth failed. Fix: probe liveness and rebuild a dead tunnel instead of reusing
# it. These tests stub the oc/curl collaborators (no cluster required).

# _keycloak_pf_alive reports dead when no port-forward has been started.
_KEYCLOAK_PF_PID=""
status=0
set +e
_keycloak_pf_alive
status=$?
set -e
assert_eq "$status" "1" "_keycloak_pf_alive reports dead when no port-forward PID cached"

# ensure_keycloak_admin_base rebuilds a dead tunnel rather than reusing it.
# A backgrounded oc stub keeps a real PID alive so cleanup has something to kill;
# the curl stub makes the health probe pass immediately. Proof of rebuild is the
# refreshed base (stale :9999 -> :18080), which is race-free unlike the async oc.
oc_marker="${stub_dir}/oc-portforward-invoked"
rm -f "$oc_marker"
cat >"${stub_dir}/oc" <<EOF
#!/usr/bin/env bash
touch "$oc_marker"
exec sleep 300
EOF
chmod +x "${stub_dir}/oc"
cat >"${stub_dir}/curl" <<'EOF'
#!/usr/bin/env bash
exit 0
EOF
chmod +x "${stub_dir}/curl"

_keycloak_pf_alive() { return 1; }                    # simulate a dead tunnel
export OPENSHIFT_CI=true
export KEYCLOAK_ADMIN_BASE="http://127.0.0.1:9999"    # stale cached target
ensure_keycloak_admin_base
assert_eq "$KEYCLOAK_ADMIN_BASE" "http://127.0.0.1:18080" \
  "ensure_keycloak_admin_base rebuilds a dead tunnel and refreshes the cached base"
cleanup_keycloak_admin_proxy                          # kill the backgrounded stub oc
trap 'rm -rf "$stub_dir"' EXIT                        # ensure_* clobbered the EXIT trap

# ensure_keycloak_admin_base reuses a live tunnel without a new port-forward.
rm -f "$oc_marker"
_keycloak_pf_alive() { return 0; }                    # simulate a healthy tunnel
export KEYCLOAK_ADMIN_BASE="http://127.0.0.1:18080"
ensure_keycloak_admin_base
assert_eq "$([ -e "$oc_marker" ] && echo yes || echo no)" "no" \
  "ensure_keycloak_admin_base reuses a live tunnel (no new oc port-forward)"
assert_eq "$KEYCLOAK_ADMIN_BASE" "http://127.0.0.1:18080" \
  "ensure_keycloak_admin_base keeps the cached base when the tunnel is alive"

unset KEYCLOAK_ADMIN_BASE OPENSHIFT_CI
rm -f "${stub_dir}/oc"

rhbk_default="$(grep -E '^RHBK_SCRIPT=' "${ROOT}/scripts/deploy-byoi.sh" || true)"
assert_eq "$rhbk_default" \
  'RHBK_SCRIPT="${RHBK_SCRIPT:-${ROOT}/scripts/deploy-rhbk.sh}"' \
  "deploy-byoi.sh defaults RHBK_SCRIPT to this repo"

# --- review #24: credentials never appear in curl's argv (behavior test) ---
arglog="${stub_dir}/argv.log"
filelog="${stub_dir}/files.log"
cat >"${stub_dir}/curl" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "${arglog}"
# Show what the @file indirection actually delivers:
for a in "\$@"; do
  if [[ "\$a" == @* && -f "\${a#@}" ]]; then
    printf 'FILE %s: ' "\$a" >> "${filelog}"
    cat "\${a#@}" >> "${filelog}"
    printf '\n' >> "${filelog}"
  fi
done
printf '{"ok":true}'
exit 0
EOF
chmod +x "${stub_dir}/curl"
: >"$arglog"
: >"$filelog"

out="$(safe_curl -X POST https://keycloak.example/token \
  -H "Authorization: Bearer super-secret-token" \
  -H "Content-Type: application/x-www-form-urlencoded" \
  -d "username=admin" -d "password=super-secret-password" -d "grant_type=password")"
assert_eq "$out" '{"ok":true}' "hardened safe_curl still returns the body"
argv_dump="$(cat "$arglog")"
files_dump="$(cat "$filelog")"
assert_not_contains() {
  local hay="$1" needle="$2" msg="$3"
  if [[ "$hay" == *"$needle"* ]]; then
    echo "FAIL: ${msg} (found '${needle}')" >&2
    fail=1
  fi
}
assert_not_contains "$argv_dump" "super-secret-token" "bearer token not in argv"
assert_not_contains "$argv_dump" "super-secret-password" "password not in argv"
assert_not_contains "$argv_dump" "Bearer" "no Authorization value in argv at all"
case "$argv_dump" in
  *"--header @/"*) : ;;
  *) echo "FAIL: Authorization header passed via @file (got: $argv_dump)" >&2; fail=1 ;;
esac
case "$argv_dump" in
  *"--data @/"*) : ;;
  *) echo "FAIL: body passed via @file (got: $argv_dump)" >&2; fail=1 ;;
esac
# The @files must carry the real values (still sent, just not in argv):
case "$files_dump" in
  *"Authorization: Bearer super-secret-token"*) : ;;
  *) echo "FAIL: header file carries the Authorization value" >&2; fail=1 ;;
esac
case "$files_dump" in
  *"username=admin&password=super-secret-password&grant_type=password"*) : ;;
  *) echo "FAIL: body file joins repeated --data with &" >&2; fail=1 ;;
esac
case "$argv_dump" in
  *"Content-Type: application/x-www-form-urlencoded"*) : ;;
  *) echo "FAIL: non-secret headers pass through" >&2; fail=1 ;;
esac

# TLS: --cacert when the CA is set; -k otherwise
: >"$arglog"
ca_file="${stub_dir}/ca.pem"
printf 'CERT\n' >"$ca_file"
RHBK_CURL_CA="$ca_file" safe_curl https://keycloak.example/realms/master >/dev/null
case "$(cat "$arglog")" in
  *"--cacert ${ca_file}"*) : ;;
  *) echo "FAIL: router CA is used for TLS verification" >&2; fail=1 ;;
esac
case "$(cat "$arglog")" in
  *" -k "*) echo "FAIL: -k must not combine with --cacert" >&2; fail=1 ;;
esac
: >"$arglog"
RHBK_CURL_CA="" safe_curl https://keycloak.example/realms/master >/dev/null
case "$(cat "$arglog")" in
  *" -k "*) : ;;
  *) echo "FAIL: without a CA the call falls back to -k" >&2; fail=1 ;;
esac

# TLS verification failure is actionable (cross-model review #5)
cat >"${stub_dir}/curl" <<'EOF'
#!/usr/bin/env bash
echo "curl: (60) SSL certificate problem" >&2
exit 60
EOF
chmod +x "${stub_dir}/curl"
tls_out="$(safe_curl https://keycloak.example/realms/master 2>&1)" && tls_rc=0 || tls_rc=$?
assert_eq "$tls_rc" "0" "TLS failure returns safely under set -e"
case "$tls_out" in
  *"RHBK_INSECURE_TLS=1"*) : ;;
  *) echo "FAIL: TLS failure must point at RHBK_INSECURE_TLS=1 (got: $tls_out)" >&2; fail=1 ;;
esac
case "$tls_out" in
  *"TLS verification failed"*) : ;;
  *) echo "FAIL: TLS failure is named as such" >&2; fail=1 ;;
esac

# ensure_reporting_client_mapper: an existing realm (no realm import) gets
# exactly the mapper the gateway accepts when CMMO_TYPED_IDENTITY=1, and none
# when it is 0. The stub keeps the client's mappers in a JSON file.
kc_state="${stub_dir}/kc"
mkdir -p "$kc_state"
cat >"${stub_dir}/curl" <<EOF
#!/usr/bin/env bash
method=GET url="" data=""
while [ \$# -gt 0 ]; do
  case "\$1" in
    -X) method="\$2"; shift 2 ;;
    --data|-d) data="\$2"; shift 2 ;;
    --header|-H|--max-time|--cacert|-o|-w) shift 2 ;;
    -*) shift ;;
    *) url="\$1"; shift ;;
  esac
done
[[ "\$data" == @* ]] && data="\$(cat "\${data#@}")"
echo "\$method \$url" >> "${kc_state}/calls"
store="${kc_state}/mappers.json"
case "\$url" in
  */protocol/openid-connect/token) printf '{"access_token":"tok"}' ;;
  *"/clients?clientId=cost-management-operator") printf '[{"id":"uuid-1","clientId":"cost-management-operator"}]' ;;
  *"/clients?clientId="*) printf '[]' ;;
  */clients/uuid-1/protocol-mappers/models)
    if [ "\$method" = POST ]; then
      [ -f "${kc_state}/ignore-post" ] || jq --argjson m "\$data" '. + [\$m + {id: "new-\(length)"}]' "\$store" > "\$store.tmp" && mv "\$store.tmp" "\$store"
    else
      cat "\$store"
    fi ;;
  */clients/uuid-1/protocol-mappers/models/*)
    jq --arg id "\${url##*/}" 'map(select(.id != \$id))' "\$store" > "\$store.tmp" && mv "\$store.tmp" "\$store" ;;
  *) printf '{}' ;;
esac
EOF
chmod +x "${stub_dir}/curl"
get_admin_credentials() { ADMIN_USERNAME=admin; ADMIN_PASSWORD=pw; }
good_mapper='{"id":"good","protocolMapper":"oidc-hardcoded-claim-mapper","config":{"claim.name":"rh_service_account","claim.value":"true","jsonType.label":"boolean","access.token.claim":"true"}}'
string_mapper='{"id":"str","protocolMapper":"oidc-hardcoded-claim-mapper","config":{"claim.name":"rh_service_account","claim.value":"true","jsonType.label":"String","access.token.claim":"true"}}'
other_mapper='{"id":"org","protocolMapper":"oidc-hardcoded-claim-mapper","config":{"claim.name":"org_id","claim.value":"1"}}'
set_mappers() { printf '%s' "$1" >"${kc_state}/mappers.json"; : >"${kc_state}/calls"; }
count() { grep -c "^$1 .*/protocol-mappers/models" "${kc_state}/calls" 2>/dev/null || true; }
reporting() { jq -c '[.[] | select(.config["claim.name"] == "rh_service_account") | {type: .config["jsonType.label"]}]' "${kc_state}/mappers.json"; }
ids() { jq -c '[.[].id]' "${kc_state}/mappers.json"; }
mapper_rc() {
  local rc=0
  ( KEYCLOAK_ADMIN_BASE=https://kc.example CMMO_TYPED_IDENTITY="$1" COST_MGMT_OPERATOR_CLIENT_ID="${2:-cost-management-operator}" \
      ensure_reporting_client_mapper ) >/dev/null 2>&1 || rc=$?
  echo "$rc"
}

set_mappers "[$other_mapper]"
assert_eq "$(mapper_rc 1)" "0" "existing realm: mapper added"
assert_eq "$(reporting)" '[{"type":"boolean"}]' "existing realm: one boolean mapper"
assert_eq "$(count POST)" "1" "existing realm: one mapper POST"
: >"${kc_state}/calls"
assert_eq "$(mapper_rc 1)" "0" "second run succeeds"
assert_eq "$(count POST)$(count DELETE)" "00" "second run changes nothing"

set_mappers "[$other_mapper,$good_mapper]"
assert_eq "$(mapper_rc 1)" "0" "correct mapper: step succeeds"
assert_eq "$(ids)" '["org","good"]' "correct mapper: left unchanged"

set_mappers "[$other_mapper,$string_mapper]"
assert_eq "$(mapper_rc 1)" "0" "string-typed mapper: repaired"
assert_eq "$(reporting)" '[{"type":"boolean"}]' "string-typed mapper replaced by a boolean one"
assert_eq "$(count DELETE)" "1" "string-typed mapper deleted"

set_mappers "[$other_mapper,$good_mapper,$string_mapper]"
assert_eq "$(mapper_rc 0)" "0" "typed identity off: step succeeds"
assert_eq "$(ids)" '["org"]' "typed identity off: every rh_service_account mapper removed, others kept"
: >"${kc_state}/calls"
assert_eq "$(mapper_rc 0)" "0" "typed identity off, second run succeeds"
assert_eq "$(count POST)$(count DELETE)" "00" "typed identity off, second run changes nothing"

set_mappers "[]"; touch "${kc_state}/ignore-post"
assert_eq "$(mapper_rc 1)" "1" "a mapper that does not read back fails the step"
rm -f "${kc_state}/ignore-post"
assert_eq "$(mapper_rc 1 missing-client)" "1" "a missing CMMO client fails the step"
assert_eq "$(mapper_rc 2)" "1" "an invalid CMMO_TYPED_IDENTITY fails the step"

# ensure_ui_client_logout_uri: a realm imported before the Envoy auth-proxy
# keeps post.logout.redirect.uris "+" (only /oauth2/callback), so Keycloak
# rejects the UI logout. The step adds "<UI>/*", keeps other entries, never
# sends the client secret back, and changes nothing on a second run.
ui_state="${stub_dir}/ui"
mkdir -p "$ui_state"
cat >"${stub_dir}/curl" <<EOF
#!/usr/bin/env bash
method=GET url="" data=""
while [ \$# -gt 0 ]; do
  case "\$1" in
    -X) method="\$2"; shift 2 ;;
    --data|-d) data="\$2"; shift 2 ;;
    --header|-H|--max-time|--cacert|-o|-w) shift 2 ;;
    -*) shift ;;
    *) url="\$1"; shift ;;
  esac
done
[[ "\$data" == @* ]] && data="\$(cat "\${data#@}")"
echo "\$method \$url" >> "${ui_state}/calls"
store="${ui_state}/client.json"
case "\$url" in
  */protocol/openid-connect/token) printf '{"access_token":"tok"}' ;;
  *"/clients?clientId=cost-management-ui") printf '[%s]' "\$(cat "\$store")" ;;
  *"/clients?clientId="*) printf '[]' ;;
  */clients/ui-uuid)
    printf '%s' "\$data" > "${ui_state}/last-put"
    [ -f "${ui_state}/ignore-put" ] || printf '%s' "\$data" > "\$store" ;;
  *) printf '{}' ;;
esac
EOF
chmod +x "${stub_dir}/curl"
set_ui_client() {
  jq -nc --arg v "$1" '{id: "ui-uuid", clientId: "cost-management-ui", secret: "s3cr3t",
    attributes: ({"pkce.code.challenge.method": "S256"} + (if $v == "<none>" then {} else {"post.logout.redirect.uris": $v} end))}' \
    >"${ui_state}/client.json"
  : >"${ui_state}/calls"; rm -f "${ui_state}/last-put"
}
logout_uris() { jq -r '.attributes["post.logout.redirect.uris"]' "${ui_state}/client.json"; }
puts() { grep -c '^PUT ' "${ui_state}/calls" 2>/dev/null || true; }
ui_rc() {
  local rc=0
  ( KEYCLOAK_ADMIN_BASE=https://kc.example UI_BASE_URL="${2-https://ui.example}" COST_MGMT_UI_CLIENT_ID="${1:-cost-management-ui}" \
      ensure_ui_client_logout_uri ) >/dev/null 2>&1 || rc=$?
  echo "$rc"
}

set_ui_client "+"
assert_eq "$(ui_rc)" "0" "pre-auth-proxy realm: logout URI added"
assert_eq "$(logout_uris)" "https://ui.example/*" "pre-auth-proxy realm: '+' replaced by the UI URL"
assert_eq "$(jq -r 'has("secret")' "${ui_state}/last-put")" "false" "the client secret is not sent back"
assert_eq "$(jq -r '.attributes["pkce.code.challenge.method"]' "${ui_state}/client.json")" "S256" "other client attributes are kept"
: >"${ui_state}/calls"
assert_eq "$(ui_rc)" "0" "second run succeeds"
assert_eq "$(puts)" "0" "second run changes nothing"

set_ui_client "<none>"
assert_eq "$(ui_rc)" "0" "no logout attribute: added"
assert_eq "$(logout_uris)" "https://ui.example/*" "no logout attribute: set to the UI URL"

set_ui_client "https://other.example/*"
assert_eq "$(ui_rc)" "0" "other logout URI: step succeeds"
assert_eq "$(logout_uris)" "https://other.example/*##https://ui.example/*" "other logout URI kept, UI URL appended"

set_ui_client "https://other.example/*##https://ui.example/*"
assert_eq "$(ui_rc)" "0" "UI URL already listed: step succeeds"
assert_eq "$(puts)" "0" "UI URL already listed: no update"

set_ui_client "+"; touch "${ui_state}/ignore-put"
assert_eq "$(ui_rc)" "1" "an update that does not read back fails the step"
rm -f "${ui_state}/ignore-put"
assert_eq "$(ui_rc missing-client)" "1" "a missing UI client fails the step"
set_ui_client "+"
assert_eq "$(ui_rc cost-management-ui "")" "0" "no UI URL: step is skipped"
assert_eq "$(puts)$(logout_uris)" "0+" "no UI URL: client unchanged"

# --- mirror_secret copies only name, type and data ---
mdir="$(mktemp -d "${TMPDIR:-/tmp}/mirror-secret-test.XXXXXX")"
cat >"${mdir}/oc" <<EOF
#!/usr/bin/env bash
case "\$*" in
  "get secret sync-secret -n keycloak -o json")
    echo '{"apiVersion":"v1","kind":"Secret","type":"Opaque","data":{"CLIENT_SECRET":"czM="},"metadata":{"name":"sync-secret","namespace":"keycloak","resourceVersion":"42","uid":"u-1","labels":{"a":"b"}}}' ;;
  "apply -n cost-demo -f -") cat >"${mdir}/applied" ;;
  *) echo "unexpected oc \$*" >&2; exit 1 ;;
esac
EOF
chmod +x "${mdir}/oc"
PATH="${mdir}:${original_path}"
mirror_rc=0; mirror_secret sync-secret keycloak cost-demo || mirror_rc=$?
assert_eq "$mirror_rc" "0" "mirror_secret applies the copy"
assert_eq "$(jq -cS . "${mdir}/applied")" \
  '{"apiVersion":"v1","data":{"CLIENT_SECRET":"czM="},"kind":"Secret","metadata":{"name":"sync-secret","namespace":"cost-demo"},"type":"Opaque"}' \
  "mirror_secret drops resourceVersion, uid and the source namespace"
mirror_rc=0; mirror_secret missing keycloak cost-demo 2>/dev/null || mirror_rc=$?
assert_eq "$mirror_rc" "1" "mirror_secret fails when the source Secret cannot be read"
PATH="$original_path"
rm -rf "$mdir"

# --- normalize_keycloak_hostnames rewrites bare hostnames of an existing CR ---
ndir="$(mktemp -d "${TMPDIR:-/tmp}/kc-hostname-test.XXXXXX")"
cat >"${ndir}/oc" <<EOF
#!/usr/bin/env bash
case "\$*" in
  *"jsonpath={.spec.hostname.hostname}"*) cat "${ndir}/hostname" ;;
  *"jsonpath={.spec.hostname.admin}"*) cat "${ndir}/admin" ;;
  patch*|delete*) echo "\$*" >>"${ndir}/calls" ;;
  *) echo "unexpected oc \$*" >&2; exit 1 ;;
esac
EOF
chmod +x "${ndir}/oc"
set_kc_hostnames() { printf '%s' "$1" >"${ndir}/hostname"; printf '%s' "$2" >"${ndir}/admin"; : >"${ndir}/calls"; }
normalize_calls() {
  ( PATH="${ndir}:${original_path}" NAMESPACE=keycloak normalize_keycloak_hostnames ) >/dev/null 2>&1
  cat "${ndir}/calls"
}
set_kc_hostnames kc.example kc.example
assert_eq "$(normalize_calls)" 'patch keycloak keycloak -n keycloak --type merge -p {"spec":{"hostname":{"hostname":"https://kc.example","admin":"https://kc.example"}}}
delete pod keycloak-0 -n keycloak --ignore-not-found --wait=false' "bare hostnames: both rewritten, keycloak-0 restarted"
set_kc_hostnames https://kc.example https://kc.example
assert_eq "$(normalize_calls)" "" "URLs already: CR left alone"
set_kc_hostnames https://kc.example kc.example
assert_eq "$(normalize_calls | head -1)" 'patch keycloak keycloak -n keycloak --type merge -p {"spec":{"hostname":{"admin":"https://kc.example"}}}' "only the bare field is rewritten"
set_kc_hostnames https://kc.example ""
assert_eq "$(normalize_calls)" "" "unset admin: not added"
rm -rf "$ndir"

if [[ "$fail" -ne 0 ]]; then
  echo "deploy-rhbk_test: FAILED" >&2
  exit 1
fi
PATH="$original_path" python3 "${ROOT}/scripts/deploy-rhbk-sync_test.py"
echo "deploy-rhbk_test: ok"

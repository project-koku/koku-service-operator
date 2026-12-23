#!/usr/bin/env bash
# No-cluster tests for the must-gather collection scripts
# (must-gather/collection-scripts).
#
# oc is stubbed on PATH. The stub serves a fixed cluster: an operator in
# its own namespace, three CostManagementServiceConfigs in two namespaces,
# no Metrics Operator CRD. Its `oc adm inspect` writes files that contain
# credentials, and it fails for one namespace. The tests assert what is
# collected (including operator logs, which inspect does not collect for a
# single pod), that collectors write only to a staging directory, that a
# failing collector or a Masu HTTP error does not leave bad output, that no
# credential survives (also in quoted, block and escaped values), and that a
# failed redaction publishes nothing.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPTS="${ROOT}/must-gather/collection-scripts"
fail=0

TMP="$(mktemp -d)"
trap 'rm -rf "${TMP}"' EXIT

assert() {
  local msg="$1"
  shift
  if ! "$@"; then
    echo "FAIL: ${msg}" >&2
    fail=1
  fi
}

refute() {
  local msg="$1"
  shift
  if "$@"; then
    echo "FAIL: ${msg}" >&2
    fail=1
  fi
}

CMSC="costmanagementserviceconfigs.service.costmanagement.openshift.io"
JWT="eyJhbGciOiJSUzI1NiJ9.eyJzdWIiOiJ0ZXN0LXVzZXIifQ.c2lnbmF0dXJlLXZhbHVlLXg"
# Fake AWS access key, split so secret scanners do not flag this file.
AWS_KEY="AKIA""ABCDEFGHIJKLMNOP"

OP_NS="openshift-operators"
OP_POD="pod/koku-service-operator-controller-manager-1"

# The stub models oc as observed: `oc adm inspect` writes pod logs only for
# ns/<name>; any other target gets just its object file. It also records
# what the exported directory contains at every inspect call (OUT_WATCH).
mkdir -p "${TMP}/bin"
cat >"${TMP}/bin/oc" <<EOF
#!/usr/bin/env bash
echo "\$*" >>"${TMP}/calls.log"
args="\$*"
case "\${args}" in
  "get crd ${CMSC}") exit "\${CMSC_CRD_MISSING:-0}" ;;
  "get crd "*) exit 1 ;;
  "get clusterversion version -o yaml") echo "kind: ClusterVersion" ;;
  "get nodes -o wide") echo "NAME STATUS" ;;
  "get csv,subscription,installplan -A -o wide")
    echo "NAMESPACE NAME"
    echo "${OP_NS} costmanagement-service-operator.v0.9.1"
    echo "${OP_NS} other-operator.v1" ;;
  "get consolelink "*) echo "items: []" ;;
  "get deployment -A -l app.kubernetes.io/name=koku-service-operator "*)
    echo "${OP_NS} koku-service-operator-controller-manager" ;;
  "get pods -n ${OP_NS} -l app.kubernetes.io/name=koku-service-operator -o name") echo "${OP_POD}" ;;
  "get -n ${OP_NS} ${OP_POD} -o jsonpath="*) echo "manager" ;;
  "logs -n ${OP_NS} ${OP_POD} -c manager "*"--previous"*)
    echo 'error: previous terminated container "manager" not found' >&2
    exit 1 ;;
  "logs -n ${OP_NS} ${OP_POD} -c manager "*)
    echo "reconcile ok"
    echo 'level=error msg="db" password: "op-log-secret"' ;;
  "get ${CMSC} -A "*)
    printf 'ns-a cost\nns-a second\nns-b cost\n' ;;
  "get ${CMSC} cost -n ns-a "*) echo "Ready=True (Reconciled): ready" ;;
  "get ${CMSC} "*) ;;
  "get pods -n ns-a -l app.kubernetes.io/instance=cost,"*) echo "pod/cost-koku-masu-1" ;;
  "get pods "*) ;;
  "exec -n ns-a pod/cost-koku-masu-1 -- curl "*)
    # Models curl: an HTTP 500 is exit 0 with the error page unless -f is
    # given (then exit 22, no body); a timeout leaves partial output (exit 28).
    case "\${MASU_MODE:-ok}" in
      ok) echo '{"celery_status": {"broker": "redis://default:valkeypass@valkey:6379/1"}, "password": "hunter2"}' ;;
      http-error)
        if [[ "\${args}" == *" -f"* ]]; then
          echo "curl: (22) The requested URL returned error: 500" >&2
          exit 22
        fi
        echo "<html><body>Server Error (500)</body></html>" ;;
      truncated) printf '{"celery_status": {'; exit 28 ;;
    esac ;;
  "adm inspect "*)
    dest=""
    for a in "\$@"; do
      case "\$a" in --dest-dir=*) dest="\${a#--dest-dir=}" ;; esac
    done
    echo "\${dest}" >>"${TMP}/dest-dirs.log"
    (cd "\${OUT_WATCH}" 2>/dev/null && find . -type f | sort) >>"${TMP}/out-during-collection.log"
    if [[ "\${args}" == *" ns/ns-b"* ]]; then
      echo "error: simulated inspect failure" >&2
      exit 1
    fi
    target="\${args##* }"
    out="\${dest}/inspect/\${target//\//_}"
    mkdir -p "\${out}"
    echo "kind: Object" >"\${out}/object.yaml"
    if [[ "\${target}" == ns/* ]]; then
      printf 'Authorization: Bearer abc.def-123\ntoken %s\nDATABASE_PASSWORD=s3cr3t\n' "${JWT}" >"\${out}/current.log"
      printf 'AWS %s\n' "${AWS_KEY}" >"\${out}/config.yaml"
      printf '\x00\x01binary password=keep\n' >"\${out}/blob.bin"
      : >"\${out}/empty.log"
    fi ;;
  *) echo "unexpected oc call: \${args}" >&2; exit 1 ;;
esac
EOF
chmod +x "${TMP}/bin/oc"

run_gather() {
  local scripts="$1" out="$2"
  rm -f "${TMP}/calls.log" "${TMP}/dest-dirs.log" "${TMP}/out-during-collection.log"
  PATH="${TMP}/bin:${PATH}" BASE_COLLECTION_PATH="${out}" OUT_WATCH="${out}" TMPDIR="${TMP}" \
    MUST_GATHER_SINCE=2h COST_MUST_GATHER_VERSION=1.2.3 "${scripts}/gather"
}

# --- full gather --------------------------------------------------------------
OUT="${TMP}/out"
status=0
run_gather "${SCRIPTS}" "${OUT}" || status=$?
assert "gather exits 0 although one inspect fails" test "${status}" -eq 0

calls="$(cat "${TMP}/calls.log")"
assert "version file names the image version" grep -qx "1.2.3" "${OUT}/version"
assert "operator deployment inspected" grep -q "^adm inspect .* -n ${OP_NS} deployment/koku-service-operator-controller-manager$" <<<"${calls}"
assert "operator pod inspected" grep -q "^adm inspect .* -n ${OP_NS} ${OP_POD}$" <<<"${calls}"
assert "CMSC CRD inspected" grep -q "^adm inspect .* crd/${CMSC}$" <<<"${calls}"
assert "ns-a inspected exactly once for two CRs" test "$(grep -c "^adm inspect .* ns/ns-a$" <<<"${calls}")" -eq 1
assert "ns-b inspected" grep -q "^adm inspect .* ns/ns-b$" <<<"${calls}"
assert "each CR inspected" test "$(grep -c "^adm inspect .* ${CMSC}/" <<<"${calls}")" -eq 3
assert "MUST_GATHER_SINCE passed to every inspect" test "$(grep "^adm inspect" <<<"${calls}" | grep -vc -- "--since=2h")" -eq 0
refute "no inspect for the missing Metrics Operator CRD" grep -q "costmanagementmetricsconfigs.*-A" <<<"${calls}"

# Operator logs come from oc logs, not from the pod inspect (which has none).
OPLOG="${OUT}/operator/${OP_NS}/koku-service-operator-controller-manager-1/manager"
assert "operator current log collected" grep -q "reconcile ok" "${OPLOG}/current.log"
assert "MUST_GATHER_SINCE passed to every oc logs" test "$(grep "^logs " <<<"${calls}" | grep -vc -- "--since=2h")" -eq 0
assert "previous operator log requested" grep -q "^logs .* --previous$" <<<"${calls}"
refute "missing previous log leaves no file" test -e "${OPLOG}/previous.log"

# Staging: collectors never write into the exported directory.
assert "inspect writes to a staging directory" test "$(grep -c "^${TMP}/cost-must-gather\." "${TMP}/dest-dirs.log")" -eq "$(wc -l <"${TMP}/dest-dirs.log")"
assert "exported directory holds no collected data during collection" \
  test -z "$(grep -v -x -e './version' -e './gather-progress.log' "${TMP}/out-during-collection.log")"
assert "staging directory removed" test -z "$(find "${TMP}" -maxdepth 1 -name 'cost-must-gather.*')"
assert "progress log records publication" grep -q "redacted output published" "${OUT}/gather-progress.log"

DEBUG="${OUT}/gather-debug.log"
assert "missing Metrics Operator CRD logged" grep -q "costmanagementmetricsconfigs.costmanagement-metrics-cfg.openshift.io not installed" "${DEBUG}"
assert "failed inspect logged" grep -q "inspect failed: ns/ns-b" "${DEBUG}"
assert "missing previous log logged" grep -q "no previous logs: ${OP_NS}/${OP_POD} manager" "${DEBUG}"
assert "OLM listing keeps only Cost Management rows" test "$(cat "${OUT}/cluster/olm.txt")" = "$(printf 'NAMESPACE NAME\n%s costmanagement-service-operator.v0.9.1' "${OP_NS}")"
assert "conditions collected" grep -q "Ready=True" "${OUT}/cost-management/ns-a/cost/conditions.txt"
assert "masu status collected" test -s "${OUT}/cost-management/ns-a/cost/masu-status.json"
assert "no masu pod logged for ns-b" grep -q "no running Masu pod for ns-b/cost" "${DEBUG}"

# Redaction: nothing credential-shaped survives, the structure stays.
for secret in "${JWT}" "abc.def-123" "s3cr3t" "${AWS_KEY}" "hunter2" "valkeypass" "op-log-secret"; do
  refute "secret '${secret}' redacted" grep -rqF -- "${secret}" "${OUT}"
done
assert "JWT placeholder" grep -rqF "<redacted-jwt>" "${OUT}/inspect"
assert "masu JSON stays valid" python3 -c "import json,sys; json.load(open(sys.argv[1]))" "${OUT}/cost-management/ns-a/cost/masu-status.json"
assert "binary files untouched" grep -qa "password=keep" "${OUT}/inspect/ns_ns-a/blob.bin"
assert "empty files removed" test -z "$(find "${OUT}" -empty)"

# --- Masu errors never produce a status file ----------------------------------
for mode in http-error truncated; do
  OUTM="${TMP}/out-masu-${mode}"
  MASU_MODE="${mode}" run_gather "${SCRIPTS}" "${OUTM}"
  refute "masu ${mode}: no status file" test -e "${OUTM}/cost-management/ns-a/cost/masu-status.json"
  refute "masu ${mode}: no partial file" test -e "${OUTM}/cost-management/ns-a/cost/masu-status.json.partial"
  assert "masu ${mode}: failure logged" grep -q "masu status failed for ns-a/cost" "${OUTM}/gather-debug.log"
done

# --- redaction failure publishes nothing ------------------------------------
BROKEN="${TMP}/broken-scripts"
cp -R "${SCRIPTS}" "${BROKEN}"
printf '#!/usr/bin/env bash\nexit 1\n' >"${BROKEN}/gather_cost_redact"
OUT2="${TMP}/out-broken"
status=0
run_gather "${BROKEN}" "${OUT2}" || status=$?
assert "gather exits 0 when redaction fails" test "${status}" -eq 0
assert "only the progress log and version are published" test "$(cd "${OUT2}" && find . -mindepth 1 | sort | tr '\n' ' ')" = "./gather-progress.log ./version "
assert "redaction failure recorded" grep -q "redaction failed; nothing published" "${OUT2}/gather-progress.log"

# --- no Cost Management CRDs: still a clean, successful gather ---------------
OUT3="${TMP}/out-empty"
status=0
CMSC_CRD_MISSING=1 run_gather "${SCRIPTS}" "${OUT3}" || status=$?
assert "gather exits 0 without CRDs" test "${status}" -eq 0
assert "missing CMSC CRD logged" grep -q "${CMSC} not installed" "${OUT3}/gather-debug.log"

# --- publication failure is reported, not hidden --------------------------------
# A file named like a collected directory makes that move fail.
OUT4="${TMP}/out-publish-fail"
mkdir -p "${OUT4}"
: >"${OUT4}/operator"
status=0
run_gather "${SCRIPTS}" "${OUT4}" || status=$?
assert "gather exits 0 when a move fails" test "${status}" -eq 0
assert "incomplete publication recorded" grep -q "publication incomplete; not published: operator$" "${OUT4}/gather-progress.log"
refute "no success claimed" grep -q "redacted output published" "${OUT4}/gather-progress.log"
assert "other output still published" test -s "${OUT4}/cluster/olm.txt"

# --- redaction keeps JSON and YAML valid ---------------------------------------
# Every fixture is parsed before and after redaction (yq for YAML).
YQ="${YQ:-yq}"
if ! command -v "${YQ}" >/dev/null 2>&1; then
  echo "FAIL: yq is required (set YQ=/path/to/yq or run make test-scripts)" >&2
  exit 1
fi
RED="${TMP}/redact"
mkdir -p "${RED}"
cat >"${RED}/values.yaml" <<'YAML'
db:
  password: "yaml-double-secret"
  passwd: 'yaml-sin''gle-secret'
  client_secret: |
    block-secret-line-1
    block-secret-line-2

  user: keep-this-user
  "access_token": |
    quoted-key-block-secret
  db_password: |4
        explicit-indent-secret
items:
  - secret_key: >-
      folded-secret
  - name: keep-item
env: DATABASE_PASSWORD=env-secret
YAML
cat >"${RED}/values.json" <<'JSON'
{
  "access_token": "json-esc\"aped-secret",
  "password": {"value": "nested-object-secret"},
  "client_secret": ["array-secret", 12345678],
  "items": [{"secret_key": 98765432, "name": "keep-item"}],
  "passwd": null,
  "refresh_token": true,
  "url": "https://user:url-secret@host/path",
  "user": "keep-json-user"
}
JSON
printf '%s\n' '{"password":987654321,"user":"keep-json-user"}' >"${RED}/compact.json"
printf '%s\n' 'msg="{\"refresh_token\":\"embedded-secret\"}" done' >"${RED}/embedded.log"
assert "YAML fixture is valid YAML" "${YQ}" -e '.' "${RED}/values.yaml" >/dev/null
python3 "${SCRIPTS}/gather_cost_redact" "${RED}" >/dev/null
for secret in yaml-double-secret "yaml-sin''gle-secret" block-secret-line quoted-key-block-secret \
  explicit-indent-secret folded-secret env-secret json-esc aped-secret nested-object-secret \
  array-secret 12345678 98765432 987654321 url-secret embedded-secret; do
  refute "secret '${secret}' redacted" grep -rqF -- "${secret}" "${RED}"
done
assert "redacted YAML parses" "${YQ}" -e '.' "${RED}/values.yaml" >/dev/null
assert "YAML siblings kept" test "$("${YQ}" '.db.user + " " + .items[1].name' "${RED}/values.yaml")" = "keep-this-user keep-item"
assert "YAML block values redacted" test "$("${YQ}" -o=json -I=0 '[.db.client_secret, .db.access_token, .db.db_password, .items[0].secret_key]' "${RED}/values.yaml")" = '["<redacted>\n","<redacted>\n","<redacted>\n","<redacted>"]'
assert "redacted JSON parses with siblings kept" python3 -c "
import json, sys
d = json.load(open(sys.argv[1]))
assert d['user'] == 'keep-json-user' and d['items'][0]['name'] == 'keep-item', d
assert d['password'] == {'value': '<redacted>'} and d['client_secret'] == ['<redacted>', '<redacted>'], d
assert d['passwd'] == d['refresh_token'] == d['items'][0]['secret_key'] == '<redacted>', d
" "${RED}/values.json"
assert "compact JSON parses" python3 -c "import json,sys; assert json.load(open(sys.argv[1]))=={'password':'<redacted>','user':'keep-json-user'}" "${RED}/compact.json"
assert "embedded JSON tail kept" grep -qF '\"}" done' "${RED}/embedded.log"

if [[ "${fail}" -ne 0 ]]; then
  echo "must-gather tests FAILED" >&2
  exit 1
fi
echo "must-gather tests OK"

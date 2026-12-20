#!/usr/bin/env bash
# No-cluster tests for the must-gather collection scripts
# (must-gather/collection-scripts).
#
# oc is stubbed on PATH. The stub serves a fixed cluster: an operator
# deployment, three CostManagementServiceConfigs in two namespaces, no
# Metrics Operator CRD. Its `oc adm inspect` writes files that contain
# credentials, and it fails for one namespace. The tests assert what is
# collected, that a failing collector does not stop the gather, that no
# credential survives, and that a failed redaction withholds the output.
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

mkdir -p "${TMP}/bin"
cat >"${TMP}/bin/oc" <<EOF
#!/usr/bin/env bash
echo "\$*" >>"${TMP}/calls.log"
args="\$*"
case "\${args}" in
  "get crd ${CMSC}") exit 0 ;;
  "get crd "*) exit 1 ;;
  "get clusterversion version -o yaml") echo "kind: ClusterVersion" ;;
  "get nodes -o wide") echo "NAME STATUS" ;;
  "get csv,subscription,installplan -A -o wide")
    echo "NAMESPACE NAME"
    echo "openshift-operators costmanagement-service-operator.v0.9.1"
    echo "openshift-operators other-operator.v1" ;;
  "get consolelink "*) echo "items: []" ;;
  "get deployment -A -l app.kubernetes.io/name=koku-service-operator "*)
    echo "openshift-operators koku-service-operator-controller-manager" ;;
  "get pods -n openshift-operators -l app.kubernetes.io/name=koku-service-operator -o name")
    echo "pod/koku-service-operator-controller-manager-1" ;;
  "get ${CMSC} -A "*)
    printf 'ns-a cost\nns-a second\nns-b cost\n' ;;
  "get ${CMSC} cost -n ns-a "*) echo "Ready=True (Reconciled): ready" ;;
  "get ${CMSC} "*) ;;
  "get pods -n ns-a -l app.kubernetes.io/instance=cost,"*) echo "pod/cost-koku-masu-1" ;;
  "get pods "*) ;;
  "exec -n ns-a pod/cost-koku-masu-1 -- curl "*)
    echo '{"celery_status": {"broker": "redis://default:valkeypass@valkey:6379/1"}, "password": "hunter2"}' ;;
  "adm inspect "*)
    dest=""
    for a in "\$@"; do
      case "\$a" in --dest-dir=*) dest="\${a#--dest-dir=}" ;; esac
    done
    if [[ "\${args}" == *" ns/ns-b"* ]]; then
      echo "error: simulated inspect failure" >&2
      exit 1
    fi
    target="\${args##* }"
    out="\${dest}/inspect/\${target//\//_}"
    mkdir -p "\${out}"
    printf 'Authorization: Bearer abc.def-123\ntoken %s\nDATABASE_PASSWORD=s3cr3t\n' "${JWT}" >"\${out}/current.log"
    printf 'AWS %s\n' "${AWS_KEY}" >"\${out}/config.yaml"
    printf '\x00\x01binary password=keep\n' >"\${out}/blob.bin"
    : >"\${out}/empty.log" ;;
  *) echo "unexpected oc call: \${args}" >&2; exit 1 ;;
esac
EOF
chmod +x "${TMP}/bin/oc"

run_gather() {
  local scripts="$1" out="$2"
  rm -f "${TMP}/calls.log"
  PATH="${TMP}/bin:${PATH}" BASE_COLLECTION_PATH="${out}" MUST_GATHER_SINCE=2h \
    COST_MUST_GATHER_VERSION=1.2.3 "${scripts}/gather"
}

# --- full gather --------------------------------------------------------------
OUT="${TMP}/out"
status=0
run_gather "${SCRIPTS}" "${OUT}" || status=$?
assert "gather exits 0 although one inspect fails" test "${status}" -eq 0

calls="$(cat "${TMP}/calls.log")"
assert "version file names the image version" grep -qx "1.2.3" "${OUT}/version"
assert "operator deployment inspected" grep -q "^adm inspect .* -n openshift-operators deployment/koku-service-operator-controller-manager$" <<<"${calls}"
assert "operator pod inspected" grep -q "^adm inspect .* -n openshift-operators pod/koku-service-operator-controller-manager-1$" <<<"${calls}"
assert "CMSC CRD inspected" grep -q "^adm inspect .* crd/${CMSC}$" <<<"${calls}"
assert "ns-a inspected exactly once for two CRs" test "$(grep -c "^adm inspect .* ns/ns-a$" <<<"${calls}")" -eq 1
assert "ns-b inspected" grep -q "^adm inspect .* ns/ns-b$" <<<"${calls}"
assert "each CR inspected" test "$(grep -c "^adm inspect .* ${CMSC}/" <<<"${calls}")" -eq 3
assert "MUST_GATHER_SINCE passed to every inspect" test "$(grep "^adm inspect" <<<"${calls}" | grep -vc -- "--since=2h")" -eq 0
refute "no inspect for the missing Metrics Operator CRD" grep -q "costmanagementmetricsconfigs.*-A" <<<"${calls}"
assert "missing Metrics Operator CRD logged" grep -q "costmanagementmetricsconfigs.costmanagement-metrics-cfg.openshift.io not installed" "${OUT}/gather-debug.log"
assert "failed inspect logged" grep -q "inspect failed: ns/ns-b" "${OUT}/gather-debug.log"
assert "OLM listing keeps only Cost Management rows" test "$(cat "${OUT}/cluster/olm.txt")" = "$(printf 'NAMESPACE NAME\nopenshift-operators costmanagement-service-operator.v0.9.1')"
assert "conditions collected" grep -q "Ready=True" "${OUT}/cost-management/ns-a/cost/conditions.txt"
assert "masu status collected" test -s "${OUT}/cost-management/ns-a/cost/masu-status.json"
assert "no masu pod logged for ns-b" grep -q "no running Masu pod for ns-b/cost" "${OUT}/gather-debug.log"

# Redaction: nothing credential-shaped survives, the structure stays.
for secret in "${JWT}" "abc.def-123" "s3cr3t" "${AWS_KEY}" "hunter2" "valkeypass"; do
  refute "secret '${secret}' redacted" grep -rqF -- "${secret}" "${OUT}"
done
assert "JWT placeholder" grep -rqF "<redacted-jwt>" "${OUT}/inspect"
assert "masu JSON stays valid" python3 -c "import json,sys; json.load(open(sys.argv[1]))" "${OUT}/cost-management/ns-a/cost/masu-status.json"
assert "binary files untouched" grep -qa "password=keep" "${OUT}/inspect/ns_ns-a/blob.bin"
assert "empty files removed" test -z "$(find "${OUT}" -empty)"
assert "collection finished logged" grep -q "collection finished" "${OUT}/gather-debug.log"

# --- redaction failure withholds the output -----------------------------------
BROKEN="${TMP}/broken-scripts"
cp -R "${SCRIPTS}" "${BROKEN}"
printf '#!/usr/bin/env bash\nexit 1\n' >"${BROKEN}/gather_cost_redact"
OUT2="${TMP}/out-broken"
status=0
run_gather "${BROKEN}" "${OUT2}" || status=$?
assert "gather exits 0 when redaction fails" test "${status}" -eq 0
assert "only the debug log and version remain" test "$(cd "${OUT2}" && find . -mindepth 1 | sort | tr '\n' ' ')" = "./gather-debug.log ./version "
assert "redaction failure logged" grep -q "redaction failed; removing collected data" "${OUT2}/gather-debug.log"

# --- no Cost Management CRDs: still a clean, successful gather ---------------
sed -i.bak "s|\"get crd ${CMSC}\") exit 0 ;;|\"get crd ${CMSC}\") exit 1 ;;|" "${TMP}/bin/oc"
OUT3="${TMP}/out-empty"
status=0
run_gather "${SCRIPTS}" "${OUT3}" || status=$?
assert "gather exits 0 without CRDs" test "${status}" -eq 0
assert "missing CMSC CRD logged" grep -q "${CMSC} not installed" "${OUT3}/gather-debug.log"

if [[ "${fail}" -ne 0 ]]; then
  echo "must-gather tests FAILED" >&2
  exit 1
fi
echo "must-gather tests OK"

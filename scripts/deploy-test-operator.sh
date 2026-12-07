#!/usr/bin/env bash
# Operator local/CI deploy + pytest orchestration (chart-parity entrypoint).
#
# Fresh cluster: RHBK + AMQ Streams + S4 → in-cluster operator → CMSC → pytest.
# Does NOT use Helm (deprecated chart path). Prow (COST-7699) can invoke the same
# phases; the install step may use OLM instead of deploy-incluster.sh.
#
# Additive only — this script does NOT modify or replace:
#   - scripts/deploy-test-cost-onprem.sh (legacy chart orchestrator; still valid)
#   - scripts/ci/e2e.sh (Prow/BYOI path; operator must be pre-installed)
#   - scripts/demo-preprod.sh, scripts/clusterbot-smoke.sh, scripts/deploy-byoi.sh
#   - scripts/deploy-incluster.sh or any scripts/*.sh it calls (invoked as subprocesses)
#
# No --reset / teardown: does not delete namespaces or uninstall releases.
# S4 is opt-in (--deploy-s4). Re-runs use oc apply / merge patch (idempotent-ish).
#
# Usage (from repo root):
#   # ODF / NooBaa (no S4) — default lab path when cluster has openshift-storage:
#   # Installs openshift service CA Secret + spec.objectStorage.caCertSecretName for StorageReady.
#   IMG=quay.io/<you>/koku-service-operator:<tag> \
#     ./scripts/deploy-test-operator.sh --namespace cost-onprem
#
#   # Clusters without ODF (S4 stand-in):
#   IMG=... ./scripts/deploy-test-operator.sh --namespace cost-onprem --deploy-s4
#
#   ./scripts/deploy-test-operator.sh --tests-only --no-ui
#   ./scripts/deploy-test-operator.sh --dry-run --verbose
#
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# shellcheck disable=SC1091
source "${ROOT}/scripts/lib/deploy-test-operator.bash"

# Defaults (match cluster-bot pytest runbook).
NAMESPACE="${NAMESPACE:-cost-onprem}"
CR_NAME="${CR_NAME:-cost-onprem}"
HELM_RELEASE_NAME="${HELM_RELEASE_NAME:-$CR_NAME}"
KAFKA_NAMESPACE="${KAFKA_NAMESPACE:-kafka}"
KEYCLOAK_NAMESPACE="${KEYCLOAK_NAMESPACE:-keycloak}"
S4_NAMESPACE="${S4_NAMESPACE:-s4-test}"
CMSC_SAMPLE=$(printenv CMSC_SAMPLE || true)
if [[ -z "$CMSC_SAMPLE" ]]; then CMSC_SAMPLE=config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig_community.yaml; fi
BYOI_NAMESPACE=$(printenv BYOI_NAMESPACE || true)
if [[ -z "$BYOI_NAMESPACE" ]]; then BYOI_NAMESPACE=byoi-infra; fi
SKIP_BYOI_INFRA=false
CMSC_READY_TIMEOUT="${CMSC_READY_TIMEOUT:-45m}"
STORAGE_CLASS="${STORAGE_CLASS:-}"
LOG_LEVEL="${LOG_LEVEL:-INFO}"

DEPLOY_S4="${DEPLOY_S4:-false}"
SKIP_RHBK=false
SKIP_KAFKA=false
SKIP_S4=false
SKIP_OPERATOR=false
SKIP_CMSC=false
SKIP_TEST=false
TESTS_ONLY=false
PERF_ONLY=false
DRY_RUN=false
VERBOSE=false
NO_UI=false

# Performance test options (consumed by scripts/lib/perf-testing.sh)
PERF_PROFILE="${PERF_PROFILE:-baseline}"
PERF_SUITE="${PERF_SUITE:-all}"
LISTENER_CPU_LIMIT="${LISTENER_CPU_LIMIT:-}"
SKIP_PROFILE_CONFIG="${SKIP_PROFILE_CONFIG:-false}"
COLLECT_METRICS="${COLLECT_METRICS:-false}"
UPLOAD_METRICS="${UPLOAD_METRICS:-false}"
SOAK_TESTS="${SOAK_TESTS:-false}"
SOAK_CONDENSED="${SOAK_CONDENSED:-false}"
SOAK_DURATION_HOURS="${SOAK_DURATION_HOURS:-1}"

usage() {
  sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
  cat <<'EOF'

Options:
  --namespace NAME       App / operator / CMSC namespace (default: cost-onprem)
  --cr-name NAME         CostManagementServiceConfig metadata.name (default: cost-onprem)
  --deploy-s4            Deploy S4 stand-in (clusters without ODF/NooBaa; omit on ODF labs)
  --skip-byoi-infra      Reuse an existing external PostgreSQL/Valkey deployment
  --s4-namespace NAME    S4 namespace (default: s4-test)
  --skip-rhbk            Skip Keycloak deployment
  --skip-kafka           Skip AMQ Streams / Kafka deployment
  --skip-s4              Skip S4 (use when cluster has ODF/NooBaa instead)
  --skip-operator        Skip in-cluster operator rollout (requires prior install)
  --skip-cmsc            Skip CMSC apply and wait
  --skip-test            Deploy only; do not run pytest
  --tests-only           Skip all deploy steps; run pytest only
  --perf-only            Skip all deploy steps; run only performance tests
  --perf-profile PROFILE Performance profile: baseline, small, medium, large, xlarge (default: baseline)
  --perf-suite SUITES    Suite(s): all, api, ros, ingestion, scale, soak, valkey, db, kafka, celery,
                         stress, stress_ramp, stress_recovery, rbac. Comma-separated for multiple.
  --listener-cpu LIMIT   Set listener CPU before tests: 500m, 1000m, max, none (default: from cluster)
  --skip-profile-config  Skip apply_perf_profile_config — test with cluster defaults
  --collect-metrics      Collect Prometheus metrics during performance tests
  --upload-metrics       Upload results to S3 after tests (requires S3_BUCKET, S3_ENDPOINT)
  --no-ui                Pass --no-ui to run-pytest.sh
  --dry-run              Print planned steps without changing the cluster
  --verbose              Trace sub-script execution (bash -x)
  -h, --help             Show this help

Environment:
  IMG                    Operator image (required unless --tests-only or --skip-operator)
  KUBE_CONTEXT           Pin kubectl/oc context (optional; defaults to current-context from oc login)
  CMSC_SAMPLE            Path to CMSC sample YAML (default: external community sample)
  BYOI_NAMESPACE         Namespace for test PostgreSQL/Valkey (default: byoi-infra)
  CMSC_READY_TIMEOUT     Wait for day-one CMSC conditions (default: 45m)
  ODF_S3_CA_SECRET_NAME  Secret for openshift service CA on ODF path (default: odf-s3-ca)

Coexistence (unchanged workflows):
  Chart path             scripts/deploy-test-cost-onprem.sh
  Prow / BYOI pytest     scripts/ci/e2e.sh (after OLM or deploy-incluster)
  Quick smoke            scripts/clusterbot-smoke.sh + deploy-incluster.sh
  UI demo                scripts/demo-preprod.sh
EOF
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --namespace)
      NAMESPACE="$2"
      shift 2
      ;;
    --cr-name)
      CR_NAME="$2"
      HELM_RELEASE_NAME="$2"
      shift 2
      ;;
    --deploy-s4)
      DEPLOY_S4=true
      shift
      ;;
    --skip-byoi-infra)
      SKIP_BYOI_INFRA=true
      shift
      ;;
    --s4-namespace)
      S4_NAMESPACE="$2"
      shift 2
      ;;
    --skip-rhbk) SKIP_RHBK=true; shift ;;
    --skip-kafka) SKIP_KAFKA=true; shift ;;
    --skip-s4) SKIP_S4=true; shift ;;
    --skip-operator) SKIP_OPERATOR=true; shift ;;
    --skip-cmsc) SKIP_CMSC=true; shift ;;
    --skip-test) SKIP_TEST=true; shift ;;
    --tests-only) TESTS_ONLY=true; shift ;;
    --perf-only) PERF_ONLY=true; TESTS_ONLY=true; shift ;;
    --perf-profile) PERF_PROFILE="$2"; shift 2 ;;
    --perf-suite) PERF_SUITE="$2"; shift 2 ;;
    --listener-cpu) LISTENER_CPU_LIMIT="$2"; shift 2 ;;
    --skip-profile-config) SKIP_PROFILE_CONFIG=true; shift ;;
    --collect-metrics) COLLECT_METRICS=true; shift ;;
    --upload-metrics) UPLOAD_METRICS=true; shift ;;
    --no-ui) NO_UI=true; shift ;;
    --dry-run) DRY_RUN=true; shift ;;
    --verbose) VERBOSE=true; shift ;;
    -h|--help) usage; exit 0 ;;
    *)
      dto_log_error "unknown option: $1"
      usage >&2
      exit 2
      ;;
  esac
done

export NAMESPACE CR_NAME HELM_RELEASE_NAME KAFKA_NAMESPACE KEYCLOAK_NAMESPACE
export S4_NAMESPACE CMSC_SAMPLE CMSC_READY_TIMEOUT STORAGE_CLASS LOG_LEVEL BYOI_NAMESPACE
export DEPLOY_S4 DRY_RUN VERBOSE SKIP_BYOI_INFRA
export PERF_ONLY PERF_PROFILE PERF_SUITE LISTENER_CPU_LIMIT SKIP_PROFILE_CONFIG
export COLLECT_METRICS UPLOAD_METRICS
export SOAK_TESTS SOAK_CONDENSED SOAK_DURATION_HOURS

if [[ "$TESTS_ONLY" == "true" ]]; then
  SKIP_RHBK=true
  SKIP_KAFKA=true
  SKIP_S4=true
  SKIP_OPERATOR=true
  SKIP_CMSC=true
fi

if [[ "$SKIP_S4" == "true" ]]; then
  DEPLOY_S4=false
fi

if [[ "$SKIP_OPERATOR" != "true" && "$TESTS_ONLY" != "true" && -z "${IMG:-}" ]]; then
  dto_log_error "IMG is required (operator container image for deploy-incluster.sh)"
  dto_log_error "  IMG=quay.io/<org>/koku-service-operator:<tag> $0 ..."
  exit 1
fi

if [[ ! -f "$CMSC_SAMPLE" ]]; then
  dto_log_error "CMSC sample not found: ${CMSC_SAMPLE}"
  exit 1
fi

dto_print_plan

if [[ "$DRY_RUN" == "true" ]]; then
  dto_log_warning "DRY RUN — no cluster changes"
  echo ""
fi

dto_check_prerequisites
dto_check_oc_connection
dto_pin_kube_context

if [[ "$TESTS_ONLY" != "true" ]]; then
  dto_create_app_namespace
  if [[ "$SKIP_BYOI_INFRA" != "true" ]]; then
    COST_NAMESPACE=$NAMESPACE KUBE_CONTEXT=$KUBE_CONTEXT BYOI_NAMESPACE=$BYOI_NAMESPACE \
      dto_execute_script "$ROOT/scripts/deploy-byoi-infra.sh"
  fi
  dto_deploy_rhbk
  dto_deploy_kafka
  dto_deploy_s4
  dto_deploy_operator
  dto_apply_cmsc
  dto_wait_cmsc_day_one
fi

if [[ "$SKIP_TEST" != "true" ]]; then
  dto_run_pytest
else
  dto_log_warning "Skipping pytest (--skip-test)"
fi

dto_log_success "deploy-test-operator completed"
echo ""
dto_log_info "Namespace: ${NAMESPACE}"
dto_log_info "CMSC:      ${NAMESPACE}/${CR_NAME}"
if [[ "$SKIP_TEST" == "true" ]]; then
  dto_log_info "Run tests: NAMESPACE=${NAMESPACE} HELM_RELEASE_NAME=${HELM_RELEASE_NAME} ./scripts/run-pytest.sh --no-ui -v"
fi

#!/usr/bin/env bash
# scripts/lib/perf-common.sh — Shared naming and CMSC helpers for perf scripts
#
# Deployment names use the {release-prefix}-koku-listener pattern.
# Prefix resolves CMSC_NAME → HELM_RELEASE_NAME → cost-onprem.

[[ -n "${_PERF_COMMON_SOURCED:-}" ]] && return 0
_PERF_COMMON_SOURCED=1

perf_kubectl() {
    local ctx_args=()
    if [[ -n "${KUBE_CONTEXT:-}" ]]; then
        ctx_args=(--context="${KUBE_CONTEXT}")
    fi
    if command -v oc >/dev/null 2>&1; then
        oc "${ctx_args[@]}" "$@"
    else
        kubectl "${ctx_args[@]}" "$@"
    fi
}

perf_operator_path() {
    [[ "${TEST_RUNNER:-}" == "operator" ]]
}

# CMSC / Helm release prefix used for deployment names.
perf_release_prefix() {
    echo "${CMSC_NAME:-${HELM_RELEASE_NAME:-cost-onprem}}"
}

perf_deploy_name() {
    echo "$(perf_release_prefix)-$1"
}

# Keep CMSC_NAME and HELM_RELEASE_NAME aligned for pytest and oc scale helpers.
perf_sync_release_env() {
    local prefix
    prefix="$(perf_release_prefix)"
    export CMSC_NAME="${prefix}"
    export HELM_RELEASE_NAME="${prefix}"
}

perf_deployment_exists() {
    local name="$1"
    local namespace="${NAMESPACE:-cost-onprem}"
    perf_kubectl get deployment "${name}" -n "${namespace}" >/dev/null 2>&1
}

# Version slug for TEST_RUN_ID: the operator image tag.
perf_detect_version_slug() {
    local slug="unknown"
    local _img
    _img="$(perf_kubectl get deploy -n "${NAMESPACE:-cost-onprem}" \
        -l control-plane=controller-manager \
        -o jsonpath='{.items[0].spec.template.spec.containers[0].image}' 2>/dev/null || true)"
    if [[ -n "${_img}" ]]; then
        slug="${_img##*:}"
    fi

    echo "${slug}"
}

#!/usr/bin/env bash
# Flush the Cost Management RBAC response cache in Valkey/Redis.
#
# Usage: ./scripts/flush-rbac-cache.sh <namespace> [--instance <name>] [--dry-run]
#
# FLUSHALL removes all keys, including Celery metadata. Use only with a cache
# dedicated to this Cost Management instance.
set -euo pipefail

SCRIPT_NAME="$(basename "$0")"
NAMESPACE="${NAMESPACE:-}"
INSTANCE="${INSTANCE:-}"
DRY_RUN=false

log_info() { echo "[${SCRIPT_NAME}] $*"; }
log_warn() { echo "[${SCRIPT_NAME}] warning: $*" >&2; }
log_error() { echo "[${SCRIPT_NAME}] error: $*" >&2; }

usage() {
    cat <<EOF
Usage: ${SCRIPT_NAME} [namespace] [--instance <name>] [--dry-run]

Flush the RBAC response cache in a bundled Valkey/Redis pod.

Arguments:
  namespace             Target namespace (or set NAMESPACE)

Options:
  --instance <name>     Filter pods by app.kubernetes.io/instance (CMSC name)
  --dry-run             Print the action without executing it
  -h, --help            Show this help

Environment:
  NAMESPACE             Default namespace when omitted on the command line
  KUBECLI               kubectl or oc (default: detect oc, then kubectl)

For an external cache, see docs/operations/rbac-cache.md.
EOF
}

detect_kubecli() {
    if [[ -n "${KUBECLI:-}" ]]; then
        echo "$KUBECLI"
    elif command -v oc >/dev/null 2>&1; then
        echo "oc"
    elif command -v kubectl >/dev/null 2>&1; then
        echo "kubectl"
    else
        log_error "Neither oc nor kubectl found in PATH (set KUBECLI to override)"
        exit 1
    fi
}

get_pod_by_component() {
    local kubecli="$1"
    local component="$2"
    local selector="app.kubernetes.io/component=${component}"
    if [[ -n "$INSTANCE" ]]; then
        selector="${selector},app.kubernetes.io/instance=${INSTANCE}"
    fi
    "$kubecli" get pods -n "$NAMESPACE" -l "$selector" \
        -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true
}

find_valkey_pod() {
    local kubecli="$1"
    local pod
    for component in cache valkey; do
        pod="$(get_pod_by_component "$kubecli" "$component")"
        if [[ -n "$pod" ]]; then
            printf '%s' "$pod"
            return 0
        fi
    done
    return 1
}

parse_args() {
    while [[ $# -gt 0 ]]; do
        case "$1" in
            -h|--help)
                usage
                exit 0
                ;;
            --instance)
                INSTANCE="${2:?--instance requires a value}"
                shift 2
                ;;
            --dry-run)
                DRY_RUN=true
                shift
                ;;
            --)
                shift
                break
                ;;
            -*)
                log_error "Unknown option: $1"
                usage >&2
                exit 1
                ;;
            *)
                if [[ -z "$NAMESPACE" ]]; then
                    NAMESPACE="$1"
                else
                    log_error "Unexpected argument: $1"
                    usage >&2
                    exit 1
                fi
                shift
                ;;
        esac
    done
}

main() {
    parse_args "$@"
    if [[ -z "$NAMESPACE" ]]; then
        log_error "Namespace is required (argument or NAMESPACE env)"
        usage >&2
        exit 1
    fi

    local kubecli pod
    kubecli="$(detect_kubecli)"
    log_info "Namespace: ${NAMESPACE}"
    if [[ -n "$INSTANCE" ]]; then
        log_info "Instance filter: ${INSTANCE}"
    fi

    if ! pod="$(find_valkey_pod "$kubecli")"; then
        log_warn "No bundled Valkey pod found; for an external cache, flush its endpoint manually"
        log_info "See docs/operations/rbac-cache.md"
        exit 0
    fi

    if [[ "$DRY_RUN" == "true" ]]; then
        log_info "[dry-run] ${kubecli} exec -n ${NAMESPACE} ${pod} -- valkey-cli FLUSHALL"
        exit 0
    fi

    log_info "Flushing Valkey cache in pod ${pod} (FLUSHALL)..."
    if "$kubecli" exec -n "$NAMESPACE" "$pod" -- valkey-cli FLUSHALL; then
        log_info "Valkey cache flushed"
    elif "$kubecli" exec -n "$NAMESPACE" "$pod" -- redis-cli FLUSHALL; then
        log_info "Valkey cache flushed (redis-cli)"
    else
        log_error "Failed to flush Valkey cache in pod ${pod}"
        exit 1
    fi
}

main "$@"

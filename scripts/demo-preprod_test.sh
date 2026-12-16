#!/usr/bin/env bash
# Unit tests for scripts/lib/demo-preprod.bash (no cluster required).
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
# shellcheck disable=SC1091
source "${ROOT}/scripts/lib/demo-preprod.bash"

# Fixture hooks are gated behind DEMO_ALLOW_FIXTURES (issue #18): this runner
# is the intended user; a production install without the gate fails loudly.
export DEMO_ALLOW_FIXTURES=1
# Default registry fixture so the whole suite stays offline (issue #23);
# tests that exercise fallback/pinning set their own fixture, which wins.
DEFAULT_TAG_FIXTURE="$(mktemp)"
printf 'main\nlatest\nv0.0.1 sha256:%s\n' "$(printf 'e%.0s' {1..64})" >"$DEFAULT_TAG_FIXTURE"
export REGISTRY_TAG_FIXTURE="$DEFAULT_TAG_FIXTURE"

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

# TEST POLICY (issue #22): behavior tests first — stub the command and assert
# what it does (see the tmux, ready-check, and wait_for_ui tests). Source-text
# greps are kept ONLY as wiring checks for paths that need a live cluster
# (OLM apply, password generation, arch preflight wiring) and must say so.

# --- Dockerfile: OpenShift non-root UID cannot write WORKSPACE ---
tmp="$(mktemp)"
cat >"$tmp" <<'EOF'
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -a -o manager cmd/main.go
RUN CGO_ENABLED=0 GOOS=${TARGETOS:-linux} GOARCH=${TARGETARCH} go build -a -o wait-for ./cmd/wait-for/
COPY --from=builder /workspace/manager /manager
COPY --from=builder /workspace/wait-for /wait-for
EOF
patch_operator_dockerfile "$tmp"
patched="$(cat "$tmp")"
assert_contains "$patched" "go build -a -o /tmp/manager cmd/main.go" "build manager to /tmp"
assert_contains "$patched" "go build -a -o /tmp/wait-for ./cmd/wait-for/" "build wait-for to /tmp"
assert_contains "$patched" "COPY --from=builder /tmp/manager /manager" "copy manager from /tmp"
assert_contains "$patched" "COPY --from=builder /tmp/wait-for /wait-for" "copy wait-for from /tmp"
assert_not_contains "$patched" "-o manager cmd/main.go" "no WORKDIR-relative manager output"
rm -f "$tmp"

# Exercise the shipped Dockerfile too: a stale fixture must not hide changes to
# build flags, package paths, or commands that inspect the resulting binaries.
tmp="$(mktemp)"
cp "${ROOT}/Dockerfile" "$tmp"
patch_operator_dockerfile "$tmp"
patched="$(cat "$tmp")"
assert_contains "$patched" "-tags=no_openssl,nativefips -o /tmp/manager ./cmd" "preserve manager FIPS tags and package build"
assert_contains "$patched" "-tags=no_openssl,nativefips -o /tmp/wait-for ./cmd/wait-for/" "preserve helper FIPS tags and package build"
assert_contains "$patched" "RUN go version -m /tmp/manager /tmp/wait-for" "inspect redirected binaries"
assert_contains "$patched" "COPY --from=builder /tmp/manager /manager" "copy current manager output"
assert_contains "$patched" "COPY --from=builder /tmp/wait-for /wait-for" "copy current helper output"
assert_not_contains "$patched" " -o manager " "current manager output is not WORKDIR-relative"
assert_not_contains "$patched" " -o wait-for " "current helper output is not WORKDIR-relative"
patch_operator_dockerfile "$tmp"
assert_eq "$(cat "$tmp")" "$patched" "Dockerfile patch is idempotent"
rm -f "$tmp"

# --- CR: replace placeholder domain, set public issuer + skip-verify ---
tmp="$(mktemp)"
render_preprod_cr \
  "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" \
  "$tmp" \
  "apps.example.test" \
  "https://keycloak-keycloak.apps.example.test" \
  "catalog-demo" \
  "catalog-cost"
cr="$(cat "$tmp")"
assert_contains "$cr" $'  name: catalog-cost\n  namespace: catalog-demo' "CMSC name and namespace patched"
assert_contains "$cr" 'clusterDomain: "apps.example.test"' "clusterDomain patched"
assert_not_contains "$cr" "apps.cluster.example.com" "placeholder domain gone"
assert_contains "$cr" 'issuerURL: "https://keycloak-keycloak.apps.example.test"' "issuerURL set"
assert_contains "$cr" "insecureSkipVerify: true" "skip-verify for lab router CA"
assert_not_contains "$cr" $'  ros:' "CR omits the removed ROS configuration"
rm -f "$tmp"

# --- Demo uses the in-repo Keycloak provisioner by default ---
demo_root="$(mktemp -d)"
mkdir -p "${demo_root}/scripts/lib"
cp -p "${ROOT}/scripts/demo-preprod.sh" "${ROOT}/scripts/demo-preprod.env.example" "${demo_root}/scripts/"
cp -p "${ROOT}/scripts/lib/demo-preprod.bash" "${demo_root}/scripts/lib/"
plan="$(RHBK_SCRIPT= "${demo_root}/scripts/demo-preprod.sh" --dry-run)"
assert_contains "$plan" "RHBK script: ${demo_root}/scripts/deploy-rhbk.sh" "demo defaults to in-repo RHBK script"
assert_not_contains "$plan" "CHART_ROOT" "demo does not require a chart checkout"
rm -rf "$demo_root"
plan="$(RHBK_SCRIPT=/tmp/custom-deploy-rhbk.sh ./scripts/demo-preprod.sh --dry-run)"
assert_contains "$plan" "RHBK script: /tmp/custom-deploy-rhbk.sh" "demo accepts an RHBK script override"

# --- Preflight must surface the real API error (expired Cluster Bot, etc.) ---
stub_dir="$(mktemp -d)"
cat >"${stub_dir}/kubectl-dead" <<'EOF'
#!/bin/bash
echo "Unable to connect to the server: dial tcp: lookup api.expired.example: no such host" >&2
exit 1
EOF
cat >"${stub_dir}/kubectl-empty-domain" <<'EOF'
#!/bin/bash
exit 0
EOF
cat >"${stub_dir}/kubectl-ok" <<'EOF'
#!/bin/bash
if [[ "$1" == "whoami" ]]; then
  echo "kube:admin"
  exit 0
fi
echo "apps.chat-bot.example.com"
exit 0
EOF
chmod +x "${stub_dir}"/kubectl-*

dead_out="$(require_reachable_cluster "${stub_dir}/kubectl-dead" 2>&1)" && dead_rc=0 || dead_rc=$?
assert_eq "$dead_rc" "1" "dead cluster: require_reachable_cluster fails"
assert_contains "$dead_out" "kube API is not reachable" "dead cluster: high-level message"
assert_contains "$dead_out" "no such host" "dead cluster: original oc/kubectl error"

dead_dom="$(read_apps_domain "${stub_dir}/kubectl-dead" 2>&1)" && dead_dom_rc=0 || dead_dom_rc=$?
assert_eq "$dead_dom_rc" "1" "dead cluster: read_apps_domain fails"
assert_contains "$dead_dom" "failed to get ingress.config.openshift.io/cluster" "domain fetch: high-level message"
assert_contains "$dead_dom" "no such host" "domain fetch: original error, not swallowed"
assert_not_contains "$dead_dom" "could not read OpenShift apps domain" "no generic swallowed-domain message"

empty_out="$(read_apps_domain "${stub_dir}/kubectl-empty-domain" 2>&1)" && empty_rc=0 || empty_rc=$?
assert_eq "$empty_rc" "1" "empty spec.domain fails"
assert_contains "$empty_out" "empty spec.domain" "empty domain is explicit"

ok_dom="$(read_apps_domain "${stub_dir}/kubectl-ok" 2>&1)" && ok_rc=0 || ok_rc=$?
assert_eq "$ok_rc" "0" "live cluster: read_apps_domain succeeds"
assert_eq "$ok_dom" "apps.chat-bot.example.com" "live cluster: domain value"
rm -rf "$stub_dir"

# --help must work when invoked from scripts/ (relative $0 after cd to repo root)
help_out="$(cd "${ROOT}/scripts" && ./demo-preprod.sh --help 2>&1)" || {
  echo "FAIL: --help from scripts/ exited $? " >&2
  echo "$help_out" >&2
  fail=1
}
assert_contains "$help_out" "./scripts/demo-preprod.sh --dry-run" "--help from scripts/ prints usage"
assert_not_contains "$help_out" "No such file or directory" "--help from scripts/ must not sed a relative \$0"
assert_contains "$help_out" "tmux (default, when installed)" "--help documents the tmux default"
assert_contains "$help_out" "Ctrl-b d" "--help says how to detach from tmux"
assert_not_contains "$help_out" "HELP-END" "--help output ends at the marker"
# --help points at --help-env; --help-env carries the generated reference
assert_contains "$help_out" "--help-env" "--help points at the settings reference"
env_help="$(cd "$ROOT" && ./scripts/demo-preprod.sh --help-env 2>&1)"
assert_contains "$env_help" "NAMESPACE              default: cost-byoi" "--help-env lists NAMESPACE with its default"
assert_contains "$env_help" "CATALOG_REPO           quay namespace" "--help-env lists CATALOG_REPO with its description"
assert_contains "$env_help" "REALM_ADMIN_PASSWORD" "--help-env lists REALM_ADMIN_PASSWORD"
assert_contains "$env_help" "same name (--source → SOURCE)" "--help-env states the flag-to-env-var convention"
case "$env_help" in
  *"  KEY  "*) echo "FAIL: format-doc lines must not render as entries" >&2; fail=1 ;;
esac
case "$help_out" in
  *"default: cost-byoi"*) echo "FAIL: --help must not embed the full settings list" >&2; fail=1 ;;
esac

# --- Task 1 (#1): --source selector and current-context default ---
help_out="$(cd "$ROOT" && ./scripts/demo-preprod.sh --help 2>&1)"
assert_contains "$help_out" "--source=registry|local|manual" "help documents --source"

plan="$(cd "$ROOT" && env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run 2>&1)"
assert_contains "$plan" "source:      registry" "dry run defaults to the registry source"
assert_not_contains "$plan" "clusterbot" "dry run must not default KUBE_CONTEXT to clusterbot"

plan_local="$(cd "$ROOT" && env -u KUBE_CONTEXT SOURCE=local ./scripts/demo-preprod.sh --dry-run 2>&1)"
assert_contains "$plan_local" "source:      local" "SOURCE=local selects the local source"

bad_src="$(cd "$ROOT" && env -u KUBE_CONTEXT SOURCE=bogus ./scripts/demo-preprod.sh --dry-run 2>&1)" && bad_rc=0 || bad_rc=$?
assert_eq "$bad_rc" "2" "invalid SOURCE exits 2"
assert_contains "$bad_src" "registry, local or manual" "invalid SOURCE names the valid values"

# --- Task 2 (#1): manual source, --watch/--console; demo-preprod-olm.sh absorbed ---
help_out="$(cd "$ROOT" && ./scripts/demo-preprod.sh --help 2>&1)"
assert_contains "$help_out" "--watch" "help documents --watch"
assert_contains "$help_out" "--console" "help documents --console"

if [[ -e "${ROOT}/scripts/demo-preprod-olm.sh" ]]; then
  echo "FAIL: demo-preprod-olm.sh must be absorbed into demo-preprod.sh" >&2
  fail=1
fi

fx_manual="$(mktemp)"
printf 'main\nlatest\n474d937\n' >"$fx_manual"
plan_manual="$(cd "$ROOT" && env -u KUBE_CONTEXT REGISTRY_TAG_FIXTURE="$fx_manual" SOURCE=manual ./scripts/demo-preprod.sh --dry-run 2>&1)"
rm -f "$fx_manual"
assert_contains "$plan_manual" "CR file:     " "manual plan shows the CR file"
assert_contains "$plan_manual" "Install the operator through the OpenShift console" "manual plan previews the console step"
assert_contains "$plan_manual" "quay.io/project-koku/koku-service-operator-catalog:latest" "manual plan falls back to latest when no semver tag exists"
assert_contains "$plan_manual" "version:     latest" "manual plan shows the truthful resolved version"
assert_contains "$plan_manual" "--watch" "manual plan points at --watch"

# Ported from demo-preprod-olm_test.sh (offline greps against the merged script)
grep -Fq 'CONSOLE_URL="https://console-openshift-console.${DOMAIN}"' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: prepare output must derive the OpenShift Console URL" >&2
  fail=1
}
grep -Fq 'if [[ "$DEMO_CONSOLE" == "1" ]]' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: helper must offer a no-mutation Console URL mode" >&2
  fail=1
}
grep -Fq 'Console username: ${CONSOLE_USERNAME}' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: helper must print the console username" >&2
  fail=1
}
grep -Fq "crc console --credentials" "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: helper must explain where the kubeadmin password comes from" >&2
  fail=1
}

# --- Task 3 (#2): version discovery and selection ---
fx="$(mktemp)"
printf 'main\nlatest\n474d937\nv0.0.1 sha256:%s\nv0.0.3 sha256:%s\nv0.0.2 sha256:%s\n' \
  "$(printf 'a%.0s' {1..64})" "$(printf 'b%.0s' {1..64})" "$(printf 'c%.0s' {1..64})" >"$fx"

out="$(REGISTRY_TAG_FIXTURE="$fx" resolve_catalog_version project-koku/koku-service-operator-catalog 2>&1 >/dev/null)"
assert_eq "$out" "" "no warning when a semver tag exists (and its digest resolves)"

printf 'main\nlatest\n474d937\n' >"$fx"
out="$(REGISTRY_TAG_FIXTURE="$fx" resolve_catalog_version project-koku/koku-service-operator-catalog "")"
assert_eq "$out" "latest" "no semver falls back to latest"
warn="$(REGISTRY_TAG_FIXTURE="$fx" resolve_catalog_version project-koku/koku-service-operator-catalog 2>&1 >/dev/null)"
assert_contains "$warn" "no semver" "fallback sets a loud warning"
assert_contains "$warn" "moving target" "warning explains the consequence"

out="$(REGISTRY_TAG_FIXTURE="$fx" resolve_catalog_version project-koku/koku-service-operator-catalog 474d937)"
assert_eq "$out" "474d937" "commit SHA passthrough"

printf 'v0.0.1\nmain\n474d937\n' >"$fx"
out="$(REGISTRY_TAG_FIXTURE="$fx" resolve_catalog_version project-koku/koku-service-operator-catalog v0.0.1@sha256:abc123)"
assert_eq "$out" "v0.0.1@sha256:abc123" "digest suffix preserved"

out="$(REGISTRY_TAG_FIXTURE="$fx" resolve_catalog_version project-koku/koku-service-operator-catalog 474d9370123456789abcdef0123456789abcdef0)"
assert_eq "$out" "474d937" "full SHA normalized to the short tag"

out="$(REGISTRY_TAG_FIXTURE="$fx" resolve_catalog_version project-koku/koku-service-operator-catalog 0.0.1)"
assert_eq "$out" "v0.0.1" "semver without v normalized"

bad_ver="$(REGISTRY_TAG_FIXTURE="$fx" resolve_catalog_version project-koku/koku-service-operator-catalog v9.9.9 2>&1)" && bad_rc=0 || bad_rc=$?
assert_eq "$bad_rc" "1" "unknown version fails"
assert_contains "$bad_ver" "not found" "unknown version error names the problem"
assert_contains "$bad_ver" "v0.0.1" "unknown version error lists available tags"
rm -f "$fx"

out="$(REGISTRY_TAG_FIXTURE="/nonexistent-tag-fixture-$$" resolve_catalog_version project-koku/koku-service-operator-catalog v0.0.1 2>/dev/null)" && unreach_rc=0 || unreach_rc=$?
assert_eq "$unreach_rc" "0" "unreachable registry passes an explicit hint through"
assert_eq "$out" "v0.0.1" "unreachable registry uses the hint as-is"
warn="$(REGISTRY_TAG_FIXTURE="/nonexistent-tag-fixture-$$" resolve_catalog_version project-koku/koku-service-operator-catalog v0.0.1 2>&1 >/dev/null)"
assert_contains "$warn" "could not verify" "unreachable registry warns"

fx="$(mktemp)"
printf 'main\nlatest\n474d937\nv0.0.1\nv0.0.3\n' >"$fx"
plan_v="$(cd "$ROOT" && env -u KUBE_CONTEXT REGISTRY_TAG_FIXTURE="$fx" ./scripts/demo-preprod.sh --dry-run 2>&1)"
assert_contains "$plan_v" "catalog:     quay.io/project-koku/koku-service-operator-catalog:v0.0.3" "dry run prints the resolved catalog image"
plan_pin="$(cd "$ROOT" && env -u KUBE_CONTEXT REGISTRY_TAG_FIXTURE="$fx" VERSION=v0.0.1 ./scripts/demo-preprod.sh --dry-run 2>&1)"
assert_contains "$plan_pin" "catalog:     quay.io/project-koku/koku-service-operator-catalog:v0.0.1" "VERSION pins the catalog image"
rm -f "$fx"

# --- Task 4 (#3): OLM manifests and install path ---
mans="$(olm_manifests "quay.io/example/catalog:v0.0.3" "beta" "cost-demo" "koku-service-operator-catalog")"
assert_contains "$mans" "kind: CatalogSource" "manifests include the CatalogSource"
assert_contains "$mans" "name: koku-service-operator-catalog" "CatalogSource named"
assert_contains "$mans" "namespace: openshift-marketplace" "CatalogSource in openshift-marketplace"
assert_contains "$mans" "sourceType: grpc" "CatalogSource is grpc"
assert_contains "$mans" "image: quay.io/example/catalog:v0.0.3" "CatalogSource pins the resolved image"
assert_contains "$mans" "kind: OperatorGroup" "manifests include the OperatorGroup"
assert_not_contains "$mans" "targetNamespaces" "OperatorGroup is AllNamespaces (no targetNamespaces)"
assert_contains "$mans" "kind: Subscription" "manifests include the Subscription"
assert_contains "$mans" "installPlanApproval: Automatic" "Subscription is Automatic"
assert_contains "$mans" "channel: beta" "Subscription uses the channel"
assert_contains "$mans" "namespace: cost-demo" "OG and Subscription live in the app namespace"
assert_contains "$mans" "source: koku-service-operator-catalog" "Subscription points at the CatalogSource"

warn_out="$(warn_existing_install cost-demo 2>&1)"
assert_contains "$warn_out" "--reset" "existing-install warning names --reset"
assert_contains "$warn_out" "same CSV version" "existing-install warning explains the equal-version trap"

stub_dir="$(mktemp -d)"
cat >"${stub_dir}/oc-csv" <<'EOF'
#!/bin/bash
if [[ "$1" == "get" && "$2" == "csv" ]]; then
  echo "clusterserviceversion.operators.coreos.com/koku-service-operator.v0.0.1"
  exit 0
fi
exit 0
EOF
chmod +x "${stub_dir}/oc-csv"
assert_contains "$(olm_existing_csvs "${stub_dir}/oc-csv" cost-demo)" "koku-service-operator.v0.0.1" "existing koku CSVs are detected"

cat >"${stub_dir}/oc-nocsv" <<'EOF'
#!/bin/bash
if [[ "$1" == "get" && "$2" == "csv" ]]; then
  echo "clusterserviceversion.operators.coreos.com/something-else.v1.0.0"
  exit 0
fi
exit 0
EOF
chmod +x "${stub_dir}/oc-nocsv"
assert_eq "$(olm_existing_csvs "${stub_dir}/oc-nocsv" cost-demo)" "" "unrelated CSVs are ignored"
rm -rf "$stub_dir"

# Behavior: the registry plan shows the OLM install step (not the build steps).
plan_reg="$(cd "$ROOT" && env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run 2>&1)"
assert_contains "$plan_reg" "[4/8] Operator install (registry via OLM" "registry plan shows the OLM step"
assert_not_contains "$plan_reg" "Operator image (" "registry plan promises no image build"
# Wiring (cluster-only path): the marketplace permission pre-check.
grep -Fq 'can-i create catalogsources -n openshift-marketplace' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: registry source must pre-check marketplace permissions" >&2
  fail=1
}

# --- Task 5 (#4): architecture discovery and image-arch checks ---
archfx="$(mktemp -d)"
printf 'amd64 arm64\n' >"${archfx}/quay.io_example_multi_v1.txt"
printf 'amd64\n' >"${archfx}/quay.io_example_single_v1.txt"

out="$(IMAGE_ARCH_FIXTURE="$archfx" image_arches quay.io/example/multi:v1)"
assert_eq "$out" "amd64 arm64" "multi-arch image detected"
out="$(IMAGE_ARCH_FIXTURE="$archfx" image_arches quay.io/example/single:v1)"
assert_eq "$out" "amd64" "single-arch image detected"
out="$(IMAGE_ARCH_FIXTURE="$archfx" image_arches quay.io/example/missing:v1)"
assert_eq "$out" "unknown" "missing fixture degrades to unknown"

arch_out="$(IMAGE_ARCH_FIXTURE="$archfx" assert_arch_compatible arm64 quay.io/example/single:v1 2>&1)" && arch_rc=0 || arch_rc=$?
assert_eq "$arch_rc" "1" "arch mismatch fails"
assert_contains "$arch_out" "quay.io/example/single:v1" "mismatch names the image"
assert_contains "$arch_out" "#219" "mismatch references upstream #219"
assert_contains "$arch_out" "ARCH_CHECK=0" "mismatch names the escape hatch"

arch_out="$(IMAGE_ARCH_FIXTURE="$archfx" assert_arch_compatible arm64 quay.io/example/missing:v1 2>&1)" && unverify_rc=0 || unverify_rc=$?
assert_eq "$unverify_rc" "0" "unverifiable image does not fail"
assert_contains "$arch_out" "could not verify" "unverifiable image warns"

arch_out="$(IMAGE_ARCH_FIXTURE="$archfx" assert_arch_compatible amd64 quay.io/example/multi:v1 2>&1)" && ok_rc=0 || ok_rc=$?
assert_eq "$ok_rc" "0" "compatible image passes"
assert_not_contains "$arch_out" "warning" "compatible image passes silently"

stub_dir="$(mktemp -d)"
mk_oc_arch() {
  cat >"$1" <<EOF
#!/bin/bash
if [[ "\$1" == "get" && "\$2" == "nodes" ]]; then
  printf '%b\n' '$2'
  exit 0
fi
exit 0
EOF
  chmod +x "$1"
}
mk_oc_arch "${stub_dir}/oc-amd64" 'amd64'
mk_oc_arch "${stub_dir}/oc-mixed" 'amd64\narm64'
mk_oc_arch "${stub_dir}/oc-s390x" 's390x'

out="$(cluster_node_arch "${stub_dir}/oc-amd64")"
assert_eq "$out" "amd64" "cluster arch detected"
mixed_out="$(cluster_node_arch "${stub_dir}/oc-mixed" 2>&1)" && mixed_rc=0 || mixed_rc=$?
assert_eq "$mixed_rc" "1" "mixed-architecture clusters are refused"
assert_contains "$mixed_out" "mixed-architecture" "mixed-arch error names the problem"
assert_contains "$mixed_out" "homogeneous" "mixed-arch error suggests the fix"

s390x_out="$(cluster_node_arch "${stub_dir}/oc-s390x" 2>&1)" && s390x_rc=0 || s390x_rc=$?
assert_eq "$s390x_rc" "1" "unsupported arch fails"
assert_contains "$s390x_out" "unsupported" "unsupported arch message"

# CR workload image extraction
tmp_cr="$(mktemp)"
render_preprod_cr "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" "$tmp_cr" \
  "apps.example.test" "https://keycloak-keycloak.apps.example.test" "catalog-demo" "catalog-cost"
cr_imgs="$(cr_workload_images "$tmp_cr")"
assert_contains "$cr_imgs" "quay.io/project-koku/koku-onprem:v0.0.2" "CR images include the multi-arch koku-onprem build"
assert_contains "$cr_imgs" "registry.redhat.io/openshift-service-mesh/istio-proxyv2-rhel9:1.31.4" "CR images include the Envoy gateway (also the UI auth-proxy)"
assert_eq "$(printf '%s\n' "$cr_imgs" | grep -c .)" "4" "CR yields four workload image slots (koku api + masu, gateway, ui)"
rm -f "$tmp_cr"
# DEMO_KOKU_IMAGE replaces the whole repository, for api and masu alike
tmp_cr="$(mktemp)"
DEMO_KOKU_IMAGE=quay.io/me/koku DEMO_KOKU_TAG=arm64 render_preprod_cr \
  "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" "$tmp_cr" \
  "apps.example.test" "https://keycloak-keycloak.apps.example.test" "catalog-demo" "catalog-cost"
ov_imgs="$(cr_workload_images "$tmp_cr")"
assert_eq "$(printf '%s\n' "$ov_imgs" | grep -c '^quay.io/me/koku:arm64$')" "2" "koku override applies to api and masu"
assert_not_contains "$ov_imgs" "koku-onprem" "koku override leaves no part of the default repository"
assert_contains "$ov_imgs" "quay.io/project-koku/koku-ui-onprem:v0.0.2" "koku override preserves UI"
DEMO_UI_TAG=custom render_preprod_cr \
  "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" "$tmp_cr" \
  "apps.example.test" "https://keycloak-keycloak.apps.example.test" "catalog-demo" "catalog-cost"
ov_imgs="$(cr_workload_images "$tmp_cr")"
assert_contains "$ov_imgs" "quay.io/project-koku/koku-ui-onprem:custom" "UI tag override applies"
assert_contains "$ov_imgs" "quay.io/project-koku/koku-onprem:v0.0.2" "UI override preserves koku"
rm -f "$tmp_cr"

# installed operator image from the CSV (stub oc)
cat >"${stub_dir}/oc-opimg" <<'EOF'
#!/bin/bash
if [[ "$2" == "csv" ]]; then
  echo "clusterserviceversion.operators.coreos.com/koku-service-operator.v0.0.1"
  exit 0
fi
if [[ "$1" == "get" ]]; then
  echo "quay.io/project-koku/koku-service-operator@sha256:deadbeef"
  exit 0
fi
exit 0
EOF
chmod +x "${stub_dir}/oc-opimg"
out="$(installed_operator_image "${stub_dir}/oc-opimg" cost-demo)"
assert_eq "$out" "quay.io/project-koku/koku-service-operator@sha256:deadbeef" "operator image read from the CSV"
rm -rf "$stub_dir" "$archfx"

grep -Fq 'assert_arch_compatible "$NODE_ARCH"' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: preflight must assert image arch compatibility" >&2
  fail=1
}
grep -Fq -- '--platform linux/${arch}' "${ROOT}/scripts/lib/demo-preprod.bash" || {
  echo "FAIL: container build must target the discovered arch" >&2
  fail=1
}
grep -Fq 'build_operator_image "$tool" "$NODE_ARCH"' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: build_docker must pass the discovered arch to build_operator_image" >&2
  fail=1
}
grep -Fq 'byoi_pod_images' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: post-deploy pass must check BYOI pod images" >&2
  fail=1
}

# --- Task 13 (#12): container tool abstraction (docker/podman) ---
toolbin="$(mktemp -d)"
tlog="${toolbin}/log"

mk_docker_stub() {
  cat >"${toolbin}/docker" <<EOF
#!/bin/bash
if [[ "\$1" == "info" ]]; then exit $1; fi
if [[ "\$1" == "buildx" && "\$2" == "version" ]]; then exit $2; fi
printf '%s\n' "\$*" >> "${tlog}"
exit 0
EOF
  chmod +x "${toolbin}/docker"
}
cat >"${toolbin}/podman" <<EOF
#!/bin/bash
printf '%s\n' "\$*" >> "${tlog}"
exit 0
EOF
chmod +x "${toolbin}/podman"

SAVE_PATH="$PATH"
export PATH="${toolbin}:$PATH"

# podman-docker shim emulation: `docker info` works, `docker buildx` does not
mk_docker_stub 0 1
docker_up && shim_rc=0 || shim_rc=1
assert_eq "$shim_rc" "1" "podman-docker shim fails the capability probe"
out="$(container_tool)"
assert_eq "$out" "podman" "shim falls through to podman when present"

rm -f "${toolbin}/podman"
# Isolated PATH: only the stub dir — no real podman from the system PATH.
out="$(cd "$ROOT" && PATH="${toolbin}" "$BASH" -c 'source scripts/lib/demo-preprod.bash && container_tool')"
assert_eq "$out" "none" "shim with no podman yields none"

# capable docker (info and buildx both work)
mk_docker_stub 0 0
out="$(container_tool)"
assert_eq "$out" "docker" "capable docker detected"

cat >"${toolbin}/podman" <<EOF
#!/bin/bash
printf '%s\n' "\$*" >> "${tlog}"
exit 0
EOF
chmod +x "${toolbin}/podman"
out="$(CONTAINER_TOOL=podman container_tool)"
assert_eq "$out" "podman" "CONTAINER_TOOL override wins"
bad_ct="$(CONTAINER_TOOL=bogus container_tool 2>&1)" && ct_rc=0 || ct_rc=$?
assert_eq "$ct_rc" "1" "invalid CONTAINER_TOOL fails"
assert_contains "$bad_ct" "docker or podman" "invalid CONTAINER_TOOL names the valid values"

# command emission
: >"$tlog"
build_operator_image docker amd64 quay.example/op:tag /tmp/fake-root >/dev/null
assert_contains "$(cat "$tlog")" "buildx build --platform linux/amd64 -t quay.example/op:tag --push /tmp/fake-root" "docker emits one buildx --push command"

: >"$tlog"
build_operator_image podman arm64 quay.example/op:tag /tmp/fake-root >/dev/null
pod_log="$(cat "$tlog")"
assert_contains "$pod_log" "build --platform linux/arm64 -t quay.example/op:tag /tmp/fake-root" "podman emits build"
assert_contains "$pod_log" "push quay.example/op:tag" "podman emits push"

build_operator_image none amd64 img root >/dev/null 2>&1 && none_rc=0 || none_rc=$?
assert_eq "$none_rc" "1" "no tool fails the build"
rm -rf "$toolbin"
export PATH="$SAVE_PATH"

grep -Fq 'container_tool' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: auto mode must pick the container tool via container_tool" >&2
  fail=1
}
grep -Fq 'build_operator_image' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: build_docker must delegate to build_operator_image" >&2
  fail=1
}

# --- Task 6 (#9): unified wait and post-install verification ---
vdir="$(mktemp -d)"
cat >"${vdir}/cmsc-alltrue.json" <<'EOF'
{"status":{"phase":"Ready","conditions":[
 {"type":"Available","status":"True","reason":"AllComponentsReady"},
 {"type":"UIReady","status":"True","reason":"OAuthClientSecretReady"},
 {"type":"Progressing","status":"False","reason":"ReconcileComplete"},
 {"type":"Degraded","status":"False","reason":"ReconcileComplete"},
 {"type":"DiscoveryComplete","status":"True","reason":"Discovered"},
 {"type":"DatabaseReady","status":"True","reason":"DatabaseReachable"},
 {"type":"CacheReady","status":"True","reason":"CacheReachable"},
 {"type":"StorageReady","status":"True","reason":"StorageBucketsAccessible"},
 {"type":"AuthenticationReady","status":"True","reason":"OIDCReachable"},
 {"type":"SchemaUpToDate","status":"True","reason":"MigrationComplete"},
 {"type":"RBACReady","status":"True","reason":"RBACAvailable"},
 {"type":"IngressReady","status":"True","reason":"IngressReady"},
 {"type":"GatewayReady","status":"True","reason":"GatewayReady"}
]}}
EOF
cat >"${vdir}/cmsc-bad.json" <<'EOF'
{"status":{"phase":"Degraded","conditions":[
 {"type":"Available","status":"False","reason":"WaitingForRBAC"},
 {"type":"UIReady","status":"True","reason":"OAuthClientSecretReady"},
 {"type":"Progressing","status":"True","reason":"Reconciling"},
 {"type":"Degraded","status":"True","reason":"MigrationFailed"},
 {"type":"DatabaseReady","status":"False","reason":"DatabaseUnreachable"}
]}}
EOF
mk_oc_cmsc() {
  cat >"$1" <<EOF
#!/bin/bash
if [[ "\$2" == "cmsc" ]]; then cat "$2"; exit 0; fi
exit 0
EOF
  chmod +x "$1"
}
mk_oc_cmsc "${vdir}/oc-good" "${vdir}/cmsc-alltrue.json"
mk_oc_cmsc "${vdir}/oc-bad" "${vdir}/cmsc-bad.json"

good_out="$(verify_conditions "${vdir}/oc-good" cost-demo cost-management)" && good_rc=0 || good_rc=$?
assert_eq "$good_rc" "0" "all-True conditions pass"
assert_contains "$good_out" "Available" "table lists Available"
assert_contains "$good_out" "PASS" "table marks passes"
assert_not_contains "$good_out" "FAIL" "no failures on the healthy fixture"
assert_not_contains "$good_out" "Kafka" "the table no longer requires the retired KafkaReady condition"

bad_out="$(verify_conditions "${vdir}/oc-bad" cost-demo cost-management)" && bad_rc=0 || bad_rc=$?
assert_eq "$bad_rc" "1" "failing conditions fail"
assert_contains "$bad_out" "FAIL" "table marks failures"
assert_contains "$bad_out" "DatabaseUnreachable" "failure row shows the reason"
assert_contains "$bad_out" "DatabaseReady" "failure row names the condition"
assert_contains "$bad_out" "MISSING" "absent conditions are reported"
rm -rf "${vdir}"

grep -Fq 'verify_conditions "$KUBECTL"' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: main flow must run the CMSC verification table" >&2
  fail=1
}
# --- #15: wait_for_ui never reports success after a failed rollout (behavior test) ---
wbin="$(mktemp -d)"
cat >"${wbin}/oc" <<'EOF'
#!/bin/bash
if [[ "$*" == *"rollout status"* ]]; then
  exit "$ROLLOUT_RC"
fi
if [[ "$*" == *"availableReplicas"* ]]; then
  echo "1"
  exit 0
fi
if [[ "$*" == *" cmsc "* ]]; then
  echo "phase=Progressing"
  exit 0
fi
exit 0
EOF
chmod +x "${wbin}/oc"

export ROLLOUT_RC=1
wout="$(wait_for_ui "${wbin}/oc" cost-demo cost-management https://ui.example 0 2 0 2>&1)" && wrc=0 || wrc=$?
assert_eq "$wrc" "1" "failed rollout fails the wait"
assert_not_contains "$wout" "UI ready" "no success message after a failed rollout"
assert_contains "$wout" "rollout failed" "failure names the rollout"

export ROLLOUT_RC=0
wout="$(wait_for_ui "${wbin}/oc" cost-demo cost-management https://ui.example 0 2 0 2>&1)" && wrc=0 || wrc=$?
assert_eq "$wrc" "0" "successful rollout passes"
assert_contains "$wout" "UI ready" "success message printed"
unset ROLLOUT_RC

# Timeout path: deployment never becomes available; 2s deadline, 0s poll.
cat >"${wbin}/oc" <<'EOF'
#!/bin/bash
if [[ "$*" == *"availableReplicas"* ]]; then
  exit 1
fi
if [[ "$2" == "cmsc" ]]; then
  echo "phase=Progressing"
  exit 0
fi
exit 0
EOF
chmod +x "${wbin}/oc"
wout="$(wait_for_ui "${wbin}/oc" cost-demo cost-management https://ui.example 0 2 0 2>&1)" && wrc=0 || wrc=$?
assert_eq "$wrc" "1" "deadline expiry fails the wait"
assert_contains "$wout" "did not become Available" "timeout message printed"
rm -rf "$wbin"

# --- Task 7 (#5): demo-profile hardening ---
tmp7="$(mktemp)"
render_preprod_cr "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" "$tmp7" \
  "apps.example.test" "https://keycloak-keycloak.apps.example.test" "catalog-demo" "catalog-cost"
rendered7="$(cat "$tmp7")"
assert_not_contains "$rendered7" "IQE_TEST_RUN" "default render drops IQE_TEST_RUN"
assert_not_contains "$rendered7" "CURRENCY_URL" "default render drops CURRENCY_URL"
assert_not_contains "$rendered7" "open.er-api.com" "default render drops the external currency API"
rm -f "$tmp7"

tmp7="$(mktemp)"
DEMO_SMOKE=1 render_preprod_cr "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" "$tmp7" \
  "apps.example.test" "https://keycloak-keycloak.apps.example.test" "catalog-demo" "catalog-cost"
unset DEMO_SMOKE
rendered7="$(cat "$tmp7")"
assert_contains "$rendered7" "IQE_TEST_RUN" "smoke escape hatch keeps IQE_TEST_RUN"
assert_contains "$rendered7" "CURRENCY_URL" "smoke escape hatch keeps CURRENCY_URL"
rm -f "$tmp7"

banner7="$(demo_profile_banner)"
assert_contains "$banner7" "not for production" "banner states the demo profile"
assert_contains "$banner7" "docs/install/production.md" "banner points at the production docs"
assert_contains "$banner7" "sslMode=disable" "banner lists the insecure settings"
assert_not_contains "$banner7" "Kafka" "banner no longer mentions the retired Kafka"

grep -Fq 'openssl rand' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: the demo must generate a random realm password" >&2
  fail=1
}
grep -Fq 'realm-admin' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: the demo must store the realm password in a Secret" >&2
  fail=1
}
# The password read back from the Secret must reach deploy-rhbk.sh: --reset
# keeps the Secret and re-provisions the realm user in a child process.
readback="$(awk '/^if \[\[ -z "\$\{REALM_ADMIN_PASSWORD:-\}" \]\]; then$/,/^fi$/' "${ROOT}/scripts/demo-preprod.sh")"
assert_contains "$readback" 'get secret "${CR_NAME}-realm-admin"' "read-back block found"
assert_contains "$readback" "export REALM_ADMIN_PASSWORD" "read-back password is exported to child scripts"
grep -Fq 'demo_profile_banner' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: the demo must print the profile banner" >&2
  fail=1
}

# --- Task 8 (#6): prereqs-only, skip-prereqs, --cr-file ---
help_out="$(cd "$ROOT" && ./scripts/demo-preprod.sh --help 2>&1)"
assert_contains "$help_out" "--prereqs-only" "help documents --prereqs-only"
assert_contains "$help_out" "--skip-prereqs" "help documents --skip-prereqs"
assert_contains "$help_out" "--cr-file" "help documents --cr-file"

plan_po="$(cd "$ROOT" && env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --prereqs-only 2>&1)"
assert_contains "$plan_po" "stopping after the prerequisites" "prereqs-only plan states it stops"

tmp_cr8="$(mktemp)"
printf 'apiVersion: service.costmanagement.openshift.io/v1alpha1\nkind: CostManagementServiceConfig\nmetadata:\n  name: cost-management\n  namespace: cost-byoi\n' >"$tmp_cr8"
plan_sp="$(cd "$ROOT" && env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --skip-prereqs --cr-file "$tmp_cr8" 2>&1)"
rm -f "$tmp_cr8"
assert_contains "$plan_sp" "CR:          " "skip-prereqs plan shows the user CR"
assert_contains "$plan_sp" "user-provided; rendering skipped" "plan marks the CR as user-provided"
assert_contains "$plan_sp" "BYOI is skipped" "skip-prereqs plan states BYOI is skipped"

bad_combo="$(cd "$ROOT" && env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --prereqs-only --skip-prereqs 2>&1)" && combo_rc=0 || combo_rc=$?
assert_eq "$combo_rc" "2" "prereqs-only + skip-prereqs rejected"
assert_contains "$bad_combo" "mutually exclusive" "combo error names the conflict"

bad_cr="$(cd "$ROOT" && env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --cr-file /nonexistent-cr.yaml 2>&1)" && cr_rc=0 || cr_rc=$?
assert_eq "$cr_rc" "2" "missing --cr-file fails fast"
assert_contains "$bad_cr" "not found" "missing --cr-file error names the file"

grep -Fq '"$CR_TO_APPLY"' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: the apply step must use the resolved CR (user file or rendered)" >&2
  fail=1
}
grep -Fq 'USER_CR_FILE' "${ROOT}/scripts/demo-preprod.env.example" || {
  echo "FAIL: env example documents the user CR override" >&2
  fail=1
}

# deploy-byoi.sh re-run with every stage skipped (the demo's healthy-infra
# path) must exit 0: an EXIT trap ending in `[[ … ]] && rm` used to return 1
# here, and the demo's errexit stopped with no message after the BYOI stage.
byoi_dir="$(mktemp -d)"
cat >"${byoi_dir}/kubectl" <<'EOF'
#!/bin/bash
case "$1" in
  get) [[ "$2" == sc ]] && exit 1; exit 0 ;;  # StorageClass listing forbidden
  apply) cat >/dev/null ;;
esac
exit 0
EOF
chmod +x "${byoi_dir}/kubectl"
byoi_out="$(cd "$ROOT" && env -u KUBE_CONTEXT KUBECTL="${byoi_dir}/kubectl" SKIP_INFRA=1 SKIP_KEYCLOAK=1 SKIP_OAUTH_MIRROR=1 \
  ./scripts/deploy-byoi.sh 2>&1 < /dev/null)" && byoi_rc=0 || byoi_rc=$?
assert_eq "$byoi_rc" "0" "deploy-byoi.sh exits 0 when every stage is skipped ($byoi_out)"
assert_contains "$byoi_out" "=== BYOI dependencies ready ===" "deploy-byoi.sh reaches its summary"
rm -rf "$byoi_dir"

# --- Task 9 (#8): single-node profile and crc.env split ---
plan_sn="$(cd "$ROOT" && env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --single-node 2>&1)"
assert_contains "$plan_sn" "profile:     single-node" "single-node shows in the plan"
assert_contains "$plan_sn" "no sizing changes since Kafka was retired" "plan says the single-node flag has no effect"
assert_not_contains "$plan_sn" "kafka NS" "plan lists no Kafka namespace"
assert_contains "$plan_sn" "context:     <current>" "profile does not pin KUBE_CONTEXT"
assert_not_contains "$plan_sn" "martin_povolny" "plan has no arm64 image overrides"

plan_crc_alias="$(cd "$ROOT" && env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --crc 2>&1)"
assert_eq "$plan_crc_alias" "$plan_sn" "--crc is an alias for --single-node"

if [[ -e "${ROOT}/scripts/demo-preprod.crc.env" ]]; then
  echo "FAIL: demo-preprod.crc.env must be replaced by the opt-in arm64 template" >&2
  fail=1
fi
if [[ ! -f "${ROOT}/scripts/demo-preprod.arm64.env" ]]; then
  echo "FAIL: demo-preprod.arm64.env template must exist" >&2
  fail=1
fi
if grep -qE "load_env_file.*arm64" "${ROOT}/scripts/demo-preprod.sh"; then
  echo "FAIL: no flag may auto-load the arm64 template" >&2
  fail=1
fi
# --- Task 11 (#10): consolidation — remaining acceptance coverage ---
help_out="$(cd "$ROOT" && ./scripts/demo-preprod.sh --help 2>&1)"
for _flag in --reset --dry-run --no-tmux --rebuild --no-open --version --catalog-repo --channel --source; do
  case "$help_out" in
    *"$_flag"*) ;;
    *) echo "FAIL: help must document $_flag" >&2; fail=1 ;;
  esac
done

# KUBE_CONTEXT defaults to empty (current context), never clusterbot
grep -Fq 'KUBE_CONTEXT="${KUBE_CONTEXT:-}"' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: KUBE_CONTEXT must default to the current context" >&2
  fail=1
}

# ARCH_CHECK=0 skip path exists and warns
grep -Fq 'ARCH_CHECK=0 — image architecture checks skipped' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: ARCH_CHECK=0 must warn that checks are skipped" >&2
  fail=1
}

# --cr-file passthrough: the apply step uses the resolved CR, not a fixed path
grep -Fq '"$KUBECTL" apply -f "$CR_TO_APPLY"' "${ROOT}/scripts/demo-preprod.sh" || {
  echo "FAIL: the apply step must use the resolved CR (rendered or user-provided)" >&2
  fail=1
}

# The arm64 template is parseable as an env file (comments + KEY=VALUE only)
while IFS= read -r _line || [[ -n "$_line" ]]; do
  _line="${_line%$'\r'}"
  [[ "$_line" =~ ^[[:space:]]*# ]] && continue
  [[ -z "${_line//[[:space:]]/}" ]] && continue
  [[ "$_line" =~ ^[A-Za-z_][A-Za-z0-9_]*= ]] || {
    echo "FAIL: demo-preprod.arm64.env has a non-assignment line: ${_line}" >&2
    fail=1
  }
done <"${ROOT}/scripts/demo-preprod.arm64.env"

# --- #13: tmux wrapper forwards every flag to the inner run (behavior test) ---
tbin="$(mktemp -d)"
tlog="${tbin}/tmux.log"
cat >"${tbin}/tmux" <<EOF
#!/bin/bash
printf '%s\n' "\$*" >> "${tlog}"
exit 0
EOF
chmod +x "${tbin}/tmux"
fx13="$(mktemp)"
printf 'v0.0.1\n' >"$fx13"
# The outer process exits after start_tmux; the stub captures the inner
# command, which points at a runner file carrying the caller's full exported
# environment plus the raw invocation. Assert against the RUNNER (the
# cross-model review proved command-line allowlists drop documented vars).
env -u KUBE_CONTEXT PATH="${tbin}:$PATH" REGISTRY_TAG_FIXTURE="$fx13" \
  ./scripts/demo-preprod.sh --prereqs-only --version v0.0.1 --channel stable >/dev/null 2>&1 || true
inner_cmd="$(grep 'send-keys' "$tlog" | grep demo-preprod-runner | tail -1 || true)"
assert_contains "$inner_cmd" "bash " "inner runs via the env runner"
assert_contains "$inner_cmd" "demo-preprod-runner" "inner command names the runner"
runner13="$(printf '%s\n' "$inner_cmd" | grep -oE '/[^ ]*demo-preprod-runner[^ ]*' | head -1 || true)"
if [[ -z "$runner13" || ! -f "$runner13" ]]; then
  echo "FAIL: cannot locate the runner file from: $inner_cmd" >&2
  fail=1
else
  runner_body="$(cat "$runner13")"
  assert_contains "$runner_body" "--prereqs-only" "runner receives --prereqs-only"
  assert_contains "$runner_body" "--version v0.0.1" "runner receives --version v0.0.1"
  assert_contains "$runner_body" "--channel stable" "runner receives --channel stable"
fi
rm -rf "$tbin" "$fx13" "$runner13"

# --- #14: .local.env overrides the example defaults (behavior test) ---
demo_root14="$(mktemp -d)"
mkdir -p "${demo_root14}/scripts/lib"
cp -p "${ROOT}/scripts/demo-preprod.sh" "${ROOT}/scripts/demo-preprod.env.example" "${demo_root14}/scripts/"
cp -p "${ROOT}/scripts/lib/demo-preprod.bash" "${demo_root14}/scripts/lib/"
printf 'NAMESPACE=custom-ns\nINFRA_NAMESPACE=custom-infra\n' >"${demo_root14}/scripts/demo-preprod.local.env"
fx14="$(mktemp)"
printf 'v0.0.1\n' >"$fx14"
plan14="$(cd "${demo_root14}" && env -u KUBE_CONTEXT REGISTRY_TAG_FIXTURE="$fx14" ./scripts/demo-preprod.sh --dry-run 2>&1)"
assert_contains "$plan14" "custom-ns" "local.env NAMESPACE overrides the example default"
assert_contains "$plan14" "custom-infra" "local.env INFRA_NAMESPACE overrides the example default"
assert_not_contains "$plan14" "cost-byoi " "example default namespace is not used when overridden"
rm -rf "${demo_root14}" "$fx14"

# --- #16: zero/empty availableReplicas is NOT ready (behavior test) ---
rbin="$(mktemp -d)"
mk_oc_avail() {
  cat >"${rbin}/oc" <<EOF
#!/bin/bash
if [[ "\$*" == *"availableReplicas"* ]]; then
  printf '%s' "$1"
  exit 0
fi
exit 1
EOF
  chmod +x "${rbin}/oc"
}
mk_oc_avail "1"
deploy_available "${rbin}/oc" ns dep && avail_rc=0 || avail_rc=$?
assert_eq "$avail_rc" "0" "one available replica is ready"
mk_oc_avail ""
deploy_available "${rbin}/oc" ns dep && avail_rc=0 || avail_rc=$?
assert_eq "$avail_rc" "1" "EMPTY availableReplicas (zero, omitted by k8s) is not ready"
mk_oc_avail "0"
deploy_available "${rbin}/oc" ns dep && avail_rc=0 || avail_rc=$?
assert_eq "$avail_rc" "1" "explicit zero replicas is not ready"
cat >"${rbin}/oc" <<'EOF'
#!/bin/bash
exit 1
EOF
chmod +x "${rbin}/oc"
deploy_available "${rbin}/oc" ns dep && avail_rc=0 || avail_rc=$?
assert_eq "$avail_rc" "1" "missing deployment is not ready"
rm -rf "$rbin"

# --- #18: fixture hooks refuse to run without the explicit gate ---
gate_fx="$(mktemp)"
printf 'v0.0.1\n' >"$gate_fx"
gate_out="$(env -u DEMO_ALLOW_FIXTURES REGISTRY_TAG_FIXTURE="$gate_fx" \
  bash -c 'source scripts/lib/demo-preprod.bash && registry_list_tags project-koku/koku-service-operator-catalog' 2>&1)" && gate_rc=0 || gate_rc=$?
assert_eq "$gate_rc" "1" "fixture without the gate fails"
assert_contains "$gate_out" "fixture mode is not enabled" "ungated fixture names the problem"
rm -f "$gate_fx"

# --- #17: inputs are validated before interpolation ---
validate_version_hint "v0.0.1" && v17=0 || v17=$?
validate_version_hint "latest" && : || v17=1
validate_version_hint "474d937" && : || v17=1
validate_version_hint "474d9370123456789abcdef0123456789abcdef0" && : || v17=1
validate_version_hint "v0.0.1@sha256:$(printf 'a%.0s' {1..64})" && : || v17=1
validate_version_hint "" && : || v17=1
assert_eq "$v17" "0" "valid version hints pass"
bad_v="$(validate_version_hint $'v0.0.1\nextra: yaml' 2>&1)" && bv17=0 || bv17=$?
assert_eq "$bv17" "1" "multiline version rejected"
bad_v="$(validate_version_hint 'v0.0.1@sha256:short' 2>&1)" && bv17=0 || bv17=$?
assert_eq "$bv17" "1" "short digest rejected"
bad_v="$(validate_version_hint 'a"b' 2>&1)" && bv17=0 || bv17=$?
assert_eq "$bv17" "1" "quoted version rejected"

# hostile REALM_ADMIN_PASSWORD survives as JSON (deploy-rhbk.sh builds it with jq --arg)
pw17='bad"pass\word'
json17="$(jq -n --arg pw "$pw17" '[{"username":"admin","password":$pw}]')"
jq -e --arg pw "$pw17" '.[0].password == $pw' <<<"$json17" >/dev/null \
  && : || { echo "FAIL: jq --arg must round-trip hostile passwords" >&2; fail=1; }
grep -Fq 'jq -n --arg pw' "${ROOT}/scripts/deploy-rhbk.sh" || {
  echo "FAIL: deploy-rhbk.sh must build the default users JSON with jq --arg" >&2
  fail=1
}

# DEMO_* override charset
tmp17="$(mktemp)"
render17_rc=0
DEMO_KOKU_TAG='x"y' render_preprod_cr "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" "$tmp17" \
  "apps.example.test" "https://kc.apps.example.test" "ns17" "cr17" >/dev/null 2>&1 || render17_rc=$?
assert_eq "$render17_rc" "1" "override value with a quote fails the render"
rm -f "$tmp17"

# --- #19: resolved versions are pinned by digest when known ---
fx19="$(mktemp)"
printf 'main\nv0.0.1 sha256:%s\nv0.0.3 sha256:%s\n' "$(printf 'b%.0s' {1..64})" "$(printf 'c%.0s' {1..64})" >"$fx19"
out="$(REGISTRY_TAG_FIXTURE="$fx19" resolve_catalog_version project-koku/koku-service-operator-catalog "")"
assert_eq "$out" "v0.0.3@sha256:$(printf 'c%.0s' {1..64})" "discovered semver is digest-pinned"
out="$(REGISTRY_TAG_FIXTURE="$fx19" resolve_catalog_version project-koku/koku-service-operator-catalog v0.0.1)"
assert_eq "$out" "v0.0.1@sha256:$(printf 'b%.0s' {1..64})" "explicit tag is digest-pinned"
out="$(REGISTRY_TAG_FIXTURE="$fx19" resolve_catalog_version project-koku/koku-service-operator-catalog main)"
assert_eq "$out" "main" "fixture without a digest stays a bare tag"
out="$(REGISTRY_TAG_FIXTURE="$fx19" resolve_catalog_version project-koku/koku-service-operator-catalog "v0.0.1@sha256:$(printf 'd%.0s' {1..64})")"
assert_eq "$out" "v0.0.1@sha256:$(printf 'd%.0s' {1..64})" "user-supplied digest is preserved verbatim"
rm -f "$fx19"

# --- #21: drifted samples fail the render instead of rendering wrong ---
tmp21a="$(mktemp)"; tmp21b="$(mktemp)"
sed 's/clusterDomain: "apps.cluster.example.com"/clusterDomain: "renamed.example.com"/' \
  "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" >"$tmp21a"
render21_rc=0
render_preprod_cr "$tmp21a" "$tmp21b" "apps.example.test" "https://kc.apps.example.test" "ns21" "cr21" >/dev/null 2>&1 || render21_rc=$?
assert_eq "$render21_rc" "1" "drifted clusterDomain placeholder fails the render"
sed 's/  namespace: cost-byoi$/  namespace: renamed-ns$/' \
  "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" >"$tmp21a"
render21_rc=0
render_preprod_cr "$tmp21a" "$tmp21b" "apps.example.test" "https://kc.apps.example.test" "ns21" "cr21" >/dev/null 2>&1 || render21_rc=$?
assert_eq "$render21_rc" "1" "drifted namespace block fails the render"
rm -f "$tmp21a" "$tmp21b"

# --- re-review regressions: --no-open folding, env-form forwarding, watch password ---
out="$(DEMO_NO_OPEN=1 OPEN_BROWSER=1 should_open_browser)"
assert_eq "$out" "0" "--no-open suppresses the browser"
out="$(DEMO_NO_OPEN=0 OPEN_BROWSER=1 should_open_browser)"
assert_eq "$out" "1" "default opens the browser"
out="$(DEMO_NO_OPEN=0 OPEN_BROWSER=0 should_open_browser)"
assert_eq "$out" "0" "OPEN_BROWSER=0 suppresses the browser"

# env forms survive the tmux wrapper (behavior test with the tmux stub)
tbin2="$(mktemp -d)"
tlog2="${tbin2}/tmux.log"
cat >"${tbin2}/tmux" <<EOF
#!/bin/bash
printf '%s\n' "\$*" >> "${tlog2}"
exit 0
EOF
chmod +x "${tbin2}/tmux"
# Cross-model review regression: variables beyond any allowlist (SOURCE,
# NAMESPACE, CATALOG_IMG, DEMO_SMOKE, image overrides) must reach the inner
# run — the runner serializes the whole exported environment.
env -u KUBE_CONTEXT PATH="${tbin2}:$PATH" REGISTRY_TAG_FIXTURE="$DEFAULT_TAG_FIXTURE" \
  SOURCE=manual NAMESPACE=crosscheck-ns CR_NAME=crosscheck-cr CATALOG_IMG=quay.io/x/catalog:v9.9.9 \
  DEMO_SMOKE=1 DEMO_KOKU_IMAGE=quay.io/me/koku-build PREREQS_ONLY=1 \
  ./scripts/demo-preprod.sh >/dev/null 2>&1 || true
env2_cmd="$(grep 'send-keys' "$tlog2" | grep demo-preprod-runner | tail -1 || true)"
runner2="$(printf '%s\n' "$env2_cmd" | grep -oE '/[^ ]*demo-preprod-runner[^ ]*' | head -1 || true)"
if [[ -z "$runner2" || ! -f "$runner2" ]]; then
  echo "FAIL: cannot locate the runner file from: $env2_cmd" >&2
  fail=1
else
  env2_body="$(cat "$runner2")"
  assert_contains "$env2_body" 'SOURCE="manual"' "runner carries SOURCE"
  assert_contains "$env2_body" 'NAMESPACE="crosscheck-ns"' "runner carries NAMESPACE"
  assert_contains "$env2_body" 'CR_NAME="crosscheck-cr"' "runner carries CR_NAME"
  assert_contains "$env2_body" 'CATALOG_IMG="quay.io/x/catalog:v9.9.9"' "runner carries CATALOG_IMG (digest pin preserved)"
  assert_contains "$env2_body" 'DEMO_SMOKE="1"' "runner carries DEMO_SMOKE"
  assert_contains "$env2_body" 'DEMO_KOKU_IMAGE="quay.io/me/koku-build"' "runner carries image overrides"
  assert_contains "$env2_body" 'PREREQS_ONLY="1"' "runner carries the PREREQS_ONLY env form"
fi
rm -rf "$tbin2" "$runner2"

# ungated fixture aborts the install outright
ungated="$(env -u KUBE_CONTEXT -u DEMO_ALLOW_FIXTURES REGISTRY_TAG_FIXTURE="$DEFAULT_TAG_FIXTURE" \
  ./scripts/demo-preprod.sh --dry-run 2>&1)" && ungated_rc=0 || ungated_rc=$?
assert_eq "$ungated_rc" "1" "ungated fixture aborts"
assert_contains "$ungated" "aborting" "ungated fixture names the abort"

# CATALOG_IMG validation + truthful CATALOG_VERSION for explicit overrides
bad_img="$(env -u KUBE_CONTEXT CATALOG_IMG='bad"img' ./scripts/demo-preprod.sh --dry-run 2>&1)" && bi_rc=0 || bi_rc=$?
assert_eq "$bi_rc" "2" "CATALOG_IMG with a quote is rejected"
img_plan="$(env -u KUBE_CONTEXT CATALOG_IMG=quay.io/example/catalog:v9.9.9 ./scripts/demo-preprod.sh --dry-run 2>&1)"
assert_contains "$img_plan" "version:     v9.9.9" "explicit CATALOG_IMG version shows the tag, not a digest fragment"

# --- cross-model review: cr-file reconciliation, channel validation, repo normalization ---
badcr="$(mktemp)"
sed 's/  namespace: cost-byoi$/  namespace: elsewhere-ns/' \
  "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" >"$badcr"
cr_mismatch="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --cr-file "$badcr" 2>&1)" && cm_rc=0 || cm_rc=$?
assert_eq "$cm_rc" "2" "cr-file with mismatched namespace is rejected before anything runs"
assert_contains "$cr_mismatch" "elsewhere-ns" "mismatch error names the CR's namespace"
rm -f "$badcr"

bad_ch="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --channel $'beta\nevil: x' 2>&1)" && ch_rc=0 || ch_rc=$?
assert_eq "$ch_rc" "2" "multiline channel rejected"
assert_contains "$bad_ch" "CHANNEL" "channel error names the variable"

repo_norm="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --catalog-repo project-koku 2>&1)"
assert_contains "$repo_norm" "catalog:     quay.io/project-koku/koku-service-operator-catalog:" "bare catalog repo normalizes to quay.io"

# --- #25: OAuth mirror is required when the secret is absent OR stale ---
obin="$(mktemp -d)"
cat >"${obin}/oc-secret" <<'EOF'
#!/bin/bash
if [[ "$3" == "get" && "$4" == "secret" ]]; then exit 0; fi
exit 1
EOF
cat >"${obin}/oc-nosecret" <<'EOF'
#!/bin/bash
if [[ "$3" == "get" && "$4" == "secret" ]]; then echo "Error from server (NotFound)" >&2; exit 1; fi
exit 1
EOF
chmod +x "${obin}/oc-secret" "${obin}/oc-nosecret"
# Return 0 = mirror required. Secret exists + Keycloak skipped -> NOT required.
oauth_mirror_needed "${obin}/oc-secret" ns cr 1 && om=0 || om=$?
assert_eq "$om" "1" "existing secret with skipped Keycloak: no re-mirror"
# Secret exists + Keycloak being (re)provisioned -> required (stale client secret)
oauth_mirror_needed "${obin}/oc-secret" ns cr 0 && om=0 || om=$?
assert_eq "$om" "0" "existing secret with fresh Keycloak: re-mirror (stale client secret)"
# Secret absent -> always required
oauth_mirror_needed "${obin}/oc-nosecret" ns cr 1 && om=0 || om=$?
assert_eq "$om" "0" "absent secret with skipped Keycloak: mirror"
oauth_mirror_needed "${obin}/oc-nosecret" ns cr 0 && om=0 || om=$?
assert_eq "$om" "0" "absent secret with fresh Keycloak: mirror"
rm -rf "$obin"

# --- #25: registry client parsing against recorded API responses ---
RC_TD="${ROOT}/scripts/testdata/registry"
rc_py() {
  python3 - "$@" <<'PYRC'
import sys
sys.path.insert(0, sys.argv[1])
import registry_client as rc
print(eval(sys.argv[2]))
PYRC
}
# quay tag pages: names + pagination flag
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.parse_tag_page(open('${RC_TD}/quay-tag-page-1.json').read())")"
assert_contains "$rc_out" "'main'" "recorded quay page 1 parses tag names"
assert_contains "$rc_out" "True" "recorded quay page 1 reports has_additional (pagination continues)"
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.parse_tag_page(open('${RC_TD}/quay-tag-page-2.json').read())")"
assert_contains "$rc_out" "True" "recorded quay page 2 continues pagination"
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.parse_tag_page(open('${RC_TD}/quay-tag-digest-v0.0.1.json').read())")"
assert_contains "$rc_out" "False" "recorded filtered query ends pagination"
# quay digest query
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.parse_tag_digest(open('${RC_TD}/quay-tag-digest-v0.0.1.json').read(), 'v0.0.1')")"
assert_contains "$rc_out" "sha256:439e1d9d18c58496a2e85d56a3892657b2347b947e15643acc885dcd7cf3efb9" "recorded digest query parses manifest_digest"
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.parse_tag_digest(open('${RC_TD}/quay-tag-digest-v0.0.1.json').read(), 'no-such-tag')")"
assert_eq "$rc_out" "" "unknown tag yields an empty digest"
# image ref splitting: docker.io redirect, tag+digest refs, bare repos
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.split_image_ref('docker.io/library/postgres:16')")"
assert_contains "$rc_out" "'registry-1.docker.io', 'library/postgres', '16'" "docker.io refs address registry-1"
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.split_image_ref('docker.io/pgsty/silo:latest@sha256:abc')")"
assert_contains "$rc_out" "'registry-1.docker.io', 'pgsty/silo', 'sha256:abc'" "tag+digest refs split to the digest"
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.split_image_ref('quay.io/project-koku/koku-onprem')")"
assert_contains "$rc_out" "'quay.io', 'project-koku/koku-onprem', 'latest'" "bare refs default to latest"
# token URL from the docker.io challenge (no scope in the header -> constructed)
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.token_url_from_challenge(open('${RC_TD}/docker-io-challenge.txt').read().strip(), 'library/postgres')")"
assert_contains "$rc_out" "https://auth.docker.io/token?service=registry.docker.io" "challenge realm and service parsed"
assert_contains "$rc_out" "scope=repository:library/postgres:pull" "pull scope constructed when the challenge omits it"
# manifest list architectures (real postgres:16 index)
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.architectures_from_manifests(__import__('json').load(open('${RC_TD}/docker-io-manifest-list-postgres16.json'))['manifests'])")"
assert_contains "$rc_out" "'amd64'" "postgres:16 manifest list yields amd64"
assert_contains "$rc_out" "'arm64'" "postgres:16 manifest list yields arm64"
assert_not_contains "$rc_out" "'unknown'" "no unknown architectures from the recorded index"
# config blob architecture
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.architecture_from_config(open('${RC_TD}/docker-io-config-postgres16-amd64.json').read())")"
assert_eq "$rc_out" "amd64" "config blob yields the architecture"
unset RC_TD

# --- CodeRabbit round (fork #42): registry client and digest pinning ---
# split_image_ref must preserve single-component repositories on custom
# registries (rpartition returns the whole string as the tail when no
# separator exists — these used to yield an EMPTY repository).
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.split_image_ref('registry.example:5000/operator@sha256:abc')")"
assert_contains "$rc_out" "'registry.example:5000', 'operator', 'sha256:abc'" "single-component repo with digest preserved"
rc_out="$(rc_py "${ROOT}/scripts/lib" "rc.split_image_ref('registry.example:5000/operator')")"
assert_contains "$rc_out" "'registry.example:5000', 'operator', 'latest'" "untagged single-component repo preserved"

# A digest lookup that comes back empty must warn about the moving tag, not
# silently install unpinned (every other fallback warns; the PR promises pins).
fx42="$(mktemp)"
printf 'main\nv0.0.1\n' >"$fx42"
out42="$(REGISTRY_TAG_FIXTURE="$fx42" resolve_catalog_version project-koku/koku-service-operator-catalog v0.0.1)"
assert_eq "$out42" "v0.0.1" "digest-less fixture still resolves the bare tag"
warn42="$(REGISTRY_TAG_FIXTURE="$fx42" resolve_catalog_version project-koku/koku-service-operator-catalog v0.0.1 2>&1 >/dev/null)"
assert_contains "$warn42" "could not resolve the manifest digest" "missing digest warns about the moving tag"
assert_contains "$warn42" "moving tag" "warning names the consequence"
rm -f "$fx42"

# --- --context flag: sets KUBE_CONTEXT, wins over env files ---
ctx_plan="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --context my-cluster 2>&1)"
assert_contains "$ctx_plan" "context:     my-cluster" "--context selects the kube context"
help_out2="$(./scripts/demo-preprod.sh --help 2>&1)"
assert_contains "$help_out2" "--context <name>" "help documents --context"
assert_contains "$help_out2" "oc config get-contexts lists them" "help says how to discover context names"
assert_contains "$help_out2" "Common examples:" "help has an examples section"
assert_contains "$help_out2" "--context my-context   # kubeconfig context name — oc config get-contexts lists yours" "example 1: full-cluster evaluation with an unambiguous context placeholder"
assert_contains "$help_out2" "./scripts/demo-preprod.sh --context crc --single-node --source local" "example 2: CRC developer command"
assert_contains "$help_out2" "leave clean: --uninstall" "example 2 mentions the teardown follow-ups"

# --- --flag=value form works for every value-taking flag ---
eq_plan="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --source=local --context=ctx9 --channel=stable 2>&1)"
assert_contains "$eq_plan" "source:      local" "--source=local (equals form) parses"
assert_contains "$eq_plan" "context:     ctx9" "--context=ctx9 (equals form) parses"
eq_ver="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --source=registry --version=v0.0.1 --context=ctx9 2>&1)"
assert_contains "$eq_ver" "version:     v0.0.1" "--version=v0.0.1 (equals form) parses"
eq_sp="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --source local --context ctx9 2>&1)"
assert_eq "$eq_sp" "$eq_plan" "equals and space forms are equivalent"

# --- tenant bootstrap + API smoke check (Settings is broken until the demo
# tenant exists: data-retention 503s, currency dropdown empty) ---
tb="$(mktemp -d)"
cat >"${tb}/oc" <<EOF
#!/bin/bash
# Record the invocation; stdin (the bootstrap snippet) is saved to a file so
# the assertions can inspect exactly what was piped into manage.py shell.
echo "ARGS: \$*" >"${tb}/args.txt"
cat >"${tb}/stdin.txt"
echo "BOOTSTRAP OK schema=org1234567 currencies=23"
EOF
chmod +x "${tb}/oc"
bt_out="$(bootstrap_tenant "${tb}/oc" cost-byoi cost-management 1234567 7890123)" && bt_rc=0 || bt_rc=$?
assert_eq "$bt_rc" "0" "bootstrap_tenant succeeds when the pod reports BOOTSTRAP OK"
assert_contains "$bt_out" "BOOTSTRAP OK schema=org1234567 currencies=23" "bootstrap_tenant surfaces the summary line"
bt_args="$(cat "${tb}/args.txt")"
bt_stdin="$(cat "${tb}/stdin.txt")"
assert_contains "$bt_args" "exec -i -n cost-byoi deploy/cost-management-koku-api" "bootstrap_tenant execs into the koku-api deployment with stdin"
assert_contains "$bt_args" "cd /opt/koku/koku && python manage.py shell" "bootstrap_tenant runs manage.py shell in the pod"
# The snippet piped on stdin must be the idempotent provisioning.
assert_contains "$bt_stdin" 'IdentityHeaderMiddleware.create_customer(ACCOUNT, ORG_ID, "POST")' "snippet provisions the Customer row"
assert_contains "$bt_stdin" 'Tenant.objects.get_or_create(schema_name=schema)' "snippet is idempotent (get_or_create Tenant)"
assert_contains "$bt_stdin" "tenant.create_schema()" "snippet creates the schema when missing"
assert_contains "$bt_stdin" 'ORG_ID = "1234567"' "snippet carries the configured org_id"
assert_contains "$bt_stdin" 'ACCOUNT = "7890123"' "snippet carries the configured account number"

# Non-alphanumeric identity values are rejected before reaching the pod.
bt_bad="$(bootstrap_tenant "${tb}/oc" cost-byoi cost-management '12"; DROP' 7890123 2>&1)" && bb_rc=0 || bb_rc=$?
assert_eq "$bb_rc" "1" "bootstrap_tenant rejects non-alphanumeric org_id"
assert_contains "$bt_bad" "alphanumeric" "rejection message names the constraint"

# A failing pod (no BOOTSTRAP OK marker) fails the bootstrap with the log.
cat >"${tb}/oc-fail" <<'EOF'
#!/bin/bash
cat >/dev/null
echo "Traceback (most recent call last):" >&2
echo "psycopg2.errors.UndefinedTable" >&2
exit 1
EOF
chmod +x "${tb}/oc-fail"
bt_fail="$(bootstrap_tenant "${tb}/oc-fail" cost-byoi cost-management 1234567 7890123 2>&1)" && bf_rc=0 || bf_rc=$?
assert_eq "$bf_rc" "1" "bootstrap_tenant fails when the pod command fails"
assert_contains "$bt_fail" "UndefinedTable" "bootstrap_tenant surfaces the pod log on failure"
assert_contains "$bt_fail" "tenant bootstrap failed" "bootstrap failure names the step"

# Smoke check: two stubbed curl responses decide pass/fail. Bodies live in
# files so the stub heredoc never has to quote JSON.
smoke_oc() {
  printf '%s' "$1" >"${tb}/retention.json"
  printf '%s' "$2" >"${tb}/currency.json"
  cat >"${tb}/oc-smoke" <<EOF
#!/bin/bash
if [[ "\$*" == *data-retention* ]]; then
  cat "${tb}/retention.json"
else
  cat "${tb}/currency.json"
fi
EOF
  chmod +x "${tb}/oc-smoke"
}
smoke_oc '{"data_retention_months":4,"env_override":false}' '{"meta":{"count":23},"data":[]}'
sm_out="$(smoke_tenant_api "${tb}/oc-smoke" cost-byoi cost-management 1234567 7890123)" && sm_rc=0 || sm_rc=$?
assert_eq "$sm_rc" "0" "smoke_tenant_api passes on healthy tenant endpoints"
assert_contains "$sm_out" "data-retention     PASS" "data-retention row passes"
assert_contains "$sm_out" "currency list      PASS" "currency row passes"
assert_contains "$sm_out" "23 enabled" "currency row shows the enabled count"

smoke_oc '{"detail": "Service Unavailable"}' '{"meta":{"count":23},"data":[]}'
sm_out="$(smoke_tenant_api "${tb}/oc-smoke" cost-byoi cost-management 1234567 7890123 2>&1)" && sm_rc=0 || sm_rc=$?
assert_eq "$sm_rc" "1" "smoke_tenant_api fails on data-retention error body"
assert_contains "$sm_out" "data-retention     FAIL" "data-retention row fails"

smoke_oc '{"data_retention_months":4}' '{"meta":{"count":0},"data":[]}'
sm_out="$(smoke_tenant_api "${tb}/oc-smoke" cost-byoi cost-management 1234567 7890123 2>&1)" && sm_rc=0 || sm_rc=$?
assert_eq "$sm_rc" "1" "smoke_tenant_api fails on empty currency list"
assert_contains "$sm_out" "currency list      FAIL" "currency row fails on count 0"

rm -rf "$tb"

# Wiring (cluster-only path, documented source grep per test policy): the
# install flow must call the bootstrap and the smoke check after CMSC
# verification, and the plan must announce the step.
demo_src="$(cat "${ROOT}/scripts/demo-preprod.sh")"
assert_contains "$demo_src" 'bootstrap_tenant "$KUBECTL" "$NAMESPACE" "$CR_NAME" "$DEMO_ORG_ID" "$DEMO_ACCOUNT_NUMBER"' "install flow calls bootstrap_tenant"
assert_contains "$demo_src" 'smoke_tenant_api "$KUBECTL" "$NAMESPACE" "$CR_NAME" "$DEMO_ORG_ID" "$DEMO_ACCOUNT_NUMBER"' "install flow calls smoke_tenant_api"
assert_contains "$demo_src" 'Bootstrap demo tenant' "step header present"
# --watch (the manual-source completion path) must bootstrap too — otherwise
# --source=manual reproduces the broken-Settings state (#223; CodeRabbit).
watch_block="$(sed -n '/DEMO_WATCH" == "1"/,/start_watch_tmux/p' "${ROOT}/scripts/demo-preprod.sh")"
assert_contains "$watch_block" 'if [[ "$DEMO_BOOTSTRAP_TENANT" == "1" ]]' "--watch bootstraps only behind the explicit --bootstrap-tenant flag (review: watch stays read-only)"
assert_contains "$watch_block" 'bootstrap_tenant "$KUBECTL"' "--watch --bootstrap-tenant provisions the tenant (manual source path)"
assert_contains "$watch_block" 'smoke_tenant_api "$KUBECTL"' "--watch --bootstrap-tenant smoke-checks the tenant endpoints"
plan_out="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run 2>&1)"
assert_contains "$plan_out" "Bootstrap demo tenant" "dry-run plan lists the tenant step"
local_plan="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --source local 2>&1)"
assert_contains "$local_plan" "[9/9] open the UI Route" "local plan renumbers to 9 steps"
env_help="$(./scripts/demo-preprod.sh --help-env 2>&1)"
assert_contains "$env_help" "DEMO_ORG_ID" "--help-env documents DEMO_ORG_ID"
assert_contains "$env_help" "DEMO_ACCOUNT_NUMBER" "--help-env documents DEMO_ACCOUNT_NUMBER"

# --- CodeRabbit round (fork #42): truthful plans and env-mapping exceptions ---
plan_po2="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --prereqs-only 2>&1)"
assert_contains "$plan_po2" "stopping after the prerequisites" "prereqs-only plan states it stops"
assert_not_contains "$plan_po2" "Operator install (registry via OLM" "prereqs-only plan omits the operator steps it never runs"
plan_sp2="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --skip-prereqs 2>&1)"
assert_contains "$plan_sp2" "BYOI is skipped (--skip-prereqs)" "skip-prereqs marks the BYOI step as skipped"
env_help42="$(./scripts/demo-preprod.sh --help-env 2>&1)"
assert_contains "$env_help42" "--no-tmux → DEMO_NO_TMUX" "--help-env names the no-tmux exception"
assert_contains "$env_help42" "--cr-file → USER_CR_FILE" "--help-env names the cr-file exception"
arm64_42="$(cat "${ROOT}/scripts/demo-preprod.arm64.env")"
assert_not_contains "$arm64_42" "--profile=single-node" "arm64 template documents the current flag name"

# Teardown through the CLI, with an offline kubeconfig and a client boundary.
teardown_fixture="$(mktemp -d)"
cat >"$teardown_fixture/original" <<'EOF'
caller-context
EOF
cat >"$teardown_fixture/client" <<'EOF'
#!/usr/bin/env bash
set -eu
printf '%s: %s\n' "$(cat "$KUBECONFIG")" "$*" >>"$DEMO_TEST_CALLS"
case "$*" in
  '--context demo-cluster config view --raw --flatten --minify')
    [[ "$DEMO_TEST_CASE" != snapshot-failure ]] || exit 1
    echo demo-cluster
    ;;
  'config current-context') cat "$KUBECONFIG" ;;
  'whoami --show-server') echo https://demo-cluster.invalid ;;
  'auth can-i create catalogsources '*) exit 1 ;;
  'api-resources '*)
    case "$DEMO_TEST_CASE" in
      absent-api) ;;
      uninstall|uninstall-foreign-kafka)
        echo costmanagementserviceconfigs.service.costmanagement.openshift.io
        echo keycloakrealmimports.k8s.keycloak.org
        echo keycloaks.k8s.keycloak.org ;;
      *) echo costmanagementserviceconfigs.service.costmanagement.openshift.io ;;
    esac ;;
  'get ingress.config.openshift.io '*) echo apps.demo-cluster.invalid ;;
  'get nodes '*) echo amd64 ;;
  *' get secret '*) exit 1 ;;
  *' get deploy postgresql') exit 1 ;;
  *'get deploy minio '*) echo deployment.apps/minio ;;
  'apply -f -') cat >/dev/null ;;
  *' wait --for=condition=complete job/minio-clear '*) exit 1 ;;
  'get costmanagementserviceconfigs.service.costmanagement.openshift.io -A -o json')
    case "$DEMO_TEST_CASE" in
      other-cmsc) echo '{"items":[{"metadata":{"namespace":"cost-byoi","name":"other"}}]}' ;;
      cmsc-still-present|cmsc-get-forbidden) echo '{"items":[{"metadata":{"namespace":"cost-byoi","name":"cost-management"}}]}' ;;
      forbidden) exit 1 ;;
      malformed) echo '{"items":null}' ;;
      uninstall|uninstall-foreign-kafka|reset-unowned-*) echo '{"items":[{"metadata":{"namespace":"cost-byoi","name":"cost-management"}}]}' ;;
      *) echo '{"items":[]}' ;;
    esac ;;
  *' get costmanagementserviceconfigs.service.costmanagement.openshift.io cost-management --ignore-not-found -o name')
    case "$DEMO_TEST_CASE" in
      cmsc-still-present) echo costmanagementserviceconfig.service.costmanagement.openshift.io/cost-management ;;
      cmsc-get-forbidden) exit 1 ;;
    esac ;;
  'get namespace kafka '*)
    # Legacy Kafka namespace from an older demo: owned unless the case says not.
    if [[ "$*" == *jsonpath* ]]; then
      [[ "$DEMO_TEST_CASE" == uninstall-foreign-kafka ]] || echo 'cost-byoi/cost-management'
    elif [[ "$DEMO_TEST_CASE" == uninstall-foreign-kafka ]]; then
      echo '{"metadata":{"name":"kafka"}}'
    else
      echo '{"metadata":{"name":"kafka","annotations":{"service.costmanagement.openshift.io/demo-owner":"cost-byoi/cost-management"}}}'
    fi ;;
  'get namespace '*)
    if [[ "$DEMO_TEST_CASE" == uninstall || "$DEMO_TEST_CASE" == uninstall-foreign-kafka || "$DEMO_TEST_CASE" == foreign-namespace || "$DEMO_TEST_CASE" == minio-wipe-failure || "$DEMO_TEST_CASE" == reset-unowned-* ]]; then
      ns="$3"
      if [[ "$DEMO_TEST_CASE" == "reset-unowned-${ns}" || ( "$DEMO_TEST_CASE" == foreign-namespace && "$ns" == cost-byoi-infra ) ]]; then
        printf '{"metadata":{"name":"%s"}}\n' "$ns"
      else
        printf '{"metadata":{"name":"%s","annotations":{"service.costmanagement.openshift.io/demo-owner":"cost-byoi/cost-management"}}}\n' "$ns"
      fi
    fi ;;
esac
EOF
chmod +x "$teardown_fixture/client"
for fixture_case in other-cmsc forbidden malformed foreign-namespace snapshot-failure absent-api cmsc-still-present cmsc-get-forbidden uninstall uninstall-foreign-kafka; do
  : >"$teardown_fixture/calls"
  uut_output="$(KUBECONFIG="$teardown_fixture/original" KUBECTL="$teardown_fixture/client" \
    DEMO_TEST_CALLS="$teardown_fixture/calls" DEMO_TEST_CASE="$fixture_case" \
    RHBK_SCRIPT="$teardown_fixture/nonexistent" \
    ./scripts/demo-preprod.sh --no-tmux --context demo-cluster --uninstall 2>&1)" && uut_rc=0 || uut_rc=$?
  uut_calls="$(cat "$teardown_fixture/calls")"
  assert_eq "$(cat "$teardown_fixture/original")" "caller-context" "uninstall preserves caller kubeconfig"
  assert_not_contains "$uut_calls" 'config use-context' "uninstall never switches shared current-context"
  if [[ "$fixture_case" == uninstall ]]; then
    assert_eq "$uut_rc" "0" "uninstall succeeds without install permissions or provisioner ($uut_output)"
    assert_contains "$uut_calls" 'demo-cluster: delete namespace cost-byoi' "uninstall deletes the owned app namespace on the selected cluster"
    assert_contains "$uut_calls" 'demo-cluster: delete namespace kafka' "uninstall deletes the Kafka namespace an older demo left behind"
    assert_contains "$uut_output" "created by an older demo for Kafka" "uninstall says why it removes the legacy namespace"
    assert_not_contains "$uut_calls" 'delete crd' "uninstall keeps cluster-scoped CRDs"
    assert_not_contains "$uut_calls" 'delete subscription amq-streams' "uninstall keeps the shared AMQ Streams operator"
    assert_not_contains "$uut_calls" 'delete catalogsource' "uninstall keeps shared catalogs"
    assert_contains "$uut_calls" 'delete keycloakrealmimports.k8s.keycloak.org kubernetes-realm --ignore-not-found --wait=true --timeout=180s' "uninstall deletes and waits for the realm import"
    assert_contains "$uut_calls" 'delete keycloaks.k8s.keycloak.org keycloak --ignore-not-found --wait=true --timeout=180s' "uninstall deletes and waits for the Keycloak instance"
    keycloak_delete_order="$(printf '%s\n' "$uut_calls" | awk '/delete keycloakrealmimports.k8s.keycloak.org kubernetes-realm/ { realm_import = NR } /delete keycloaks.k8s.keycloak.org keycloak/ { keycloak = NR } /delete namespace keycloak/ { namespace = NR } END { if (realm_import > 0 && keycloak > realm_import && namespace > keycloak) print "ordered"; else print "wrong" }')"
    assert_eq "$keycloak_delete_order" "ordered" "Keycloak CRs are gone before deleting the operator namespace"
    first_delete="$(printf '%s\n' "$uut_calls" | awk '/ delete / { print; exit }')"
    assert_contains "$first_delete" 'delete costmanagementserviceconfigs.service.costmanagement.openshift.io cost-management' "CMSC finalizer runs before namespace removal"
  elif [[ "$fixture_case" == uninstall-foreign-kafka ]]; then
    assert_eq "$uut_rc" "0" "a kafka namespace the demo does not own does not block uninstall ($uut_output)"
    assert_not_contains "$uut_calls" 'delete namespace kafka' "uninstall leaves a kafka namespace it does not own"
    assert_contains "$uut_calls" 'demo-cluster: delete namespace cost-byoi' "uninstall still removes the owned namespaces"
  elif [[ "$fixture_case" == absent-api ]]; then
    assert_eq "$uut_rc" "0" "already removed CMSC API allows uninstall"
    assert_not_contains "$uut_calls" 'get costmanagementserviceconfigs.' "no CMSC list when the API is absent"
  elif [[ "$fixture_case" == cmsc-still-present || "$fixture_case" == cmsc-get-forbidden ]]; then
    assert_eq "$uut_rc" "1" "$fixture_case stops teardown after CMSC delete ($uut_output)"
    assert_contains "$uut_calls" 'delete costmanagementserviceconfigs.service.costmanagement.openshift.io cost-management' "CMSC deletion was requested"
    assert_not_contains "$uut_calls" 'delete namespace' "namespace deletion waits for confirmed CMSC absence"
  else
    assert_eq "$uut_rc" "1" "$fixture_case refuses teardown ($uut_output)"
    delete_calls="$(printf '%s\n' "$uut_calls" | awk '{ for (i = 2; i <= NF; i++) if ($i == "delete") print }')"
    assert_eq "$delete_calls" "" "$fixture_case prevents every delete, including namespaced deletes"
  fi
done

# Reset must prove ownership of every retained infrastructure namespace before
# it deletes the CMSC or wipes any data there.
for fixture_case in reset-unowned-cost-byoi-infra reset-unowned-keycloak; do
  : >"$teardown_fixture/calls"
  uut_output="$(KUBECONFIG="$teardown_fixture/original" KUBECTL="$teardown_fixture/client" \
    DEMO_TEST_CALLS="$teardown_fixture/calls" DEMO_TEST_CASE="$fixture_case" SOURCE=local ARCH_CHECK=0 \
    ./scripts/demo-preprod.sh --no-tmux --context demo-cluster --reset 2>&1)" && uut_rc=0 || uut_rc=$?
  uut_calls="$(cat "$teardown_fixture/calls")"
  assert_eq "$uut_rc" "1" "$fixture_case refuses reset ($uut_output)"
  assert_contains "$uut_output" "not owned by demo cost-byoi/cost-management" "$fixture_case reports ownership failure"
  delete_calls="$(printf '%s\n' "$uut_calls" | awk '{ for (i = 2; i <= NF; i++) if ($i == "delete") print }')"
  assert_eq "$delete_calls" "" "$fixture_case prevents CMSC and infrastructure deletes"
  assert_not_contains "$uut_calls" 'apply -f -' "$fixture_case prevents the MinIO wipe Job"
  assert_not_contains "$uut_calls" 'FLUSHALL' "$fixture_case prevents the Valkey flush"
done

: >"$teardown_fixture/calls"
uut_output="$(KUBECONFIG="$teardown_fixture/original" KUBECTL="$teardown_fixture/client" \
  DEMO_TEST_CALLS="$teardown_fixture/calls" DEMO_TEST_CASE=minio-wipe-failure SOURCE=local ARCH_CHECK=0 \
  ./scripts/demo-preprod.sh --no-tmux --context demo-cluster --reset 2>&1)" && uut_rc=0 || uut_rc=$?
assert_eq "$uut_rc" "1" "MinIO wipe failure fails reset ($uut_output)"
assert_contains "$uut_output" "minio-clear job did not complete" "reset reaches the MinIO wipe"
assert_not_contains "$(cat "$teardown_fixture/calls")" 'delete namespace cost-byoi' "failed wipe keeps app namespace and credentials"
rm -rf "$teardown_fixture"

# --- --reset / --uninstall teardown helpers (fork #37/#38) ---
td="$(mktemp -d)"
rec_oc() {
  cat >"${td}/oc" <<EOF
#!/bin/bash
echo "ARGS: \$*" >>"${td}/oc-args.log"
if [[ "\$*" == *'get deploy minio'* ]]; then echo deployment.apps/minio; exit 0; fi
if [[ -t 0 ]]; then :; else cat >>"${td}/oc-stdin.log"; echo >>"${td}/oc-stdin.log"; fi
exit 0
EOF
  chmod +x "${td}/oc"
  : >"${td}/oc-args.log"
  : >"${td}/oc-stdin.log"
}

# recreate_demo_databases: DROP + CREATE with owners; password via stdin
cat >"${td}/oc-db" <<EOF
#!/bin/bash
echo "ARGS: \$*" >>"${td}/oc-args.log"
case "\$*" in
  *postgres-user*) printf 'postgres' | base64 ;;
  *koku-user*) printf 'koku_user' | base64 ;;
  *rbac-user*) printf 'rbac_user' | base64 ;;
  *postgres-password*) printf 'pgpass123' | base64 ;;
  *part-of*) printf 'koku-service-operator-byoi' ;;
  exec*) cat >>"${td}/oc-stdin.log"; echo >>"${td}/oc-stdin.log" ;;
esac
exit 0
EOF
chmod +x "${td}/oc-db"
: >"${td}/oc-args.log"; : >"${td}/oc-stdin.log"
db_out="$(recreate_demo_databases "${td}/oc-db" cost-byoi cost-byoi-infra)" && db_rc=0 || db_rc=$?
assert_eq "$db_rc" "0" "recreate_demo_databases succeeds with credentials present"
db_args="$(cat "${td}/oc-args.log")"
db_stdin="$(cat "${td}/oc-stdin.log")"
assert_contains "$db_args" "get secret byoi-db-credentials -n cost-byoi " "credentials read from the app namespace"
assert_contains "$db_args" "exec -i -n cost-byoi-infra deploy/postgresql" "database wipe execs into infra postgres with stdin"
assert_not_contains "$db_args" "pgpass123" "postgres password never appears in oc argv"
assert_contains "$db_stdin" "DROP DATABASE IF EXISTS costonprem_koku WITH (FORCE)" "koku DB dropped with FORCE"
assert_contains "$db_stdin" "CREATE DATABASE costonprem_rbac OWNER rbac_user" "rbac DB recreated with owner"
assert_contains "$db_stdin" "DROP DATABASE IF EXISTS costonprem_ros WITH (FORCE)" "legacy ros DB removed"
assert_contains "$db_stdin" "CREATE EXTENSION IF NOT EXISTS pg_stat_statements" "pg_stat_statements extension restored (migration needs it)"
assert_contains "$db_stdin" "pgpass123" "password travels via stdin"

# missing secret + no demo-owned postgres → skip, not fail
rec_oc
db_skip="$(recreate_demo_databases "${td}/oc" cost-byoi cost-byoi-infra)" && db_skip_rc=0 || db_skip_rc=$?
assert_eq "$db_skip_rc" "0" "missing db secret skips cleanly"
assert_contains "$db_skip" "skipping database wipe" "skip message names what was skipped"

# missing secret + demo-owned postgres running → strict failure (fork #40):
# a claimed-successful reset with stale databases is worse than an error.
cat >"${td}/oc-strict" <<EOF
#!/bin/bash
echo "ARGS: \$*" >>"${td}/oc-args.log"
case "\$*" in
  *byoi-db-credentials*) : ;;
  *get\ deploy\ postgresql*-o\ jsonpath*) printf 'koku-service-operator-byoi' ;;
  *deploy\ postgresql*) exit 0 ;;
  *) exit 0 ;;
esac
exit 0
EOF
chmod +x "${td}/oc-strict"
: >"${td}/oc-args.log"
db_strict="$(recreate_demo_databases "${td}/oc-strict" cost-byoi cost-byoi-infra 2>&1)" && db_strict_rc=0 || db_strict_rc=$?
assert_eq "$db_strict_rc" "1" "demo-owned postgres without credentials fails the reset"
assert_contains "$db_strict" "demo postgres is running in cost-byoi-infra but byoi-db-credentials is absent from cost-byoi" "error names both namespaces"
assert_contains "$db_strict" "Recovery: re-run the installer" "error states the recovery path"
assert_contains "$db_strict" "--uninstall" "error mentions the uninstall alternative"
assert_not_contains "$db_strict" "skipping database wipe" "no skip message on the strict path"

# missing secret + FOREIGN postgres (no part-of label) → still skips
cat >"${td}/oc-foreign" <<EOF
#!/bin/bash
case "\$*" in
  *byoi-db-credentials*) : ;;
  *get\ deploy\ postgresql*-o\ jsonpath*) printf 'some-other-owner' ;;
  *deploy\ postgresql*) exit 0 ;;
  *) exit 0 ;;
esac
exit 0
EOF
chmod +x "${td}/oc-foreign"
db_foreign="$(recreate_demo_databases "${td}/oc-foreign" cost-byoi custom-infra)" && db_foreign_rc=0 || db_foreign_rc=$?
assert_eq "$db_foreign_rc" "0" "foreign postgres without credentials still skips (scope guard)"
assert_contains "$db_foreign" "skipping database wipe" "foreign infra gets the skip message"

# legacy_demo_namespace_owned: only a namespace carrying our owner annotation
cat >"${td}/oc-legacy" <<'EOF'
#!/bin/bash
case "$3" in
  owned) echo 'cost-byoi/cost-management' ;;
  other) echo 'someone/else' ;;
  error) exit 1 ;;
esac
exit 0
EOF
chmod +x "${td}/oc-legacy"
legacy_demo_namespace_owned "${td}/oc-legacy" owned cost-byoi/cost-management && lg_rc=0 || lg_rc=$?
assert_eq "$lg_rc" "0" "legacy namespace with our owner annotation is ours"
legacy_demo_namespace_owned "${td}/oc-legacy" other cost-byoi/cost-management && lg_rc=0 || lg_rc=$?
assert_eq "$lg_rc" "1" "legacy namespace owned by someone else is not ours"
legacy_demo_namespace_owned "${td}/oc-legacy" missing cost-byoi/cost-management && lg_rc=0 || lg_rc=$?
assert_eq "$lg_rc" "1" "missing or unannotated legacy namespace is not ours"
legacy_demo_namespace_owned "${td}/oc-legacy" error cost-byoi/cost-management && lg_rc=0 || lg_rc=$?
assert_eq "$lg_rc" "1" "API error counts as not ours"

# flush_valkey: FLUSHALL via exec, password via stdin
: >"${td}/oc-args.log"; : >"${td}/oc-stdin.log"
cat >"${td}/oc-valkey" <<EOF
#!/bin/bash
echo "ARGS: \$*" >>"${td}/oc-args.log"
case "\$*" in
  *'get deploy valkey'*) echo deployment.apps/valkey ;;
  *redis-password*) printf 'vpass9' | base64 ;;
  exec*) cat >>"${td}/oc-stdin.log"; echo >>"${td}/oc-stdin.log"; echo OK ;;
esac
exit 0
EOF
chmod +x "${td}/oc-valkey"
flush_valkey "${td}/oc-valkey" cost-byoi-infra
vargs="$(cat "${td}/oc-args.log")"; vstdin="$(cat "${td}/oc-stdin.log")"
assert_contains "$vargs" "exec -i -n cost-byoi-infra deploy/valkey" "valkey flush execs with stdin"
assert_contains "$vargs" "FLUSHALL" "valkey FLUSHALL issued"
assert_contains "$vstdin" "vpass9" "valkey password travels via stdin"
assert_not_contains "$vargs" "vpass9" "valkey password never in argv"

# clear_minio: applies a Job that empties the buckets, waits, deletes it
rec_oc
clear_minio "${td}/oc" cost-byoi-infra
margs="$(cat "${td}/oc-args.log")"; mstdin="$(cat "${td}/oc-stdin.log")"
assert_contains "$margs" "apply -f -" "minio-clear Job applied via stdin"
assert_contains "$mstdin" "name: minio-clear" "Job named minio-clear"
assert_contains "$mstdin" "mc rb --force" "Job removes bucket contents"
assert_contains "$mstdin" "koku-upload-bucket" "Job covers the upload bucket"
assert_contains "$margs" "wait --for=condition=complete job/minio-clear" "Job completion is awaited"
assert_contains "$margs" "delete job minio-clear --ignore-not-found --cascade=foreground --timeout=60s" "Job deletion waits for dependent Pods before replacement and after completion"
minio_delete_count="$(printf '%s\n' "$margs" | awk 'index($0, "delete job minio-clear") { n++ } END { print n + 0 }')"
assert_eq "$minio_delete_count" "2" "MinIO cleanup foreground-deletes both the prior and completed Job"

# Run the generated Job payload with mc at the process boundary. A failed
# bucket removal must fail the Job even if bucket creation would succeed.
mkdir -p "${td}/minio-bin"
cat >"${td}/minio-bin/mc" <<'EOF'
#!/usr/bin/env bash
printf '%s\n' "$*" >>"$MINIO_TEST_CALLS"
if [[ "$1" == rb && "$FAIL_BUCKET_DELETE" == 1 ]]; then
  exit 1
fi
EOF
chmod +x "${td}/minio-bin/mc"
mjob="$(printf '%s\n' "$mstdin" | awk '/^            - \|/ { job=1; next } job && /^              / { sub(/^              /, ""); print }')"
for fail_bucket in 0 1; do
  : >"${td}/mc-calls"
  PATH="${td}/minio-bin:$PATH" MINIO_ROOT_USER=fixture MINIO_ROOT_PASSWORD=fixture \
    FAIL_BUCKET_DELETE="$fail_bucket" MINIO_TEST_CALLS="${td}/mc-calls" \
    bash -c "$mjob" >"${td}/mc-output" 2>&1 && job_rc=0 || job_rc=$?
  assert_eq "$job_rc" "$fail_bucket" "MinIO Job propagates bucket delete errors"
  if [[ "$fail_bucket" == 1 ]]; then
    assert_not_contains "$(cat "${td}/mc-output")" 'buckets cleared' "failed bucket deletion never reports success"
  else
    assert_contains "$(cat "${td}/mc-calls")" 'rb --force local/ros-data' "legacy ROS bucket is cleared during reset"
  fi
done

cat >"${td}/oc-valkeyfail" <<'EOF'
#!/usr/bin/env bash
case "$*" in
  *'get deploy valkey'*) echo deployment.apps/valkey ;;
  *redis-password*) printf fixture | base64 ;;
  exec*)
    if [[ "$VALKEY_TEST_ERROR" == "reply" ]]; then
      echo "NOAUTH Authentication required"
    else
      exit 1
    fi ;;
esac
EOF
chmod +x "${td}/oc-valkeyfail"
for valkey_error in exec reply; do
  VALKEY_TEST_ERROR="$valkey_error" flush_valkey "${td}/oc-valkeyfail" cost-byoi-infra >/dev/null 2>&1 && vf_rc=0 || vf_rc=$?
  assert_eq "$vf_rc" "1" "Valkey failure ($valkey_error) must fail reset"
done

# delete_keycloak_realm: token + DELETE via Admin API; secrets out of argv
kr="$(mktemp -d)"
cat >"${kr}/oc" <<EOF
#!/bin/bash
echo "\$*" >>"${kr}/oc.log"
case "\$*" in
  *keycloak-initial-admin*username*) printf 'kcadmin' | base64 ;;
  *keycloak-initial-admin*password*) printf 'kcpass77' | base64 ;;
  *route*keycloak*) echo 'keycloak.apps.demo.test' ;;
  *) : ;;
esac
exit 0
EOF
chmod +x "${kr}/oc"
cat >"${kr}/curl" <<EOF
#!/bin/bash
echo "CURL: \$*" >>"${kr}/curl.log"
if [[ "\$*" == *"/token"* ]]; then
  echo '{"access_token":"tok-abc"}'
else
  echo 204
fi
exit 0
EOF
chmod +x "${kr}/curl"
kr_out="$(PATH="${kr}:${PATH}" RHBK_INSECURE_TLS=1 delete_keycloak_realm "${kr}/oc" keycloak kubernetes)" && kr_rc=0 || kr_rc=$?
assert_eq "$kr_rc" "0" "realm deletion succeeds on 204"
assert_contains "$kr_out" "realm 'kubernetes' deleted" "success message names the realm"
kr_curl="$(cat "${kr}/curl.log")"
assert_contains "$kr_curl" "https://keycloak.apps.demo.test/admin/realms/kubernetes" "DELETE hits the realm endpoint"
assert_not_contains "$kr_curl" "kcpass77" "admin password never in curl argv"
assert_not_contains "$kr_curl" "tok-abc" "bearer token never in curl argv"
kr_oc="$(cat "${kr}/oc.log")"
assert_contains "$kr_oc" "-n keycloak delete keycloakrealmimport kubernetes-realm --ignore-not-found --wait=true --timeout=180s" "reset removes the old realm import and waits"
assert_contains "$kr_oc" "-n keycloak get keycloakrealmimport kubernetes-realm --ignore-not-found -o name" "reset verifies the old realm import is gone"
# 404 → already gone, still success
cat >"${kr}/curl" <<EOF
#!/bin/bash
if [[ "\$*" == *"/token"* ]]; then echo '{"access_token":"tok-abc"}'; else echo 404; fi
exit 0
EOF
chmod +x "${kr}/curl"
kr404="$(PATH="${kr}:${PATH}" RHBK_INSECURE_TLS=1 delete_keycloak_realm "${kr}/oc" keycloak kubernetes)" && kr404_rc=0 || kr404_rc=$?
assert_eq "$kr404_rc" "0" "404 counts as already-gone"
assert_contains "$kr404" "already gone" "404 message says already gone"
# token failure → hard error
cat >"${kr}/curl" <<'EOF'
#!/bin/bash
if [[ "$*" == *"/token"* ]]; then echo '{"error":"invalid_grant"}'; else echo 500; fi
exit 0
EOF
chmod +x "${kr}/curl"
krfail="$(PATH="${kr}:${PATH}" RHBK_INSECURE_TLS=1 delete_keycloak_realm "${kr}/oc" keycloak kubernetes 2>&1)" && krf_rc=0 || krf_rc=$?
assert_eq "$krf_rc" "1" "token failure fails the reset"
assert_contains "$krfail" "could not obtain a Keycloak admin token" "token failure message is explicit"
# An unreachable Route (curl exit 6) must reach that error under the demo's
# errexit + pipefail, not end the reset without a message.
cat >"${kr}/curl" <<'EOF'
#!/bin/bash
exit 6
EOF
chmod +x "${kr}/curl"
krdns="$(PATH="${kr}:${PATH}" RHBK_INSECURE_TLS=1 bash -euo pipefail -c \
  'source "$1"; delete_keycloak_realm "$2" keycloak kubernetes' _ \
  "${ROOT}/scripts/lib/demo-preprod.bash" "${kr}/oc" 2>&1)" && krdns_rc=0 || krdns_rc=$?
assert_eq "$krdns_rc" "1" "unreachable Admin API fails the reset"
assert_contains "$krdns" "could not obtain a Keycloak admin token" "unreachable Admin API reports the token failure"
# KEYCLOAK_ADMIN_VIA=port-forward: Admin API through keycloak-service over the
# kube API; no Route lookup and no router CA.
cat >"${kr}/oc" <<EOF
#!/bin/bash
echo "\$*" >>"${kr}/oc-pf.log"
case "\$*" in
  *keycloak-initial-admin*username*) printf 'kcadmin' | base64 ;;
  *keycloak-initial-admin*password*) printf 'kcpass77' | base64 ;;
  *route*) echo "unexpected route lookup" >&2; exit 1 ;;
  *port-forward*) touch "${kr}/pf-up"; exec sleep 30 ;;
  *) : ;;
esac
exit 0
EOF
chmod +x "${kr}/oc"
: >"${kr}/curl.log"
cat >"${kr}/curl" <<EOF
#!/bin/bash
echo "CURL: \$*" >>"${kr}/curl.log"
if [[ "\${@: -1}" == "http://127.0.0.1:18099/" ]]; then [[ -f "${kr}/pf-up" ]]; exit \$?; fi
if [[ "\$*" == *"/token"* ]]; then echo '{"access_token":"tok-abc"}'; elif [[ "\$*" == *"-X DELETE"* ]]; then echo 204; fi
exit 0
EOF
chmod +x "${kr}/curl"
krpf="$(PATH="${kr}:${PATH}" KEYCLOAK_ADMIN_VIA=port-forward KEYCLOAK_ADMIN_LOCAL_PORT=18099 bash -euo pipefail -c \
  'source "$1"; delete_keycloak_realm "$2" keycloak kubernetes' _ \
  "${ROOT}/scripts/lib/demo-preprod.bash" "${kr}/oc" 2>&1)" && krpf_rc=0 || krpf_rc=$?
assert_eq "$krpf_rc" "0" "port-forward realm deletion succeeds"
assert_contains "$krpf" "realm 'kubernetes' deleted" "port-forward deletion reports success"
krpf_curl="$(cat "${kr}/curl.log")"
assert_contains "$krpf_curl" "http://127.0.0.1:18099/admin/realms/kubernetes" "DELETE goes through the port-forward"
assert_not_contains "$krpf_curl" "https://" "port-forward path does not use the Route"
assert_contains "$(cat "${kr}/oc-pf.log")" "port-forward svc/keycloak-service 18099:8080" "port-forward targets keycloak-service"
assert_not_contains "$(cat "${kr}/oc-pf.log")" "route" "no Route lookup with port-forward"
# Something else already answers on the local port: no credentials go there.
touch "${kr}/pf-up"; : >"${kr}/curl.log"; : >"${kr}/oc-pf.log"
krbusy="$(PATH="${kr}:${PATH}" KEYCLOAK_ADMIN_VIA=port-forward KEYCLOAK_ADMIN_LOCAL_PORT=18099 bash -euo pipefail -c \
  'source "$1"; delete_keycloak_realm "$2" keycloak kubernetes' _ \
  "${ROOT}/scripts/lib/demo-preprod.bash" "${kr}/oc" 2>&1)" && krbusy_rc=0 || krbusy_rc=$?
assert_eq "$krbusy_rc" "1" "busy local port fails the realm deletion"
assert_contains "$krbusy" "127.0.0.1:18099 is already in use" "busy port is named"
assert_not_contains "$(cat "${kr}/curl.log")" "/token" "no admin credentials sent to a foreign listener"
assert_not_contains "$(cat "${kr}/oc-pf.log")" "port-forward" "no port-forward started on a busy port"
rm -f "${kr}/pf-up"

# A missing admin secret or route still removes the importer CR. If Keycloak is
# Ready, reset must stop rather than claim the realm was deleted; if it is not
# Ready, the missing realm can be skipped safely.
for kr_ready in True False; do
  kr_missing="$(mktemp -d)"
  cat >"${kr_missing}/oc" <<'EOF'
#!/bin/bash
echo "$*" >>"$KR_MISSING_LOG"
case "$*" in
  *"get keycloak keycloak"*) echo "$KR_MISSING_READY" ;;
esac
exit 0
EOF
  chmod +x "${kr_missing}/oc"
  kr_missing_out="$(KR_MISSING_LOG="${kr_missing}/oc.log" KR_MISSING_READY="$kr_ready" \
    PATH="${kr_missing}:${PATH}" delete_keycloak_realm "${kr_missing}/oc" keycloak kubernetes 2>&1)" \
    && kr_missing_rc=0 || kr_missing_rc=$?
  kr_missing_calls="$(cat "${kr_missing}/oc.log")"
  assert_contains "$kr_missing_calls" "delete keycloakrealmimport kubernetes-realm --ignore-not-found --wait=true --timeout=180s" \
    "missing admin data still removes the old realm import"
  assert_contains "$kr_missing_calls" "get keycloakrealmimport kubernetes-realm --ignore-not-found -o name" \
    "missing admin data still verifies the old realm import is gone"
  if [[ "$kr_ready" == "True" ]]; then
    assert_eq "$kr_missing_rc" "1" "Ready Keycloak with missing admin data fails reset"
    assert_contains "$kr_missing_out" "Keycloak is Ready but its admin secret or route is missing" \
      "Ready Keycloak failure explains why reset stopped"
  else
    assert_eq "$kr_missing_rc" "0" "non-Ready Keycloak with missing admin data can be skipped"
    assert_contains "$kr_missing_out" "skipping realm deletion: Keycloak is not Ready" \
      "non-Ready Keycloak skip is explicit"
  fi
  rm -rf "$kr_missing"
done
rm -rf "$kr"

# Flag wiring: --uninstall plan, mutual exclusion, flow wiring (cluster-only
# paths — documented source greps per test policy).
un_plan="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --uninstall --context tctx 2>&1)"
assert_contains "$un_plan" "--uninstall: demo-owned namespaces (cost-byoi, cost-byoi-infra, keycloak)" "--uninstall plan describes full teardown"
un_plan_skip="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --uninstall --skip-prereqs --context tctx 2>&1)"
assert_contains "$un_plan_skip" "--uninstall: demo-owned namespaces (cost-byoi)" "skip-prereqs plan shows only the application namespace"
assert_not_contains "$un_plan_skip" "cost-byoi-infra, keycloak" "skip-prereqs plan excludes retained infrastructure namespaces"
rs_plan="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --reset --context tctx 2>&1)"
assert_contains "$rs_plan" "--reset: CM instance + operator + data (keep infra" "--reset plan describes the instance reset"
both_out="$(./scripts/demo-preprod.sh --reset --uninstall 2>&1)" && both_rc=0 || both_rc=$?
assert_eq "$both_rc" "2" "--reset + --uninstall rejected"
assert_contains "$both_out" "mutually exclusive" "rejection explains the two modes"
# Destructive modes refuse the implicit current context (review #1)
no_ctx="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --reset 2>&1)" && nc_rc=0 || nc_rc=$?
assert_eq "$nc_rc" "2" "--reset without an explicit context is rejected"
assert_contains "$no_ctx" "refuse the implicit current kube context" "rejection names the fix (--context)"
no_ctx_u="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --uninstall 2>&1)" && ncu_rc=0 || ncu_rc=$?
assert_eq "$ncu_rc" "2" "--uninstall without an explicit context is rejected"
ctx_ok="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --reset --context tctx 2>&1)" && ctx_rc=0 || ctx_rc=$?
assert_eq "$ctx_rc" "0" "--reset with an explicit context proceeds"
demo_src="$(cat "${ROOT}/scripts/demo-preprod.sh")"
assert_contains "$demo_src" 'scripts/deploy-dev.sh" "$NAMESPACE"' "local source bootstraps CRD+RBAC via deploy-dev.sh (#39)"
assert_not_contains "$demo_src" "kafka_ready" "the demo no longer waits for a Kafka cluster"
assert_not_contains "$demo_src" "need_ns \"\$KAFKA_NAMESPACE\"" "the demo no longer creates the Kafka namespace"
assert_not_contains "$demo_src" "delete_demo_kafka_topics" "reset no longer deletes Kafka topics"
assert_contains "$demo_src" "keycloakrealmimport kubernetes-realm" "keycloak_ready requires the realm import after a reset"
assert_contains "$demo_src" 'name: "${ns}"' "new namespace manifest emits name as a YAML string"
# Uninstall dispatches before discovery and the architecture gate (review #5)
assert_contains "$demo_src" '"$DEMO_UNINSTALL" == "1" || "$SOURCE" == "local"' "catalog discovery is skipped for --uninstall"
# --bootstrap-tenant (review #7): explicit flag, watch read-only by default
help_martin="$(./scripts/demo-preprod.sh --help 2>&1)"
assert_contains "$help_martin" "--bootstrap-tenant" "--help documents --bootstrap-tenant"
manual_plan_m="$(env -u KUBE_CONTEXT ./scripts/demo-preprod.sh --dry-run --source manual 2>&1)"
assert_contains "$manual_plan_m" "--watch --bootstrap-tenant" "manual plan points at the explicit completion"
# deploy-dev kustomize download is OS-aware (review #4)
assert_contains "$(cat "${ROOT}/scripts/deploy-dev.sh")" "Darwin) KOS=darwin" "kustomize asset selection covers macOS"
assert_contains "$(cat "${ROOT}/scripts/deploy-dev.sh")" "kustomize_\${KUSTOMIZE_VERSION}_\${KOS}_\${KARCH}.tar.gz" "download URL uses both OS and architecture"

# minio-clear wait failure is fatal (review #3)
cat >"${td}/oc-miniofail" <<'EOF'
#!/bin/bash
printf '%s\n' "$*" >>"$MINIO_TEST_LOG"
if [[ "$*" == *"get deploy minio"* ]]; then echo deployment.apps/minio; exit 0; fi
if [[ "$*" == *"apply"* ]]; then exit 0; fi
if [[ "$*" == *"wait"* ]]; then exit 1; fi
exit 0
EOF
chmod +x "${td}/oc-miniofail"
mf_out="$(MINIO_TEST_LOG="${td}/oc-miniofail.log" clear_minio "${td}/oc-miniofail" cost-byoi-infra 2>&1)" && mf_rc=0 || mf_rc=$?
assert_eq "$mf_rc" "1" "failed minio-clear wait fails the reset"
assert_contains "$mf_out" "minio-clear job did not complete" "failure names the job"
minio_fail_calls="$(cat "${td}/oc-miniofail.log")"
assert_contains "$minio_fail_calls" "delete job minio-clear --ignore-not-found --cascade=foreground --timeout=60s" "timeout cleanup foreground-deletes the Job Pods"
minio_fail_delete_count="$(printf '%s\n' "$minio_fail_calls" | awk 'index($0, "delete job minio-clear") { n++ } END { print n + 0 }')"
assert_eq "$minio_fail_delete_count" "2" "timeout path foreground-deletes before retry and before returning"

rm -rf "$td"

# Realm deletion without an extractable CA fails closed (review #6): strict
# TLS for the destructive call, explicit RHBK_INSECURE_TLS=1 opt-in.
kr2="$(mktemp -d)"
cat >"${kr2}/oc" <<EOF
#!/bin/bash
case "\$*" in
  *keycloak-initial-admin*username*) printf 'kcadmin' | base64 ;;
  *keycloak-initial-admin*password*) printf 'kcpass77' | base64 ;;
  *route*keycloak*) echo 'keycloak.apps.demo.test' ;;
  *) : ;;
esac
exit 0
EOF
chmod +x "${kr2}/oc"
cat >"${kr2}/curl" <<'EOF'
#!/bin/bash
echo "CURL: $*" >> "${KR2_LOG}"
exit 0
EOF
chmod +x "${kr2}/curl"
kr2_out="$(KR2_LOG="${kr2}/curl.log" PATH="${kr2}:${PATH}" delete_keycloak_realm "${kr2}/oc" keycloak kubernetes 2>&1)" && kr2_rc=0 || kr2_rc=$?
assert_eq "$kr2_rc" "1" "realm deletion fails closed when the router CA cannot be extracted"
assert_contains "$kr2_out" "RHBK_INSECURE_TLS=1" "failure points at the explicit opt-in"
assert_not_contains "$(cat "${kr2}/curl.log" 2>/dev/null)" " -k " "no insecure call made"
rm -rf "$kr2"

# recreate_demo_databases with credentials present still checks ownership
# (review #2c): a foreign (unlabelled) postgres refuses the SQL.
td2="$(mktemp -d)"
cat >"${td2}/oc-foreign3" <<EOF
#!/bin/bash
case "\$*" in
  *postgres-user*) printf 'postgres' | base64 ;;
  *koku-user*) printf 'koku_user' | base64 ;;
  *rbac-user*) printf 'rbac_user' | base64 ;;
  *postgres-password*) printf 'pgpass123' | base64 ;;
  *jsonpath*part-of*) printf 'some-other-owner' ;;
  *deploy\ postgresql*) exit 0 ;;
  *) exit 0 ;;
esac
exit 0
EOF
chmod +x "${td2}/oc-foreign3"
db3="$(recreate_demo_databases "${td2}/oc-foreign3" cost-byoi cost-byoi-infra 2>&1)" && db3_rc=0 || db3_rc=$?
assert_eq "$db3_rc" "1" "credentials present + foreign postgres refuses the wipe"
assert_contains "$db3" "not demo-owned" "refusal names the ownership mismatch"
rm -rf "$td2"

# --- Keycloak principal sync: CR wiring and the one-off run --------------------
ksdir="$(mktemp -d)"
# Stub oc: a Secret and a CronJob exist when their marker files do; a created
# Job reports the condition in ${ksdir}/job-state (empty = still running).
cat >"${ksdir}/oc" <<EOF
#!/bin/bash
args="\$*"
case "\$args" in
  *"get secret "*) [[ -f "${ksdir}/has-secret" ]]; exit \$? ;;
  *"get cronjob "*) [[ -f "${ksdir}/has-cronjob" ]]; exit \$? ;;
  *"keycloakSync.enabled"*) [[ -f "${ksdir}/cmsc-read-fails" ]] && { echo "connection refused" >&2; exit 1; }
    cat "${ksdir}/enabled" 2>/dev/null || echo true; exit 0 ;;
  *"create job "*) echo "\$args" >>"${ksdir}/created"; exit 0 ;;
  *"get job "*) cat "${ksdir}/job-state" 2>/dev/null; exit 0 ;;
  *" logs "*) echo "sync log line"; exit 0 ;;
esac
exit 0
EOF
chmod +x "${ksdir}/oc"
cat >"${ksdir}/cr.yaml" <<'EOF'
spec:
  rbac:
    api:
      replicas: 1
  ui:
    enabled: true
EOF
cp "${ksdir}/cr.yaml" "${ksdir}/cr.orig"

ks_out="$(add_keycloak_sync "${ksdir}/oc" "${ksdir}/cr.yaml" cost-demo)" && ks_rc=0 || ks_rc=$?
assert_eq "$ks_rc" "0" "missing sync Secret is not an error"
assert_contains "$ks_out" "skipped: no Secret cost-demo/keycloak-client-secret-rbac-sync" "skip names the Secret"
assert_eq "$(cat "${ksdir}/cr.yaml")" "$(cat "${ksdir}/cr.orig")" "CR unchanged without the Secret"

touch "${ksdir}/has-secret"
ks_out="$(add_keycloak_sync "${ksdir}/oc" "${ksdir}/cr.yaml" cost-demo)" && ks_rc=0 || ks_rc=$?
assert_eq "$ks_rc" "0" "sync enabled when the Secret exists"
assert_eq "$ks_out" "enabled (keycloak-client-secret-rbac-sync)" "reports the enabled Secret"
expected_cr="$(cat <<'EOF'
spec:
  rbac:
    keycloakSync:
      enabled: true
      clientId: "rbac-keycloak-sync"
      clientSecretRef:
        name: keycloak-client-secret-rbac-sync
        key: CLIENT_SECRET
    api:
      replicas: 1
  ui:
    enabled: true
EOF
)"
assert_eq "$(cat "${ksdir}/cr.yaml")" "$expected_cr" "keycloakSync block lands under spec.rbac; siblings kept"

cp "${ksdir}/cr.yaml" "${ksdir}/cr.enabled"
ks_out="$(add_keycloak_sync "${ksdir}/oc" "${ksdir}/cr.yaml" cost-demo)"
assert_contains "$ks_out" "skipped: the CR already configures" "second run is a no-op"
assert_eq "$(cat "${ksdir}/cr.yaml")" "$(cat "${ksdir}/cr.enabled")" "no duplicate keycloakSync block"

ks_out="$(add_keycloak_sync "${ksdir}/oc" "${ksdir}/cr.orig" cost-demo 'bad name;x' 2>&1)" && ks_rc=0 || ks_rc=$?
assert_eq "$ks_rc" "1" "invalid Secret name rejected"
assert_contains "$ks_out" "invalid Secret name" "rejection names the problem"

# The CronJob takes the client ID from the CR, so an RBAC_SYNC_CLIENT_ID
# override (deploy-rhbk.sh provisions that client) must reach the CR too.
cp "${ksdir}/cr.orig" "${ksdir}/cr.client"
ks_out="$(RBAC_SYNC_CLIENT_ID=demo-sync add_keycloak_sync "${ksdir}/oc" "${ksdir}/cr.client" cost-demo)"
assert_contains "$(cat "${ksdir}/cr.client")" 'clientId: "demo-sync"' "RBAC_SYNC_CLIENT_ID override lands in the CR"
ks_out="$(RBAC_SYNC_CLIENT_ID='bad id;x' add_keycloak_sync "${ksdir}/oc" "${ksdir}/cr.orig" cost-demo 2>&1)" && ks_rc=0 || ks_rc=$?
assert_eq "$ks_rc" "1" "invalid sync client ID rejected"
assert_contains "$ks_out" "invalid Keycloak sync client ID" "client ID rejection names the problem"

echo false >"${ksdir}/enabled"
run_out="$(run_keycloak_sync_once "${ksdir}/oc" cost-demo cost-management)" && run_rc=0 || run_rc=$?
assert_eq "$run_rc" "0" "sync not enabled is not an error"
assert_contains "$run_out" "skipped: spec.rbac.keycloakSync is not enabled on cost-demo/cost-management" "skip names the CR"
assert_eq "$(cat "${ksdir}/created" 2>/dev/null)" "" "no Job created while the sync is not enabled"

# A failed CMSC read is an error, not a disabled sync.
touch "${ksdir}/cmsc-read-fails"
run_out="$(run_keycloak_sync_once "${ksdir}/oc" cost-demo cost-management 2>&1)" && run_rc=0 || run_rc=$?
assert_eq "$run_rc" "1" "failed CMSC read fails the sync step"
assert_contains "$run_out" "cannot read spec.rbac.keycloakSync.enabled" "read failure is named"
assert_eq "$(cat "${ksdir}/created" 2>/dev/null)" "" "no Job created after a failed CMSC read"
rm -f "${ksdir}/cmsc-read-fails"

# Disabled moments ago: the operator has not deleted the CronJob yet.
touch "${ksdir}/has-cronjob"
run_out="$(run_keycloak_sync_once "${ksdir}/oc" cost-demo cost-management)" && run_rc=0 || run_rc=$?
assert_eq "$run_rc" "0" "disabled sync with a leftover CronJob is skipped"
assert_eq "$(cat "${ksdir}/created" 2>/dev/null)" "" "no manual Job for a disabled sync with a leftover CronJob"

echo true >"${ksdir}/enabled"
echo "Complete" >"${ksdir}/job-state"
run_out="$(DEMO_SYNC_POLL_SECONDS=0 run_keycloak_sync_once "${ksdir}/oc" cost-demo cost-management 5)" && run_rc=0 || run_rc=$?
assert_eq "$run_rc" "0" "completed sync Job succeeds"
assert_contains "$run_out" "completed (cost-management-rbac-keycloak-sync-demo-" "reports the Job"
assert_contains "$(cat "${ksdir}/created")" "--from=cronjob/cost-management-rbac-keycloak-sync" "Job created from the CronJob"

echo "SuccessCriteriaMet Failed" >"${ksdir}/job-state"
run_out="$(DEMO_SYNC_POLL_SECONDS=0 run_keycloak_sync_once "${ksdir}/oc" cost-demo cost-management 5 2>&1)" && run_rc=0 || run_rc=$?
assert_eq "$run_rc" "1" "failed sync Job fails the run"
assert_contains "$run_out" "failed" "failure is reported"
assert_contains "$run_out" "sync log line" "failure shows the Job log"

: >"${ksdir}/job-state"
run_out="$(DEMO_SYNC_POLL_SECONDS=0 run_keycloak_sync_once "${ksdir}/oc" cost-demo cost-management 1 2>&1)" && run_rc=0 || run_rc=$?
assert_eq "$run_rc" "1" "unfinished sync Job times out"
assert_contains "$run_out" "did not finish within 1s" "timeout is reported"

# wait_for_cmsc_settled: polls until Available=True and Progressing=False
settle_dir="$(mktemp -d)"
cat >"${settle_dir}/oc" <<'EOF'
#!/bin/bash
# Each line of states is "Available Progressing"; one line per poll, the last repeats.
dir="$(dirname "$0")"
n="$(cat "${dir}/n" 2>/dev/null || echo 0)"
line="$(sed -n "$((n + 1))p" "${dir}/states")"
[[ -n "$line" ]] || line="$(tail -1 "${dir}/states")"
case "$*" in
  *'type=="Available"'*) echo -n "${line%% *}" ;;
  *'type=="Progressing"'*) echo -n "${line##* }"; echo $((n + 1)) >"${dir}/n" ;;
esac
EOF
chmod +x "${settle_dir}/oc"
printf 'False True\nTrue True\nTrue False\n' >"${settle_dir}/states"
settle_out="$(DEMO_SETTLE_POLL_SECONDS=0 wait_for_cmsc_settled "${settle_dir}/oc" cost-demo cost-management 30 2>&1)" && settle_rc=0 || settle_rc=$?
assert_eq "$settle_rc" "0" "settle wait succeeds once Available=True and Progressing=False"
assert_eq "$(cat "${settle_dir}/n")" "3" "settle wait polls until the third state"
assert_contains "$settle_out" "Available=True, Progressing=True" "settle wait reports the unsettled state"
assert_not_contains "$settle_out" "warning" "no warning when the CMSC settles"
rm -f "${settle_dir}/n"; printf 'True True\n' >"${settle_dir}/states"
settle_out="$(DEMO_SETTLE_POLL_SECONDS=0 wait_for_cmsc_settled "${settle_dir}/oc" cost-demo cost-management 0 2>&1)" && settle_rc=0 || settle_rc=$?
assert_eq "$settle_rc" "0" "settle timeout leaves the verdict to verify_conditions"
assert_contains "$settle_out" "not settled after 0s (Available=True, Progressing=True); verifying anyway" "settle timeout is reported"
rm -rf "$settle_dir"
demo_src_settle="$(cat "${ROOT}/scripts/demo-preprod.sh")"
assert_eq "$(grep -c 'wait_for_cmsc_settled "$KUBECTL" "$NAMESPACE" "$CR_NAME"' <<<"$demo_src_settle")" "2" "both verification paths wait for the CMSC to settle"
assert_eq "$(grep -B1 'verify_conditions "$KUBECTL" "$NAMESPACE" "$CR_NAME" ||' <<<"$demo_src_settle" | grep -c wait_for_cmsc_settled)" "2" "the settle wait runs right before each verification"

long_name="cr-name-that-is-long-enough-to-overflow-a-dns-label"
: >"${ksdir}/created"; echo "Complete" >"${ksdir}/job-state"
run_out="$(DEMO_SYNC_POLL_SECONDS=0 run_keycloak_sync_once "${ksdir}/oc" cost-demo "$long_name" 5)"
job_name="${run_out#completed (}"; job_name="${job_name%)}"
if (( ${#job_name} > 63 )); then
  echo "FAIL: sync Job name exceeds 63 characters: ${job_name}" >&2
  fail=1
fi
rm -rf "${ksdir}"


# --- reporting client: listed in the rendered CR when the CRD supports it ---
tdrc="$(mktemp -d)"
cat >"${tdrc}/oc-new-crd" <<'EOF'
#!/bin/bash
[[ "$1 $2" == "get crd" ]] && { echo -n "array"; exit 0; }
exit 1
EOF
cat >"${tdrc}/oc-old-crd" <<'EOF'
#!/bin/bash
[[ "$1 $2" == "get crd" ]] && exit 0
exit 1
EOF
chmod +x "${tdrc}/oc-new-crd" "${tdrc}/oc-old-crd"
render_preprod_cr "${ROOT}/config/samples/byoi/app/costmanagementserviceconfig.yaml" "${tdrc}/cr.yaml" \
  "apps.example.test" "https://kc.apps.example.test" "cost-byoi" "cost-management" >/dev/null
cp "${tdrc}/cr.yaml" "${tdrc}/cr-orig.yaml"

rc_out="$(add_reporting_client "${tdrc}/oc-old-crd" "${tdrc}/cr.yaml" cost-management-operator 1234567 7890123 1)"
assert_contains "$rc_out" "skipped: the installed CRD has no spec.rbac.reportingClients" "older CRD: reporting client skipped"
assert_eq "$(cat "${tdrc}/cr.yaml")" "$(cat "${tdrc}/cr-orig.yaml")" "older CRD: CR unchanged"

rc_out="$(add_reporting_client "${tdrc}/oc-new-crd" "${tdrc}/cr.yaml" cost-management-operator 1234567 7890123 0)"
assert_contains "$rc_out" "skipped: CMMO_TYPED_IDENTITY=0" "typed identity off: reporting client skipped"
assert_eq "$(cat "${tdrc}/cr.yaml")" "$(cat "${tdrc}/cr-orig.yaml")" "typed identity off: CR unchanged"

rc_out="$(add_reporting_client "${tdrc}/oc-new-crd" "${tdrc}/cr.yaml" cost-management-operator 1234567 7890123 1)"
assert_eq "$rc_out" "added cost-management-operator" "supported CRD: reporting client added"
# Decode the CR as YAML, as the API server does, and check structure and types.
# make test-scripts passes the pinned bin/yq as YQ; a direct run uses yq on PATH.
YQ="${YQ:-yq}"
command -v "$YQ" >/dev/null 2>&1 || { echo "FAIL: yq is required to decode the rendered CR (run make test-scripts or set YQ)" >&2; fail=1; }
rbac_json() {
  "$YQ" -o=json '.spec.rbac' "$1" | python3 -c '
import json, sys
rbac = json.load(sys.stdin)
print(json.dumps({"reportingClients": rbac.get("reportingClients"), "apiReplicas": rbac.get("api", {}).get("replicas")}, sort_keys=True))'
}
assert_eq "$(rbac_json "${tdrc}/cr.yaml")" \
  '{"apiReplicas": 1, "reportingClients": [{"accountNumber": "7890123", "clientId": "cost-management-operator", "orgId": "1234567"}]}' \
  "reporting client sits under spec.rbac as strings; spec.rbac.api kept"

rc_out="$(add_reporting_client "${tdrc}/oc-new-crd" "${tdrc}/cr.yaml" cost-management-operator 1234567 7890123 1)"
assert_contains "$rc_out" "skipped: the CR already lists reporting clients" "second run is a no-op"
assert_eq "$(grep -c "clientId:" "${tdrc}/cr.yaml")" "1" "second run adds no duplicate"

cp "${tdrc}/cr-orig.yaml" "${tdrc}/cr.yaml"
add_reporting_client "${tdrc}/oc-new-crd" "${tdrc}/cr.yaml" 12345 1234567 7890123 1 >/dev/null
assert_eq "$(rbac_json "${tdrc}/cr.yaml")" \
  '{"apiReplicas": 1, "reportingClients": [{"accountNumber": "7890123", "clientId": "12345", "orgId": "1234567"}]}' \
  "numeric-looking client ID stays a string"

cp "${tdrc}/cr-orig.yaml" "${tdrc}/cr.yaml"
rc_bad_rc=0
add_reporting_client "${tdrc}/oc-new-crd" "${tdrc}/cr.yaml" 'evil"; x: y' 1234567 7890123 1 >/dev/null 2>&1 || rc_bad_rc=$?
assert_eq "$rc_bad_rc" "1" "client ID outside the CRD pattern is rejected"
assert_eq "$(cat "${tdrc}/cr.yaml")" "$(cat "${tdrc}/cr-orig.yaml")" "rejected client ID leaves the CR unchanged"
rm -rf "$tdrc"

# --- reporting client on an applied CR (completing a --source=manual install) ---
tdlive="$(mktemp -d)"
cat >"${tdlive}/oc" <<EOF
#!/bin/bash
echo "\$*" >>"${tdlive}/calls"
case "\$1 \$2" in
  "get crd") [[ -f "${tdlive}/old-crd" ]] || echo -n "array"; exit 0 ;;
esac
case "\$*" in
  *"get cmsc"*) cat "${tdlive}/current" 2>/dev/null; exit 0 ;;
  *"patch cmsc"*) exit 0 ;;
esac
exit 1
EOF
chmod +x "${tdlive}/oc"
live() { ensure_live_reporting_client "${tdlive}/oc" cost-byoi cost-onprem "$@"; }
patches() { grep -c "patch cmsc" "${tdlive}/calls" 2>/dev/null || true; }

: >"${tdlive}/calls"
assert_eq "$(live cost-management-operator 1234567 7890123 1)" "added cost-management-operator" "applied CR without clients: client added"
patch_args="$(grep "patch cmsc" "${tdlive}/calls")"
assert_contains "$patch_args" "-n cost-byoi patch cmsc cost-onprem --type=merge -p" "merge patch on the applied CR"
assert_eq "$(sed -n 's/.* -p //p' <<<"$patch_args" | python3 -c 'import json,sys; print(json.dumps(json.load(sys.stdin), sort_keys=True))')" \
  '{"spec": {"rbac": {"reportingClients": [{"accountNumber": "7890123", "clientId": "cost-management-operator", "orgId": "1234567"}]}}}' \
  "patch lists the client with string fields"

: >"${tdlive}/calls"
printf '[{"clientId":"other"}]' >"${tdlive}/current"
assert_eq "$(live cost-management-operator 1234567 7890123 1)" "skipped: the CR already lists reporting clients" "applied CR with clients: unchanged"
assert_eq "$(patches)" "0" "applied CR with clients: no patch"
rm -f "${tdlive}/current"

: >"${tdlive}/calls"
assert_contains "$(live cost-management-operator 1234567 7890123 0)" "skipped: CMMO_TYPED_IDENTITY=0" "typed identity off: applied CR unchanged"
touch "${tdlive}/old-crd"
assert_contains "$(live cost-management-operator 1234567 7890123 1)" "skipped: the installed CRD has no spec.rbac.reportingClients" "older CRD: applied CR unchanged"
rm -f "${tdlive}/old-crd"
live_bad_rc=0
live 'evil"; x' 1234567 7890123 1 >/dev/null 2>&1 || live_bad_rc=$?
assert_eq "$live_bad_rc" "1" "applied CR: client ID outside the CRD pattern is rejected"
assert_eq "$(patches)" "0" "skipped and rejected cases send no patch"
rm -rf "$tdlive"

# --- Keycloak principal sync on an applied CR (completing a --source=manual install) ---
lsdir="$(mktemp -d)"
cat >"${lsdir}/oc" <<EOF
#!/bin/bash
args="\$*"
echo "\$args" >>"${lsdir}/calls"
case "\$args" in
  *"get secret "*) [[ -f "${lsdir}/has-secret" ]]; exit \$? ;;
  *"keycloakSync.enabled"*) cat "${lsdir}/enabled" 2>/dev/null; exit 0 ;;
  *"get cmsc "*) cat "${lsdir}/current" 2>/dev/null; exit 0 ;;
  *"patch cmsc "*) exit 0 ;;
  *"get cronjob "*)
    n=\$(( \$(cat "${lsdir}/cron-polls" 2>/dev/null || echo 0) + 1 )); echo \$n >"${lsdir}/cron-polls"
    [[ -f "${lsdir}/cron-after" ]] && (( n > \$(cat "${lsdir}/cron-after") )); exit \$? ;;
  *"create job "*) exit 0 ;;
  *"get job "*) echo Complete; exit 0 ;;
esac
exit 0
EOF
chmod +x "${lsdir}/oc"
lsync() { ensure_live_keycloak_sync "${lsdir}/oc" cost-demo cost-management "$@"; }
lpatches() { grep -c "patch cmsc" "${lsdir}/calls" 2>/dev/null || true; }

: >"${lsdir}/calls"
assert_contains "$(lsync)" "skipped: no Secret cost-demo/keycloak-client-secret-rbac-sync" "applied CR: no sync Secret, no change"
assert_eq "$(lpatches)" "0" "applied CR: no patch without the Secret"

touch "${lsdir}/has-secret"; : >"${lsdir}/calls"
assert_eq "$(lsync)" "enabled (keycloak-client-secret-rbac-sync)" "applied CR: sync enabled"
ls_patch="$(grep "patch cmsc" "${lsdir}/calls")"
assert_contains "$ls_patch" "-n cost-demo patch cmsc cost-management --type=merge -p" "applied CR: merge patch"
assert_eq "$(sed -n 's/.* -p //p' <<<"$ls_patch" | python3 -c 'import json,sys; print(json.dumps(json.load(sys.stdin), sort_keys=True))')" \
  '{"spec": {"rbac": {"keycloakSync": {"clientId": "rbac-keycloak-sync", "clientSecretRef": {"key": "CLIENT_SECRET", "name": "keycloak-client-secret-rbac-sync"}, "enabled": true}}}}' \
  "applied CR: patch enables keycloakSync with the Secret"

printf '{"enabled":false}' >"${lsdir}/current"; : >"${lsdir}/calls"
assert_contains "$(lsync)" "skipped: the CR already configures spec.rbac.keycloakSync" "applied CR: existing keycloakSync left alone"
assert_eq "$(lpatches)" "0" "applied CR: no patch when keycloakSync is configured"
# The operator's finalizer update leaves a placeholder (empty clientSecretRef
# plus CRD defaults); that is not configuration, so the sync is still enabled.
printf '{"clientId":"rbac-keycloak-sync","clientSecretRef":{"key":"","name":""},"pruneOrphans":true,"schedule":"*/15 * * * *"}' >"${lsdir}/current"; : >"${lsdir}/calls"
assert_eq "$(lsync)" "enabled (keycloak-client-secret-rbac-sync)" "applied CR: reconciled placeholder still gets the sync"
assert_eq "$(lpatches)" "1" "applied CR: placeholder is patched"
printf '{"enabled":true,"clientSecretRef":{"key":"CLIENT_SECRET","name":"my-sync"}}' >"${lsdir}/current"; : >"${lsdir}/calls"
assert_contains "$(lsync)" "skipped: the CR already configures" "applied CR: enabled sync left alone"
printf '{"clientSecretRef":{"key":"CLIENT_SECRET","name":"my-sync"}}' >"${lsdir}/current"; : >"${lsdir}/calls"
assert_contains "$(lsync)" "skipped: the CR already configures" "applied CR: a named Secret counts as configuration"
assert_eq "$(lpatches)" "0" "applied CR: no patch for a named Secret"
rm -f "${lsdir}/current"
ls_rc=0; lsync 'bad name;x' >/dev/null 2>&1 || ls_rc=$?
assert_eq "$ls_rc" "1" "applied CR: invalid Secret name rejected"
: >"${lsdir}/calls"
RBAC_SYNC_CLIENT_ID=demo-sync lsync >/dev/null
assert_contains "$(grep "patch cmsc" "${lsdir}/calls")" '"clientId": "demo-sync"' "applied CR: RBAC_SYNC_CLIENT_ID override reaches the patch"

# run_keycloak_sync_once waits for the CronJob once the CR enables the sync
echo true >"${lsdir}/enabled"; echo 2 >"${lsdir}/cron-after"; rm -f "${lsdir}/cron-polls"
ls_out="$(DEMO_SYNC_POLL_SECONDS=0 run_keycloak_sync_once "${lsdir}/oc" cost-demo cost-management 30 2>&1)" && ls_rc=0 || ls_rc=$?
assert_eq "$ls_rc" "0" "sync enabled on the CR: waits for the CronJob, then runs"
assert_contains "$ls_out" "completed (cost-management-rbac-keycloak-sync-demo-" "sync Job runs once the CronJob appears"
rm -f "${lsdir}/cron-after" "${lsdir}/cron-polls"
ls_out="$(DEMO_SYNC_POLL_SECONDS=0 run_keycloak_sync_once "${lsdir}/oc" cost-demo cost-management 0 2>&1)" && ls_rc=0 || ls_rc=$?
assert_eq "$ls_rc" "1" "sync enabled but no CronJob: times out"
assert_contains "$ls_out" "did not appear within 0s" "CronJob timeout is reported"
rm -f "${lsdir}/enabled"
ls_out="$(DEMO_SYNC_POLL_SECONDS=0 run_keycloak_sync_once "${lsdir}/oc" cost-demo cost-management 30 2>&1)" && ls_rc=0 || ls_rc=$?
assert_eq "$ls_rc" "0" "sync disabled: still skipped"
assert_contains "$ls_out" "skipped: spec.rbac.keycloakSync is not enabled" "sync disabled: skip names the CR"
rm -rf "$lsdir"

if [[ "$fail" -ne 0 ]]; then
  echo "demo-preprod tests FAILED" >&2
  exit 1
fi
echo "demo-preprod tests OK"

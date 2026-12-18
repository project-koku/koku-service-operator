#!/usr/bin/env bash
# No-cluster tests for scripts/deploy-s4-test.sh.
#
# curl, helm and kubectl are stubbed on PATH: the script is run as a subprocess
# and the chart release it downloads plus the `helm upgrade --install` arguments
# are asserted. Nothing here touches a cluster or the network.
#
# Why the image tag matters: the S4 chart defaults to image.tag=latest with
# pullPolicy=Always, so an unpinned install floats to whatever `latest` is on
# quay.io. S4 <= 0.4.1 published amd64 only (ImagePullBackOff on arm64 / Apple
# Silicon CRC); S4 >= 0.4.2 is a multi-arch index. The script must pin chart and
# image together.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
SCRIPT="${ROOT}/scripts/deploy-s4-test.sh"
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

assert_line() {
  local file="$1" want="$2" msg="$3"
  if ! grep -qxF -- "$want" "$file"; then
    echo "FAIL: ${msg}" >&2
    echo "  missing line: ${want}" >&2
    echo "  in: $(tr '\n' ' ' <"$file")" >&2
    fail=1
  fi
}

assert_no_line_matching() {
  local file="$1" pattern="$2" msg="$3"
  if grep -qE -- "$pattern" "$file"; then
    echo "FAIL: ${msg}" >&2
    echo "  unexpected match: ${pattern}" >&2
    echo "  in: $(tr '\n' ' ' <"$file")" >&2
    fail=1
  fi
}

work="$(mktemp -d "${TMPDIR:-/tmp}/deploy-s4-test.XXXXXX")"
trap 'rm -rf "$work"' EXIT
stubs="${work}/bin"
mkdir -p "$stubs" "${work}/release/s4-fake/charts/s4"
echo "name: s4" >"${work}/release/s4-fake/charts/s4/Chart.yaml"
tar czf "${work}/release.tar.gz" -C "${work}/release" s4-fake

# curl: record the URL, serve the fake release archive.
cat >"${stubs}/curl" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\${@: -1}" >>"${work}/curl.log"
cat "${work}/release.tar.gz"
EOF

# helm: record one argument per line.
cat >"${stubs}/helm" <<EOF
#!/usr/bin/env bash
printf '%s\n' "\$@" >"${work}/helm.args"
EOF

# kubectl: succeed for everything; \`apply -f -\` drains stdin.
cat >"${stubs}/kubectl" <<EOF
#!/usr/bin/env bash
if [[ "\${1:-}" == "apply" ]]; then cat >/dev/null; fi
exit 0
EOF
chmod +x "${stubs}/curl" "${stubs}/helm" "${stubs}/kubectl"

# Run the script with stubs; extra args are KEY=VALUE env overrides.
run_deploy() {
  rm -f "${work}/curl.log" "${work}/helm.args"
  env -u S4_RELEASE_TAG -u S4_IMAGE_TAG -u S4_REPO -u STORAGE_CLASS -u STORAGE_SIZE \
    "$@" PATH="${stubs}:${PATH}" "$SCRIPT" s4-ns >"${work}/out.log" 2>&1 || {
    echo "FAIL: deploy-s4-test.sh exited non-zero" >&2
    cat "${work}/out.log" >&2
    fail=1
  }
}

# --- default: a multi-arch release, chart and image pinned together ---
run_deploy
assert_eq "$(cat "${work}/curl.log")" \
  "https://github.com/rh-aiservices-bu/s4/archive/refs/tags/v0.4.2.tar.gz" \
  "default chart release is v0.4.2"
assert_line "${work}/helm.args" "image.tag=0.4.2" "default image tag matches the chart release (no floating latest)"
# Every --set key the script relies on must keep being passed.
assert_line "${work}/helm.args" "s3.accessKeyId=s4admin" "access key id set"
assert_line "${work}/helm.args" "auth.enabled=false" "UI auth disabled"
assert_line "${work}/helm.args" "route.enabled=false" "route disabled"
assert_line "${work}/helm.args" "storage.data.size=10Gi" "default PVC size"
assert_no_line_matching "${work}/helm.args" '^s3\.secretAccessKey=$' "secret key not empty"
assert_line "${work}/helm.args" "--namespace" "namespace flag passed"
assert_no_line_matching "${work}/helm.args" 'storageClass' "no storage class unless STORAGE_CLASS is set"

# --- deploy-test-cost-onprem.sh exports S4_RELEASE_TAG="" when unset ---
run_deploy S4_RELEASE_TAG=
assert_eq "$(cat "${work}/curl.log")" \
  "https://github.com/rh-aiservices-bu/s4/archive/refs/tags/v0.4.2.tar.gz" \
  "empty S4_RELEASE_TAG falls back to the default release"
assert_line "${work}/helm.args" "image.tag=0.4.2" "empty S4_RELEASE_TAG still pins the image"

# --- chart release override pins the matching image (images carry no v prefix) ---
run_deploy S4_RELEASE_TAG=v0.4.3
assert_eq "$(cat "${work}/curl.log")" \
  "https://github.com/rh-aiservices-bu/s4/archive/refs/tags/v0.4.3.tar.gz" \
  "S4_RELEASE_TAG selects the chart release"
assert_line "${work}/helm.args" "image.tag=0.4.3" "image tag follows S4_RELEASE_TAG"

# --- explicit image tag override wins ---
run_deploy S4_RELEASE_TAG=v0.4.2 S4_IMAGE_TAG=0.4.1
assert_line "${work}/helm.args" "image.tag=0.4.1" "S4_IMAGE_TAG overrides the derived tag"

# --- a release ref that is not vX.Y.Z (branch, sha) leaves the chart's image tag alone ---
run_deploy S4_RELEASE_TAG=main
assert_no_line_matching "${work}/helm.args" '^image\.tag=' "non-semver release ref does not invent an image tag"
run_deploy S4_RELEASE_TAG=main S4_IMAGE_TAG=0.4.2
assert_line "${work}/helm.args" "image.tag=0.4.2" "S4_IMAGE_TAG still applies to a non-semver release ref"

# --- STORAGE_CLASS reaches the chart's real key (storage.data.storageClass) ---
run_deploy STORAGE_CLASS=gp3-csi
assert_line "${work}/helm.args" "storage.data.storageClass=gp3-csi" "STORAGE_CLASS sets storage.data.storageClass"
assert_no_line_matching "${work}/helm.args" 'storageClassName' "chart has no storage.data.storageClassName key"

# --- cleanup does not download or install ---
rm -f "${work}/curl.log" "${work}/helm.args"
env PATH="${stubs}:${PATH}" "$SCRIPT" s4-ns cleanup >/dev/null 2>&1
if [[ -e "${work}/curl.log" ]]; then
  echo "FAIL: cleanup must not download the chart" >&2
  fail=1
fi
assert_line "${work}/helm.args" "uninstall" "cleanup uninstalls the release"

if [[ "$fail" -ne 0 ]]; then
  exit 1
fi
echo "OK: deploy-s4-test tests passed"

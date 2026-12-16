#!/usr/bin/env bash
# Validates the operator-rendered Envoy configs (API gateway and UI auth
# sidecar) with `envoy --mode validate` in each gateway image, so an Envoy
# image bump cannot silently break the config the operator generates.
#
# Usage: scripts/verify-envoy-config.sh [IMAGE...]
#   Default images: the upstream gateway (internal/release/images.json) and the
#   downstream gateway (hack/bundle/downstream.yaml, needs registry.redhat.io
#   login). Env: CONTAINER_TOOL (default docker).
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
tool=${CONTAINER_TOOL:-docker}

images=("$@")
if [ ${#images[@]} -eq 0 ]; then
  images=(
    "$(sed -n 's/.*"gateway": *"\([^"]*\)".*/\1/p' "$root/internal/release/images.json")"
    "$(sed -n 's/^ *gateway: *//p' "$root/hack/bundle/downstream.yaml")"
  )
fi

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
(cd "$root" && go run ./hack/envoy -out "$work/configs")

# Throwaway TLS material and secrets: validation loads every referenced file.
mkdir -p "$work/tls" "$work/secrets" "$work/ca"
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=envoy-validate \
  -keyout "$work/tls/tls.key" -out "$work/tls/tls.crt" 2>/dev/null
cp "$work/tls/tls.crt" "$work/ca/ca-bundle.crt"
printf 'validate-only' > "$work/secrets/client-secret"
printf 'validate-only' > "$work/secrets/hmac"
chmod -R a+rX "$work"

fail=0
for img in "${images[@]}"; do
  for cfg in "$work"/configs/*/*/envoy.yaml; do
    dir=$(dirname "$cfg")
    label="${dir#"$work"/configs/}"
    if out=$("$tool" run --rm --entrypoint /usr/local/bin/envoy \
      -v "$dir:/etc/envoy:ro,z" -v "$work/tls:/etc/tls/private:ro,z" \
      -v "$work/secrets:/etc/ui-auth:ro,z" -v "$work/ca:/etc/ca-certificates:ro,z" \
      "$img" --mode validate -c /etc/envoy/envoy.yaml 2>&1) && grep -q "configuration '/etc/envoy/envoy.yaml' OK" <<<"$out"; then
      echo "OK   $img $label"
    else
      echo "FAIL $img $label"
      { grep -iE "critical|error" <<<"$out" || printf '%s\n' "$out"; } | tail -3
      fail=1
    fi
  done
done
exit $fail

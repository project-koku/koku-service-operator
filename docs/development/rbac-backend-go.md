# RBAC Go backend (rbac-mini) — beta

`spec.rbac.backend: go` runs the experimental **rbac-mini** binary that is
**built into the operator image**, not a separately published Quay image.

Default (empty / omit `backend`, or `django`) still uses insights-rbac from
`spec.rbac.image` and is unchanged.

## How the image is chosen

| Backend | Workload image |
|---------|----------------|
| `go` | Always `OperatorImage` (`--operator-image` / OLM CSV). **`spec.rbac.image` is ignored.** |
| django / empty | `spec.rbac.image` (insights-rbac) |

If `--operator-image` is empty the operator fails closed at startup (same as
wait-for init containers). Go-backend RBAC API, migrate Job, and Keycloak sync
CronJob all reuse that operator image and invoke `/usr/local/bin/rbac-mini`.

## Bumping the Mini commit

[The Mini archive lockfile](../../build/rbac-mini/artifacts.lock.json) records the
full Git commit in the download URL and the SHA-256 of that archive. Clean
community builds fetch it during the image build. Both Konflux operator runs
fetch and unpack it before Go dependency prefetch. Each project builds with its
own `go.mod` and `go.sum` using the operator’s Red Hat Go 1.26 toolchain.
Konflux includes the source archive in the final prefetch input for the SBOM.

1. Choose a Mini commit compatible with the pinned builder and native FIPS.
2. Replace the commit in the lockfile URL, download that exact archive, and
   update the checksum with the output of `sha256sum rbac-mini.tar.gz`.
3. Run `make docker-build` and `make verify-fips` with the same `IMG`
   to check the manager, wait-for, and Mini binaries.

### Local Mini override (optional)

Default builds use the pinned archive. To test unpublished changes,
point the build at a local checkout of Mini or a fork.

```bash
make docker-build IMG=... RBAC_MINI_LOCAL_DIR=../rbac-mini
make crc-operator-image RBAC_MINI_LOCAL_DIR=../rbac-mini
```

`make docker-buildx` also runs `prepare-rbac-mini-src`, so the same
`RBAC_MINI_LOCAL_DIR` override applies on the multi-arch path. Leaving it
unset clears any previously staged `rbac-mini-src/` contents and uses the
pinned archive.

## Sizing (COST-8625)

With `backend: go` the `rbac-api` container defaults to a `64Mi` memory request /
`128Mi` limit (django keeps `512Mi`/`1Gi`); `spec.rbac.api.resources` still
overrides. Basis and override example:
[rbac-mini OPERATOR-SWAP.md](https://github.com/project-koku/rbac-mini/blob/main/doc/OPERATOR-SWAP.md#rbac-api-resource-sizing-cost-8625).

## Keycloak sync (COST-8598)

Enabling `spec.rbac.keycloakSync` still requires a client secret
(`clientSecretRef`) for both backends. The go path runs
`/usr/local/bin/rbac-mini sync` with the same `KEYCLOAK_*` / `SYNC_*` env as
the Django script (multi-org discovery via `SYNC_ORG_GROUP_PREFIX`, org-admin
realm role via `SYNC_ORG_ADMIN_SUBGROUP`). Operator sample comments and this
page are the customer-facing docs for flipping `backend: go` without a
separate Quay RBAC image.

## Sample snippet (optional)

Django remains the documented default. For lab experiments only:

```yaml
# apiVersion: service.costmanagement.openshift.io/v1alpha1
# kind: CostManagementServiceConfig
# metadata:
#   name: cost-management
# spec:
#   rbac:
#     backend: go   # beta — uses operator image; ignore image below for go
#     # image: ...  # still required for django; unused when backend is go
#     # keycloakSync:
#     #   enabled: true
#     #   clientSecretRef:
#     #     name: keycloak-rbac-sync
```

## Upgrade / rollback

With `backend: go`, the Mini binary follows the **running operator image**.
A `status.upgrade` rollback restores the CR spec but cannot restore a
previous Mini binary — roll the operator Deployment (or OLM CSV) back to the
previous operator image if you need the prior Mini. Freezing the resolved
embedded image inside application revisions is a follow-up to the upgrade
lifecycle work; it is intentionally out of scope for this beta embed.

## CI coverage

Unit tests cover image selection and command wiring. Pytest / CI e2e do not
yet toggle `backend: go`; CRC smoke remains the integration check for beta.
Add a CI job or pytest toggle before calling the go backend stable.

## FIPS

`/usr/local/bin/rbac-mini` is built and verified with the same native Go FIPS
contract as `/manager` and `/wait-for`. See [fips.md](fips.md).

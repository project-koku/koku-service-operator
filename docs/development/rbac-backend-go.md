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

1. Pick a Mini commit with passing CI and native FIPS support
   (`cmd/rbac-go/fips.go` and `--fips-status`). The builder uses
   `GOTOOLCHAIN=local`, so Mini's `go.mod` must be compatible with the Go
   version in the Red Hat Go toolset image pinned in the Dockerfile.
2. Set `ARG RBAC_MINI_REF` in the [Dockerfile](../../Dockerfile) to the full
   40-character commit SHA.
3. Run `make docker-build` and `make verify-fips` with the same `IMG` to
   check the manager, wait-for, and Mini binaries.
4. Ship the updated operator image. Customers get the new Mini binary when
   they upgrade the operator.

A clean community build clones the pinned commit. Konflux reads the Dockerfile
pin before Go prefetch and stages the checkout in `rbac-mini-src/`. Both builds
use Mini's own `go.mod` and `go.sum`. Konflux rejects build arguments that select
a different commit or repository. To change what Konflux builds, update
`RBAC_MINI_REF` or `RBAC_MINI_REPO` in the Dockerfile.

### Local Mini override (optional)

Default builds use the Dockerfile pin. To test unpublished changes, set
`RBAC_MINI_LOCAL_DIR` explicitly, even if the Mini checkout is next to the
operator repository.

```bash
make docker-build IMG=... RBAC_MINI_LOCAL_DIR=../rbac-mini
make crc-operator-image RBAC_MINI_LOCAL_DIR=../rbac-mini
```

`make docker-buildx` also runs `prepare-rbac-mini-src`, so the same
`RBAC_MINI_LOCAL_DIR` override applies on the multi-arch path. Leaving it
unset clears any previously staged `rbac-mini-src/` contents and uses the
Dockerfile pin.

To build directly from a remote fork outside Konflux, use a clean build context
with only `.gitkeep` in `rbac-mini-src/`. Set `MINI_SHA` to the full commit
SHA and replace `ORG` with the fork's owner.

```bash
docker build \
  --build-arg RBAC_MINI_REPO=https://github.com/ORG/rbac-mini \
  --build-arg RBAC_MINI_REF="$MINI_SHA" .
```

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

## Postgres connection budget (COST-8622)

Each Mini replica holds up to 25 Postgres connections, so
`spec.rbac.api.replicas × 25` must fit in the instance-wide `max_connections`
(default 100, shared with koku and ROS on a BYOI database). The default of 1
replica is safe; 3 replicas already use 75. Canonical table and lab evidence:
[rbac-mini `doc/OPERATOR-SWAP.md`](https://github.com/project-koku/rbac-mini/blob/main/doc/OPERATOR-SWAP.md#postgres-connection-budget-cost-8622).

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

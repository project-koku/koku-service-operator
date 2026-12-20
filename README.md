# koku-service-operator

[![CI](https://github.com/project-koku/koku-service-operator/actions/workflows/ci.yml/badge.svg)](https://github.com/project-koku/koku-service-operator/actions/workflows/ci.yml)

Kubernetes operator for self-managed (on-premise) Cost Management on OpenShift.
Users install via OLM, apply a single `CostManagementServiceConfig` CR, and the
operator deploys and manages the full Cost Management stack against their
existing external infrastructure (PostgreSQL, cache, S3, OIDC).

## Beta release notes

**Upload timeout overrides (COST-8749).** Before upgrading, save any timeout
overrides under `spec.auth.envoy` in your `CostManagementServiceConfig`.
Replace the `ingress` prefix on those two keys with `upload`, keeping the
same durations. Apply the updated manifest once the new CRD is installed.
The operator uses the [profile defaults](docs/design/profile-sizing-maps.md#non-resource-settings)
until you reapply the overrides. There is no automatic conversion.

- `uploadTimeout` controls the full report upload.
- `uploadPerTryTimeout` controls each upstream attempt.

If you use the profile defaults, no action is required.

## Documentation

| Document | Description |
|----------|-------------|
| [CONTRIBUTING.md](CONTRIBUTING.md) | Branch/PR naming with Jira (`COST-####`) |
| [releases/README.md](releases/README.md) | Refresh CVE release notes for component images |
| [docs/install/](docs/install/) | **Install and configure** (prerequisites, quickstart, production, CMMO) |
| [docs/development/clusterbot.md](docs/development/clusterbot.md) | Cluster Bot day-one: BYOI fixture → in-cluster operator |
| [docs/development/demo-preprod.sh.md](docs/development/demo-preprod.sh.md) | Pre-prod demo runbook: one script, three operator install sources (registry/local/manual), version and architecture discovery |
| [docs/development/allnamespaces.md](docs/development/allnamespaces.md) | AllNamespaces install/watch model and RBAC shape |
| [docs/development/crc-testing.md](docs/development/crc-testing.md) | Local development and CRC testing guide |
| [Community releases](docs/development/community-release.md) | Verify public images, export a beta bundle and qualify FBC upgrades |
| [docs/development/olm-bundle-testing.md](docs/development/olm-bundle-testing.md) | Build/push/run OLM bundle via `operator-sdk run bundle` |
| [docs/development/fips.md](docs/development/fips.md) | Native Go FIPS build, operand (Envoy) FIPS, check-payload scan, and cluster verification |
| [docs/openshift-ci/openshift-ci.md](docs/openshift-ci/openshift-ci.md) | OpenShift CI (Prow): jobs, this repo’s scripts/images, redaction |
| [config/samples/byoi/README.md](config/samples/byoi/README.md) | BYOI fixture (Postgres, Valkey, MinIO, OAuth mirror) |
| [docs/tasks.md](docs/tasks.md) | Implementation status per JIRA ticket |
| [docs/code-review-fixmes.md](docs/code-review-fixmes.md) | Open code review issues |
| [docs/design/design-vs-jira.md](docs/design/design-vs-jira.md) | Design decisions and Kubernetes best-practice analysis |
| [docs/design/identity-and-rbac.md](docs/design/identity-and-rbac.md) | Identity and RBAC: Keycloak, Envoy, Koku and rbac-mini flows, CR fields and default access |
| [docs/design/report-upload.md](docs/design/report-upload.md) | Report upload: CMMO → Envoy → Koku API → object storage → OCP worker, CR fields, `IngressReady`, troubleshooting |
| [must-gather/README.md](must-gather/README.md) | Must-gather image: `oc adm must-gather` usage, what is collected and redacted, lab build |
| [docs/jira/](docs/jira/) | JIRA ticket source (COST-7678–7700) |

## Quick start

Customer BYOI install: [docs/install/quickstart.md](docs/install/quickstart.md).
Prerequisites and Secret keys: [docs/install/prerequisites.md](docs/install/prerequisites.md).

Contributor local loop:

```bash
make generate manifests    # regenerate CRD and deep-copy code
make build                 # compile to bin/manager
NAMESPACE=<cr-ns> IMG=<operator-image> make run # local (pins cache; requires IMG)
```

See [docs/development/clusterbot.md](docs/development/clusterbot.md) for Cluster Bot,
[docs/development/crc-testing.md](docs/development/crc-testing.md) for CRC, or
[docs/development/demo-preprod.sh.md](docs/development/demo-preprod.sh.md)
for a full in-cluster BYOI + UI smoke.

**CRD:** `service.costmanagement.openshift.io/v1alpha1` — Kind `CostManagementServiceConfig` (short name `cmsc`).
Installs in AllNamespaces mode ([docs](docs/development/allnamespaces.md)).
OwnNamespace is not supported.

## Project status

Core reconciler, application services (Koku, including report upload, RBAC, Envoy, UI),
Keycloak sync, BYOI fixtures, and multiple install paths (CRC,
Cluster Bot, pre-prod) are implemented and tested. See
[docs/tasks.md](docs/tasks.md) for per-ticket status and
[docs/code-review-fixmes.md](docs/code-review-fixmes.md) for open issues.

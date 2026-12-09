# PR #259 removal follow-ups

## Authorization and setup

This spec applies to the user's request to finish the operator removals, run
operator tests, update obsolete guidance, and validate the new BYOI path. The
user authorized continuing and adding separate commits. Exact spec approval was
not requested; implementation proceeds autonomously within this stated scope.

- Work in the existing isolated worktree `/private/tmp/kso-pr259-rebase`.
- Do not change the user's main checkout or active Kubernetes context.
- Use the existing Go, controller-gen, operator-sdk, and envtest toolchain. Add
  no dependencies.
- Regenerate API artifacts with `make generate manifests bundle` after marker
  changes; run `make test` and relevant shell/document checks.
- Preserve the three requested removal boundaries: rbac-mini stays; old Django
  insights-rbac is removed; operator-managed database/cache and ROS/Kruize stay
  removed.

## Failure model

| Failure mode | Required check |
|---|---|
| A CMSC omits its external database or cache configuration and later probes an empty hostname | Admission requires both configuration objects; reconciliation reports a specific not-ready reason if an empty host reaches it |
| A database host exists but credentials are not configured or the Secret is invalid | Admission requires the Secret name; reconciliation never reports DatabaseReady=True without checking required Secret keys |
| Cache auth is enabled without a password Secret | Admission and reconciliation reject it; an explicitly unauthenticated external cache remains supported |
| An old performance test patches an operator-owned PostgreSQL StatefulSet that no longer exists | Remove that stale test rather than touching an externally managed database |
| Removed ROS images still influence QE test recommendations | Remove ROS/Kruize image mappings from the operator test impact map |
| Historical architecture guidance is mistaken for the current product contract | Label the old design document as historical and link current install guidance |
| RBAC removal regresses the retained Mini API | Existing rbac-mini resource, migration, and reconciliation tests stay in the full suite |

## Acceptance criteria

1. The CRD rejects a CMSC without `spec.database`, `spec.cache`, a database
   hostname, or a database Secret name; it continues to allow cache auth to be
   disabled, and requires a cache Secret name when auth is enabled.
2. Reconciliation reports `DatabaseHostMissing`, `DatabaseSecretNameMissing`,
   `CacheHostMissing`, or `CacheSecretNameMissing` for the corresponding
   invalid input, and does not report the affected dependency ready.
3. Valid external database/cache configurations retain their existing secret
   key checks, network probes, and readiness behavior.
4. The obsolete PostgreSQL resource-sweep test and ROS/Kruize image mappings
   are removed from the operator test path. The historical architecture
   document clearly says it is not the current operator contract.
5. rbac-mini remains deployed and tested. No new grant is added to the
   operator's runtime roles.
6. `make generate manifests bundle`, the repository's `make test`, and
   focused script/document checks pass on the final source state. Any skipped
   check or environmental limitation is recorded in the evidence report.

## Evidence plan

- Run the new validation tests RED before implementing the checks.
- Run `make generate manifests bundle` and verify only expected generated CRD
  and bundle output changes.
- Run `GOCACHE=/private/tmp/kso-pr259-gocache make test` on the final state.
- Run shell syntax/help checks for the modified CMMO helper and `git diff
  --check`.
- Record the existing Cluster Bot CMMO live result separately: CMMO 4.5.1
  collected and packaged metrics, rbac-mini's test bootstrap granted only
  Sources administrator to `cost-mgmt-operator`, source creation returned 201,
  and ingress accepted the report with 202. This live result does not prove
  later Koku report processing.
- Manual adversarial mutations will be limited to removing the missing-host
  guard and the missing-Secret guard; each corresponding test must fail before
  the mutation is reverted.

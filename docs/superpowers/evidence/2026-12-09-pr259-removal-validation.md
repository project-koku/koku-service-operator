# PR 259 removal validation

Validation notes for the beta operator changes removing managed PostgreSQL and
Valkey, ROS/Kruize, and the Django insights-rbac backend while keeping
rbac-mini. The tested code head is `800487f`; later pending changes are limited
to documentation and comments.

## Automated checks

- `make test` passed with Kubernetes envtest 1.33. Controller coverage was
  89.0%; resource coverage was 96.4%. `make test` also ran generation,
  formatting, and `go vet`.
- `make lint` passed with golangci-lint v2.15.0 and 0 issues.
- `operator-sdk bundle validate ./bundle` passed on the same runtime code
  before the latest test-only and documentation-only commits.
- Shell syntax and `--help` checks passed for the updated setup scripts.
- Python syntax compilation passed for the edited pytest helpers and tests.
- Pytest collection was not run locally because `pytest` is not installed in
  this environment. At PR head `f35b1abf5649130c279d5d9b28cfa54ff16dd867`,
  GitHub Test, Lint, Build, Bundle Validate, Check Generated Code, Scripts,
  Check Links, Scan for secrets, and E2E passed. Konflux operator and bundle
  pull-request pipelines passed, as did the Prow build and bundle jobs.
  Container Build and Prow images were pending at the latest refresh.
- The PR-group Enterprise Contract scan failed with 19 policy blockers:
  five registry-prefix violations, six unpinned image references, seven
  missing/invalid feature annotations, and the missing
  `operators.openshift.io/valid-subscription` annotation. It also reported
  seven informative-test warnings, including `ecosystem-cert-preflight-checks`
  and `sast-shell-check-oci-ta`. This report scans the PR-built bundle and does
  not list the removed insights-rbac, ROS, or Kruize images.
- The component-level Enterprise Contract scan paired the PR operator image
  with a bundle image whose source revision was the base commit `42ae545`, not
  the PR head. That scan reported 28 failures, including old insights-rbac,
  ROS, and Kruize CSV references, missing hermetic/source-build evidence, and
  the policy findings above. Those legacy image references are absent from
  the PR-built bundle; the component scan's source selection is a separate CI
  follow-up.
- The sibling Koku Metrics Operator CSV is a useful partial pattern: it sets
  every `features.operators.openshift.io/*` value explicitly and pins both
  `containerImage` and `relatedImages` to a digest. It still uses
  `quay.io/project-koku` and has no `valid-subscription` annotation, so it does
  not establish that this bundle passes the current policy.
- CodeRabbit skipped review because the PR exceeds its 100-file limit. GitHub
  reports PR #259 OPEN and MERGEABLE but
  REVIEW_REQUIRED; there are no inline review comments. The latest submitted
  review is COMMENTED, not an approval.
- Mutation checks disabled the external database host and Secret-name guards;
  the new regression test failed in both cases, then passed after the guards
  were restored.

## Guide changes

- `docs/install/README.md` documents fresh installation only for this beta,
  data that is not migrated, required external PostgreSQL/Valkey configuration,
  Django RBAC data handling, and cleanup of orphaned Kruize cluster RBAC.
- `docs/install/cmmo.md` documents the ROS-disabled configuration, CMMO
  service-account Sources permission gap, and the lab-tested upload endpoint.
- `docs/install/prerequisites.md` no longer lists the removed RBAC worker as a
  database consumer.
- `docs/development/rbac-mini.md` now states that prior Django RBAC data is
  not upgraded or imported and must be recreated after reinstall. It also
  records that rbac-mini PR #19 merged, while the operator's pinned revision
  predates it.
- `Dockerfile` comments now describe the Go 1.27 builder and record the
  separate rbac-mini pin and permission-coverage follow-up.
- Performance and Cluster Bot guides were updated for externally managed DB
  and cache dependencies and the removed ROS tests.
- Historical design notes and uninstall instructions still mention ROS/Kruize
  where they explain legacy installations; those references are intentional.
- `docs/development/fips.md` still names a Go 1.26.10 builder, while the
  Dockerfile uses UBI Go toolset 1.27. Update that guide after confirming the
  current Red Hat FIPS toolchain details and rerunning its image verification.

## Live Cluster Bot / CMMO test

- The operator image `quay.io/martin_povolny/koku-service-operator:pr259-followup-a084cdd`
  was rolled out to the isolated `clusterbot-pr259` context. Later commits in
  this PR changed only tests and documentation, so the runtime code is the same
  as the current head.
- The active CMSC reached `DatabaseReady`, `CacheReady`, `KafkaReady`,
  `AuthenticationReady`, `SchemaUpToDate`, `RBACReady`, `CoreServicesReady`,
  `IngressReady`, and `GatewayReady` true. UI readiness remained false because
  the lab does not have the UI OAuth Secret/Keycloak setup.
- The pinned UI source (`koku-ui` commit `d64d393`) still builds and ships
  `koku-ui-ros` ([on-prem build](https://github.com/project-koku/koku-ui/blob/d64d393ede6ab625e53c63202a6bcdb6fa48e718/apps/koku-ui-onprem/Containerfile#L29-L64)).
  Its [Scalprum config](https://github.com/project-koku/koku-ui/blob/d64d393ede6ab625e53c63202a6bcdb6fa48e718/apps/koku-ui-onprem/src/data/scalprum.ts#L20-L23)
  declares the `costManagementRos` remote, and the
  [HCCM Optimizations route](https://github.com/project-koku/koku-ui/blob/d64d393ede6ab625e53c63202a6bcdb6fa48e718/apps/koku-ui-hccm/src/routes/optimizations/optimizations.tsx#L83)
  invokes it and [requests ROS OpenAPI data](https://github.com/project-koku/koku-ui/blob/d64d393ede6ab625e53c63202a6bcdb6fa48e718/apps/koku-ui-hccm/src/routes/optimizations/optimizations.tsx#L120)
  in on-prem mode. This operator no longer serves `/costManagementRos/`, and Envoy sends all
  `/api/cost-management/` requests to Koku. The UI behavior is therefore a
  confirmed cross-repository follow-up; the lab's unavailable UI prevented a
  browser-level check.
- The earlier CMMO exercise initially received HTTP 403 while checking or
  creating a Sources record. After the lab-only `rbac-mini bootstrap` grant,
  Sources returned 200/201, Applications returned 201, and the ingress
  accepted a 35,382-byte report with HTTP 202.
- CMMO status stayed stale until a new package was eligible: `upload_cycle` has
  a 60-minute minimum, and the previous package was at 08:03:49 UTC. At 09:02
  it was still too early and skipped the source check.
- At 09:07 UTC, CMMO found the existing source, packaged
  `20261209T090702_263157-cost-mgmt.tar.gz`, and received HTTP 202 from ingress.
  Status then showed `source_defined=true`, no source/upload error, and
  `last_successful_upload_time=09:07:05Z`.
- The temporary `spec.source.check_cycle: 1` was restored to its original
  1440-minute value and verified. `upload_cycle` remained at 60 minutes.
- The CMMO report was accepted through the live ingress, but this was not a
  browser/UI test: the lab has no UI OAuth Secret or Keycloak setup, and
  `UIReady` stayed false.

## Open follow-ups

- The supported principal-materialization path for a CMMO service account is
  still open under COST-8231 / COST-8648. The test used an explicit lab-only
  Sources-admin bootstrap.
- Coordinate a ROS-free or ROS-disabled on-prem UI image (or another explicit
  product decision) before removing the route and static module together. The
  pinned `koku-ui-onprem` image still contains the ROS MFE, while the new
  operator routes `/api/cost-management/` to Koku.
- The operator still pins an rbac-mini revision predating permission-based
  role/group/principal endpoints from rbac-mini PR #19 (merged as `2083d1c`).
  Bump and test that pin separately, including role/permission coverage.
- Resolve or explicitly accept the baseline Enterprise Contract policy
  violations before merge; they span registry allowlists, image digests, CSV
  annotations, and the subscription annotation.
- Correct the component-level Enterprise Contract snapshot so it tests the
  PR-built bundle instead of pairing the PR operator image with the base-branch
  bundle. The current PR-group scan uses the PR-built bundle and confirms the
  removed ROS/Kruize/Django RBAC references are absent.
- Verify rbac-mini's CI provides the seed-drift check that replaced the removed
  Django RBAC seed check, and refresh the Prow skip-count baseline after ROS
  test removal.
- Update the stale Go 1.26.10 statement in `docs/development/fips.md` after
  confirming the supported Go 1.27 Red Hat FIPS builder details.
- The current PR head requires maintainer re-review; no approval or merge has
  been performed.

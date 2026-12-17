# CMSC operator lifecycle e2e (COST-7698)

Go e2e tests in `test/e2e/cmsc_*.go` exercise **operator reconciler behavior** on
a live, reconciled `CostManagementServiceConfig` stack. They are **not**
application-level tests — those live in the pytest suite
([clusterbot-operator-pytest.md](clusterbot-operator-pytest.md), COST-7697).

This suite is **not** run in GitHub Actions Kind CI (`make test-e2e`) and is **not**
wired into Prow yet ([COST-7699](https://redhat.atlassian.net/browse/COST-7699)).
Operator Prow jobs (OLM, pytest, IQE) are documented in
[openshift-ci.md](../openshift-ci/openshift-ci.md).

## Quick start

```bash
# 1. Deploy stack (pick one lab path below)
IMG=quay.io/.../koku-service-operator:<tag> ./scripts/deploy-test-operator.sh --namespace cost-onprem --skip-test

# 2. Confirm day-one gate
oc get cmsc -n cost-onprem -o jsonpath='SchemaUpToDate={.status.conditions[?(@.type=="SchemaUpToDate")].status} Available={.status.conditions[?(@.type=="Available")].status}{"\n"}'

# 3. Run suite (OpenShift labs: set KUBECTL=oc)
export E2E_CLUSTER=1
export NAMESPACE=cost-onprem
export CMSC_NAME=cost-onprem
export KUBECTL=oc
make test-e2e-cmsc
```

Build tag: tests compile only with `-tags cluster_e2e` (the Makefile sets this).

### Lab deploy paths

Any path that leaves a reconciled CMSC in `cost-onprem` with
`SchemaUpToDate=True` and `Available=True` is valid:

| Path | When to use |
|------|-------------|
| [clusterbot-operator-pytest.md](clusterbot-operator-pytest.md) | Cluster Bot / MCE lab: infra + `scripts/deploy-incluster.sh` + CMSC — then run **pytest** and/or this Go suite |
| `scripts/deploy-test-operator.sh --skip-test` | Chart-parity orchestrator (RHBK, ODF/S4, operator, CMSC); skips pytest |
| Existing stack | Already deployed — go straight to step 2 above |

Use the **same** `NAMESPACE` / `CMSC_NAME` as the deploy runbook (`cost-onprem` by default).

## Default suite (`make test-e2e-cmsc`)

With no extra env vars beyond `E2E_CLUSTER=1`:

| Runs | Skips |
|------|-------|
| OP-E2E-001/004 (pause halts drift) | OP-E2E-005 (needs `E2E_KOKU_UPGRADE_TAG`) |
| OP-E2E-002 (resume + drift correction) | OP-E2E-009 (blocked on COST-7694) |
| OP-E2E-003 (drift correction) | |
| OP-E2E-005b (downgrade gating + explicit recovery, ~10–20 min) | |
| OP-E2E-007 / 008 (dependency validation) | |

## Operator vs application images

Deploy uses the **operator** image (`IMG=...`). Migration specs patch the Koku
application image on the CMSC. A new operator tag does not satisfy
`E2E_KOKU_UPGRADE_TAG`.

| Image | Example registry path | How it is set | Go e2e specs |
|-------|----------------------|---------------|--------------|
| Operator | `quay.io/project-koku/koku-service-operator:<tag>` | `IMG=` at deploy | All specs after deploy (pause, drift, dependency, …) |
| Koku app | `quay.io/project-koku/koku-onprem:<tag>` | CMSC `spec.costManagement.api.image` | OP-E2E-005 (`E2E_KOKU_UPGRADE_TAG`), OP-E2E-005b (`E2E_KOKU_DOWNGRADE_TAG`) |

**What you need to run migration specs**

| Spec | Application tag required? | Notes |
|------|---------------------------|-------|
| Default suite (no `E2E_*_UPGRADE_TAG`) | No | OP-E2E-005 skips; OP-E2E-005b runs if downgrade tag ≠ current Koku tag |
| OP-E2E-005 (upgrade) | Yes — Koku | Set `E2E_KOKU_UPGRADE_TAG` to a pullable tag **different** from CMSC; migrate Job must succeed |
| OP-E2E-005b (downgrade gating) | Yes — Koku | Uses `E2E_KOKU_DOWNGRADE_TAG` (default `5432d06`); passes on migrate success, or on `UpgradeFailed`/`RecoveryRequired` followed by explicit recovery to Ready |

Lab sample tag (BYOI CMSC): Koku `768be82` — see
`config/samples/byoi/app/costmanagementserviceconfig.yaml`. You do not need a
newly published tag for 005b; any **different** pullable tag is enough.

## Cluster prerequisites (all specs)

| Requirement | Detail |
|-------------|--------|
| OwnNamespace | Operator, CMSC, and `NAMESPACE` env must match (e.g. `cost-onprem`) |
| CMSC CRD + operator | Installed and watching the app namespace |
| Day-one conditions | `BeforeSuite` waits for `SchemaUpToDate=True`, `Available=True`, `Phase=Ready` and **no** `status.upgrade.operation`. A leftover `RecoveryRequired`/`RolledBack` hold from an earlier run fails the gate — clear it first (see [Order independence](#order-independence-and-recovery)) |
| `cost-onprem-koku-api` Deployment | Required for pause/drift specs (name = `{CMSC_NAME}-koku-api`) |
| Active `oc` / `kubectl` session | Tests use the current kubeconfig context |
| Time budget | Default suite **~15–25 min** on a warm lab cluster; upper bound **~35–45 min** if drift/migration waits max out (005b with recovery is the longest spec). Quick pass (skip 005b): **~8–12 min** |

## Environment variables

| Variable | Required | Default | Used by |
|----------|----------|---------|---------|
| `E2E_CLUSTER` | **Yes** | — | Entire suite (`TestCMSCE2E` skips unless `1`) |
| `NAMESPACE` | No | `cost-onprem` | CMSC and workload namespace |
| `CMSC_NAME` | No | `cost-onprem` | CMSC `metadata.name`; falls back to `CR_NAME` |
| `CR_NAME` | No | — | Alias for `CMSC_NAME` when set |
| `KUBECONFIG` | No | default kubeconfig | API client |
| `KUBE_CONTEXT` | No | current context | Pin cluster context |
| `KUBECTL` | No | `kubectl` | CLI for jobs/logs (`oc` works if `KUBECTL=oc`) |
| `E2E_KOKU_UPGRADE_TAG` | For OP-E2E-005 only | — | **Newer** pullable `spec.costManagement.api.image.tag`; spec **skipped** if unset |
| `E2E_KOKU_DOWNGRADE_TAG` | No | `5432d06` | OP-E2E-005b downgrade target; must differ from current tag |

`make test-e2e-cmsc` fails fast if `E2E_CLUSTER` is not `1`.

## Per-spec requirements

| ID | Spec | Runs by default? | Extra configuration |
|----|------|------------------|---------------------|
| OP-E2E-001/004 | Pause halts drift | Yes | `cost-onprem-koku-api` Deployment |
| OP-E2E-002 | Resume + drift | Yes | Same; resume triggers a reconcile that reverts the held drift promptly; waits up to **~6 min** (usually seconds) |
| OP-E2E-003 | Drift correction | Yes | Same; revert is event-driven (sub-second); waits up to **~6 min** (5m `requeueDrift` backstop) |
| OP-E2E-005 | Koku **upgrade** migrate → rollout | **Skipped** | `E2E_KOKU_UPGRADE_TAG` = newer tag than CMSC; image pullable from cluster; migrate Job must **succeed** |
| OP-E2E-005b | Koku **downgrade** gating | Yes | `E2E_KOKU_DOWNGRADE_TAG` (default `5432d06`); accepts migrate **success**, or **`UpgradeFailed` → `RecoveryRequired` → explicit recovery → Ready**; **~10–25 min** |
| OP-E2E-007 | DB dependency (validation) | Yes | Temporarily sets an unreachable external host; retains the configured database Secret. Asserts **no upgrade operation** is planned |
| OP-E2E-008 | Cache dependency (validation) | Yes | Temporarily sets an unreachable external host; retains the configured cache authentication settings. Asserts **no upgrade operation** is planned |
| OP-E2E-009 | Secret rotation | **Skipped** | Blocked on [COST-7694](https://redhat.atlassian.net/browse/COST-7694) |

### Notes on drift correction (003)

The operator owns its Deployments, so a manual edit triggers a reconcile and is
reverted by server-side apply in about a second on an idle stack; the 5-minute
`requeueDrift` is only the backstop. A spec must therefore never re-read the
Deployment to confirm its own manual edit: that read races the revert (seed
`9999` exposed it as `Expected 1 to equal 3`). OP-E2E-003 proves the edit landed
from the `Update` response (`spec.replicas`, `metadata.generation`) and proves the
operator reverted it by waiting for `metadata.generation` to advance again.

### Notes on dependency tests (007/008)

The tests simulate dependency failures by patching the configured external
hostname to an unreachable value. They do not require a separate infra
namespace.

While unreachable, OP-E2E-007/008 also assert top-level conditions:
`Available=False` (`DependencyNotReady`) and `Degraded=True`
(`DependencyUnreachable`). Both are restored in each spec's `defer`, which then
waits for `Available=True`, `Phase=Ready` **and** no `status.upgrade.operation`.

**Unreachable database endpoint is held by a planner gate (COST-8548).** The database
host and port are migration inputs (`resources.MigrationExecutionID` includes
`DATABASE_SERVICE_HOST/PORT`, `DATABASE_HOST/PORT`), so a change to a *reachable*
database replays the migrations. Before planning, the upgrade planner probes a changed
endpoint with the validation stage's TCP probe. The 007 injection (an unreachable
external host) is therefore held: **no upgrade operation is planned, `koku-api` keeps
serving, and restoring the spec returns to Ready with no recovery request** (the target
identity equals the installed one again). Without the gate the host change planned a
quiesced migration against the unreachable database, left `koku-api` at 0 replicas in
`Migrating`/`UpgradeRetrying` even after the host was restored, and made 008 (and
002/003) fail by cascade. 007 asserts the absence of an operation, which guards the gate
on a live cluster; the cache host (008) is runtime-only for the identity, so it never
plans one. A reachable replacement database (a quiesced migration) is deliberately not a
live spec; it is covered by `TestReachableDatabaseEndpointChangePlansQuiescedMigration`.
A database *binding* change (name, user, credential Secret) or an image change also
replays migrations. Design and tables:
[application-upgrades.md](../design/application-upgrades.md#migration-identity).

### Notes on migration tests (005/005b/006)

- Migration Jobs are keyed on the CMSC application image tag (see table above), via
  the Job annotation `koku.costmanagement.io/image-tag`.
- Helpers wait for a **replacement** Job whose annotation matches the patched tag.
  A prior succeeded Job for an older tag does not satisfy the wait. Since COST-7693 the
  Job starts only after the operator has quiesced the application Deployments and their
  Pods drained, so that wait uses the 10-minute migration budget.
- Tag must **change** from the value on the completed migrate Job annotation.
- **Upgrade (005):** tag must exist in the registry and migrate Job must complete
  within the Job deadline (600s).
- **Downgrade (005b):** schema downgrade may fail (e.g. `768be82` → `5432d06`). A
  started migration may have committed DDL, so the COST-7693 contract is **not**
  "stay on the prior image":
  1. `UpgradeFailed=True` and `RecoveryRequired=True`, `Available=False`
     (`RecoveryRequired`), `Phase=Degraded`; the operation is in stage `RecoveryRequired`
     with `schemaMutationPossible=true` and the source revision in its journal;
  2. `koku-api` is held at **0 replicas** with the failed *target* image retained;
  3. `spec.upgrade.recovery` `ResumePrevious` (bound to the operation ID) → stage
     `RolledBack`: the source image serves again (`Available=True`) while `UpgradeFailed`
     stays `True` and `Phase` stays `Degraded`;
  4. restoring the source tag and submitting a bound `Retry` clears the hold →
     `Phase=Ready`, `UpgradeFailed=False`, `RecoveryRequired=False`, no operation.

  Restoring the image tag alone never clears `RolledBack`; only a bound `Retry` does.
  If the lab database accepts the downgrade, the migration succeeds and the rollout
  completes on the older image (the success branch).
- Tests **restore** the original CMSC image tag in `defer` after each migration spec,
  and that restore recovers any held operation with an explicit `Retry`.

## Order independence and recovery

Ginkgo randomizes spec order, so every spec must start from — and leave behind —
`Available=True`, `Phase=Ready`, no `status.upgrade.operation`, and the baseline spec:

- Each degrading spec restores its own injection in `defer` and waits for that state
  (`waitForCMSCReadyAndNoUpgradeOperation`, or `waitCMSCReadyOrRecoveryAndRecover`
  for specs that can leave an upgrade held).
- "Settled" (`cmscSettledReason`) also requires `status.observedGeneration ==
  metadata.generation`: a spec edit bumps the generation at once, while status keeps
  its previous Ready/`Available=True`/no-operation until the controller reconciles, so
  without this check a restore wait could return before the restored spec was even
  observed and its migration planned.
- `AfterEach` collects forensics **first** if the spec failed, removes a leftover pause
  annotation (failed specs only), then `recoverCMSCToReady`: restores the baseline CMSC
  spec recorded in `BeforeSuite` (keeping the live recovery request so a consumed one is
  not replayed), and if the operation is parked in `RecoveryRequired`/`RolledBack`,
  submits a bound `Retry`. It returns at once when the stack is already settled and the
  spec unchanged.
- A paused CR counts as **settled** for `AfterEach`: `markPaused` leaves `Phase` and
  `Available` untouched, and the Ordered pause container (OP-E2E-001, then 002) needs the
  annotation to survive between its two specs. So `AfterEach` never clears the pause for a
  passing spec, and `cmscSettledReason` does not check it. Instead a failed spec removes
  the annotation (retrying on conflict, without waiting) before recovery, `AfterSuite`
  does the same before its recovery, and the day-one gate (`waitCMSCHealthyGate`, used by
  `BeforeSuite` and `AfterSuite`) fails fast if the annotation is present and waits for the
  controller to stop reporting `Paused=True`, so a run can neither start nor end paused.
  `AfterSuite` repeats the recovery and the gate, so a run ends on the state it started
  from. A pause annotation left by an *aborted earlier run* makes `BeforeSuite` fail
  immediately (nothing in the gate clears it); remove it by hand and re-run:

  ```bash
  oc -n "$NAMESPACE" annotate cmsc "$CMSC_NAME" \
    costmanagementserviceconfigs.service.costmanagement.openshift.io/pause-
  ```

- **Circuit breaker (fail fast).** If the recovery in `AfterEach` (or in `AfterSuite`)
  cannot settle the stack within its budget (`cmscMigrationWait` + `cmscMigrationDeadline`
  = 10m + 10m = 20m), the stack is considered broken (`cmscStackBroken`) and the suite
  stops instead of letting every remaining spec burn another 20 minutes:
  - `AfterEach` collects forensics (for a spec that passed, the recovery failure is the
    first failure, so they are collected then; for a failed spec they were already
    collected once, before the recovery) and calls Ginkgo's `AbortSuite`. Ginkgo permits
    it in an `AfterEach` node: the spec is reported as *aborted* and every remaining spec
    is skipped. Aborting replaces the spec's reported failure, so the abort message repeats
    it. The run prints `CMSC stack is broken: recovery after "<spec>" did not return it to
    Ready within 20m0s: <last reason>. Aborting the suite; the remaining specs are skipped.`
    followed by `First failure of this spec: ...` when the spec itself failed.
  - `AfterSuite` then skips the long recovery wait and the day-one gate, prints
    `CMSC stack was left broken (...)`, logs one non-waiting snapshot of the CMSC phase,
    conditions and upgrade operation, and still removes a leaked pause annotation. If the
    breaker was not tripped but `AfterSuite`'s own recovery fails, it trips the breaker,
    logs the snapshot and fails without running the gate.
  - Worst case after the first stack failure: before, each of the remaining specs (up to
    seven of the eight) could add its own 20 minute recovery wait, then `AfterSuite` added
    another 20 minute recovery plus up to 30 minutes in the gate (three 10 minute waits),
    about 3.5 hours of waiting on top of the specs' own time. Now exactly one 20 minute
    recovery wait (the one that trips) is spent after the first failure that does not
    recover, and `AfterSuite` adds no wait. A failed spec whose recovery succeeds does
    not trip it: the run continues exactly as before. Passing runs are unchanged.
  - The Ordered pause container's `AfterAll` still runs after an abort, so it removes a
    leftover pause annotation (waiting up to `cmscDriftWait`, 6m, for `Paused=False`).
  - The recovery's own API reads and writes still fail the hook immediately (they do not
    trip the breaker); only a settle timeout does.
- Recovery uses `Retry`; it never edits the database. An image-only `Retry` (no schema
  mutation recorded, unchanged migration identities, matching completed receipts) goes
  straight to `RollingOut` with no drain and no Job. Any other `Retry` drains the
  applications and recreates only failed, missing or changed migration Jobs (completed,
  matching receipts are kept). If a recreated migration Job fails, the recovery times out
  and the failure is reported instead of being masked. `Ready` only means the dependencies
  are TCP-reachable and the Secret keys are present; it does not verify database data, so
  check the database state separately.
- To clear a stack left held by an aborted run before starting:

  ```bash
  oc -n "$NAMESPACE" get cmsc "$CMSC_NAME" -o jsonpath='{.status.upgrade.operation.id}{"\n"}'
  oc -n "$NAMESPACE" patch cmsc "$CMSC_NAME" --type merge -p \
    '{"spec":{"upgrade":{"recovery":{"operationID":"<id>","requestID":"manual-1","action":"Retry"}}}}'
  ```

  (restore the original image tags in the spec first — `Retry` applies the requested
  spec).

Verify order independence with two seeds, and single specs in isolation:

```bash
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E -ginkgo.seed=1234 -timeout 60m -ginkgo.timeout 60m
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E -ginkgo.seed=9999 -timeout 60m -ginkgo.timeout 60m
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E -ginkgo.focus='OP-E2E-008' -timeout 15m -ginkgo.timeout 15m
```

Every command here sets both `-timeout` and `-ginkgo.timeout` to the same value. `go test
-timeout` only bounds the test binary; Ginkgo has its own suite timeout (default 1h) that
`-timeout` does not change, so a run longer than an hour would be aborted by Ginkgo even
with `-timeout 2h`.

## Ginkgo labels

Each `Describe` block sets labels for `-ginkgo.label-filter`:

| Label | Specs |
|-------|-------|
| `cmsc` | All CMSC lifecycle specs |
| `pause` | OP-E2E-001/002/004 |
| `drift` | OP-E2E-003 |
| `upgrade` | OP-E2E-005, 005b, 006 |
| `dependency` | OP-E2E-007, 008, 007b, 008b |
| `secret-rotation` | OP-E2E-009 (stub) |

The `upgrade` label runs the two Koku migration specs.

Every filtered run still requires `E2E_CLUSTER=1` (and usually `KUBECTL=oc` on
OpenShift).

## Filtering specs

```bash
export E2E_CLUSTER=1 NAMESPACE=cost-onprem CMSC_NAME=cost-onprem KUBECTL=oc

# Full default suite
make test-e2e-cmsc

# Quick pass — skip ~10–20 min downgrade (005b)
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E \
  -ginkgo.skip='OP-E2E-005b' -timeout 30m -ginkgo.timeout 30m

# By label
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E \
  -ginkgo.label-filter='pause' -timeout 30m -ginkgo.timeout 30m
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E \
  -ginkgo.label-filter='drift' -timeout 30m -ginkgo.timeout 30m
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E \
  -ginkgo.label-filter='dependency' -timeout 30m -ginkgo.timeout 30m

# Upgrade label — 005 and 005b
export E2E_KOKU_UPGRADE_TAG=768be82   # must differ from current CMSC Koku tag
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E \
  -ginkgo.label-filter='upgrade' -timeout 45m -ginkgo.timeout 45m

# Single spec by name
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E \
  -ginkgo.focus='OP-E2E-005b' -timeout 45m -ginkgo.timeout 45m
go test -tags cluster_e2e ./test/e2e/ -run TestCMSCE2E \
  -ginkgo.focus='OP-E2E-007' -timeout 15m -ginkgo.timeout 15m
```

## Prow integration (COST-7699)

Prow wiring for this Go suite is tracked in [COST-7699](https://redhat.atlassian.net/browse/COST-7699)
and is **not** in `openshift/release` yet. Existing operator Prow jobs:
[openshift-ci.md](../openshift-ci/openshift-ci.md). After the stack is Ready
(`SchemaUpToDate=True`, `Available=True`), run `make test-e2e-cmsc` with
`E2E_CLUSTER=1` (see env vars above).

## Related

- [clusterbot-operator-pytest.md](clusterbot-operator-pytest.md) — Cluster Bot deploy + pytest (same namespace; run Go suite after Ready)
- [openshift-ci.md](../openshift-ci/openshift-ci.md) — OpenShift CI (Prow) for this repo
- [COST-7698 Jira](../jira/COST-7698.md)
- [COST-7699](https://redhat.atlassian.net/browse/COST-7699) — Prow CI gate
- [COST-7694](https://redhat.atlassian.net/browse/COST-7694) — blocks OP-E2E-009 (secret rotation)

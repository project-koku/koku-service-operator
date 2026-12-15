# Application upgrades and recovery (COST-7693)

The controller manages application upgrades from CMSC image edits and operator
release changes. Production PostgreSQL upgrades, backups and restores remain
customer-owned. The operator never reverses schema migrations or upgrades the
PostgreSQL engine.

## Image ownership

`spec.upgrade.imagePolicy` has two modes:

- **Pinned** (default): all enabled application images are explicit CMSC pins.
  Operator replacement preserves them and reconciles updated workload templates.
- **FollowOperator**: omitted application images resolve from the operator's
  release. Complete explicit pins win. Omitted Masu inherits the effective Koku
  image; partial overrides fail closed. The default sample (OperatorHub
  example) uses this policy and pins no operand images.

The release is the set of `RELATED_IMAGE_*` variables on the operator
Deployment, written into the CSV by the bundle; without them the embedded
`internal/release/images.json` applies. One operator image therefore serves
upstream and Red Hat bundles ([olm-bundle-testing.md](../development/olm-bundle-testing.md#upstream-and-red-hat-bundles)).

References accept a repository plus tag or SHA-256 digest. A digest takes
precedence over a descriptive tag. The controller resolves defaults in a copy;
it never writes them into the requested spec. Changing the operator's bundle can
therefore change the target without a CMSC generation change.

Automatic release transitions require a declared source bundle in
`internal/release/compatible-from.json` and a complete shipped application
combination. A bundle ID does not certify custom overrides. Unknown source
releases and untested mixtures block before mutation. Administrators can retain
all explicit pins and select their own compatible target instead.

If a target is rejected, the requested CMSC remains unchanged and its other
edits remain pending. The controller continues reconciling the complete last
Ready configuration; a configuration edit already partly applied can therefore
be restored to that checkpoint until the rejected image request is corrected.

Release authors update the image manifest and supported source IDs together,
validate the release pair, and regenerate the bundle. OLM `relatedImages`
contains the same shipped operand references for catalog/mirroring tooling.
A release ID hashes the effective image map, so upstream and Red Hat releases
have distinct IDs and each needs its own `compatible-from.json` entries.
Development database/cache images are outside the application bundle.

## Persisted upgrade operation

A healthy reconciliation records the installed application revision. Status
contains resolved images, migration execution identities, discovered connection
references, and a frozen spec. Secret objects are never copied into status.
Literal environment values supplied in the spec retain the CMSC's access boundary.

Before changing children, the controller checkpoints an operation containing the
source, frozen target, target generation, stage, timestamps and failure state.
A failed status write cannot launch an unjournaled migration. Mid-flight edits
remain pending; restart resumes the recorded target.

Existing installations are adopted only when their images and successful
migration receipts match the requested configuration. If an upgrade was requested
before a baseline could be recorded, restore the installed pins/configuration,
let reconciliation record the baseline, then request the upgrade.

The execution sequence is:

```text
Plan -> [Quiesce -> Migrate] -> Rollout -> Ready
                      failure -> Restore source if schema is untouched
                                -> RolledBack (safe to resume)
                                -> RecoveryRequired (failed target held at zero)
```

UI-only changes and other updates with matching migration receipts use rolling
rollout directly. Migration-bearing changes use maintenance: suspend managed
CronJobs (resumed by the target rollout), scale application Deployments to zero, and wait for application Pods
and earlier migration writers to stop. Database/cache infrastructure remains up.
Target shared configuration is applied after quiescence.

Koku and RBAC migrate/seed Jobs run sequentially. The controller
uses uncached safety reads, retains unfinished/failed Jobs, waits for surviving
Pods, and foreground-deletes completed mismatched receipts with UID preconditions.
Migration identity includes image, command, database endpoint (host and port) and
bindings (name and credential references) / input references and seed revision.
Runtime-only settings (object storage, cache, schedules, retention, logging) and
helper-image changes do not invalidate successful migrations; they roll out without
maintenance. Unknown environment inputs still count.

### Migration identity

The database host and port (`DATABASE_SERVICE_HOST/PORT` for Koku,
`DATABASE_HOST/PORT` for RBAC) **are** migration inputs: they identify which database
the migrations run against (COST-7693 design). Pointing the CR at a different database
therefore replays the idempotent migrations there. A changed endpoint is handled by a
**reachability gate** in the upgrade planner (`databaseEndpointHeld` in
`internal/controller/upgrade_lifecycle.go`) that runs before any operation is planned
and before any child write:

| Requested endpoint | Result | Pinned by |
|---|---|---|
| Same as the installed revision's (host and effective port) | No probe, no gate; ordinary planning | `TestDatabaseProbeRunsOnlyWhenEndpointDiffersFromInstalled` |
| Different and **unreachable** (mistyped, down) | **No operation is planned.** The ordinary stack pass reports `DatabaseReady=False`/`DatabaseUnreachable`, `Available=False`/`DependencyNotReady`, `Degraded=True`/`DependencyUnreachable`, stops before the migration gate and applies no workload, so `koku-api` keeps serving. The gate requeues. | `TestDatabaseEndpointChangeDoesNotPlanUpgrade`, `TestHeldDatabaseEndpointVerdictIsReplayedToValidation` |
| Different and **reachable** (new empty database, restored snapshot, failover) | One quiesced migration is planned as for an image change: `Quiescing`, `SchemaUpToDate=False`/`MigrationPending`, applications drained, Jobs recreated against the **new** host, rollout, Ready. One brief drain is the accepted cost of schema correctness. | `TestReachableDatabaseEndpointChangePlansQuiescedMigration` |

Restoring the original host after an unreachable edit returns straight to Ready with
nothing dangling: the target identity equals the installed one again
(`TestDatabaseEndpointChangeDoesNotPlanUpgrade`). A mistyped host that is later
corrected to the real replacement plans the migration only once it is reachable
(`TestMistypedDatabaseEndpointThenReachablePlansMigrationOnlyOnceReachable`).

How the gate decides:

- The installed endpoint is read from `status.upgrade.installed.spec` (the spec of the
  last Ready revision, i.e. what the stack serves), not from the live migration Jobs, so
  a deleted receipt is never mistaken for an endpoint change. An unreadable installed
  spec fails open (the planner behaves as without the gate).
- The probe is the validation stage's (`probeTCP`, `validationTimeout`, host and port
  with the same 5432 default). Its verdict is replayed to validation for that pass, so a
  flapping endpoint cannot pass a second probe and let the stack apply an unplanned
  change.
- An image change combined with an unreachable endpoint holds **everything** (images,
  replicas) until the endpoint is reachable; both are then planned together
  (`TestImageChangeWithUnreachableDatabaseEndpointHoldsUntilReachable`).
- It does not touch a saved operation (`advanceFrozenUpgrade`, recovery, rollback), the
  first-install and legacy-baseline paths (there is no installed endpoint to compare), or
  a target rejected by `ValidateTransition` (rejected before the gate).

**Not detected:** a database that is restored or recreated **at the same address** keeps
the same identity, so nothing is replayed. Use the procedure below for that case.

Consequence: a database restored from an older snapshot **at the same address** is not
re-migrated, and the recovery actions below cannot repair that state.
`Retry` and `ResumePrevious` act only on an existing upgrade operation in
`RecoveryRequired` or `RolledBack` that is named by `spec.upgrade.recovery.operationID`
(`status.upgrade.operation.id`); a Ready CR has no operation, so they do nothing for
it. For a **held** upgrade, `Retry` is not a guaranteed migration replay either:

- An image-only `Retry` (no schema mutation recorded, unchanged migration identities,
  completed matching receipts) goes straight to `RollingOut`: no writer stop and no
  Job (`TestImageOnlyRecoveryRetrySkipsQuiesceAndMigration`).
- Any other `Retry` drains the applications first (`Recovering` → `Quiescing` →
  `Migrating`) but then recreates only failed, missing or changed Jobs; completed
  matching receipts are kept
  (`TestRetryAfterSchemaRiskDrainsButKeepsCompletedMatchingReceipts`).

`ResumePrevious` attests an externally restored source. To force a replay after a
snapshot restore, follow
[Replaying migrations after a snapshot restore](#replaying-migrations-after-a-snapshot-restore-operator-assisted) — the
Ready-CR procedure when no operation is active, or its held-operation branch (an
operation-bound `Retry`) when one is.

Mounted migration input changes require a script/seed revision.
If a replacement operator changes those execution inputs during a saved
operation, execution stops before target ConfigMaps or Jobs are changed. The
operation enters rollback/recovery; an explicit Retry creates a new plan using
the replacement operator's inputs.

### Replaying migrations after a snapshot restore (operator-assisted)

The restore itself, and verifying that the restored database is consistent, are the
administrator's responsibility and happen **outside** the operator; the operator only
replays the idempotent migrations once a migration Job is missing. The applications are
down for the whole sequence. This is operator-assisted maintenance, not a substitute
for an application backup. The order matters: until a replay is planned and quiesced the
applications keep serving (a `RolledBack` operation serves the source), so stop the
writers **before** the restore.

The steps below apply as written only when **no upgrade operation is active**
(`status.upgrade.operation` is empty, a Ready CR). For a held operation
(`RecoveryRequired` or `RolledBack`) see [the held-operation branch](#held-operation-branch).

1. **Pause** reconciliation. While paused the operator writes no child resource and
   does not revert manual edits:
   `oc annotate cmsc <name> -n <ns> costmanagementserviceconfigs.service.costmanagement.openshift.io/pause=true`
2. **Wait for a fresh `Paused=True`.** The annotation is only read at the start of a
   pass, and a pass already running can still apply normal replicas after your manual
   drain, even during the restore. `oc wait` reads the *stored* status, so it cannot tell
   a stale `Paused=True` from an earlier pause (the controller clears it in memory at the
   start of a resumed pass and persists that only when the pass ends) from a new one.
   If the CR was paused before and `status.conditions` still shows `Paused=True`, first
   remove the annotation and wait for the resumed pass to finish, then pause again:

   ```sh
   oc annotate cmsc <name> -n <ns> costmanagementserviceconfigs.service.costmanagement.openshift.io/pause-
   oc wait --for=condition=Paused=False cmsc/<name> -n <ns> --timeout=120s
   oc annotate cmsc <name> -n <ns> costmanagementserviceconfigs.service.costmanagement.openshift.io/pause=true
   ```

   (Run the `Paused=False` wait only when `Paused=True` is already stored; if the
   condition is absent it would time out.) Then wait for the new `Paused=True`:
   `oc wait --for=condition=Paused cmsc/<name> -n <ns> --timeout=120s`. With
   `Paused=False` or no condition beforehand, a `True` can only come from a pause pass,
   and the controller runs one worker per operator (`MaxConcurrentReconciles` is not
   overridden, so controller-runtime's default of 1 applies), so that pass started after
   the annotation and after any earlier pass finished.
3. **Stop the writers by hand.** Scale every operator-managed application Deployment to
   zero and suspend every operator-managed CronJob, then wait until no application Pod or
   CronJob-created Job is running:

   ```sh
   oc -n <ns> scale deploy -l app.kubernetes.io/instance=<name> --replicas=0
   oc -n <ns> get cronjob -l app.kubernetes.io/instance=<name> -o name \
     | xargs -r -I{} oc -n <ns> patch {} --type merge -p '{"spec":{"suspend":true}}'
   ```

4. **Restore the database** and verify it (outside the operator).
5. **Delete the completed migration Job(s)**: `<name>-koku-migrate` and
   `<name>-rbac-migrate`.
6. **Resume** by removing the pause annotation.

On resume the first pass only plans the replay (`SchemaUpToDate=False`,
`MigrationPending`) and writes no child resource, so nothing scales the applications
back up or touches the restored schema first. The Job is then recreated while the
applications are still at zero, and the rollout restores replicas and schedules. This
is controller behavior, pinned by `TestPausedRestoreResumePlansQuiescedReplayBeforeAnyChildWrite`
(`internal/controller/upgrade_lifecycle_test.go`), which also asserts `Paused=True`
while paused. Without the pause, deleting a Job on a serving stack gives the same
quiesced replay (`TestDeletedMigrationReceiptPlansQuiescedReplay`), but the applications
keep writing until it is planned, so it does not replace stopping the writers before a
restore.

#### Held-operation branch

With an active operation, `reconcile()` routes to the upgrade state machine, so deleting
the completed Jobs and resuming does **not** replay anything: the operation stays held.
Do not use the receipt-deletion shortcut alone. Follow steps 1–5 above (pause, wait for
a fresh `Paused=True`, stop writers, restore, delete `<name>-koku-migrate` and
`<name>-rbac-migrate`), then submit an operation-bound `Retry` and resume:

```sh
oc -n <ns> patch cmsc <name> --type merge -p \
  '{"spec":{"upgrade":{"recovery":{"operationID":"<status.upgrade.operation.id>","requestID":"<fresh-id>","action":"Retry"}}}}'
oc -n <ns> annotate cmsc <name> costmanagementserviceconfigs.service.costmanagement.openshift.io/pause-
```

The request is processed when reconciliation resumes. Because the receipts are missing,
the `Retry` is not image-only: it passes `Recovering` → `Quiescing` → `Migrating`, the
Jobs are recreated, and the CR returns to Ready with no operation. Without deleting the
receipts, the same `Retry` on an operation with no recorded schema mutation and
unchanged migration identities is image-only and replays nothing. Both are pinned by
`TestHeldOperationBoundRetryAfterReceiptDeletionReplaysMigration`.

## Automatic rollback and explicit recovery

Before creating a migration, status records that schema mutation is possible.
This marker survives Job deletion, missing Pod logs and controller restart.

On failure, the operator preserves the requested CMSC pins. Subsequent
reconciles keep the failed target image/configuration on stopped Deployments
when schema mutation may have occurred; they do not silently replace the target
with the source revision.

- If no migration could have executed, the operator resumes and verifies the
  previous release automatically. `Available=True` can coexist with
  `UpgradeFailed=True`: the source works, but the requested target failed.
- If a migration may have committed changes, target images are retained with
  replicas held at zero. `RecoveryRequired=True` prevents either old or target
  processes from running against an unknown schema. The source revision remains
  in operation status for an explicit `ResumePrevious`; image tags do not
  restore database schema.

Maintain and verify daily database backups, and confirm the restore procedure
before starting an upgrade. After inspecting or restoring the database, submit
a recovery request bound to the failed operation. Use a new request ID for each
deliberate attempt:

```yaml
spec:
  upgrade:
    recovery:
      operationID: <status.upgrade.operation.id>
      requestID: repair-attempt-1
      action: Retry
```

**Retry** accepts the currently requested target, retains the original source
checkpoint, and removes failed migration Jobs only after writer exclusion. A
forward-fix image can be selected before submitting the request.

**ResumePrevious** is an explicit administrator confirmation that external
repair/restore made the recorded source configuration and connection references
safe again. It resumes that source without reverse migrations. A restored
endpoint with different bindings can instead be supplied as an explicit Retry
target. An image edit or operator restart alone never clears a rollback or
recovery hold; submit Retry when ready to attempt another target.

For customer recovery steps, including first-install migration failures, see the
[application upgrade recovery runbook](../operations/application-upgrade-recovery.md).

`spec.upgrade.timeoutSeconds` defaults to 7200. Expiry requests rollback, but
never force-deletes active migrations or terminating Pods. Source restoration
that exceeds its deadline enters `RecoveryRequired`. Active migration writers
and the explicit recovery drain barrier keep `RollingBack` waiting even after
the deadline. An expired drain reports `RollbackDrainStalled` in `Degraded` and
a warning Event; inspect active Pods and Jobs while the operator continues to
wait. A completed `RolledBack`
hold continues source drift correction without a restoration deadline. The ordinary
readiness timeout does not prematurely abort a journaled upgrade or a graceful
old-Pod shutdown; a steady-state old Pod becomes Degraded only after its
one-hour termination budget plus the five-minute readiness margin.
First-install migration failure retains its Job and sets
`RecoveryRequired=True`; there is no previous installed application revision to
restore. After the database is repaired, explicitly remove the failed Job to
retry the current CMSC image pins.

## Rollout and completion

All application Deployment builders set explicit strategies:

- Stateless services: `maxSurge: 25%`, `maxUnavailable: 25%`.
- Workers and Beat: `maxSurge: 0`, `maxUnavailable: 1`.

Celery commands use `exec` so SIGTERM reaches the worker. Worker termination
has a one-hour grace budget for warm shutdown; application task acknowledgement
and redelivery semantics still determine behavior after a forced node/process
failure. Beat publishes a startup PID file for readiness. The controller waits
for old Beat Pods to terminate before applying a changed template, providing
stop-before-start behavior beyond rollout percentages alone.
The Koku API serves report uploads, so its termination grace covers the upload
timeout plus a margin for in-flight requests.

Readiness uses application endpoints where available.
Completion checks every enabled application Deployment, including UI, workers,
Beat: target images, intended replica count, observed generation,
updated/ready/available replicas and old ReplicaSet Pod termination. Zero-replica
queues must have no remaining active Pods. Percentage settings alone do not
promise zero downtime; schema maintenance deliberately interrupts service.

## Monitoring and verification

Monitoring objects are still reconciled while an operation is blocked.
Conditions and warning Events report the failed migration Job name and UID;
restarts do not repeat a failure Event, and a new failed retry is reported.
Upgrade-specific metrics and alerts follow the operator monitoring fix
(COST-8519).

Regression tests cover release selection/edges, unchanged-generation operator
replacement, checkpointing and frozen targets, quiescence, successful sequential
migration/rollout, automatic rollback before schema mutation, failure retention,
explicit forward repair/source recovery, singleton Beat replacement and complete
workload readiness. Live release-pair, rollback and BYOI restore qualification
remain acceptance verification; unit/envtest results are not evidence of an
external PostgreSQL engine support matrix or backup/restore RTO/RPO.

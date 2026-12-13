# Operator support for direct Koku uploads

[COST-8653](https://redhat.atlassian.net/browse/COST-8653) adds an Ingress-compatible Koku backend in [Koku PR #6513](https://github.com/project-koku/koku/pull/6513). This follow-up adds an opt-in, reversible gateway switch. A later change will retire legacy resources after the last acknowledged upload drains.

## Acceptance criteria

| ID | Scenario | Expected operator behavior |
| --- | --- | --- |
| O1 | Existing CR or `spec.ingress.backend: ingress` | The gateway serves the legacy Ingress backend. Existing CRs receive the same effective default. |
| O2 | `spec.ingress.backend: koku` | The regular Koku API Deployment serves uploads. It enables `ONPREM_DIRECT_UPLOAD`, inherits the Ingress profile or CR override for compressed upload size, and runs one more replica than the profile default unless the CR sets API replicas. No separate upload Deployment or Service is created. |
| O3 | Preparing the new backend | Apply the Koku API NetworkPolicy before changing the API pods. On the API port it admits only the gateway and the Koku processor, which already rely on the API trusting `X-Rh-Identity`. The policy adds gateway access to the probe port for the public readiness path. Preserve JWT validation and replacement of `X-Rh-Identity`. |
| O4 | Selected Koku image lacks the upload route or its deployment is unavailable | Keep the previous functioning gateway config during an upgrade. Hold first-install readiness until the Koku backend is ready. A generic Koku health probe can pass on an old image, so also check the upload route's capability. |
| O5 | Compatible backend ready | Route only the CMMO upload and readiness paths to the Koku API. Preserve `POST /api/ingress/v1/upload`, limits and upload timeouts. Report the API rollout in `IngressReady`. |
| O6 | Rollback to Ingress | Restore the previous gateway backend. Keep the legacy Deployment, listener, Kafka topic and storage prerequisites through the opt-in phase. The OCP worker can finish uploads already accepted into the Koku staging bucket. |

## Reconcile order

1. Add the backend field to the [CR API](../../api/v1alpha1/costmanagementserviceconfig_types.go) and regenerate the CRD and OLM bundle. Existing settings continue to specify upload limits and deployment sizing.
2. Configure the [Koku API Deployment](../../internal/resources/koku.go) when the Koku backend is selected: enable the endpoint, set the upload cap, add one replica, and extend Gunicorn's graceful timeout and the pod's shutdown grace to the gateway's upload timeout. Uploads spool to the API's existing `/tmp` volume.
3. Apply the Koku API NetworkPolicy from the core services phase before the API Deployment. The general policy pass runs later, in edge reconciliation, so the core phase applies this policy itself when the Koku backend is selected.
4. Check both the normal Koku health probe and the enabled upload route before declaring the API rollout ready. A loopback request to the enabled upload route can verify the current Koku contract of `405` with `Allow: POST` for a non-POST request. An image without the route stalls the API rollout, and the gateway keeps its previous configuration. Retarget the public readiness URL only after the rollout completes. Update the [Envoy template](../../internal/resources/envoy.go).
5. Keep the old listener in place during and after the opt-in switch. Ownership of the final drain, including a separate upload bucket when the CR overrides the Koku bucket, belongs to the retirement change.

## Verification

| Layer | Checks |
| --- | --- |
| Resource tests | Default selection, unchanged default API, upload env, replica increment and CR overrides, startup capability probe, shutdown grace, policy rules, exact routes and clusters, unchanged JWT configuration |
| Controller tests | Policy before the API Deployment, no route switch before the API rollout completes, readiness reason, rollback, no deletion of legacy workloads or storage dependencies |
| Beaker `beaker-0` | Deploy a Koku image built from the reviewed PR head. Exercise an unchanged CMMO, rejected invalid JWTs, source isolation, ingress-policy enforcement, accepted upload to visible Cost data, broker outage recovery, and rollback while an old and a new report are in flight. |

The retirement change will verify that the old announce consumer has drained and remove the Kafka dependency from the operator. It will also cover fresh installations without Kafka.

> **Outcome (COST-8653):** Kafka, the Listener, and Ingress were removed without an upload drain. Moving from Beta to GA is a reinstall, so no in-flight announce messages are carried over.

## Implementation details

- The rendered gateway config gives the direct upload an exact path match before the legacy prefix. Other Ingress endpoints still use Ingress during the transition. The public readiness path points at the Koku probe server after the backend is ready.
- Use a startup probe for the loopback upload capability check and a separate ordinary Koku readiness probe. This keeps health polling independent of whether long uploads are occupying the API workers.
- The API keeps its threaded Gunicorn workers. With threaded workers, Gunicorn's worker timeout is a heartbeat and Koku's request soft timeout is inactive, so a long upload is limited by the gateway's upload timeout. Envoy's route timeout starts only after the request body has arrived, so the upload route also sets `max_stream_duration` to the same value. That bounds the whole request, including a slow body, and keeps a slow client from holding a shared API thread past the shutdown grace. Set the upload cap from the existing Ingress profile or override. Derive Gunicorn's graceful timeout and the pod shutdown grace from the gateway's upload timeout.
- The first version of this change used a dedicated upload Deployment. The shared API replaces it because retiring Ingress and Kafka frees more capacity than one API replica needs. See the rollout plan in [Koku PR #6513](https://github.com/project-koku/koku/pull/6513) (`docs/architecture/onprem-direct-upload/plan.md`) for the sizing reasoning and the remaining capacity checks.
- On rollback, the API keeps serving the endpoint until its own rollout completes, so terminating Envoy pods can finish requests already routed there. The legacy retirement change owns cleanup after the cutover and drain.
- Resource and controller tests run with the current Go toolchain and existing envtest binaries in the isolated worktree. API additions are generated into the standalone CRD and OLM bundle. There are no new dependencies.

### Local evidence

- `make test` passed with Kubernetes 1.33 envtest, with 96.7% statement coverage in `internal/resources`. `bin/golangci-lint run ./...` reported zero issues. The CRD and OLM bundle were regenerated with the backend field and passed bundle validation; the shared API change does not alter the API types.
- Three deliberate regressions failed the intended tests: skipping the API policy in the core services phase (`TestReconcileCoreServices_UploadPolicyFailurePreventsAPIChange`), gating the cutover on the Ingress Deployment instead of the API rollout (`TestReconcileWorkers_OptInKokuUploadCutover`), and dropping the extra API replica (`TestKokuAPIDeployment_ServesDirectUploads`).
- The exact Python startup probe accepted `405` with `Allow: POST` from a local HTTP server and rejected four mismatched responses.
- Beaker verification of the shared API layout is pending: a maximum-size upload through the gateway and concurrent uploads alongside Cost report queries.

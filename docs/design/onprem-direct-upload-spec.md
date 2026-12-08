# Operator support for direct Koku uploads

[COST-8653](https://redhat.atlassian.net/browse/COST-8653) adds an Ingress-compatible Koku backend in [Koku PR #6513](https://github.com/project-koku/koku/pull/6513). This follow-up adds an opt-in, reversible gateway switch. A later change will retire legacy resources after the last acknowledged upload drains.

## Acceptance criteria

| ID | Scenario | Expected operator behavior |
| --- | --- | --- |
| O1 | Existing CR or `spec.ingress.backend: ingress` | The gateway serves the legacy Ingress backend. Existing CRs receive the same effective default. |
| O2 | `spec.ingress.backend: koku` | The operator creates a dedicated upload Deployment from the compatible Koku image and uses the same credentials and service dependencies as Koku. The upload pod enables `ONPREM_DIRECT_UPLOAD` and inherits the Ingress profile or CR override for compressed upload size. |
| O3 | Preparing the new backend | Apply the gateway-only ingress policy before creating an upload pod or Service. Its workload labels and ports must exclude it from any broader allow policy and any public Route. Preserve JWT validation and replacement of `X-Rh-Identity`. |
| O4 | Selected Koku image lacks the upload route or its deployment is unavailable | Keep the previous functioning gateway config during an upgrade. Hold first-install readiness until the Koku backend is ready. A generic Koku health probe can pass on an old image, so also check the upload route's capability. |
| O5 | Compatible backend ready | Route only the CMMO upload and readiness paths to Koku. Preserve `POST /api/ingress/v1/upload`, limits and upload timeouts. Report upload backend readiness in `IngressReady`. |
| O6 | Rollback to Ingress | Restore the previous gateway backend. Keep the legacy Deployment, listener, Kafka topic and storage prerequisites through the opt-in phase. The OCP worker can finish uploads already accepted into the Koku staging bucket. |

## Reconcile order

1. Add the backend field to the [CR API](../../api/v1alpha1/costmanagementserviceconfig_types.go) and regenerate the CRD and OLM bundle. Existing settings continue to specify upload limits and deployment sizing.
2. Add a dedicated Deployment, ClusterIP Service and gateway-only NetworkPolicy. Reuse the [Koku deployment settings](../../internal/resources/koku.go) for database, object store and broker access. Configure a bounded temporary volume and match the gateway's request timeout. Verify bundled database and cache policy allow lists for lab installs.
3. Apply the upload NetworkPolicy from the worker reconciliation phase before creating the Deployment. Today [worker reconciliation precedes edge reconciliation](../../internal/controller/costmanagementserviceconfig_controller.go#L310-L320), and the general policy pass runs in edge reconciliation. The upload deployment's readiness gate must therefore include its own earlier policy application.
4. Check both the normal Koku health probe and the enabled upload route before declaring the selected deployment ready. A loopback request to the enabled upload route can verify the current Koku contract of `405` with `Allow: POST` for a non-POST request. The enabled route returned this signal in the local Koku smoke run. The operator test must also show that an image without the route cannot pass. Retarget the public readiness URL only after the selected backend is serving. Update the [Envoy template](../../internal/resources/envoy.go) and the [rollout deployment list](../../internal/resources/rollout.go).
5. Keep the old listener in place during and after the opt-in switch. Ownership of the final drain, including a separate upload bucket when the CR overrides the Koku bucket, belongs to the retirement change.

## Verification

| Layer | Checks |
| --- | --- |
| Resource tests | Default selection, dedicated selectors and ports, gateway-only ingress, temporary storage, timeout and size overrides, exact routes, unchanged JWT configuration |
| Controller tests | Policy before pod, no route switch to an unready or incompatible image, selected backend readiness, rollback, no deletion of legacy workloads or storage dependencies |
| Beaker `beaker-0` | Deploy a Koku image built from the reviewed PR head. Exercise an unchanged CMMO, rejected invalid JWTs, source isolation, ingress-policy enforcement, accepted upload to visible Cost data, broker outage recovery, and rollback while an old and a new report are in flight. |

Kafka becomes optional for Cost-only installs after the old announce consumer drains and the remaining ROS-related Kafka call sites are gated. That change will also cover fresh installations without Kafka.

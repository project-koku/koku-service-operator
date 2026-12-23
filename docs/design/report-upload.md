# Report upload (ingest) path

How a cost report from the Cost Management Metrics Operator (CMMO) reaches Koku in an
operator-managed install, and which `CostManagementServiceConfig` (CMSC) fields and
operator resources are involved.

There is no Kafka, no Koku Listener and no `insights-ingress` service. The Koku API
receives uploads itself, stages them in object storage, and the OCP Celery worker
processes them (COST-8653). The design and rollout history is in
[onprem-direct-upload-spec.md](onprem-direct-upload-spec.md). How the caller is
authenticated is in [identity-and-rbac.md](identity-and-rbac.md).

## Path

```mermaid
sequenceDiagram
  autonumber
  participant C as CMMO (reporting cluster)
  participant R as OpenShift Route (HAProxy)
  participant E as Envoy gateway
  participant A as Koku API pod
  participant S as Object storage (Koku bucket)
  participant W as OCP Celery worker

  C->>R: POST /api/ingress/v1/upload (Bearer, multipart "file")
  R->>E: edge TLS terminated, route timeout
  E->>E: jwt_authn + Lua: X-Rh-Identity (ServiceAccount)
  E->>A: upload route: timeout + max_stream_duration
  A->>A: identity, size and media checks, read manifest
  A->>A: find a ready source for the manifest's cluster_id
  alt no ready source
    A-->>C: 409
  else
    A->>S: tarball, then receipt, then pending marker
    A->>W: enqueue register task (OCP queue)
    A-->>C: 202 + x-rh-insights-request-id
  end
  W->>S: register the marker as a staging row, claim it (2 h lease)
  W->>W: extract, process line items, summarize
```

CMMO's connectivity check posts `test=test` (as JSON or as a form field), and the API
answers 200 without staging anything. The report goes in the multipart field `file`
(`upload` is also accepted).

## Responses

From `koku/api/onprem_upload.py` (Koku):

| Status | When |
|---|---|
| 200 | Connectivity probe (`test=test`) |
| 202 | Report staged; body has `request_id`, header `x-rh-insights-request-id` |
| 400 | Malformed request, invalid probe, no report file, or an archive without a valid manifest |
| 401 | No valid gateway identity |
| 409 | No ready source for the report's cluster ID (create the OpenShift source first) |
| 411 / 413 | Missing `Content-Length` / report larger than the upload limit |
| 415 | Request not `multipart/form-data` (or a JSON / form probe), or report part not `application/vnd.redhat.hccm.tar+tgz` |
| 503 | Object storage write failed; retryable |

Envoy answers 401 itself for a missing or invalid token, before the API is reached.

## Staging and processing (Koku)

An accepted upload is written to Koku's object-storage bucket under
`<warehouse path>/ingress_staging/`:

- the tarball at `<org>/<cluster>/…`;
- a receipt under `by_request/`;
- a pending marker under `pending/`, written last.

The pending marker is what makes the upload durable: it's written last, and the API
answers 202 only after it.

The API then queues a register task on the OCP queue. Celery beat backs that up:

| Beat task | Schedule | Purpose |
|---|---|---|
| `reconcile_ingress_staging` | every minute | Registers pending markers (up to 1000 per run), and re-queues rows a worker has not finished |
| `expire_ingress_staging` | hourly | Deletes processed staging rows older than 7 days, with their tarballs and receipts |

A worker holds a staging row for 2 hours (`INGRESS_STAGING_LEASE`). If the worker dies,
the row is picked up again after that. A hard kill (OOM, eviction, Celery time limit)
counts as an attempt; after `MAX_UPDATE_RETRIES` (5) the row is marked `FAILED` and isn't
re-queued, and the hourly expiry keeps it and its objects. Koku has no replay command:
find failed rows in `reporting_common_ingress_staging_payload` (`state` = `FAILED`,
`last_error`). After the line items are queued, a 24-hour hand-off lease stops a
backed-up queue from looking like a dead worker. Code:
`koku/masu/external/downloader/ocp/payload_landing/` (Koku).

## What the operator configures

| Resource | Upload-related settings | Code |
|---|---|---|
| Koku API Deployment | `ONPREM_DIRECT_UPLOAD=true`, `ONPREM_UPLOAD_MAX_BYTES`, Gunicorn `GRACEFUL_TIMEOUT`; termination grace of at least the upload timeout + 20 s; a startup probe that requires the image to answer `HEAD /api/ingress/v1/upload` with `405` and `Allow: POST` | [`koku_upload.go`](../../internal/resources/koku_upload.go) |
| Envoy gateway | Exact route `/api/ingress/v1/upload` to the Koku API, with the upload timeout, `max_stream_duration` and a per-try timeout; `/api/ingress/ready` to the API's health port (`/readyz`). Every route requires a valid JWT | [`envoy.go`](../../internal/resources/envoy.go) |
| API Route | Edge TLS; HAProxy timeout from the sizing profile | [`profile-sizing-maps.md`](profile-sizing-maps.md) |
| OCP Celery worker | Processes the staged reports; sized by the profile | [`profiles.go`](../../internal/resources/profiles.go) |

The upload is served by the Koku API Deployment that also serves the REST API. There is
no separate upload Deployment.

### CMSC fields

| Field | Effect | Default |
|---|---|---|
| `spec.ingress.maxUploadSize` | Compressed upload cap (`ONPREM_UPLOAD_MAX_BYTES`) | Sizing profile value |
| `spec.auth.envoy.uploadTimeout` | Envoy route timeout and `max_stream_duration` for `/api/ingress/v1/upload`. Koku rounds up to whole seconds and adds 10 s for Gunicorn `GRACEFUL_TIMEOUT` and 20 s for the minimum API pod termination grace | Sizing profile value |
| `spec.auth.envoy.uploadPerTryTimeout` | Envoy per-try timeout on the upload route | Sizing profile value |
| `spec.costManagement.api.replicas` | API pods that accept uploads. An explicit value, including `0`, is used as is; `0` means nothing accepts reports | Unset: sizing profile value + 1, because the API also serves uploads ([`koku.go`](../../internal/resources/koku.go)) |

The profile values (upload size, Envoy timeouts, HAProxy route timeout) are in
[profile-sizing-maps.md](profile-sizing-maps.md). If `uploadTimeout` exceeds the route
timeout, raise the route timeout too ([production.md](../install/production.md)).

### Status

`IngressReady` reports whether the Koku API Deployment that serves uploads is ready. It's
set by the workers phase, before the gateway and Route are reconciled
([status-model.md](status-model.md)), so it doesn't show that CMMO can reach the endpoint:
check `GatewayReady` (for example `RouteNotAdmitted`) and `Available` as well.

| Value | Reason | Meaning |
|---|---|---|
| `True` | `IngressReady` | The Koku API Deployment, which serves uploads, is ready |
| `False` | `WaitingForKokuUpload` | The API rollout is in progress, or the image fails the upload startup probe |
| `False` | `KokuAPIScaledToZero` | `spec.costManagement.api.replicas` is `0` |

## CMMO settings

Point CMMO at the gateway Route ([cmmo.md](../install/cmmo.md)):

| CMMO field | Value |
|---|---|
| `spec.api_url` | `https://<gateway host>` |
| `spec.upload.ingress_path` | `/api/ingress/v1/upload` |
| `spec.upload.upload_timeout` | Match the gateway upload timeout in [whole seconds](../install/cmmo.md#upload-timing) |
| Authentication | Service-account client credentials from the reporting Keycloak client |

## Troubleshooting

| Symptom | Check |
|---|---|
| CMMO gets 409 | The OpenShift source for that cluster ID exists and is ready (`/api/cost-management/v1/sources/`) |
| CMMO gets 401 | Token issuer and audience match `spec.auth.keycloak`; the reporting client has the `rh_service_account` mapper ([identity-and-rbac.md](identity-and-rbac.md)) |
| CMMO gets 413 | `spec.ingress.maxUploadSize` against the report size |
| CMMO gets 504 or a reset | `spec.auth.envoy.uploadTimeout` and the HAProxy route timeout |
| 202 but no data in reports | OCP worker logs and restarts (`OOMKilled` holds a report for the 2-hour lease); a `FAILED` row in `reporting_common_ingress_staging_payload` after 5 attempts; masu and Celery beat running |
| `IngressReady=False/WaitingForKokuUpload` for a long time | Koku API pod events: a failing startup probe means the Koku image predates the direct upload endpoint |

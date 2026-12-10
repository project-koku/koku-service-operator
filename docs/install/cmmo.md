# Configure Cost Management Metrics Operator (CMMO)

How to point **Cost Management Metrics Operator** on a reporting cluster at the
Cost Management instance this operator deployed — not at `console.redhat.com`.

CMMO is a **separate** product. This operator does not install or manage it.

Keep Resource Optimization collection disabled in CMMO for this installation;
the operator does not deploy ROS APIs.

### Upload URL status

| Item | Status |
|------|--------|
| `api_url` must be **HTTPS** against this instance's gateway Route | **Required** for production (in transit). Never use `http://`. |
| `upload.validate_cert: true` | **Required** for production; trust the gateway (and token URL) certs |
| `api_url` + `ingress_path` values below | **Lab-validated** against this operator's Envoy gateway (`scripts/setup-cost-mgmt-tls.sh`). Working path for beta/lab. |
| Certified CMMO support contract for GA | **Open** — confirm with CMMO owners before a GA install |

Until that confirmation lands, treat the path as the supported **operator-side**
upload target, not a CMMO product commitment.

## What CMMO talks to

Uploads go through the **Envoy gateway Route**, which only matches path `/api`
and sends uploads to the selected backend. Insights Ingress is the default. Edge TLS on that Route is
documented under [production.md](production.md#tls).

| Piece | Value |
|-------|--------|
| Gateway host | `{cr-name}-gateway-{namespace}.{apps-domain}` |
| `spec.api_url` | `https://<gateway-host>` — **HTTPS, no path**, not `console.redhat.com` |
| `spec.upload.ingress_path` | `/api/ingress/v1/upload` |
| Resulting upload URL | `https://<gateway-host>/api/ingress/v1/upload` |
| Auth | Keycloak `client_credentials` (CMMO `authentication.type: service-account`) |
| JWT audiences Envoy accepts | `cost-management-operator`, `cost-management-ui` |

Find the host:

```bash
oc -n "$NAMESPACE" get route -l app.kubernetes.io/component=gateway \
  -o jsonpath='{.items[0].spec.host}{"\n"}'
```

## Opt in to the direct Koku backend

For a test installation, pin a Koku image that implements the direct upload API in `spec.costManagement.api.image` and set `spec.ingress.backend` to `koku`. See the [cutover design](../design/onprem-direct-upload-spec.md) and [Koku endpoint PR](https://github.com/project-koku/koku/pull/6513).

The Koku API Deployment serves uploads and runs one more replica than the profile default. The operator checks the route in the new image before changing the gateway. If `IngressReady` reports `WaitingForKokuUpload`, check the Koku API pods' startup probe and verify the selected image. CMMO uses the same public URL, credentials and upload configuration. The direct endpoint returns `409` until the cluster source is available to the authenticated org.

Set `spec.ingress.backend` to `ingress` to route uploads back to Insights Ingress. Keep the legacy Kafka and storage prerequisites during this opt-in phase. Accepted direct uploads continue through Koku's staging worker.

## Keycloak client for CMMO

Create a confidential client in the same realm the Cost Management CR uses
(samples: `kubernetes`) with the **client credentials** grant. The access token
must be accepted by Envoy (audience in `spec.auth.keycloak.audiences`). Realm
and claim setup: [keycloak.md](keycloak.md).

On **each reporting cluster**, store that client in a Secret. CMMO’s field
names use underscores:

| Key | Required |
|-----|----------|
| `client_id` | Yes |
| `client_secret` | Yes |

```bash
# On the reporting cluster, in the namespace where you install CMMO
oc -n costmanagement-metrics-operator create secret generic cost-management-auth-secret \
  --from-literal=client_id='<cmmo-client-id>' \
  --from-literal=client_secret='<cmmo-client-secret>'
```

Token URL (replace host and realm):

`https://<keycloak-issuer-host>/realms/kubernetes/protocol/openid-connect/token`

Use the same issuer host that matches `spec.auth.keycloak.issuerURL` (or `url`
when issuer is derived from it).

## RBAC for the CMMO service account

| Capability | What is required |
|------------|------------------|
| Ingress upload (`202 Accepted`) | Valid JWT + identity (`org_id`, `account_number`, matching `aud`). No RBAC role. |
| Source create (`create_source: true`) | RBAC **Sources administrator** (`sources:*:*`) on the principal the gateway sees |

The operator uses `rbac-mini` for authorization. There is no User Access
“create principal” action: `/api/rbac/v1/principals/` is list-only, and adding
an unknown username to a group returns 400 until the principal exists.

1. Create the Keycloak CMMO client and claim mappers as in
   [keycloak.md](keycloak.md#cmmo-client_credentials).
2. Decode a client-credentials access token and note the username Envoy uses
   (`preferred_username`, else `sub`). Labs often map this to
   `cost-mgmt-operator`. Keycloak’s internal user is typically
   `service-account-<client-id>` — bind the JWT username, not that internal
   name, unless they match.
3. If the gateway username is a user in the organization's Keycloak group,
   enable `spec.rbac.keycloakSync` and let the sync create its principal. Then,
   as a human org-admin, open User Access (or the RBAC API) and bind that
   principal to a group with **Sources administrator** only. rbac-mini does
   not create principals when `/access/` is called, so a gateway-only service
   account cannot be added through this flow.
4. If `spec.rbac.keycloakSync` is enabled and the gateway username is not a
   Keycloak user (common with a `preferred_username` mapper), set
   `spec.rbac.keycloakSync.pruneOrphans: false`. Sync skips
   `service-account-*` usernames; with prune left at the default `true` (and
   the usual ~15-minute schedule), each run can delete the gateway principal
   and its group membership. Turning prune off keeps the bind, but orphaned
   Keycloak users for that org are no longer cleaned up automatically.

rbac-mini's group member endpoint rejects unknown usernames, and Keycloak sync
skips `service-account-*` identities or cannot see a mapped gateway-only
username. There is not yet a supported customer path to materialize that
principal; track the gap under [COST-8231](https://redhat.atlassian.net/browse/COST-8231)
/ [COST-8648](https://redhat.atlassian.net/browse/COST-8648).

## CostManagementMetricsConfig

Install CMMO from OperatorHub on the reporting cluster (OpenShift documentation
for that operator), then apply a config. Example:

```yaml
apiVersion: costmanagement-metrics-cfg.openshift.io/v1beta1
kind: CostManagementMetricsConfig
metadata:
  name: costmanagementmetricscfg
  namespace: costmanagement-metrics-operator
spec:
  # Must be THIS instance's gateway. Empty/default uploads to console.redhat.com.
  api_url: "https://cost-management-minimal-gateway-cost-onprem.apps.cluster.example.com"

  authentication:
    type: service-account
    token_url: "https://keycloak-keycloak.apps.cluster.example.com/realms/kubernetes/protocol/openid-connect/token"
    secret_name: cost-management-auth-secret

  upload:
    upload_toggle: true
    upload_cycle: 360
    ingress_path: /api/ingress/v1/upload
    # Production: true, with a CA that trusts the gateway Route.
    # Lab self-signed only: false.
    validate_cert: true

  prometheus_config:
    service_address: "https://thanos-querier.openshift-monitoring.svc:9091"
    skip_tls_verification: false
    collect_previous_data: true
    context_timeout: 120
    disable_metrics_collection_cost_management: false
    disable_metrics_collection_resource_optimization: true

  source:
    create_source: true
    check_cycle: 1440
    sources_path: /api/cost-management/v1/
    name: ""
```

Set `disable_metrics_collection_resource_optimization: true` for beta.

`validate_cert: false` appears in the lab script for self-signed Keycloak and
must not be copied into production. Trust the gateway and token URL
certificates instead.

## Do not

- Do not run `scripts/setup-cost-mgmt-tls.sh` on a customer cluster. It is a
  same-cluster E2E helper (installs CMMO next to the stack, skips cert
  validation).
- Do not leave `api_url` unset — CMMO then talks to hosted console.redhat.com.
- Do not enable ROS collection against this instance; its operator stack has no ROS APIs.

For same-cluster lab verification only, [the setup helper](../../scripts/setup-cost-mgmt-tls.sh)
selects the current stable CMMO CSV from the cluster catalog and disables
Resource Optimization collection. Set `CMMO_UPLOAD_CYCLE=60` for a lab run
that needs a faster upload cycle; 60 minutes is CMMO's minimum. The helper
still disables certificate validation for its self-signed lab setup.

## Upload timing

`spec.upload.upload_cycle` is in **minutes**. The example above uses `360`
(six hours), the CMMO default. CMMO clamps values below **60** minutes up to
60. For lab testing only, you may lower `upload_cycle` to `60` — keep
production values conservative.

How soon the first upload runs depends on CMMO startup and Prometheus
collection; use `status.upload` (below) instead of assuming an immediate cycle.

## Check

On the **reporting** cluster:

```bash
oc -n costmanagement-metrics-operator get costmanagementmetricsconfig -o yaml
oc -n costmanagement-metrics-operator logs deploy/costmanagement-metrics-operator --tail=100
oc -n costmanagement-metrics-operator get costmanagementmetricsconfig \
  -o jsonpath='upload={.status.upload.last_upload_status} time={.status.upload.last_successful_upload_time}{"\n"}'
```

A successful cycle often shows `status.upload.last_upload_status` such as
`202 Accepted` and a recent `status.upload.last_successful_upload_time`.

On the **Cost Management** cluster:

1. **UI** → **Integrations** (or **Sources**) — a new OpenShift source when
   `spec.source.create_source` is true.
2. Listener / Ingress activity on topic `platform.upload.announce` after a
   successful cycle (operator logs or your Kafka tooling).

Do not rely on a single `grep` in Listener logs before the first CMMO cycle
completes — other uploads (for example lab seed data) may use different
cluster IDs or timestamps.

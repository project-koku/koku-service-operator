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

## Register a reporting client

A reporting client is a confidential Keycloak client with service accounts
enabled and the standard and direct-access grants disabled. CMMO uses it to get
OAuth client-credentials tokens that carry the deployment's org ID, account
number and an accepted audience.

1. **Keycloak.** Configure the client and its claim mappers as in
   [keycloak.md](keycloak.md#cmmo-client_credentials). Then add a
   **Hardcoded claim** mapper named `rh_service_account`: type Boolean, value
   `true`, included in access tokens only. Add it only to confidential
   reporting clients whose interactive grants are disabled. For a lab realm,
   `./scripts/deploy-rhbk.sh` adds the mapper to the CMMO client when
   `CMMO_TYPED_IDENTITY=1`, also when the realm already exists, and replaces
   an `rh_service_account` mapper that does not emit a boolean `true` in
   access tokens. With `CMMO_TYPED_IDENTITY=0` it removes the mapper, so the
   client's tokens carry a `User` identity again.
2. **RBAC principal.** The gateway forwards these tokens as a `ServiceAccount`
   identity named `service-account-<client-id>`. List the client under
   `spec.rbac.reportingClients`, with the `org_id` and `account_number` its
   tokens carry:

   ```yaml
   spec:
     rbac:
       reportingClients:
         - clientId: cost-management-operator
           orgId: "1234567"
           accountNumber: "7890123"
   ```

   The operator runs `rbac-mini bootstrap` in the `<cr-name>-rbac-bootstrap` Job
   once the RBAC API is ready, and again whenever the list changes. The Job
   creates the principal and grants it **Sources administrator** through the
   system group *Cost Management reporting service accounts*. A failed Job sets
   `RBACReady=False` with reason `ReportingClientBootstrapFailed` and stays in
   place for its logs; it does not block the rest of the install. Removing an
   entry does not delete the principal or its group membership. To revoke a
   client, disable or delete it in Keycloak so that it can no longer get
   tokens. A client re-created later with the same client ID gets the same
   access back.
3. **Additional roles (optional).** In **User Access → Groups**, open a regular
   group that carries the roles, select its **Service accounts** tab and add the
   client. Removing it from that group revokes those roles after Koku's RBAC
   cache TTL.
4. **CMMO.** Configure the client ID, client secret, token URL and upload URL.
   Confirm that source registration and the next upload succeed.

### What identifies the client

Envoy verifies the token's signature, issuer and audience, then builds the
identity from the verified `azp` (client ID), `iss` and `sub` claims. A token
with the mapper never carries `is_org_admin`, even if the Keycloak service-account
user has the `org-admin` realm role. A marked token whose claim is not boolean
`true`, or that lacks `azp`, `iss` or `sub`, is rejected with `401`.

RBAC Mini identifies the client only by its principal name,
`service-account-<client-id>`. Koku also uses the issuer and subject, but only to
keep the client's cached grants separate from every other identity; neither value
is checked against a stored registration. Any token the gateway accepts with the
mapper and the same `azp` therefore receives the same grants. That is why the
mapper belongs only on confidential reporting clients.

RBAC Mini resolves a `ServiceAccount` identity only to a service-account
principal and a `User` identity only to a user principal, so a person whose
username matches the client's principal name does not receive its grants.

To stop a client, disable it in Keycloak. That stops new tokens; tokens already
issued stay valid until they expire.

## What CMMO talks to

Uploads go through the **Envoy gateway Route** at `/api/ingress/v1/upload`,
which sends them to the Koku API. Edge TLS on that Route is documented under
[production.md](production.md#tls).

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

## Upload backend

The Koku API serves uploads directly; there is no separate Ingress service or
Kafka topic. See [report-upload.md](../design/report-upload.md) for the path, the
CR fields and troubleshooting, and the [direct upload design](../design/onprem-direct-upload-spec.md)
and the [Koku endpoint PR](https://github.com/project-koku/koku/pull/6513).

The Koku API Deployment runs one more replica than the profile default. If
`IngressReady` reports `WaitingForKokuUpload`, check the Koku API pods' startup
probe and the selected image. The endpoint returns `409` until the cluster
source is available to the authenticated org. `KokuAPIScaledToZero` means
`spec.costManagement.api.replicas` is 0, so no pod accepts uploads.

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
| Upload (`202 Accepted`) | Valid JWT + identity (`org_id`, `account_number`, matching `aud`). No RBAC role. |
| Source create (`create_source: true`) | RBAC **Sources administrator** (`sources:*:*`) on the principal the gateway sees |

Register the client as in [Register a reporting client](#register-a-reporting-client).
A token without the `rh_service_account` mapper reaches the gateway as a `User`
identity named after its `preferred_username` claim and is not supported as a
reporting client.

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

On each reporting cluster with a CMMO version that supports
`spec.upload.upload_timeout`, set it in **whole seconds**. The default of 30
seconds can expire while Koku is still handling a report. Use `180` for a
`small` or `medium` KSO profile and `600` for `large` or `xlarge`.

If you override `spec.auth.envoy.uploadTimeout` on the receiving cluster,
allow at least that long for CMMO, rounding up to whole seconds. Keep the
client timeout at or below the [OpenShift Route timeout](production.md#sizing-profile).
For example, use `upload_timeout: 300` for `uploadTimeout: 5m` and a Route
timeout of at least `300s`. Check `status.upload.upload_timeout` for the
effective value.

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
2. The accepted upload in the Koku API pod logs, then report processing in the
   Celery worker logs.

Do not rely on a single `grep` in those logs before the first CMMO cycle
completes — other uploads (for example lab seed data) may use different
cluster IDs or timestamps.

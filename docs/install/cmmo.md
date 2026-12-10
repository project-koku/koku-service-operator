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

## Register a reporting client in User Access

This flow requires compatible Koku, RBAC Mini, the operator, and the on-prem
UI. It applies to a confidential Keycloak client with service accounts enabled
and interactive and password grants disabled. The client issues normal OAuth
client-credentials tokens with the deployment's org ID, account number and
accepted audience.

1. In **User Access → Users**, select **Register Keycloak client**. Enter the
   realm's issuer URL, the client ID and the service account's stable token
   subject (the `sub` claim). The client secret belongs in the reporting cluster's
   CMMO Secret. A new registration has zero reporting grants.
2. If CMMO will create its own source, create a group with the **Sources
   administrator** role. Open its **Service accounts** tab and add the
   registered client. For an already-registered source, skip this grant.
3. On the Keycloak reporting client, add a **Hardcoded claim** mapper named
   `rh_service_account`. Set its type to Boolean, its value to `true`, and include
   it in access tokens only. The gateway reads the verified token's issuer,
   subject and authorized party (`azp`). Apply the mapper only to confidential
   reporting clients with interactive grants disabled. For a freshly imported
   lab realm, `CMMO_TYPED_IDENTITY=1 ./scripts/deploy-rhbk.sh` adds this mapper to
   the CMMO client.
4. Configure CMMO with the usual client ID, client secret, token URL, and
   upload URL. Confirm that source registration and the next upload succeed.

During an upgrade, deploy the compatible images and register the existing
client and grant its reporting role before enabling the mapper. Remove any
old Keycloak org-admin grant from the reporting account. The machine path
uses the `ServiceAccount` identity and scoped Mini permissions. Removing the
group assignment or disabling the registration revokes the Sources grant
after Koku's access-cache TTL. Keycloak client disablement stops issuance of
new tokens. Existing upload tokens may remain usable until expiry for a
ready source in the same org.

## What CMMO talks to

Uploads go through the **Envoy gateway Route** at `/api/ingress/v1/upload`.
Use the same URL with either the legacy Ingress backend or the direct Koku
backend. See [Gateway TLS](production.md#tls).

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

Use [typed client registration](#register-a-reporting-client-in-user-access)
for new clients. The steps below describe how legacy, untyped clients are
resolved during an upgrade.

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
username. These legacy clients use a username lookup. The earlier bootstrap work is
tracked under [COST-8231](https://redhat.atlassian.net/browse/COST-8231)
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

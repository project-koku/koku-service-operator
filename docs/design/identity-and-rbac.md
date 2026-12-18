# Identity and RBAC on-prem: Keycloak, Envoy, Koku and rbac-mini

How a request is authenticated and authorized in an operator-managed install, and which
`CostManagementServiceConfig` (CMSC) fields drive each piece. This page covers the
integration. rbac-mini's own contract (API, CLI, data model, authorization rules) is in
[rbac-mini `doc/SPEC.md`](https://github.com/project-koku/rbac-mini/blob/main/doc/SPEC.md),
and building or updating rbac-mini is covered in [rbac-mini.md](../development/rbac-mini.md).

There are two kinds of caller:

- **Users** sign in to the UI through Keycloak and get a `User` identity.
- **Reporting clients**, such as the Cost Management Metrics Operator (CMMO) on a
  reporting cluster, use the OAuth client-credentials grant and get a `ServiceAccount`
  identity (COST-8706).

## Components

```mermaid
flowchart LR
  subgraph Callers
    B[Browser]
    C[CMMO on a reporting cluster]
  end
  subgraph KC["Keycloak realm"]
    UIc["client cost-management-ui<br/>authorization code + PKCE"]
    OPc["reporting client, e.g. cost-management-operator<br/>client credentials<br/>rh_service_account=true"]
    SYc["client rbac-keycloak-sync<br/>Admin API reader"]
    G["groups org-&lt;orgId&gt;<br/>attributes org_id, account_number"]
    R["realm role org-admin"]
  end
  subgraph UIpod["UI pod"]
    AP["auth-proxy<br/>(Envoy oauth2 filter)"]
    NG["nginx: UI assets, /api/ to the gateway"]
  end
  subgraph GW["Envoy gateway"]
    JWT["jwt_authn: issuer, audience, signature (JWKS)"]
    LUA["Lua: claims to X-Rh-Identity"]
  end
  K["Koku API"]
  M["rbac-mini"]
  SJ["CronJob rbac-keycloak-sync"]
  BJ["Job rbac-bootstrap"]

  B --> AP
  AP <-->|OIDC| UIc
  AP --> NG --> JWT
  C -->|token| OPc
  C -->|Bearer| JWT
  JWT --> LUA
  LUA -->|/api/cost-management/, /api/ingress/v1/upload| K
  LUA -->|/api/rbac/| M
  K -->|"GET /api/rbac/v1/access/<br/>same X-Rh-Identity"| M
  SJ -->|reads users, org groups, org-admin| KC
  SJ -->|user principals| M
  BJ -->|service-account principals| M
```

Envoy authenticates every API request. Koku and rbac-mini trust the `X-Rh-Identity` header
that Envoy builds. The rbac-mini NetworkPolicy admits only the gateway, `koku-api`, masu and
Prometheus; the migrate, bootstrap and sync Jobs go straight to the database.

## User flow

```mermaid
sequenceDiagram
  autonumber
  actor U as User
  participant A as auth-proxy (UI pod)
  participant KC as Keycloak
  participant E as Envoy gateway
  participant K as Koku API
  participant M as rbac-mini

  U->>A: open the UI
  A->>KC: authorization code + PKCE (client cost-management-ui)
  KC-->>A: access token: preferred_username, email,<br/>org_id + account_number (from the org-<orgId> group),<br/>realm_access.roles
  A->>E: /api/... with Authorization: Bearer
  E->>E: jwt_authn: issuer, audience, signature
  E->>E: Lua: org_id and account_number required<br/>no rh_service_account claim → User
  Note over E: type User, username = preferred_username (else sub)<br/>email (else username@example.com)<br/>is_org_admin = realm role org-admin
  E->>K: X-Rh-Identity
  K->>M: GET /access/?application=cost-management&limit=100,<br/>then ?application=sources&limit=100 (same header)
  M->>M: principal = username in org, type user, enabled<br/>its groups + platform_default<br/>+ admin_default when is_org_admin
  M-->>K: permissions + resourceDefinitions
  K->>K: cache the grants (RBAC_CACHE_TTL, default 30 s)
  K-->>U: response
```

A user has grants only after the Keycloak sync has created their rbac-mini principal.
That includes org admins, because Koku runs with `ENHANCED_ORG_ADMIN=False` and asks
rbac-mini for them too. Until then, `/access/` returns an empty list and Koku denies access.

## Reporting client flow

What happens to an upload after the gateway (staging, processing, CR fields, status) is in
[report-upload.md](report-upload.md).

```mermaid
sequenceDiagram
  autonumber
  participant C as CMMO
  participant KC as Keycloak
  participant E as Envoy gateway
  participant K as Koku API
  participant M as rbac-mini

  C->>KC: client_credentials (reporting client + secret)
  KC-->>C: token: azp, iss, sub, org_id, account_number,<br/>rh_service_account=true
  C->>E: upload or Sources API call (Bearer)
  E->>E: jwt_authn, then Lua: rh_service_account present
  alt rh_service_account is true and iss, sub, azp are valid
    Note over E: type ServiceAccount<br/>username = "service-account-" + azp<br/>client_id = azp, issuer = iss, subject = sub<br/>never org admin
  else claim not true, or iss / sub / azp missing or too long
    E-->>C: 401
  end
  E->>K: X-Rh-Identity
  alt POST /api/ingress/v1/upload
    K->>K: needs a ready source for the cluster (409 otherwise), no RBAC call
  else other API paths
    K->>M: GET /access/ for cost-management, then for sources (as for users)
    M->>M: principal = service-account-<azp> in org, type service-account
    M-->>K: Sources administrator from the bootstrap group,<br/>plus roles of any regular group it was added to
  end
```

A token without the `rh_service_account` claim takes the User path under its
`preferred_username`. rbac-mini resolves `User` identities only to `type=user` principals,
so such a client can't use the bootstrapped service account.

## Envoy claim mapping

Source: the Lua filter in [`internal/resources/envoy.go`](../../internal/resources/envoy.go)
(`build_xrhid_json`, `build_reporting_identity`, `envoy_on_request`).

| X-Rh-Identity field | User | ServiceAccount |
|---|---|---|
| `org_id`, `identity.org_id` | `org_id` claim (required, validated) | same |
| `identity.account_number` | `account_number` claim (required, validated) | same |
| `identity.type` | `User` | `ServiceAccount` |
| username | `user.username` = `preferred_username`, else `sub`, else `user` | `service_account.username` = `service-account-` + `azp` |
| `email` | `email` claim, else `<username>@example.com` | not set |
| `is_org_admin` | realm role `org-admin` | not set; rbac-mini never treats a service account as org admin |
| `client_id`, `issuer`, `subject` | not set | `azp`, `iss`, `sub` (at most 255, 1024 and 255 characters) |
| `entitlements.cost_management.is_entitled` | `true` | `true` |
| chosen when | no `rh_service_account` claim | `rh_service_account` present (must be `true`, else 401) |

Envoy also forwards the token as `X-Bearer-Token`.

## What the realm must provide

`scripts/deploy-rhbk.sh` creates this for the demo and CI. A customer realm needs the same pieces.

| Piece | Purpose |
|---|---|
| Group `org-<orgId>` with attributes `org_id` and `account_number` | Source of the users' tenant claims (the UI client's user-attribute mappers resolve group attributes), and how the sync discovers orgs. A user outside such a group gets no org claims: Envoy rejects the token, and the sync never creates the principal |
| Realm role `org-admin` | Marks org admins: Envoy sets `is_org_admin`, and the sync stores it on the principal |
| Client `cost-management-ui` | UI sign-in, with mappers for `org_id`, `account_number`, audience and realm roles |
| Reporting client per reporting cluster | Client credentials, hard-coded `org_id` and `account_number`, audience, and `rh_service_account=true` |
| Client `rbac-keycloak-sync` | Service account with the `realm-management` roles `view-users`, `query-users` and `view-realm`, plus the default client scopes `roles` and `kc-admin-api` (without the scopes the Admin API answers 401) |

This realm's user profile drops unmanaged user attributes, so `org_id` set on the user
itself is lost. Put users in the `org-<orgId>` group.

## How the operator runs rbac-mini

| Workload | What it runs | When |
|---|---|---|
| `<cr>-rbac-migrate` Job | `rbac-mini migrate`, then `rbac-mini seed` | Install and upgrade, after the Koku migration Job and before the core services (rbac-mini API, then Koku) roll out |
| `<cr>-rbac-api` Deployment | `rbac-mini serve --addr :8080`; liveness and readiness probe `GET /api/rbac/v1/status/` | Always |
| `<cr>-rbac-bootstrap` Job | `rbac-mini bootstrap --org <orgId> --account <accountNumber> --users service-account-<clientId>` for each `spec.rbac.reportingClients` entry | Once the RBAC API is ready, and again whenever the list changes. A failed Job is kept for its logs and reported as `RBACReady=False`, reason `ReportingClientBootstrapFailed`, without blocking the install: uploads need no RBAC grant, only source creation does |
| `<cr>-rbac-keycloak-sync` CronJob | `rbac-mini sync` | When `spec.rbac.keycloakSync.enabled`; default schedule `*/15 * * * *` |

Seeding is idempotent. It creates the roles Cost Administrator, Sources administrator and
RBAC Administrator, which are admin-default (every org admin has them), plus Cost Price List
Administrator, Cost Price List Viewer, Cost OpenShift Viewer and RBAC Principal Viewer for
admins to bind to groups.

### CMSC fields to rbac-mini settings

| CMSC field | rbac-mini setting | Workloads |
|---|---|---|
| `spec.database.host`, `.port`, `.sslMode` | `DATABASE_HOST`, `DATABASE_PORT`, `PGSSLMODE` | all four |
| `spec.database.secretName` (keys `rbac-user`, `rbac-password`) | `DATABASE_USER`, `DATABASE_PASSWORD` | all four |
| (fixed) `costonprem_rbac` | `DATABASE_NAME` | all four |
| (fixed) `cost-management,sources` | `ROLE_CREATE_ALLOW_LIST` | all four |
| `spec.rbac.api.replicas`, `.resources` | Deployment replicas and resources | API |
| `spec.rbac.reportingClients[].clientId`, `.orgId`, `.accountNumber` | `bootstrap --users service-account-<clientId> --org --account` | bootstrap Job |
| `spec.auth.keycloak.url` | `KEYCLOAK_URL` | sync |
| `spec.auth.keycloak.realm` (default `kubernetes`) | `KEYCLOAK_REALM` | sync |
| `spec.rbac.keycloakSync.clientId`, `.clientSecretRef` | `KEYCLOAK_CLIENT_ID`, `KEYCLOAK_CLIENT_SECRET` | sync |
| `spec.rbac.keycloakSync.orgGroupPrefix` (default `org-`) | `SYNC_ORG_GROUP_PREFIX` | sync |
| `spec.rbac.keycloakSync.orgAdminSubgroup` (default `org-admin`) | `SYNC_ORG_ADMIN_SUBGROUP` (the realm role name) | sync |
| `spec.rbac.keycloakSync.pruneOrphans` (default `true`) | `SYNC_PRUNE_ORPHANS` | sync |
| `spec.rbac.keycloakSync.schedule`, `.resources` | CronJob schedule and resources | sync |
| `spec.auth.keycloak.tls.caCertSecretName` | Read-only `ca.crt` under `/etc/keycloak-ca`, added to `SSL_CERT_DIR` for HTTPS | sync |

The sync always verifies Keycloak HTTPS connections using Go's system roots
and any configured CA. The JWKS probe and Envoy honor `insecureSkipVerify`
only when no CA Secret is configured. A successful probe does not establish
that the scheduled sync can connect. See [Keycloak TLS](../install/keycloak.md#tls-when-issuerurl-is-a-public-route).

Koku finds rbac-mini through `RBAC_SERVICE_HOST`, `RBAC_SERVICE_PORT=8080`,
`RBAC_SERVICE_PATH=/api/rbac/v1/access/` and `RBAC_SERVICE_PROTOCOL=http`
([`internal/resources/env.go`](../../internal/resources/env.go)). The operator does not set
`SYNC_ORG_ID` or `SYNC_GROUP`, so the sync discovers every org from the `org-` groups and
creates principals without adding them to a group.

## What each identity can do by default

| Identity | Grants | From |
|---|---|---|
| Org admin (realm role `org-admin`) | `cost-management:*:*`, `sources:*:*`, `rbac:*:*` | admin-default roles, once the sync has created the principal |
| Other users | nothing until an org admin adds them to a group with roles | groups |
| Reporting client | `sources:*:*` | Sources administrator in the system group "Cost Management reporting service accounts", created by bootstrap |

To give a reporting client more, an org admin adds it to a regular group (the group's
Service accounts tab in User Access, or
`POST /api/rbac/v1/groups/{uuid}/principals/?principal_type=service-account` with
`{"usernames": ["service-account-<clientId>"]}`). The bootstrap group is a system group,
so the API won't change its members.

## Test setups

- The operator's `scripts/run-iqe-tests.sh` bootstraps `service-account-${KEYCLOAK_CLIENT_ID}`
  and `admin`, which gives Sources administrator only.
- IQE's `onprem_setup` scripts (iqe-cost-management-plugin) grant the IQE identity the Cost,
  Sources and RBAC administrator roles through a regular group, over the RBAC API.
- Test users must join `org-<orgId>`. Running the sync CronJob once
  (`oc -n <namespace> create job <cr>-rbac-sync-manual --from=cronjob/<cr>-rbac-keycloak-sync`)
  creates their principals without waiting for the schedule. The Job name must be a DNS label of at
  most 63 characters; `run_keycloak_sync_once` in `scripts/lib/demo-preprod.bash` builds one from a
  truncated CronJob name.

## Known gaps

| Gap | Effect | Where |
|---|---|---|
| The sync skips `org-` groups without an `org_id` attribute without logging it | Users in such a group never get a principal | rbac-mini `internal/keycloak` |
| Removing a user from an `org-` group reaches rbac-mini only at the next sync (`*/15 * * * *` by default). With `pruneOrphans: true` that sync deletes the principal, unless the user was the group's last usable member: rbac-mini prunes only when the pass saw at least one. With `pruneOrphans: false`, the principal keeps its `is_org_admin` flag and group bindings | A removed user can keep access for up to 15 minutes, or indefinitely after a last-member removal or with pruning off | rbac-mini `internal/keycloak` (`applyOrg`), `spec.rbac.keycloakSync` |
| A role or group change in rbac-mini reaches Koku after its grant cache expires (`RBAC_CACHE_TTL`, default 30 s; the operator doesn't set it). `RBAC_CACHE_TIMEOUT=300`, which the operator sets, is only the cache alias default and doesn't apply to grants. Disabling a Keycloak client stops new tokens; issued tokens stay valid until they expire | Revocation is delayed | Koku `koku/rbac.py`, `koku/middleware.py` |
| Probes use `/status/`, which doesn't check the database; `/ready/` does | A pod that has lost its database stays Ready; `/access/` answers 503 | `internal/resources/rbac.go` |

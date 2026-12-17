# Configure external Keycloak (RHBK)

The Cost Management service operator **never deploys Keycloak**. You supply
Red Hat build of Keycloak (RHBK) or a compatible OIDC provider. Set
`spec.auth.keycloak.url` on the `CostManagementServiceConfig` so Envoy can
fetch JWKS. The operator does not auto-detect Keycloak.

This page is the QE and install recipe for realm, clients, client scopes,
audience mappers, and protocol mappers. It matches what the gateway Lua
filter requires. Realm, clients, and JWT claims must match the CR.

## Spec fields

| Field | Required | Purpose |
|-------|----------|---------|
| `spec.auth.keycloak.url` | Yes | URL reachable by Envoy to fetch JWKS. Prefer an in-cluster Service URL so Envoy does not depend on the OpenShift router. Must start with `http://` or `https://` and include a host. Example: `http://keycloak-service.keycloak.svc:8080` |
| `spec.auth.keycloak.issuerURL` | No | Token `iss` value. Must use `https://` when set. Set this to the public Route URL when RHBK issues tokens with that `iss` even if clients talk to the in-cluster Service. When empty, issuer is derived from `url` + realm |
| `spec.auth.keycloak.realm` | No | Default `kubernetes` |
| `spec.auth.keycloak.audiences` | No | Default `cost-management-operator`, `cost-management-ui` |
| `spec.auth.keycloak.tls.caCertSecretName` | No | Secret with key `ca.crt` for Keycloak certificates signed by a private CA |

`url` is the JWKS fetch URL. `issuerURL` is the token `iss` Envoy validates.
They are often different on OpenShift: HTTP Service for JWKS, HTTPS Route for
`iss`.

Admission rejects a missing `spec.auth.keycloak` block, an empty or
whitespace-only `url`, a `url` that does not start with `http://` or
`https://`, and a `url` with no host (for example `http://`). A failed JWKS
probe sets `AuthenticationReady=False`. An empty
`url` that reaches reconcile (tests that bypass admission) sets
`AuthenticationReady=False` with reason `OIDCConfigMissing`. That does not by
itself block `GatewayReady`.

## Realm

Create a realm named **`kubernetes`**, unless you set
`spec.auth.keycloak.realm` to something else. Every client, scope, and mapper
in this recipe belongs in that realm.

In the RHBK Admin Console: **Create realm** → Realm name `kubernetes` →
**Create**.

## Clients

Create these in the realm named by `spec.auth.keycloak.realm` (default
`kubernetes`).

### UI (confidential)

The Envoy auth-proxy sidecar on the UI Deployment uses a confidential client.
It forwards the user's **access token** (not the ID token) to the gateway, so
the audience scope and claim mappers below must be on the access token.
The sidecar keeps each token in its own cookie, and browsers drop cookies over
4 KB, so keep tokens small: do not map large claims (such as group lists) into
this client's tokens. A typical access token cookie is about 1.5 KB.

1. **Clients** → **Create client**.
2. Client type: **OpenID Connect**. Client ID: a stable name such as
   `cost-management-ui` (this value goes in the Secret below).
3. Enable **Client authentication** (confidential). Enable **Standard flow**.
   Disable **Direct access grants** in production; labs may leave it on for
   password-grant tests.
4. Valid redirect URI (exact, one entry):

   `https://{cr-name}-ui-{namespace}.{apps-domain}/oauth2/callback`

   Example for CR `cost-onprem` in namespace `cost-onprem` on
   `apps.cluster.example.com`:

   `https://cost-onprem-ui-cost-onprem.apps.cluster.example.com/oauth2/callback`

5. Valid post logout redirect URIs (Keycloak attribute
   `post.logout.redirect.uris`):

   `https://{cr-name}-ui-{namespace}.{apps-domain}/*`

   UI logout sends the browser to the Keycloak `end_session` endpoint with
   `post_logout_redirect_uri=https://{ui-host}/`. Without this entry,
   Keycloak rejects the logout redirect.

6. Copy the client secret from **Credentials**.

Store the credentials in a Secret in the **CR namespace**. Default name:
`{cr-name}-ui-oauth-client` (override with `spec.ui.oauthClientSecretRef.name`).

| Key | Required |
|-----|----------|
| `client-id` | Yes |
| `client-secret` | Yes |

Until this Secret exists with both keys, `UIReady` and `Available` stay False
(`OAuthClientSecretMissing`). Core services can still come up
(`CoreServicesReady=True`).

Assign the audience client scope (below) and the claim mappers (below) to
this client.

UI session length follows the realm's token and SSO session settings
(**Realm settings** → **Sessions** / **Tokens**). The sidecar refreshes the
access token when it expires.

### CMMO (`client_credentials`)

Reporting clusters that upload with Cost Management Metrics Operator need a
second confidential client with **only** the **Client credentials** grant
(Service accounts roles). Standard flow is not required.

Create the client in the same realm. Assign the **same** audience client
scope and **same** `org_id` / `account_number` mappers as the UI client.
Service-account tokens must carry those claims (set them on the
service-account user, or as hardcoded mapper values).

Also add a **Hardcoded claim** mapper named `rh_service_account` (type
Boolean, value `true`, access token only). With it, the gateway forwards the
token as a `ServiceAccount` identity named `service-account-<client-id>`,
never as an org admin. Without it, the token is a `User` identity, which is not
supported for reporting clients: uploads work but source creation is refused.
Do not add a `preferred_username` mapper for this purpose.

Then register the client under `spec.rbac.reportingClients`, which grants it
Sources administrator; see
[cmmo.md](cmmo.md#register-a-reporting-client). The `org-admin` realm role
in this page is for **human** first administrators, not the CMMO client.

On each reporting cluster, store `client_id` / `client_secret` (underscore
keys) as described in [cmmo.md](cmmo.md).

### Other API clients

The gateway accepts any client whose access-token `aud` intersects
`spec.auth.keycloak.audiences`. You do not need a dedicated operator-owned
client beyond the audiences you configure. Any extra client still needs the
audience scope and claim mappers if it will call the gateway.

## Audience mapper (client scope)

Access-token `aud` must intersect `spec.auth.keycloak.audiences`. Defaults:

- `cost-management-operator`
- `cost-management-ui`

Envoy rejects tokens whose `aud` does not match. Create a **dedicated
client scope** and attach it to every Cost Management client (UI and CMMO)
instead of copying mappers onto each client by hand.

1. **Client scopes** → **Create client scope**.
2. Name: `cost-management-audiences`. Protocol: **OpenID Connect**. Type:
   **Optional** (or Default if every client in the realm should get it).
3. Open the new scope → **Mappers** → **Configure a new mapper** →
   **Audience**.
4. Add one Audience mapper per default audience (or per value in
   `spec.auth.keycloak.audiences` if you overrode the CR):

   | Mapper name | Included Client Audience | Add to access token |
   |-------------|--------------------------|---------------------|
   | `aud-cost-management-operator` | `cost-management-operator` | On |
   | `aud-cost-management-ui` | `cost-management-ui` | On |

   Leave **Add to ID token** off unless you need it. Envoy reads the
   **access token**.

5. On the UI client and the CMMO client: **Client scopes** → **Add client
   scope** → `cost-management-audiences` → **Default**.

Decode a token and confirm `aud` is a string or list that includes at least
one configured audience.

## Protocol mappers (required claims)

Envoy Lua hard-401s if either claim is missing. There are **no** fallback
claim names (`organization_id`, `tenant_id`, `account_id`, and similar are
ignored).

| Claim | Required | Format |
|-------|----------|--------|
| `org_id` | Yes | String matching `^[a-zA-Z0-9._-]+$`, max 128 characters |
| `account_number` | Yes | Same as `org_id` |

Use **User Attribute** protocol mappers (or equivalent Hardcoded claim
mappers on a service account) so every **access token** carries **exactly**
these names.

Add the mappers on both the **UI confidential client** and the **CMMO
client_credentials client**. Putting them on a shared client scope (for
example the `cost-management-audiences` scope above) is fine; both clients
must still receive that scope.

For each claim:

1. **Clients** → client (or the shared scope) → **Client scopes** /
   **Mappers** → **Add mapper** → **By configuration** → **User Attribute**.
2. Settings:

   | Field | `org_id` mapper | `account_number` mapper |
   |-------|-----------------|-------------------------|
   | Name | `org_id` | `account_number` |
   | User Attribute | `org_id` | `account_number` |
   | Token Claim Name | `org_id` | `account_number` |
   | Claim JSON Type | String | String |
   | Add to access token | On | On |
   | Add to ID token | Off | Off |
   | Multivalued | Off | Off |

3. On each human user (UI password / authorization-code flow):
   **Users** → user → **Attributes** → add `org_id` and `account_number`
   with values that match `^[a-zA-Z0-9._-]+$` and are at most 128
   characters.
4. On the CMMO service-account user (or via hardcoded mappers): set the
   same two attributes so client-credentials tokens are not 401'd by Lua.

Do **not** map `organization_id`, `tenant_id`, `account_id`, or `account`.
Lua does not read those names.

### Optional claims

These apply to `User` identities. A reporting client's identity comes from
`azp`, `iss` and `sub` instead.

| Claim | If missing |
|-------|------------|
| `preferred_username` | Lua uses `sub`, then `"user"` |
| `email` | Lua synthesizes `{username}@example.com` |

## Org-admin realm role (first administrator)

The operator **does not create human users**. A Keycloak (or IdP) admin
provisions users, sets `org_id` and `account_number` attributes (above), and
assigns the **`org-admin` realm role** to anyone who should administer Cost
Management or delegate access to others.

### What it does

On each request, Envoy Lua reads the access token. If the token includes the
**realm role** `org-admin`, Envoy sets `is_org_admin: true` in the
`X-Rh-Identity` header it forwards to Koku and rbac-mini. Without that
role, `is_org_admin` is `false`.

rbac-mini includes grants from **admin_default** groups when
`is_org_admin` is true. Its seed data includes the Cost Administrator
(`cost-management:*:*`) and Sources administrator (`sources:*:*`) grants.
The migration Job seeds those roles and the default admin group; the realm
role supplies the admin identity on each request.

### Why it is required

Without `org-admin`, a user can authenticate (valid JWT with `org_id` and
`account_number`) but receives **no** admin_default permissions — they cannot
manage Cost data or use the User Access UI to delegate roles. There is no
chicken-and-egg for the **first** administrator: assigning the realm role is
enough; the user does not need a pre-existing RBAC group membership.

RBAC migration alone does not make anyone an admin. Keycloak user creation
plus the `org-admin` realm role is the supported first-admin path.

### How to assign it

> **Use the correct realm.** The Admin Console opens in the **`master`**
> realm by default. Cost Management UI login uses the realm named by
> `spec.auth.keycloak.realm` (default **`kubernetes`**). Create human users
> in that realm — not in `master` when your CR uses the default. Confirm the
> realm dropdown (top-left) matches `spec.auth.keycloak.realm` and
> **Clients** lists `cost-management-ui` before you create a user. With the
> default `kubernetes` realm, a user created only in `master` cannot log
> into the UI.

1. **Realm roles** → create realm role `org-admin` if it does not exist
   (in the realm named by `spec.auth.keycloak.realm`).
2. **Users** → **Create user** (in that realm). Leave **Required user
   actions** empty. Set **First name** and **Last name** when your realm
   user profile requires them (otherwise `VERIFY_PROFILE` can block login).
   Then set **Credentials** → add `org_id` and `account_number` on
   **Attributes** → **Role mapping** → **Assign role** → `org-admin`.
3. User logs in through the UI (auth-proxy sidecar → Keycloak).

CMMO client credentials use **Sources administrator** in RBAC, not this
realm role — see [cmmo.md](cmmo.md#rbac-for-the-cmmo-service-account).

### Not the same as the `org-admin` Keycloak subgroup

If you enable `spec.rbac.keycloakSync`, labs often create a group layout such
as `org-{orgId}/org-admin/`. That **subgroup name is for observability only**
in the sync CronJob — it does **not** grant admin access and is not a
substitute for the realm role.

| Mechanism | Grants admin access? |
|-----------|----------------------|
| **`org-admin` realm role** | **Yes** — JWT → `is_org_admin=true` → admin_default |
| **`org-admin` Keycloak subgroup** | **No** — sync logs membership; admin stays JWT-based |

For gateway authentication, assign the **realm role**.

## UI login troubleshooting

The UI Deployment runs an Envoy **auth-proxy** sidecar (the
`spec.auth.envoy.image`) beside the nginx app container. The sidecar sends
all Keycloak calls (authorize, token, JWKS, end_session) to
`spec.auth.keycloak.issuerURL` (or the issuer derived from `url` + realm when
`issuerURL` is unset).

That is a **different** URL than the JWKS probe the operator uses for
`AuthenticationReady`. Envoy fetches JWKS from `spec.auth.keycloak.url`
(often an in-cluster HTTP Service). The UI talks to the **public issuer**
(typically an HTTPS OpenShift Route). `AuthenticationReady=True` and
`UIReady=True` do **not** guarantee the UI Route serves traffic.

### `UIReady` vs a working UI

`UIReady=True` means the UI OAuth client Secret is valid, the UI Route is
admitted (when a cluster domain is known), **and** the UI Deployment
(auth-proxy + app) is Ready. A UI pod that is not Ready shows as
`UIReady=False` reason `WaitingForUI` and `Available=False` `WaitingForUI`;
after 5 minutes the operator also sets `Degraded=True` `DeploymentNotReady`
("UI is not ready").

The auth-proxy probe (`/ping`) does not call Keycloak, so Ready pods do not
prove an end-to-end login (Keycloak TLS, redirect URI, realm settings). When
login fails, inspect the Deployment and auth-proxy logs:

```bash
export NAMESPACE=cost-onprem
export CR_NAME=cost-management-minimal

oc -n "$NAMESPACE" get deploy "${CR_NAME}-ui"
oc -n "$NAMESPACE" get pods -l app.kubernetes.io/component=ui
oc -n "$NAMESPACE" logs deploy/"${CR_NAME}"-ui -c auth-proxy --tail=50
```

Both containers (`auth-proxy` and the app) should be `Running` and the
Deployment should show `READY` matching desired replicas.

### TLS when `issuerURL` is a public Route

When RHBK issues tokens with `iss` on a public HTTPS Route, set
`spec.auth.keycloak.issuerURL` to that Route host. The auth-proxy then
verifies the Route certificate against a combined CA bundle: system trust,
the OpenShift service CA, and `spec.auth.keycloak.tls.caCertSecretName`
(Secret key `ca.crt`).

Public Routes signed by the cluster's default **ingress/router** CA are not
in that bundle unless you supply the CA Secret. A common symptom is a login
that fails at `/oauth2/callback`, with `upstream connect error`,
`TLS_error` or `CERTIFICATE_VERIFY_FAILED` in the auth-proxy logs.

**Production fix:** create a Secret with the ingress/router CA (or a bundle
that includes it) and set `spec.auth.keycloak.tls.caCertSecretName`. See
[production.md](production.md).

**Lab only:** `spec.auth.keycloak.tls.insecureSkipVerify: true` skips TLS
verification for the auth-proxy, gateway and operator JWKS probe only when
`caCertSecretName` is unset. A configured CA takes precedence. A missing
or invalid CA Secret causes `AuthenticationReady` to report `OIDCCACertInvalid`.
The sync CronJob always verifies HTTPS. Do not use skip-verify in production.

Example (replace Secret name and issuer host):

```yaml
spec:
  auth:
    keycloak:
      url: "http://keycloak-service.keycloak.svc.cluster.local:8080"
      issuerURL: "https://keycloak-keycloak.apps.cluster.example.com"
      tls:
        caCertSecretName: "keycloak-ingress-ca"
```

### Symptom table

| Symptom | Check |
|---------|-------|
| `UIReady=False`, reason `OAuthClientSecretMissing` | Create `{cr-name}-ui-oauth-client` with `client-id` / `client-secret` |
| `UIReady=False`, reason `WaitingForUI` | `oc describe pod` and `oc logs deploy/{cr}-ui -c auth-proxy` (image pull, config, or TLS errors) |
| `UIReady=True`, Route shows "Application is not available" | `oc logs deploy/{cr}-ui -c auth-proxy` for TLS errors |
| Login fails at `/oauth2/callback`; auth-proxy logs show `CERTIFICATE_VERIFY_FAILED` | Set `tls.caCertSecretName` to ingress CA when `issuerURL` is a Route |
| Login redirect fails after UI loads | Redirect URI in Keycloak must match `https://{cr}-ui-{ns}.{domain}/oauth2/callback` |
| Logout stops on a Keycloak error page instead of returning to the UI | Add `https://{cr}-ui-{ns}.{domain}/*` to the UI client's **Valid post logout redirect URIs** |
| After an upgrade, the browser loops between the UI and `/logout`, or shows **Error loading component** | Reload once without the cache (or clear the site data). The UI served by older operator versions could stay in the browser cache without a session; the current UI asks the browser to revalidate it |

## Authorization

Koku runs with `ENHANCED_ORG_ADMIN=False`. Authorization goes through
rbac-mini. The `org-admin` realm role is the supported way to receive
admin_default permissions at login; it is not a bypass of RBAC.

Keycloak-to-RBAC principal sync (`spec.rbac.keycloakSync`) is a separate
CronJob. It copies top-level `org-{orgId}` group members into RBAC
Principals. It is not required for JWT gateway auth and does not replace
assigning the `org-admin` realm role to administrators. The CronJob trusts the
system trust store. For a private HTTPS endpoint, put the CA certificate in a
Secret with the key `ca.crt` and set `spec.auth.keycloak.tls.caCertSecretName`.
The CronJob adds that CA to its system roots. Neither the sync nor the operator
JWKS probe automatically adds the OpenShift service CA. If the internal URL
and public issuer use different private CAs, include both in `ca.crt`.

Check that a scheduled sync Job completes before verifying user permissions.
Users can sign in but receive `403 Forbidden` if the sync cannot create their
principals. If the Job logs show `x509: certificate signed by unknown authority`,
check the CA chain for `spec.auth.keycloak.url` and verify the next scheduled Job.

## Native Mini principal provisioning

Enable principal provisioning before testing
first-admin access or assigning a newly created user to an RBAC group. A valid
JWT authenticates the user; Mini's application grants also require the stored
principal. The operator runs `/usr/local/bin/rbac-mini sync` in the CronJob.

The Keycloak sync client must have `fullScopeAllowed: false`, the read-only
`realm-management` roles `view-users`, `query-users`, and `view-realm` assigned
to its service-account user **and** allowed in the client's role-scope mappings.
Attach both built-in client scopes as defaults:

- `roles`, to emit the scoped role claims.
- `kc-admin-api`, to emit the Admin API URL audience and scope required by
  current Keycloak. An audience of `realm-management` alone is insufficient.

See the [Keycloak upgrade guide](https://www.keycloak.org/docs/latest/upgrading/index.html#_admin_rest_api_now_enforces_an_audience_check).
The lab installer uses the current RHBK `stable-v26` channel and configures
these scopes for new and existing sync clients. It does not require
`realm-admin`, `manage-users`, or broad client scope.

Copy the sync client's Secret into the application namespace, then configure:

```yaml
spec:
  rbac:
    backend: go
    keycloakSync:
      enabled: true
      clientId: rbac-keycloak-sync
      clientSecretRef:
        name: keycloak-client-secret-rbac-sync
        key: CLIENT_SECRET
```

After creating users and placing them in the appropriate `org-{orgId}` group,
wait for a successful scheduled sync, or run an immediate Job from the
operator-managed CronJob. Verify that the user appears in the unfiltered
principal list before assigning roles. Keep assigning the `org-admin` realm
role to intended administrators; provisioning does not replace that role.

## Upgrade note

The UI auth-proxy is Envoy, which ends the Keycloak session on logout. A UI
client created for older operator versions (oauth2-proxy) usually has no
**Valid post logout redirect URIs**, or `+`, which allows only the
`/oauth2/callback` redirect URI. Keycloak then rejects every logout from the
UI. Before or during the upgrade, add `https://{cr-name}-ui-{namespace}.{apps-domain}/*`
to that field (attribute `post.logout.redirect.uris`). `scripts/deploy-rhbk.sh`
does this for an existing realm, and keeps any other entries.

`spec.auth.keycloak.namespace` is removed. If a live CR still sets that field,
delete it before upgrading the CRD.

Older operator versions silently defaulted `spec.auth.keycloak.url` to
`https://keycloak.keycloak.svc.cluster.local` when the field was empty. That
default is gone. If a live CR has no `spec.auth.keycloak.url`, the gateway
will break after upgrade until you set the field. Patch
`spec.auth.keycloak.url` before or during the CRD upgrade, same as the
namespace field.

# Test Microsoft Entra ID through Keycloak on ClusterBot

Keycloak brokers Entra sign-in and issues the token used by Cost Management. This runbook uses the existing operator and rbac-mini. The [COST-8520 plan](PLAN.md) tracks direct OIDC separately.

## Prepare ClusterBot and get the redirect URI

Connect the new reservation as `clusterbot`. Use a dedicated kubeconfig for scripts that use the active context. Confirm the API endpoint belongs to the new reservation before making changes.

```bash
export KUBECONFIG=/path/to/isolated-clusterbot.kubeconfig
CTX=clusterbot
NS=cost-byoi
CMSC=cost-management
oc --context="$CTX" whoami --show-server
APPS_DOMAIN="$(oc --context="$CTX" get ingress.config.openshift.io cluster -o jsonpath='{.spec.domain}')"
KEYCLOAK_HOST="keycloak-keycloak.$APPS_DOMAIN"
printf 'Entra Web redirect URI: https://%s/realms/kubernetes/broker/entra/endpoint\n' "$KEYCLOAK_HOST"
```

The default lab places Keycloak in namespace `keycloak` and uses realm `kubernetes`. You can register the expected callback while the lab installs. Once the Route exists, confirm the host with `oc --context="$CTX" -n keycloak get route keycloak -o jsonpath='{.spec.host}'`. Update the registration after each ClusterBot hostname change.

Use the [ClusterBot preparation guide](CLUSTERBOT-PREP.md) to deploy the stack. To reproduce the December 3 deployment, run the following from a checkout of the [operator at commit `220b32a`](https://github.com/project-koku/koku-service-operator/tree/220b32a75dc322ce2b4d45758845577e87c394de). These commands use the [demo installer](https://github.com/project-koku/koku-service-operator/blob/220b32a75dc322ce2b4d45758845577e87c394de/scripts/demo-preprod.sh) for the BYOI prerequisites and install the matching published operator image.

```bash
./scripts/demo-preprod.sh --context "$CTX" --source local --prereqs-only --no-tmux --no-open
IMG=quay.io/project-koku/koku-service-operator@sha256:a050cc2a3a1c192679e301f25f17981f12d477dae7d56fb98c43463d6f329385 \
  KUBE_CONTEXT="$CTX" ./scripts/deploy-incluster.sh "$NS"
```

Render the demo CMSC with the [installer's rendering helper](https://github.com/project-koku/koku-service-operator/blob/220b32a75dc322ce2b4d45758845577e87c394de/scripts/lib/demo-preprod.bash), then switch to the embedded Go backend and use the lab ingress CA. The CMSC uses the Route issuer and keeps its Keycloak Service URL for JWKS and sync. See the [Keycloak install guide](../install/keycloak.md) for the OAuth client and CA settings.

```bash
CA_FILE="$(mktemp)"
oc --context="$CTX" -n openshift-ingress-operator get secret router-ca \
  -o 'jsonpath={.data.tls\.crt}' | openssl base64 -d -A > "$CA_FILE"
oc --context="$CTX" -n "$NS" create secret generic keycloak-ingress-ca \
  --from-file=ca.crt="$CA_FILE" --dry-run=client -o yaml | oc --context="$CTX" apply -f -
curl --fail --silent --show-error --cacert "$CA_FILE" \
  "https://$KEYCLOAK_HOST/realms/kubernetes/.well-known/openid-configuration" | jq -r '.issuer'

CMSC_FILE="$(mktemp)"
source scripts/lib/demo-preprod.bash
render_preprod_cr config/samples/byoi/app/costmanagementserviceconfig.yaml \
  "$CMSC_FILE" "$APPS_DOMAIN" "https://$KEYCLOAK_HOST" "$NS" "$CMSC"
yq -i '.spec.rbac.backend = "go" |
  del(.spec.auth.keycloak.tls.insecureSkipVerify) |
  .spec.auth.keycloak.tls.caCertSecretName = "keycloak-ingress-ca"' "$CMSC_FILE"
oc --context="$CTX" -n "$NS" apply -f "$CMSC_FILE"
oc --context="$CTX" -n "$NS" wait --for=condition=Available "cmsc/$CMSC" --timeout=15m
bootstrap_tenant oc "$NS" "$CMSC" 1234567 7890123
```

Confirm the CMSC reports `Available=True` and `UIReady=True`. The browser needs to trust the certificate chain of both Routes as well as oauth2-proxy trusting Keycloak through the CA Secret.

## Register the Entra Web app

1. Open the [Azure portal SSO entry point](https://portal.azure.com/?feature.refreshtokenbinding=true#home) or the [Microsoft Entra admin center](https://entra.microsoft.com/). Sign in and switch to the approved development directory. App registration rights are managed in the directory. See [Microsoft's app registration guide](https://learn.microsoft.com/en-us/entra/identity-platform/quickstart-register-app).
2. Search for **App registrations** and select **New registration**. If you are viewing an existing application's **Overview**, return to the list to create a dedicated app. If **New registration** is disabled, ask the directory administrator for access.
3. Name the app `cost-8520-entra-clusterbot`, choose **Single tenant only**, and leave **Service management reference** blank if directory policy allows it. Select platform **Web** and paste the redirect URI from the lab. Select **Register**.
4. In the app's **Authentication (Preview) → Redirect URI configuration**, verify the exact callback appears under **Web**. If it is missing, choose **Add Redirect URI → Web**, paste it, and save. Leave **Front-channel logout URL** empty and both **Implicit grant and hybrid flows** checkboxes clear. Keycloak uses the [authorization code flow](https://learn.microsoft.com/en-us/entra/identity-platform/v2-oauth2-auth-code-flow). See [Microsoft's redirect URI guide](https://learn.microsoft.com/en-us/entra/identity-platform/how-to-add-redirect-uri).
5. On the app's **Overview**, copy the **Application (client) ID** and **Directory (tenant) ID**. Inside the same app, select **Manage → Certificates & secrets → Client secrets → New client secret**. The Overview's **Add a certificate or secret** link opens the same page.
6. Give the credential a description and a short expiry. Use the copy button on the **Value** immediately after creation. The display may be truncated. The **Secret ID** identifies the credential record and Keycloak needs the complete **Value**. See [Microsoft's credential guide](https://learn.microsoft.com/en-us/entra/identity-platform/how-to-add-credentials).

Enter the value directly in Keycloak or hand it to local automation by file path. In zsh, save it to a private file without echoing it at the prompt. Share only the path.

```zsh
umask 077
entra_secret_file=$(mktemp "${TMPDIR:-/tmp}/cost-8520-entra-secret.XXXXXXXX")
read -rs 'entra_secret?Paste the Entra client secret Value: '
printf '\n'
printf '%s' "$entra_secret" > "$entra_secret_file"
unset entra_secret
printf '%s\n' "$entra_secret_file"
```

## Configure the Entra identity provider in Keycloak

Open `https://<keycloak-host>/admin/master/console/` using the [generated RHBK administrator credentials](GOOGLE-AUTH-SETUP.md#admin-console-and-bootstrap-credentials). Switch to **kubernetes → Identity providers → Add provider → OpenID Connect v1.0**. Import the tenant-specific discovery document. See the [Keycloak brokering guide](https://www.keycloak.org/docs/latest/server_admin/) and [Entra OIDC discovery](https://learn.microsoft.com/en-us/entra/identity-platform/v2-protocols-oidc).

| Setting | Value |
|---|---|
| Alias | `entra` |
| Display name | Microsoft Entra ID |
| Discovery endpoint | `https://login.microsoftonline.com/<directory-tenant-id>/v2.0/.well-known/openid-configuration` |
| Issuer | `https://login.microsoftonline.com/<directory-tenant-id>/v2.0` |
| Client ID and secret | Entra Application (client) ID and client secret Value |
| Client authentication | Client secret sent as POST (`client_secret_post`) |
| Default scopes | `openid profile email` |
| Validate signatures and Use JWKS URL | On, using the discovery document's `jwks_uri` |
| PKCE | On, using `S256` |
| Sync mode | Import |
| Trust Email | Off. Verify the test address separately if Keycloak leaves it unverified. |

Verify that Keycloak displays the same redirect URI registered in Entra. If the directory requires app assignment or consent, have the app owner follow the directory's policy for the test user.

## Run the Cost check

1. Open the Cost UI in a fresh browser session and choose **Microsoft Entra ID**. Verify that the browser goes through the selected tenant's sign-in and returns to Keycloak.
2. Look up the linked account in **kubernetes → Users**. If the Cost callback returns HTTP 500, use the [callback troubleshooting steps](#cost-callback-returns-http-500) before setting up the Cost principal.
3. Set the user's **Attributes** to the lab tenant values `org_id=1234567` and `account_number=7890123`. Add the user to the top-level **Groups** entry `/org-1234567` and leave `org-admin` unassigned. Sign out and back in to refresh the Keycloak token. The user attributes affect the login token and the group membership controls which users the sync imports.
4. From the guide branch, configure the dedicated sync client with [the setup helper](../../scripts/oidc/configure-keycloak-rbac-mini.py). Enable the sync on the CMSC with the client Secret written by the helper. The default schedule is every 15 minutes. After saving the user's group membership, run one job for an immediate check. See the [Keycloak and rbac-mini guide](KEYCLOAK-RBAC-MINI.md).

```bash
python3 ./scripts/oidc/configure-keycloak-rbac-mini.py \
  --keycloak-url "https://$KEYCLOAK_HOST" --realm kubernetes \
  --admin-secret-namespace keycloak --admin-secret-name keycloak-initial-admin \
  --context "$CTX" --namespace "$NS" --ca-cert "$CA_FILE"
oc --context="$CTX" -n "$NS" patch cmsc "$CMSC" --type=merge -p \
  '{"spec":{"rbac":{"keycloakSync":{"enabled":true,"pruneOrphans":false,"clientId":"rbac-keycloak-sync","clientSecretRef":{"name":"keycloak-client-secret-rbac-sync","key":"CLIENT_SECRET"}}}}}'
oc --context="$CTX" -n "$NS" wait --for=create "cronjob/$CMSC-rbac-keycloak-sync" --timeout=7m
JOB="$CMSC-rbac-keycloak-sync-$(date +%s)"
oc --context="$CTX" -n "$NS" create job \
  --from="cronjob/$CMSC-rbac-keycloak-sync" "$JOB"
oc --context="$CTX" -n "$NS" wait --for=condition=complete "job/$JOB" --timeout=5m
```

5. Confirm the unassigned user sees “You do not have access to Cost management.” Then follow the [role assignment check](#verify-access-after-a-cost-role-assignment).

## Verify access after a Cost role assignment

Use a separate browser session for the demo realm's `admin` user. The demo installer stores this user's password in the app namespace. Retrieve it locally.

```bash
oc --context="$CTX" -n "$NS" extract "secret/$CMSC-realm-admin" --keys=password --to=-
```

Sign in to the Cost UI as `admin`. In User Access, find the synced Entra principal and add it to a Cost RBAC group with the minimum role needed for the operation under test. Start a fresh Entra session and repeat that operation. Record the effective permission and the page or API result. If you use a temporary test assignment, remove it when finished and verify that the operation is denied again. The [Keycloak authorization guide](../install/keycloak.md#authorization) describes how the demo administrator can delegate access.

The December 3 browser check stopped at the expected no-access screen. Run this role assignment check on the next reservation to verify access after a grant.

## Repeat on a new reservation

Read the new Keycloak and Cost UI Route hosts from the new cluster. In the existing test Entra app, replace the old ClusterBot **Web** redirect with the new Keycloak callback. Use the existing lab client credential if it is still available and valid. Recreate the broker in the new `kubernetes` realm and repeat the user verification, tenant membership, and Cost RBAC steps. Treat the sync Secret and the two Keycloak admin accounts as specific to the new deployment.

## Cost callback returns HTTP 500

Check the Cost UI oauth2-proxy logs for `email in id_token ... isn't verified`. This command counts matching errors without printing addresses or callback parameters.

```bash
oc --context="$CTX" -n "$NS" logs "deploy/$CMSC-ui" -c oauth-proxy --since=15m |
  rg -c "email in id_token .*isn't verified"
```

This error means oauth2-proxy rejected the verification flag on the ID token issued by Keycloak. In **kubernetes → Users**, open the account linked to the `entra` provider and check **Email verified**. Use Keycloak's email verification flow if SMTP is configured. On the disposable lab without SMTP, confirm the tester controls the address and enable **Email verified** only on that test user. Keep **Trust Email** off on the Entra provider and keep the proxy's email check enabled. Start a new sign-in from the Cost UI to obtain a fresh token. See the [Keycloak user administration guide](https://www.keycloak.org/docs/latest/server_admin/) and the [Entra ID token claim reference](https://learn.microsoft.com/en-us/entra/identity-platform/id-token-claims-reference).

## Cost opens and then signs the user out

If the proxy logs show `AuthSuccess` and a 302 from `/oauth2/callback`, followed by 401 responses from Cost APIs and a request to `/oauth2/sign_out`, check the Keycloak user attributes. The gateway requires both `org_id` and `account_number` in the token. Set the fixture values on the Entra-linked user and start a fresh browser sign-in. Joining the tenant group and running sync makes the principal visible in User Access. An active principal with zero effective permissions still needs a Cost role assigned by an org admin. See the [Cost check steps](#run-the-cost-check).

## ClusterBot evidence from 2026-12-03

- OpenShift 4.22.24 ran operator commit `220b32a` with the embedded Go backend. Koku and RBAC migrations completed, the CMSC reached `Available=True` and `UIReady=True`, and the baseline Keycloak sync completed. Demo tenant bootstrap, data retention, and currency list checks passed.
- A single tenant Entra Web app was registered and the exact broker redirect was visible in the Azure portal. The live Keycloak broker used signature validation, PKCE S256, and tenant-specific discovery.
- With the lab ingress CA, the Cost UI reached the Keycloak login page. The Entra option returned HTTP 303 to the expected Entra authorization endpoint with the configured client, exact redirect, and PKCE S256.
- Interactive Entra sign-in created the linked Keycloak user. The Cost UI returned HTTP 500 at `/oauth2/callback` and the oauth2-proxy logs reported an unverified email. The linked user's `emailVerified` flag was false, and the lab realm had no SMTP configured. After the administrator verified the test user's address, a fresh login logged `AuthSuccess` and returned HTTP 302 from the callback.
- Cost API calls then returned 401 and the UI signed the user out. The linked account was missing both tenant attributes. Onboarding set both attributes, added the user to `/org-1234567`, and completed a manual sync. The RBAC API confirmed an active principal with `is_org_admin=false` and zero effective permissions.
- A fresh Entra login with the tenant attributes reached the Cost UI. The callback returned 302, the Cost User Access check returned 200, and the Sources and Account Settings APIs returned 403. The UI displayed “You do not have access to Cost management,” as expected for a user with no Cost role. The role assignment check remains pending.

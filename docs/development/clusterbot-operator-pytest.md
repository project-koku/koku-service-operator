# Cluster Bot: operator deploy + pytest

Runbook for reproducing the **operator** path on a Cluster Bot / MCE lab cluster
and running the ported `cost-onprem-chart` pytest suite against it.

This path continues [COST-7697](https://redhat.atlassian.net/browse/COST-7697)
(operator pytest parity, **Closed** — original port in PR #56). Active triage and
cluster-bot reproduction are tracked in
[COST-8121](https://redhat.atlassian.net/browse/COST-8121). Deploys via
`CostManagementServiceConfig` — **not** the Helm chart.

| Related docs | When to use |
|--------------|-------------|
| [clusterbot.md](clusterbot.md) | Quick Redpanda smoke (`scripts/clusterbot-smoke.sh`) — no AMQ Streams pytest infra |
| [allnamespaces.md](allnamespaces.md) | AllNamespaces watch vs suggested install NS |
| [demo-preprod.sh.md](demo-preprod.sh.md) | Full BYOI + UI OAuth mirror |
| [crc-testing.md](crc-testing.md) | Laptop `make run` against CRC |
| [cmsc-e2e.md](cmsc-e2e.md) | Operator lifecycle Go e2e after stack is Ready (COST-7698; not pytest) |
| [openshift-ci.md](../openshift-ci/openshift-ci.md) | Prow analogue: OLM catalog install + same stack/pytest scripts |
| [olm-bundle-testing.md](olm-bundle-testing.md) | Personal Quay bundle/catalog build (`catalog-build-amd64` on Mac ARM) |

## IQE OLM smoke only (no full stack)

Use this path to validate **OLM catalog install** (CatalogSource → Subscription
→ CSV → controller Deployment → CRD) **without** RHBK, Kafka, S3, or CMSC
reconcile. Tracked in [COST-8166](https://redhat.atlassian.net/browse/COST-8166)
(iqe-cost-management-plugin).

| Path | Infra needed | Validates |
|------|----------------|-----------|
| **IQE OLM smoke** (this section) | cluster-bot + `oc login` only | OLM wiring, operator pod, CRD, RBAC |
| **Full pytest** (below) | RHBK + Kafka + S4 + CMSC Ready | Application/day-one stack |

### Prerequisites

- MCE / cluster-bot cluster (OCP **4.18+**, **amd64** workers)
- IQE venv with `iqe-cost-management-plugin` checked out
- Pullable catalog image (see [catalog image](#catalog-image))

### Catalog image

| Source | When |
|--------|------|
| `quay.io/project-koku/koku-service-operator-catalog:latest` | After [operator CI](https://github.com/project-koku/koku-service-operator) publishes a bundle whose CSV references a pullable operator tag (see project PRs fixing `bundle-publish`) |
| Personal Quay (`quay.io/<user>/koku-service-operator-catalog:<tag>`) | PR branches, Mac-built catalogs — must be **public** (or cluster pull secret) and **linux/amd64** on cluster-bot |

Build personal catalog on Mac ARM: [olm-bundle-testing.md](olm-bundle-testing.md#build-and-push-catalog-personal-quay).

### Run IQE smoke

From `iqe-cost-management-plugin` (does not need local koku API or full `iqe tests plugin`):

```bash
export SERVICE_OPERATOR_CATALOG_IMAGE=quay.io/project-koku/koku-service-operator-catalog:latest

pytest --noconftest -p iqe_cost_management.fixtures.operator_fixtures \
  iqe_cost_management/tests/operator/test_service_operator.py::test_service_operator_clean_olm_catalog_installation \
  -vv -s --log-cli-level=INFO
```

Expect ~1–3 min after catalog is READY: CSV `Succeeded`, controller pod in
`openshift-operators`, operand namespace `cost-byoi` (default).

**Note:** The published CSV uses **AllNamespaces** install mode — controller in
`openshift-operators`, not OwnNamespace `cost-onprem`. Full CMSC pytest still
follows [Critical rules](#critical-rules-read-first) below.

### OLM cleanup between runs

```bash
oc delete subscription koku-service-operator -n openshift-operators --ignore-not-found
oc delete csv -n openshift-operators -l operators.coreos.com/koku-service-operator.openshift-operators --ignore-not-found
oc delete catalogsource koku-service-operator-catalog -n openshift-marketplace --ignore-not-found
oc delete namespace cost-byoi --ignore-not-found
```

## Goal

| Step | Outcome |
|------|---------|
| Infra | RHBK + AMQ Streams Kafka + S4 (S3 stand-in) on the cluster |
| Operator | Manager running **in-cluster** (not laptop `make run`) |
| CMSC | Sample CR reconciled to day-one success |
| Tests | `./scripts/run-pytest.sh` (~25–60 min without UI; ~1h with UI) |

Step 1 deploys external infra only. The default CMSC sample still **bundles
PostgreSQL and Valkey** in `cost-onprem` (lab/CI — not production BYOI).

**Day-one success (enough for most pytest):**

- `SchemaUpToDate=True`, `CoreServicesReady=True` (`CoreServicesAvailable`)
- Core Deployments healthy

`Available=True` (`AllComponentsReady`) and `Phase=Ready` are set only when
the whole pipeline succeeds, which requires Keycloak and the UI OAuth Secret.

**Expected to stay False without extra UI work:**

- `UIReady=False` and `Available=False` (`OAuthClientSecretMissing`)
- `Phase=Progressing` (until `UIReady=True`)

## Critical rules (read first)

### 1. AllNamespaces — suggested install NS `cost-onprem`

The operator watches **every** namespace. Recommended lab layout is still one
NS for operator + CR + pytest:

```text
operator NS  ==  CR NS  ==  NAMESPACE for pytest  ==  cost-onprem
```

BYOI (Kafka, RHBK, S4) may live in other namespaces. `make deploy` scaffolds
into `cost-onprem`.

See [allnamespaces.md](allnamespaces.md).

### 2. Use `scripts/deploy-incluster.sh`, not `make deploy` from a laptop

| Path | Cluster Bot pytest? |
|------|---------------------|
| `IMG=quay.io/... ./scripts/deploy-incluster.sh cost-onprem` | **Yes** — Quay image, lab webhook TLS, AllNamespaces |
| `make deploy` / `install-cmsc.sh` operator step | **No** — integrated registry push from laptop, cert-manager |
| `make run` / `go run ./cmd/main.go` | **No** — `*.svc.cluster.local` not reachable from laptop |

`deploy-incluster.sh` calls `scripts/deploy-dev.sh` (CRDs + RBAC), creates a
self-signed webhook serving-cert Secret, and rolls out the manager. It does
**not** install Validating/MutatingWebhookConfiguration — CR apply is not
admission-gated on this lab path (OLM/cert-manager covers production).

### 3. Pytest `NAMESPACE` must match the CR namespace

```bash
export NAMESPACE=cost-onprem
# Prefix for managed resource names (app.kubernetes.io/instance = CR name). Not a Helm release.
export HELM_RELEASE_NAME=cost-onprem
export KEYCLOAK_NAMESPACE=keycloak
```

## Cluster choice

| Item | Recommendation |
|------|----------------|
| **OCP version** | **4.18+** minimum; **4.20+** matches JIRA verification targets |
| **Bot type** | **MCE** for pytest (~1h) — longer TTL than CI Hypershift (~2h) |
| **Workers** | **≥2 workers** strongly recommended |
| **Storage** | Any default `StorageClass` (e.g. `gp3-csi` on AWS) |
| **S3** | Clusters without ODF/NooBaa need **`--deploy-s4`** |

Example cluster (Aug 2026 lab run):

- MCE AWS, OCP 4.20
- 3 masters + 3 workers, all `Ready`
- Domain: `apps.<cluster-id>.crt-mce-aws.devcluster.openshift.com`

## Prerequisites

### On the cluster

```bash
oc login --token=... --server=https://api....:6443
oc whoami                    # kube:admin
oc get nodes                 # all Ready
DOMAIN=$(oc get ingresses.config cluster -o jsonpath='{.spec.domain}')
echo "$DOMAIN"
```

### On your laptop

| Tool | Notes |
|------|--------|
| `oc`, `kubectl` | OpenShift 4.x CLI |
| `helm` v3+ | AMQ Streams / RHBK scripts |
| `yq`, `jq` | Deploy scripts |
| `openssl` | Used by `deploy-incluster.sh` for lab webhook certs |
| **bash 4+** | macOS `/bin/bash` is 3.2 — use Homebrew bash for `deploy-test-cost-onprem.sh` |
| Container engine | Only when **building** a new operator image |

### Mac vs Fedora / Linux

| Topic | macOS | Fedora / Linux |
|-------|-------|----------------|
| **bash** | `/opt/homebrew/bin/bash ./scripts/...` | `./scripts/...` |
| **Image arch** | `docker buildx build --platform linux/amd64 ...` | Usually native amd64 |
| **Registry push** | Integrated registry Route often fails (TLS) — **use Quay** | Same — prefer Quay |
| **pytest SSL** | Homebrew sets `REQUESTS_CA_BUNDLE` — see [Pytest on macOS](#pytest-on-macos) |

## Operator image (one-time or per branch)

Build and push **linux/amd64** (required on Apple Silicon):

```bash
export IMG=quay.io/<your-quay-user>/koku-service-operator:clusterbot-test

docker buildx build --platform linux/amd64 -t "$IMG" --push .
```

Keep `IMG` for all clusters until operator code changes.

## Step 1 — Infra (RHBK + Kafka + S4)

Creates `cost-onprem`, `keycloak`, `kafka`, `s4-test`. Skips operator, CMSC, and pytest.

**Mac:**

```bash
/opt/homebrew/bin/bash ./scripts/deploy-test-cost-onprem.sh \
  --namespace cost-onprem \
  --deploy-s4 \
  --skip-helm \
  --skip-chart-tests \
  --skip-tls \
  --verbose
```

**Fedora / Linux:**

```bash
./scripts/deploy-test-cost-onprem.sh \
  --namespace cost-onprem \
  --deploy-s4 \
  --skip-helm \
  --skip-chart-tests \
  --skip-tls \
  --verbose
```

**Verify (~30–45 min):**

```bash
oc get pods -n keycloak
oc get pods -n kafka
oc get pods -n s4-test
oc get kafka -n kafka
```

### Known S4 credential gap (script bug — fix in PR #127)

`deploy-s4-test.sh` creates Secret **`s4-credentials`**, but
`deploy-test-cost-onprem.sh` expects **`cost-onprem-storage-credentials`** in
`cost-onprem`. If the copy step logs a warning, sync manually before CMSC:

```bash
ACCESS_KEY=$(kubectl get secret s4-credentials -n s4-test -o jsonpath='{.data.access-key}' | base64 -d)
SECRET_KEY=$(kubectl get secret s4-credentials -n s4-test -o jsonpath='{.data.secret-key}' | base64 -d)
kubectl create secret generic cost-onprem-storage-credentials \
  --namespace=cost-onprem \
  --from-literal=access-key="${ACCESS_KEY}" \
  --from-literal=secret-key="${SECRET_KEY}" \
  --dry-run=client -o yaml | kubectl apply -f -
```

After CMSC reconcile, create buckets if preflight fails (`HeadBucket 403` /
`SignatureDoesNotMatch`). Re-run pytest — `s3_bucket_preflight` exercises bucket
access — or create them explicitly against the S4 endpoint:

```bash
# Redeploy regenerates s4-credentials only — it does not update cost-onprem-storage-credentials.
./scripts/deploy-s4-test.sh s4-test cleanup && ./scripts/deploy-s4-test.sh s4-test deploy

# Re-sync credentials into the operator namespace before CMSC reconcile / pytest:
ACCESS_KEY=$(kubectl get secret s4-credentials -n s4-test -o jsonpath='{.data.access-key}' | base64 -d)
SECRET_KEY=$(kubectl get secret s4-credentials -n s4-test -o jsonpath='{.data.secret-key}' | base64 -d)
kubectl create secret generic cost-onprem-storage-credentials \
  --namespace=cost-onprem \
  --from-literal=access-key="${ACCESS_KEY}" \
  --from-literal=secret-key="${SECRET_KEY}" \
  --dry-run=client -o yaml | kubectl apply -f -
```

Required buckets: `koku-bucket`, `ros-data`, `insights-upload-perma`
(`deploy-s4-test.sh` does not create them).

### S3 buckets before CMSC (recommended)

Step 1 deploys S4 and syncs credentials but **does not create** application
bucket names. Without buckets, `StorageReady` stays False and ingress readiness
fails (`HeadBucket` 404) until buckets exist. Create them **after Step 2**
(operator running) and **before Step 3** (or rely on pytest
`s3_bucket_preflight` at the start of Step 4 — that is too late for ingress
during CMSC reconcile):

```bash
oc -n cost-onprem exec deploy/cost-onprem-koku-api -- python3 -c "
import boto3, os
s3 = boto3.client('s3',
  endpoint_url=os.environ.get('S3_ENDPOINT'),
  aws_access_key_id=os.environ['AWS_ACCESS_KEY_ID'],
  aws_secret_access_key=os.environ['AWS_SECRET_ACCESS_KEY'],
  verify=False)
for b in ['koku-bucket', 'ros-data', 'insights-upload-perma']:
    try:
        s3.head_bucket(Bucket=b)
        print('exists', b)
    except Exception:
        s3.create_bucket(Bucket=b)
        print('created', b)
"
```

If the `exec` fails because `cost-onprem-koku-api` does not exist yet, create
buckets after CMSC reconcile using the same command, or use the pytest preflight
in Step 4.

### Keycloak Admin Console (lab)

RHBK stores bootstrap credentials in `keycloak-initial-admin`. Decode **both**
fields (username is base64-encoded in the Secret):

```bash
echo -n 'user='; oc get secret keycloak-initial-admin -n keycloak -o jsonpath='{.data.username}' | base64 -d; echo
echo -n 'pass='; oc get secret keycloak-initial-admin -n keycloak -o jsonpath='{.data.password}' | base64 -d; echo
```

Open `https://<keycloak-route>/admin`, select realm **`kubernetes`** (not
`master`). Customer-facing Keycloak user and **CMMO service account**
procedures: [keycloak.md](../install/keycloak.md) and [cmmo.md](../install/cmmo.md).

## Step 2 — Operator in-cluster

```bash
export IMG=quay.io/<your-quay-user>/koku-service-operator:clusterbot-test
./scripts/deploy-incluster.sh cost-onprem
```

```bash
oc -n cost-onprem rollout status deploy/koku-service-operator --timeout=180s
oc -n cost-onprem logs deploy/koku-service-operator --tail=30
```

## Step 3 — CMSC + cluster-bot patches

The community lab sample connects to external PostgreSQL/Valkey in `byoi-infra`.
Provision them with `scripts/deploy-byoi-infra.sh`, then apply the sample into
**`cost-onprem`** (same NS as Step 2). Do **not** use
`service.costmanagement_v1alpha1_costmanagementserviceconfig.yaml` unedited —
that file is a BYOI template with empty required fields and admission rejects it
until hosts and secrets are filled in.

```bash
DOMAIN=$(oc get ingresses.config cluster -o jsonpath='{.spec.domain}')
KEYCLOAK_HOST="$(oc get route keycloak -n keycloak -o jsonpath='{.spec.host}')"
test -n "$KEYCLOAK_HOST"
KEYCLOAK_URL="https://${KEYCLOAK_HOST}"

# oauth2-proxy verifies the Keycloak Route (issuerURL) TLS chain with this CA.
# Without it the UI pod crash-loops (x509: unknown authority) and the CR stays
# UIReady=False / Available=False reason WaitingForUI.
oc -n openshift-config-managed get configmap default-ingress-cert \
  -o jsonpath='{.data.ca-bundle\.crt}' > /tmp/ingress-ca.crt
oc -n cost-onprem create secret generic keycloak-ingress-ca \
  --from-file=ca.crt=/tmp/ingress-ca.crt --dry-run=client -o yaml | oc apply -f -

DOMAIN="$DOMAIN" KEYCLOAK_URL="$KEYCLOAK_URL" yq e '
  .metadata.namespace = "cost-onprem" |
  .metadata.name = "cost-onprem" |
  .spec.global.clusterDomain = strenv(DOMAIN) |
  .spec.objectStorage.endpoint = "s4.s4-test.svc.cluster.local" |
  .spec.objectStorage.port = 7480 |
  .spec.objectStorage.useSSL = false |
  .spec.objectStorage.secretName = "cost-onprem-storage-credentials" |
  .spec.objectStorage.buckets.koku = "koku-bucket" |
  .spec.objectStorage.s3.region = "us-east-1" |
  .spec.auth.keycloak.url = "http://keycloak-service.keycloak.svc.cluster.local:8080" |
  .spec.auth.keycloak.issuerURL = strenv(KEYCLOAK_URL) |
  .spec.auth.keycloak.tls.caCertSecretName = "keycloak-ingress-ca"
' config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig_community.yaml \
  | oc apply -f -
```

`scripts/deploy-incluster.sh` → `deploy-dev.sh` already grants `anyuid` to the
default ServiceAccount in the operator namespace.

Why these patches (sample defaults are ODF/CRC, not cluster-bot S4):

| Field | Sample default | Cluster-bot value |
|-------|----------------|-------------------|
| `objectStorage.endpoint` | ODF `s3.openshift-storage.svc` | S4 in `s4-test` |
| `objectStorage.s3.region` | unset | `us-east-1` (SigV4 with S4) |
| `auth.keycloak.url` | empty (`""`) | JWKS on in-cluster HTTP `:8080` (`http://keycloak-service.keycloak.svc.cluster.local:8080`) |
| `auth.keycloak.issuerURL` | commented | public Route HTTPS (tokens use this `iss`) |
| `auth.keycloak.tls.caCertSecretName` | unset (service-CA) | `keycloak-ingress-ca` — ingress CA so oauth2-proxy trusts the Keycloak Route |

Watch reconcile (~10–20 min):

```bash
oc -n cost-onprem get cmsc cost-onprem -o jsonpath='{range .status.conditions[*]}{.type}={.status} ({.reason}){"\n"}{end}'
oc -n cost-onprem get pods
```

Example good end state:

```text
SchemaUpToDate=True (MigrationComplete)
CoreServicesReady=True (CoreServicesAvailable)
Available=False (OAuthClientSecretMissing)
GatewayReady=True (GatewayReady)
IngressReady=True (IngressReady)
StorageReady=True (StorageReady)
UIReady=False (OAuthClientSecretMissing)
```

## Step 4 — Pytest

```bash
export NAMESPACE=cost-onprem
export HELM_RELEASE_NAME=cost-onprem
export KEYCLOAK_NAMESPACE=keycloak

# Without UI (recommended first pass on Mac)
./scripts/run-pytest.sh --no-ui -v

# Full suite including UI (see Playwright section)
./scripts/run-pytest.sh -v
```

Reports: `test/pytest/reports/junit.xml`, `test/pytest/reports/report.html`.

### Baseline numbers (reference only)

| Run | Result | Notes |
|-----|--------|-------|
| Elkana PR #56 (reference) | 151 passed, 62 failed, 17 skipped, 74 errors | Aggregate from PR; not apples-to-apples with below |
| Cluster-bot Aug 2026 (`--no-ui`) | 209 passed, 5 failed, 30 errors, 9 skipped | 253 tests; after S3 + Mac SSL fixes; MCE AWS OCP 4.20 |

Compare runs using the **same** `run-pytest.sh` flags and pytest markers.

### Pytest on macOS

Homebrew Python often exports `REQUESTS_CA_BUNDLE`, which makes `requests`
ignore `session.verify=False` unless `session.trust_env=False`.

**Workaround (until fixed in repo):**

```bash
unset REQUESTS_CA_BUNDLE SSL_CERT_FILE
./scripts/run-pytest.sh --no-ui -v
```

A code fix (`trust_env=False` in session fixtures + unset in `run-pytest.sh`)
is tracked for a follow-up PR.

### UI tests (Playwright)

`--no-ui` excludes `ui`, `performance`, and `helm` markers.

To run UI tests:

```bash
cd test/pytest && python3 -m venv .venv && source .venv/bin/activate
pip install -r requirements.txt
playwright install chromium
python -c "from playwright.sync_api import sync_playwright; p = sync_playwright().start(); b = p.chromium.launch(); b.close(); p.stop(); print('OK')"
```

Also requires `UIReady=True` — mirror OAuth secret:

```bash
NAMESPACE=cost-onprem CR_NAME=cost-onprem ./config/samples/byoi/mirror-ui-oauth-secret.sh
```

On macOS, `run-pytest.sh` may fail during `playwright install` (temp dir /
browser cache). Install browsers manually (above) or run UI tests on Fedora/CI.

## Known test gaps (Aug 2026 triage)

Failures after a healthy stack are concentrated in a few buckets — not hundreds
of unrelated bugs:

| Bucket | Symptom | Likely cause |
|--------|---------|--------------|
| **interpod suite** | `fixture 'rh_identity_header' not found` | Missing fixture in `suites/interpod/conftest.py` (PR bug) |
| **cost_management / rbac E2E setup** | `Could not get OpenShift source type ID` | `register_source()` curls from ingress pod; `complete_flow` uses test-runner pod |
| **E2E pipeline** | manifest/masu timeout after upload | Cluster-bot processing slow or backlog |
| **infra migration log** | missing string `Migrations completed successfully` | Brittle log assertion vs current koku wording |
| **tagging skips** | no tags in DB | Expected without full ingestion |
| **ROS recommendations API** | 404 on `/recommendations/openshift` | Expected when `spec.ros.enabled: false` (beta default). Pytest skips `suites/ros/` and E2E `test_09` when ROS is off — not product failures |

**ROS API coverage:** Beta cluster-bot runs use `ros.enabled: false` on the CMSC
sample. Recommendations API tests require `spec.ros.enabled: true` plus ROS/Kruize
images and reconciliation — out of G0 beta scope.

## Optional — UI login (`Phase=Ready`)

See [demo-preprod.sh.md](demo-preprod.sh.md); `mirror-ui-oauth-secret.sh` steps:
[config/samples/byoi/README.md](../../config/samples/byoi/README.md).

## Problems we hit (and fixes)

### `rhbk_args[@]: unbound variable` (Mac only)

macOS `/bin/bash` 3.2 + `set -u`. Use Homebrew bash for deploy scripts.

### Integrated registry push from laptop

`x509: certificate signed by unknown authority` on `docker login` to cluster
registry Route. **Fix:** Quay + `deploy-incluster.sh`.

### `exec format error` on operator pod

Apple Silicon built `arm64` image. **Fix:** `docker buildx build --platform linux/amd64`.

### Split operator NS vs CR NS

AllNamespaces reconciles a CMSC outside the operator pod NS. The recommended
lab is still one NS: `deploy-incluster.sh cost-onprem`.

### S3 preflight: 301 pytest errors

All tests error on `s3_bucket_preflight` (`HeadBucket 403` / `SignatureDoesNotMatch`).
**Fix:** S4 redeploy + credential sync + buckets (see Step 1).

### Mass `SSLCertVerificationError` on Mac pytest

**Fix:** unset `REQUESTS_CA_BUNDLE` or apply `trust_env=False` fix.

### Cluster died mid-run (CI Hypershift)

TTL ~2h, single worker overload. **Fix:** MCE, ≥2 workers, run infra first.

## Tear down

Delete the CR **first** and wait until it is gone. The operator lives in
`cost-onprem`; deleting the namespace first leaves the CR finalizer stuck.
Full order and recovery: [uninstall.md](../install/uninstall.md).

```bash
# Wait for the finalizer (ConsoleLink cleanup) while the operator is still up
oc delete cmsc -n cost-onprem --all --timeout=180s --ignore-not-found
# Fail closed: if the list itself fails (auth, API down), do NOT fall through
# to deleting namespaces on an empty-because-errored result.
if ! remaining=$(oc get cmsc -n cost-onprem --no-headers 2>/dev/null); then
  echo "Could not list CMSCs (oc get failed); not deleting the namespace." >&2
  exit 1
fi
if [ -n "$remaining" ]; then
  echo "CMSC still present; not deleting the namespace. See uninstall.md recovery." >&2
  exit 1
fi
oc delete ns cost-onprem s4-test kafka keycloak --ignore-not-found
```

## Quick reference — scripts

| Script | Cluster-bot pytest path? |
|--------|--------------------------|
| `deploy-test-cost-onprem.sh --deploy-s4 --skip-helm ...` | **Yes** — infra (RHBK, Kafka, S4) |
| `scripts/deploy-incluster.sh` | **Yes** — operator (preferred) |
| `scripts/deploy-byoi.sh` | Optional — full BYOI deps (see pre-prod) |
| `scripts/clusterbot-smoke.sh` | **Alternate** — Redpanda smoke, not this path |
| `install-cmsc.sh` / `make deploy` | **Avoid** on cluster-bot from laptop |
| `make run` | **No** — BYOI hostnames not reachable from laptop |
| `scripts/run-pytest.sh` | **Yes** — test orchestration |

## Related: operator lifecycle Go e2e (COST-7698)

After the stack reaches `SchemaUpToDate=True` and `Available=True`, you can run
the reconciler-focused Go suite on the **same cluster and namespace** (`cost-onprem`):

→ **[cmsc-e2e.md](cmsc-e2e.md)** — prerequisites, env vars, and per-spec skip conditions

This runbook covers **pytest** (application behavior, COST-7697). The Go suite
covers **operator lifecycle** (pause, drift, dependencies, migration gating).

## Related JIRA

- [COST-8121](https://redhat.atlassian.net/browse/COST-8121) — reproduce and triage pytest on cluster-bot (active)
- [COST-7697](https://redhat.atlassian.net/browse/COST-7697) — adapt pytest suite for operator (**Closed**)
- [COST-7698](https://redhat.atlassian.net/browse/COST-7698) — operator lifecycle Go e2e ([cmsc-e2e.md](cmsc-e2e.md))
- PR #56 — original pytest port (merged to `main`)

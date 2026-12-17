# Pre-prod demo runbook (prerequisites → operator → UI)

`scripts/demo-preprod.sh` installs a complete Cost Management self-managed
**demo/evaluation environment** on any OpenShift cluster: the prerequisites
(PostgreSQL, Valkey, MinIO-compatible object storage, RHBK Keycloak), the koku-service-operator, and the Cost Management UI.

The prerequisites are "BYOI" (bring your own infrastructure) in the operator's
design: the operator never provisions them — it validates and connects to
whatever the CR points at. For evaluation this demo deploys its own minimal
instances of the four services — real, working deployments, but single
replicas, no TLS (`--uninstall` removes them wholesale; `--reset` keeps them
and wipes only the Cost Management instance and data). For production you
point the CR at your own managed services instead; see
[docs/install/production.md](../install/production.md).

> **Demo/evaluation profile — not for production.** Insecure settings are in
> use by design (demo realm user, `sslMode: disable`, OIDC
> `insecureSkipVerify`). For production installs see
> [docs/install/production.md](../install/production.md).

## Quick start

```bash
./scripts/demo-preprod.sh                  # everything: prereqs + latest stable operator (quay.io/project-koku) + UI
./scripts/demo-preprod.sh --dry-run        # print the resolved plan and exit
./scripts/demo-preprod.sh --reset --context my-context   # instance + data teardown first (infra kept Ready; explicit context required)
./scripts/demo-preprod.sh --uninstall --context my-context  # remove demo-owned namespaces and stop
```

The default install source is `registry`: the latest **stable** operator
version, discovered from the published quay tags, installed via OLM
(CatalogSource → OperatorGroup → Subscription, Automatic approval). Nothing is
built locally. The latest stable release can lag behind the scripts in your
checkout (today that is `v0.0.1`, whose CRD still has `spec.kafka`). For the
current operator, pin a main build as described in
[Before you run](#before-you-run-match-the-scripts-and-the-operator-build)
instead of copying the unpinned Quick start command.

## Choose the operator install source

| `--source=` | What happens | Use when |
|---|---|---|
| `registry` (default) | The published operator from `quay.io/project-koku` via OLM; version discovered or pinned | You want the product as a customer gets it |
| `local` | Build the operator from this checkout (docker/podman or in-cluster OpenShift build) and deploy with raw manifests; the CMSC CRD and operator RBAC are bootstrapped by `scripts/deploy-dev.sh` first | You are developing operator code |
| `manual` | Prerequisites and the rendered CR are prepared; **you** install the operator through the OpenShift console (instructions printed) | Console-guided demos, or no cluster-admin for automation |

### Version selection (registry / manual)

- Default: the highest `vX.Y.Z` tag on the catalog repository. As of
  2026-12-17 that resolves to `v0.0.1` — the version the Red Hat Beta article
  pins. Version discovery follows catalog tags because the demo installs through OLM. Publishing an operator image alone does not add a catalog tag.
- **`v0.0.1` predates the Kafka retirement**
  ([#279](https://github.com/project-koku/koku-service-operator/pull/279)):
  its CRD still has `spec.kafka` and it runs the Listener, while this checkout
  of the script no longer deploys Kafka. To evaluate the current operator,
  pin a main build that matches your checkout, for example
  `--version "$(git rev-parse --short=7 upstream/main)"` (every main build is
  tagged with its short SHA) or `--version latest`. Only commits merged to
  `main` have catalog builds: a SHA from a local or PR branch fails with
  `version '…' not found`.
- `--version` accepts `vX.Y.Z`, a commit SHA (short or long — every main build
  is tagged), `latest`/`main`, or a tag with an `@sha256:…` digest suffix for
  absolute pinning.
- `--catalog-repo` selects another quay namespace (e.g.
  `quay.io/martin_povolny`); `--channel` sets the OLM subscription channel.
- A repository with **no semver tag** falls back to `:latest` **with a loud
  warning** — expected for personal dev repos, never silent.
- An explicit version that does not exist is an error listing available tags.

> **Version-switching caveat:** different catalog tags can contain the same
> CSV version. OLM needs an upgrade edge to move an existing installation.
> Check the installed CSV before switching builds. The demo warns about
> existing installations and offers `--reset` for a fresh install.

## Architecture handling

The cluster architecture is **autodiscovered** from the nodes (mixed-architecture
clusters warn and use the first node; anything other than amd64/arm64 fails).
Before anything is installed, the image-architecture preflight checks the
catalog image and every workload image of the CR; after the OLM install the
operator image the CSV deploys is checked too, and after the prerequisites are
deployed the running pod images are verified.

- **Mismatch → hard fail**, listing each offending image with the upstream
  [arm64 multi-arch issue](https://github.com/project-koku/koku-service-operator/issues/219)
  context and the `DEMO_*_IMAGE` override pointers.
- Images that cannot be verified (private registries such as
  `registry.redhat.io` need credentials) produce a **warning**, not a failure.
- `ARCH_CHECK=0` skips the checks (not recommended).

For **arm64 clusters**, use the sample's multi-arch Koku and UI images.
Use `--source=local` if the operator image only supports amd64.
The optional `scripts/demo-preprod.arm64.env` template sets the RHBK channel.

## Install modes

```bash
./scripts/demo-preprod.sh --prereqs-only   # prerequisites only, then stop (prints next steps)
./scripts/demo-preprod.sh --skip-prereqs --cr-file <your-cmsc.yaml>
                                           # operator only, on your own infrastructure
./scripts/demo-preprod.sh --watch          # observe an existing install (read-only) until the UI is ready
./scripts/demo-preprod.sh --watch --bootstrap-tenant
                                           # also list the CMMO reporting client, enable the principal sync and provision the demo tenant — completes a manual-source install
./scripts/demo-preprod.sh --console        # print the OpenShift console URL and username
```

`--reset` and `--uninstall` require an explicit cluster target (`--context`
or `KUBE_CONTEXT`): they refuse the implicit current kube context, so a
destructive run cannot land on whatever cluster happens to be active.

`--cr-file` applies **your** CostManagementServiceConfig instead of the
rendered one (fail-fast if the file is missing; the architecture preflight
reads its workload images; with `--source=manual` the printed instructions
point at your file). See the `_production` sample and
[docs/install/production.md](../install/production.md) for the fields a
production CR needs.

## Before you run: match the scripts and the operator build

The installer, the BYOI samples, and `deploy-rhbk.sh` run from your working
tree; only the operator comes from the catalog image. Run both from the same
point in history:

1. **Update the checkout to the upstream `main`.** An outdated checkout
   deploys an outdated stack. For example, a checkout older than
   [#279](https://github.com/project-koku/koku-service-operator/pull/279)
   still installs AMQ Streams and a Kafka cluster.

   ```bash
   git remote get-url upstream >/dev/null 2>&1 || \
     git remote add upstream https://github.com/project-koku/koku-service-operator.git
   git fetch upstream
   if [ "$(git rev-parse HEAD)" != "$(git rev-parse upstream/main)" ]; then
     echo "HEAD is not upstream/main; update the checkout before installing" >&2
     git log --oneline -1 HEAD
     git log --oneline -1 upstream/main
   fi
   ```

   If it prints the warning, move the checkout (for example
   `git switch --detach upstream/main`) before step 2.

2. **Install the operator build of that commit** (see
   [Version selection](#version-selection-registry--manual)) on the kube
   context of your cluster:

   ```bash
   if SHA="$(git rev-parse --verify --short=7 upstream/main)"; then
     ./scripts/demo-preprod.sh --context my-context --version "$SHA"
   else
     echo "upstream/main not found; add and fetch the upstream remote first" >&2
   fi
   ```

   An empty `--version` is accepted and installs the highest stable tag, so
   don't skip the check.

Expect 10–25 minutes; Keycloak and the first tenant bootstrap take the
longest.

## Small clusters (CRC, single-node OpenShift)

Small clusters need no special flag: the demo runs single replicas
everywhere. (`--single-node` and `--crc` only shrank the demo Kafka and were
removed with it.) All CRC specifics — host prerequisites, starting and
logging into the cluster, the minimal koku-only developer loop, arm64 image
rebuilds, and troubleshooting — are in [crc-testing.md](crc-testing.md).

### Local CRC (OpenShift Local): one-time setup

Start CRC and register a context named `crc` (full guide:
[crc-testing.md](crc-testing.md)):

```bash
crc start -p ~/.crc-secret.json
oc login -u kubeadmin -p "$(crc console --credentials | sed -n 's/.*-p \([^ ]*\).*/\1/p' | tail -1)" \
    https://api.crc.testing:6443 --insecure-skip-tls-verify=true
oc config set-context crc --cluster=api-crc-testing:6443 \
    --user=kubeadmin/api-crc-testing:6443 --namespace=default
```

Then run the demo against it:

```bash
./scripts/demo-preprod.sh --context crc
```

`oc login` refreshes the token; re-run it (not `set-context`) if the context
later reports `Unauthorized`.

## What you get

- Three namespaces (`cost-byoi`, `cost-byoi-infra`, `keycloak`; all
  parameterizable), the operator, and the full application stack.
- A **CMSC verification table** at the end of every run: every condition
  (`Available`, `UIReady`, `DatabaseReady`, …) with pass/fail and reasons —
  the same conditions the Red Hat Beta article lists. A failed install reports
  exactly which conditions are false and why. The table waits up to
  `DEMO_SETTLE_TIMEOUT_SECONDS` (default 300) for `Available=True` and
  `Progressing=False`, so a CMSC that is still settling after the UI rollout
  is not reported as a failure.
- A **bootstrapped demo tenant**: the Customer row and `org<org_id>` schema
  are provisioned in the koku-api pod after the CMSC is Ready, followed by an
  **API smoke check** of the two tenant-scoped endpoints (`data-retention`,
  currency list). Without this, a fresh on-prem install has no tenant until
  the first source is added: every request falls back to the `public` schema,
  Settings > Display shows "temporarily unavailable" for the data retention
  period and an empty currency dropdown, and report data stays empty. The
  bootstrap runs the same provisioning a first source would trigger
  (Customer + Tenant + schema cloned from the tenant template) and is
  idempotent. The org identity comes from `DEMO_ORG_ID` /
  `DEMO_ACCOUNT_NUMBER` (defaults `1234567` / `7890123`, matching the default
  RHBK realm); set them to the first `orgAdmin` user's values when a custom
  RHBK values file is used.
- **Keycloak principal sync**: when `deploy-rhbk.sh` has mirrored the sync
  client Secret (`keycloak-client-secret-rbac-sync`) into the app namespace,
  the rendered CR enables `spec.rbac.keycloakSync`. Before the tenant
  bootstrap, the installer runs one sync Job from the CronJob and waits for it,
  so the realm users, including `admin`, exist as RBAC principals before the
  smoke check. Without a principal, RBAC grants an org admin no Cost
  Management permissions and the smoke check fails with 403. A user-supplied
  CR (`--cr-file`) is applied unchanged.
- A **reporting client** for the cost management metrics operator (CMMO).
  The realm's `cost-management-operator` client carries the
  `rh_service_account` mapper, so its tokens reach Koku as a `ServiceAccount`
  identity. The rendered CR lists that client under
  `spec.rbac.reportingClients` with `DEMO_ORG_ID` / `DEMO_ACCOUNT_NUMBER`,
  and the operator bootstraps its `service-account-cost-management-operator`
  principal with Sources administrator (see
  [CMMO setup](../install/cmmo.md#register-a-reporting-client)). The entry is
  added only when the installed CRD has the field, and never to a
  `--cr-file` CR. `CMMO_TYPED_IDENTITY=0` keeps the client on the `User`
  identity and adds no entry; `COST_MGMT_OPERATOR_CLIENT_ID` renames the
  client.
- The UI Route and login: the realm user `admin` with a **random password**
  (generated at provisioning, stored in the Secret
  `{CR_NAME}-realm-admin` in the app namespace, printed once at the end;
  re-runs read it back from the Secret).
- Idempotent re-runs: every stage is skipped when already healthy.
- `--reset` deletes the selected CMSC, wipes the demo Keycloak realm, PostgreSQL databases, Valkey cache, and MinIO buckets,
  then recreates the application namespace for reinstall. If a wipe fails,
  reset stops before deleting the namespace and its database credentials.
  The reinstall re-imports the realm, which gives every client a new secret.
  A CMMO on the cluster keeps the old one in `cost-management-auth-secret` and
  gets `unauthorized_client`; refresh it after the reinstall (see
  [Troubleshooting](#troubleshooting)).
- `--uninstall` removes the demo-owned application and infrastructure
  namespaces and then exits. Shared CRDs, CatalogSources, cluster RBAC, and
  operators outside those namespaces remain available to other installations.
  A `kafka` namespace left by a demo from before the Kafka retirement is not
  touched; see [Troubleshooting](#troubleshooting) to remove it.

Both modes require an explicit cluster context. The script uses that context
throughout the operation and leaves the caller's active context in place.
They refuse teardown if another CMSC is present or the cluster cannot be
checked. The script records ownership when it creates a namespace. Reserve
these namespaces for this demo. For pre-existing namespaces and demo installs
created before ownership was recorded, use the [manual uninstall
procedure](../install/uninstall.md) after verifying which resources belong to
your install. When using `--skip-prereqs`, both modes leave external
infrastructure alone.

## Manual source: console install instructions

After `--source=manual` prepares everything, the script prints the exact
steps; in short: create a CatalogSource named `koku-service-operator-catalog`
in `openshift-marketplace` with the resolved catalog image (grpc), install
**Cost Management Service Operator** from the Software Catalog (channel
`beta`, All namespaces, the demo namespace, Automatic), wait for the CSV to be
`Succeeded`, then `oc apply -f` the rendered CR file, then finish and observe
with `--watch --bootstrap-tenant` (read-only observing is plain `--watch`).
That step also lists the CMMO client under `spec.rbac.reportingClients` and
enables `spec.rbac.keycloakSync`, which the console flow leaves out, then runs
one principal sync once the operator has created its CronJob.

## Configuration

`./scripts/demo-preprod.sh --help-env` prints every settings variable with
its default or description (generated from the env example, so it cannot
drift). All flags have environment-variable equivalents; the precedence is real
environment > `scripts/demo-preprod.local.env` >
`scripts/demo-preprod.env.example` (first file wins per variable). See the
comments in `scripts/demo-preprod.env.example` for the full list (namespaces,
version selection, `CONTAINER_TOOL` docker/podman, `ARCH_CHECK`,
`REALM_ADMIN_PASSWORD`, `DEMO_SMOKE`, profile, and the `DEMO_*_IMAGE`
overrides).

## Troubleshooting

- **UI pod crash-loops after a full cluster restart** — nginx resolves its
  gateway upstream at boot; it self-recovers, or delete the UI pod once the
  gateway Service exists (upstream
  [#221](https://github.com/project-koku/koku-service-operator/issues/221)).
- **No semver tag / `:latest` fallback warning** — expected on personal dev
  repos; pin `--version` for reproducibility.
- **Permission errors in preflight** — the registry source needs cluster-admin
  (CatalogSource in `openshift-marketplace`); restricted users get clear
  early errors instead of a mid-run failure. Use `--source=manual` with your
  administrator.
- **Keycloak pod crash-loops with `Provided hostname-admin is not a valid
  URL`; the script waits at "Still waiting for Keycloak CR..."** — the
  checkout predates the RHBK 26 Hostname v2 fix in `deploy-rhbk.sh`, which
  sets `spec.hostname.hostname` and `.admin` to full `https://` URLs. Update
  the checkout (see [Before you run](#before-you-run-match-the-scripts-and-the-operator-build))
  and re-run: an existing CR with bare hostnames is rewritten and `keycloak-0`
  restarted. `--uninstall` then reinstall is the clean recovery. To unblock a
  running install by hand, use the same `--context` as the demo (the demo
  doesn't switch your current context) and skip it if the value is already a
  URL:

  ```bash
  h="$(oc --context my-context -n keycloak get keycloak keycloak -o jsonpath='{.spec.hostname.hostname}')"
  case "$h" in
    http://*|https://*) echo "already a URL: $h" ;;
    *) oc --context my-context -n keycloak patch keycloak keycloak --type=merge \
         -p "{\"spec\":{\"hostname\":{\"hostname\":\"https://${h}\",\"admin\":\"https://${h}\"}}}"
       oc --context my-context -n keycloak delete pod keycloak-0 ;;
  esac
  ```
- **A `kafka` namespace (AMQ Streams, KafkaTopics) remains from an older
  demo** — demos from before the Kafka retirement created it; this demo
  neither uses nor removes it. Delete the KafkaTopics while their topic
  operator still runs, then the namespace. Check first that nothing else
  uses the namespace: the commands delete every topic in it. The AMQ Streams
  operator and the Strimzi CRDs are cluster-scoped; remove them only when
  nothing else on the cluster uses Kafka. Use the demo's `--context`:

  ```bash
  oc --context my-context -n kafka get kafkatopic,kafka,all
  oc --context my-context -n kafka delete kafkatopic --all --wait=true --timeout=120s
  oc --context my-context delete namespace kafka --timeout=300s
  # Only if no other workload uses AMQ Streams:
  oc --context my-context -n openshift-operators delete subscription amq-streams
  csvs="$(oc --context my-context -n openshift-operators get csv -o name | grep amqstreams || true)"
  [ -n "$csvs" ] && oc --context my-context -n openshift-operators delete $csvs
  crds="$(oc --context my-context get crd -o name | grep -E 'strimzi\.io$' || true)"
  [ -n "$crds" ] && oc --context my-context delete $crds
  ```

  If the namespace already hangs in `Terminating` on the
  `strimzi.io/topic-operator` finalizer (the topic operator is gone), clear
  the finalizers:
  `for t in $(oc --context my-context -n kafka get kafkatopic -o name); do oc --context my-context -n kafka patch "$t" --type=merge -p '{"metadata":{"finalizers":null}}'; done`.
- **Expected warnings on a healthy run** — `could not verify architecture`
  for `registry.redhat.io` images (credentials required; see
  [Architecture handling](#architecture-handling)),
  `Namespace 'keycloak' already exists` and `missing the
  kubectl.kubernetes.io/last-applied-configuration annotation` on a fresh
  cluster (the script creates and labels the demo namespaces before the
  sub-scripts apply them), and `Please migrate to v2beta1` from the Keycloak
  CR (`deploy-rhbk.sh` still uses `k8s.keycloak.org/v2alpha1`). The `--dry-run` plan lists the reset stage and `open UI: 1` even when
  `--reset` is not set or `--no-open` is; the run itself skips both.
- **`deploy-rhbk.sh` aborts with "curl TLS verification failed"** — the
  cluster's router CA does not match the served certificate (replaced ingress
  certificate, or a TLS-inspecting proxy in front of the `*.apps` domain).
  Set `RHBK_INSECURE_TLS=1` for such labs.
- **`--reset` fails with "could not obtain a Keycloak admin token"** — the
  machine running the installer cannot reach the Keycloak Route (no DNS for
  the cluster's `*.apps` domain). Set `KEYCLOAK_ADMIN_VIA=port-forward`: the
  realm deletion, like `deploy-rhbk.sh`, then reaches the Admin API through
  `oc port-forward` to `keycloak-service` (local port
  `KEYCLOAK_ADMIN_LOCAL_PORT`, default `18080`).
- **`--reset` fails with "demo postgres is running … but byoi-db-credentials
  is absent"** — the app namespace was deleted before `--reset` ran, so the
  database credentials (which live there) are gone while the databases still
  exist. Recovery: re-run the installer (its App Secrets step recreates the
  secret), then rerun `--reset`. For a demo-owned infra namespace,
  `--uninstall` removes the namespace and its databases.
- **CMMO reports `unauthorized_client` after `--reset`** — the realm re-import
  gave the `cost-management-operator` client a new secret, and CMMO's
  `cost-management-auth-secret` still holds the old one. Copy the new secret
  from the Keycloak namespace:

  ```bash
  oc -n costmanagement-metrics-operator patch secret cost-management-auth-secret --type=merge \
    -p "{\"data\":{\"client_secret\":\"$(oc -n keycloak get secret \
      keycloak-client-secret-cost-management-operator -o jsonpath='{.data.CLIENT_SECRET}')\"}}"
  ```

  CMMO uses it on its next upload cycle.
- **CMSC deletion times out** — verify that the operator is running and can
  complete finalizer cleanup, then retry. See the [manual recovery
  procedure](../install/uninstall.md#if-the-namespace-is-already-terminating)
  if the operator is already gone.
- **Build failures with podman** — `BUILD_MODE=docker` auto-detects docker
  (with buildx) or podman; the podman-docker shim is detected and avoided.
  Note that `BUILD_MODE=auto` prefers the in-cluster OpenShift build whenever
  `IMG` is the internal registry — set `BUILD_MODE=docker` explicitly (with
  `CONTAINER_TOOL` if you want to force the tool) to build locally.

## Related docs

- [docs/install/production.md](../install/production.md) — production installs
- [keycloak.md](../install/keycloak.md) — Keycloak/RHBK details
- [crc-testing.md](crc-testing.md) — everything CRC: host setup, the demo
  flow, the minimal koku-only developer loop, arm64 rebuilds, troubleshooting
- `./scripts/demo-preprod.sh --help` — the full flag reference

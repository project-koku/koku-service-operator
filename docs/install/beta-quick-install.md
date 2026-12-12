# Red Hat Lightspeed cost management self-managed — quick installation guide (Beta)

> **Published** — this is the content of the *quick installation guide*:
> <https://access.redhat.com/kb/7148128> (article 7148128, edited in place).
> The detailed procedures live in the *reference installation guide*:
> <https://access.redhat.com/kb/7150728> (draft: `beta-reference-install.md`).
>
> Verification status: Option A was verified end-to-end on CRC against
> commit 2258ce5 (all CMSC conditions, tenant bootstrap, API smoke checks,
> full OAuth login flow). Every Option B table value was verified against
> the installer source, the CRD defaults, and the sample CR, but the Option
> B handoff run (`--prereqs-only` → article install steps → Ready) was not
> completed: the verification host could not survive a resumed full-stack
> deployment. Re-verify on quiet hardware if users report Option B issues.

Red Hat Lightspeed cost management self-managed is a fully local deployment of
the cost management service running inside your own OpenShift cluster — you keep
full control of your data and configuration, and cluster cost data never leaves
your environment. For an introduction to cost management, the differences
between the managed and self-managed versions, and what is included in this
Beta, see the intro of the
[reference installation guide](https://access.redhat.com/kb/7150728).

*IMPORTANT: This Beta release is for **evaluation only**. Migration from the
Beta release to the general-availability release **will not be supported** —
plan to reinstall when GA is available.*

## Before you begin

- You have an OpenShift Container Platform 4.22 cluster (the version this
  Beta's catalog image is prepared for) (**amd64/x86-64** —
  arm64 clusters, including OpenShift Local on Apple Silicon, are not
  supported in this Beta: the published images are amd64-only).
- You have cluster-administrator access to the cluster, and the `oc` CLI.
- Minimum hardware for a **full installation** — Cost Management plus the
  evaluation dependencies the script deploys (Options A and B): 10 CPU
  cores, 24 GiB RAM, 550 GiB storage. On an OpenShift Local (CRC) instance,
  configure the VM with at least 24 GiB before installing
  (`crc config set memory 24576`) — the stack and its dependencies together
  exceed smaller VM sizes, and an exhausted VM stops without any diagnostic
  message — and use the `--single-node` flag. If you provide your own
  dependencies (Option C), the dependencies run outside your cluster; the
  reference installation guide lists the same minimums for the Cost
  Management stack itself.
- Cost management self-managed does **not** include its dependencies.
  PostgreSQL 16, a Redis-compatible cache, Kafka, S3-compatible object
  storage, and OIDC are prerequisites you provide. The install options below
  differ in how much of that work you do yourself.

*NOTE: Licensing exception: if you do not have your own Keycloak, PostgreSQL,
or Kafka (AMQ Streams), Red Hat Lightspeed cost management self-managed has a
licensing exception that allows you to use the Red Hat Build of Keycloak, the
Red Hat Build of Kafka, and the Red Hat PostgreSQL container image from the
Red Hat Catalog, provided that they are used only for cost management
self-managed.*

*IMPORTANT: Options A and B run `demo-preprod.sh`, a shell script from the
public `project-koku/koku-service-operator` GitHub repository, with
cluster-administrator privileges. It is an evaluation convenience provided
as-is: it deploys single-replica, no-TLS instances of the dependencies and
uses insecure demo settings. Do not run it against a production cluster, and
do not use its dependencies in production.*

## Installing Red Hat Lightspeed cost management self-managed

| | **Option A** — end-to-end script | **Option B** — script prerequisites | **Option C** — fully manual |
|---|---|---|---|
| Your time (the script then runs unattended) | about 10 minutes | about 5 minutes + the operator install | longest |
| Dependencies (PostgreSQL, cache, Kafka, storage, OIDC) | installed by the script | installed by the script | you install and configure them |
| Cost Management itself | installed by the script | you install it — the **supported operator path** | you install it — the **supported operator path** |
| Best for | the fastest look at the product | seeing the real installation with ready-made dependencies | rehearsing the production method, or using dependencies you already run |
| Evaluation only? | yes | yes | yes — but the method itself becomes the supported GA installation path |

Notes:

- Times are hands-on. Options A and B then run unattended for roughly
  30–40 minutes, including first-time image downloads.

- Options B and C install Cost Management exactly the same way — through the
  Cost Management Service Operator. They share the
  [Install Cost Management](#install-cost-management-supported-path) steps
  below; only the prerequisites differ.
- After installing Cost Management, every option continues with
  [Client clusters setup](#client-clusters-setup) and
  [Access the self-managed instance](#access-the-self-managed-instance).
- The script can also **uninstall** everything it deployed — Cost Management
  and the evaluation dependencies — leaving the cluster clean:
  `./scripts/demo-preprod.sh --uninstall --context <name>`.

## Option A — end-to-end evaluation in one command

The `demo-preprod.sh` script installs evaluation instances of the five
dependencies, then installs the published Cost Management Service Operator
and the full application stack, and finishes with a pass/fail verification
table and the UI login credentials.

1. Download the source code at the commit this guide was tested with and
   unpack it (no `git` required, use `curl` or your browser):

```
curl -L https://github.com/project-koku/koku-service-operator/archive/2258ce5.tar.gz | tar xz
cd koku-service-operator-*
```

   If you prefer `git`:
   `git clone https://github.com/project-koku/koku-service-operator.git && cd koku-service-operator && git checkout 2258ce5`

2. Run the installer (add `--single-node` on OpenShift Local):

```
./scripts/demo-preprod.sh --context <cluster-context-name> --single-node
```

*NOTE: `oc config get-contexts` lists your context names. The script prints
each numbered step as it runs and opens observer panes in `tmux` when
installed; detach with `Ctrl-b d`.*

3. When the run finishes with **Demo complete**, open the printed UI URL and
   log in as the `admin` user with the random password printed at the end.
   To retrieve it later:
   `oc -n <NAMESPACE> extract secret/<CR_NAME>-realm-admin --to=-`.

The script also provisions the demo organization, so Settings works
immediately — you can go straight to
[Client clusters setup](#client-clusters-setup) to connect a cluster and see
data.

*NOTE: This installs an **evaluation environment**: single-replica, no-TLS
dependency instances and insecure demo settings. It is not a production
installation, and migration from Beta to GA is not supported.*

**Removing everything:** `./scripts/demo-preprod.sh --uninstall --context <name>`
removes Cost Management, the operator, and all the dependencies the script
deployed, leaving the cluster clean. (Use `--reset` instead to wipe Cost
Management and its data but keep the dependencies Ready for a faster
re-install.)

## Option B — script-installed prerequisites, supported install

The script installs and wires the evaluation dependencies — including the
Keycloak realm, users, and clients — and then **you** install Cost Management
through the supported operator path, which is the part you would repeat in a
production environment.

1. Download the source code at the tested commit (as in Option A).

2. Install the prerequisites:

```
./scripts/demo-preprod.sh --context <cluster-context-name> --single-node --prereqs-only
```

3. Continue with [Install Cost Management (supported path)](#install-cost-management-supported-path)
   below, using the values the script provisioned:

| What the CostManagementServiceConfig needs | Value from the script |
|---|---|
| `metadata.namespace` | `cost-byoi` (the script's application namespace) |
| `metadata.name` | `cost-management` (the Keycloak client redirect URIs are built from these two values — keep them unless you changed the script's `NAMESPACE`/`CR_NAME`) |
| `spec.global.clusterDomain` | your cluster's apps domain (run `oc get ingress.config.openshift.io cluster -o jsonpath='{.spec.domain}'`) |
| `spec.database.host` + `port` / `secretName` / `sslMode` | `postgresql.cost-byoi-infra.svc.cluster.local` + `5432` / `byoi-db-credentials` / `disable` (the example CR's `require` does not apply — the script's PostgreSQL runs without TLS) |
| `spec.cache.host` + `port` / `auth.secretName` | `valkey.cost-byoi-infra.svc.cluster.local` + `6379` / `byoi-cache-credentials` |
| `spec.kafka.bootstrapServers` / `securityProtocol` | `cost-onprem-kafka-kafka-bootstrap.kafka.svc.cluster.local:9092` / `PLAINTEXT` |
| `spec.objectStorage.endpoint` + `port` / `useSSL` / `secretName` / `buckets` | `minio.cost-byoi-infra.svc.cluster.local` + `9000` / `false` / `byoi-s3-credentials` / `koku: koku-bucket`, `ingress: koku-upload-bucket` |
| `spec.auth.keycloak.url` / `issuerURL` | `http://keycloak-service.keycloak.svc.cluster.local:8080` / `https://keycloak-keycloak.<your-apps-domain>` |
| `spec.auth.keycloak.tls.insecureSkipVerify` | `true` (evaluation — the script's setting; in production, trust the Route certificate with `tls.caCertSecretName` instead) |
| UI OAuth client Secret (`<cr-name>-ui-oauth-client`) | **already created by the script** — skip the two OAuth-client sections of the reference guide |
| First login user | `admin` — retrieve the password with `oc -n cost-byoi extract secret/cost-management-realm-admin --to=-` |

*NOTE: You can skip the three Keycloak procedures and the two UI-OAuth-client
procedures in the reference guide — the script already performed them in the
evaluation Keycloak. The database (`costonprem_koku`, `costonprem_rbac`), the
Kafka topic, and the buckets are also pre-created.*

*NOTE: The example CR in the reference guide runs several components at 2
replicas (Celery `ocp` and `summary` workers, listener, envoy) and enables
the bundled monitoring stack. On an OpenShift Local instance, set those
replicas to 1 and `monitoring.enabled: false` — with the full example
configuration, the VM runs out of memory and stops without a diagnostic
message. Alternatively, size the VM around 28 GiB on a host that can
dedicate that much memory to it.*

4. After Cost Management is Ready, continue with
   [Client clusters setup](#client-clusters-setup).

**Removing everything:** remove the `CostManagementServiceConfig` **first** —
while the operator is still running — then the operator, as described in
[Removing the installation](https://access.redhat.com/kb/7150728#removing) in the reference guide. The
same `--uninstall` command as Option A then removes the script-installed
dependencies.

## Option C — fully manual installation

This is the method you will use in a production environment: you provide and
configure all five dependencies yourself, then install Cost Management
through the supported operator path. If you do not have the dependencies
installed yet, this is going to take the longest.

1. Provision and configure your external infrastructure — PostgreSQL 16,
   cache, Kafka, S3-compatible object storage, and OIDC — following
   [Prerequisites for Red Hat Lightspeed cost management self-managed] in the
   reference installation guide (https://access.redhat.com/kb/7150728#prerequisites).
2. Continue with [Install Cost Management (supported path)](#install-cost-management-supported-path)
   below.

## Install Cost Management (supported path)

Options B and C install Cost Management the same way. Each step links to the
full procedure in the
[reference installation guide](https://access.redhat.com/kb/7150728) — follow the
links for explanations, verification, and troubleshooting.

1. **Add the operator to the software catalog** — create the CatalogSource:

```
apiVersion: operators.coreos.com/v1alpha1
kind: CatalogSource
metadata:
  name: koku-service-operator-catalog
  namespace: openshift-marketplace
spec:
  sourceType: grpc
  image: quay.io/project-koku/koku-service-operator-catalog:v0.0.1
  displayName: Cost Management
  publisher: Red Hat
  grpcPodConfig:
    securityContextConfig: restricted
```

```
oc apply -f catalog-source.yaml
```

Full procedure: [Add the Cost Management Service Operator to the software
catalog] (https://access.redhat.com/kb/7150728#addcmsotocatalog).

2. **Install the operator** — in the OpenShift console, **Software Catalog**
   → search **Cost Management** → **Cost Management Service Operator** (the
   *Service* Operator, not the *Metrics* Operator) → **Install** (update
   channel: `beta`, the only channel in this Beta's catalog). Confirm it
   reaches status **Succeeded**.

   Full procedure: [Install the Cost Management Service Operator]
   (https://access.redhat.com/kb/7150728#installcmso).

3. **Create the CostManagementServiceConfig** — from the installed operator,
   **Create CostManagementServiceConfig**, and fill in your infrastructure
   values (Option B: use the table above). Copy the example CR and the field
   explanations from [Configure the Cost Management Service Operator]
   (https://access.redhat.com/kb/7150728#configurecmso) in the reference guide.

4. **Create the UI OAuth client Secret** (Option B: already done by the
   script — skip):

```
oc -n <NAMESPACE> create secret generic <CR_NAME>-ui-oauth-client \
  --from-literal=client-id=<ui-client-id> \
  --from-literal=client-secret='<client-secret>'
```

   Full procedure: [Configure the Cost Management UI OAuth Client] and
   [Create the UI OAuth client Secret] (https://access.redhat.com/kb/7150728#configurecostmgmtuioauth)
   in the reference guide.

5. **Verify** — the CostManagementServiceConfig is Ready when:

```
oc get costmanagementserviceconfig <CR_NAME> -n <NAMESPACE> \
  -o jsonpath='phase={.status.phase} UIReady={.status.conditions[?(@.type=="UIReady")].status}{"\n"}'
```

   Result: `phase=Ready UIReady=True`. The full conditions table is in
   [Verify the Cost Management Service Operator] (https://access.redhat.com/kb/7150728#verifycmso).

*NOTE: Known limitation (Beta): until your first client cluster uploads data,
**Settings > Display** shows an error for the data retention period and an
empty currency list. This is expected — see
[Client clusters setup](#client-clusters-setup).*

## Client clusters setup

Cost data comes from client clusters: install the Cost Management **Metrics
Operator** on every OpenShift cluster you want cost management to track, and
point it at your self-managed instance. The full procedures are in
[Client clusters setup] in the reference guide (https://access.redhat.com/kb/7150728#clientclustersetup).

1. **Install the Cost Management Metrics Operator** on the client cluster —
   console → **Software Catalog** → **Cost Management Metrics Operator** →
   **Install**.
2. **Create the authentication Secret** with the service-account client
   credentials you created in your OIDC provider:

```
oc -n costmanagement-metrics-operator create secret generic \
  operator-service-account \
  --from-literal=client_id=<client-id> \
  --from-literal=client_secret='<client-secret>'
```

   (Option A/B: the script created a ready-to-use service-account client in
   the evaluation Keycloak. On the **server** cluster, retrieve its
   credentials with
   `oc -n keycloak extract secret/keycloak-client-secret-cost-management-operator --to=-`,
   then use those values in this Secret on the **client** cluster.)

3. **Configure the metrics upload** — open the
   `CostManagementMetricsConfig` CR (create it if none exists) and set
   `api_url` to your self-managed gateway URL, `authentication.token_url` to
   your OIDC token endpoint with `type: service-account` and your secret
   name, `sources_path: /api/cost-management/v1/`, `create_source: true` so
   the operator registers the cluster as a source (this requires the
   service-account principal to hold the Sources administrator role), and
   `validate_cert` under `upload`: `true` if the client cluster trusts the
   gateway and token endpoint certificates (required for production),
   `false` when they use certificates it does not trust, such as the
   OpenShift default router certificate (common in evaluations). The
   complete example configuration is in [Configure clients to upload data
   to the server] (https://access.redhat.com/kb/7150728#cmmoconfiguration).

## Access the self-managed instance

1. In the OpenShift console of the server cluster, **Networking > Routes**,
   select your Cost Management project, and open the
   **cost-management-ui** route.
2. Log in with an org-admin user from your OIDC provider (Option A/B: the
   `admin` user the script created).

*NOTE: until your first client cluster uploads data, Settings > Display shows
an error for the data retention period and an empty currency list — this is
expected Beta behavior and resolves after the first upload.*

From here, use the
[cost management documentation](https://docs.redhat.com/en/documentation/cost_management_service/1-latest)
to analyze and optimize your costs.

# Testing on CRC (CodeReady Containers / OpenShift Local)

CRC provides a single-node OpenShift cluster for local development. The
operator runs locally (out-of-cluster) and talks to CRC via kubeconfig.

Two paths:

| Path | What it exercises | Section |
|------|-------------------|---------|
| **`./scripts/demo-preprod.sh --crc`** | Full BYOI stack (AMQ Streams + Keycloak + koku + RBAC + ingress + Envoy + UI) with the operator from the published registry (default) or built locally — the same flow as any other cluster, on the local arm64 node | [Full BYOI demo on CRC](#full-byoi-demo-on-crc) |
| **`make run` + the CRC minimal sample** | Operator out-of-cluster with external PostgreSQL and Valkey; no Kafka/Keycloak | rest of this document |

**Scope:** use the minimal koku-only path for **operator + koku API/celery**
iteration. For full UI, Kafka, Keycloak, and nginx timeout E2E, use the
[Full BYOI demo on CRC](#full-byoi-demo-on-crc) below or
[clusterbot.md](clusterbot.md).

## Quick start (minimal koku-only)

Two terminals, one step at a time:

```bash
# 0. Preflight (every new shell)
export KUBECONFIG=${HOME}/.crc/machines/crc/kubeconfig
oc get --raw /healthz   # must print: ok

# 1. Bootstrap CRD/RBAC (once per CRC restart)
make crc-dev CRC_NAMESPACE=cost-onprem

# 2. Build + push operator image (init containers need a real image in-cluster)
make crc-operator-image CRC_NAMESPACE=cost-onprem

# 3. Terminal A — operator
NAMESPACE=cost-onprem IMG=default-route-openshift-image-registry.apps-crc.testing/cost-onprem/koku-service-operator:dev make run

# 4. Terminal B — minimal CR (external DB/cache; no UI/Kafka/Keycloak)
oc apply -n cost-onprem \
  -f config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig_crc_minimal.yaml

oc get pods -n cost-onprem -w
```

Custom koku build (feature branch on Apple Silicon):

```bash
docker build --platform linux/arm64 -t default-route-openshift-image-registry.apps-crc.testing/cost-onprem/koku:my-tag .
./scripts/push-image-crc.sh default-route-openshift-image-registry.apps-crc.testing/cost-onprem/koku:my-tag
# patch spec.costManagement.api/masu.image in the CR, then:
oc delete job -n cost-onprem cost-management-koku-migrate --ignore-not-found
```

## Full BYOI demo on CRC

`./scripts/demo-preprod.sh --crc` (alias of `--single-node`) runs the
[pre-prod demo](demo-preprod.sh.md) against local CRC. The profile is **sizing
only** — 1+1 Kafka (`KAFKA_BROKER_REPLICAS`/`KAFKA_CONTROLLER_REPLICAS=1`,
10Gi/5Gi PVCs) instead of 3+3 / 360Gi, which never binds on the single CRC
disk. It does **not** set `KUBE_CONTEXT`, does not force a build mode, does not
select an architecture, and does not load image overrides; the amd64 path is
byte-identical with or without it.

**arm64 CRC nodes** additionally need arm64 workload images: the published
koku, ingress and `koku-ui-onprem` builds are amd64-only and
segfault / fail to pull on the arm64 node (multi-arch is pending upstream:
[project-koku/koku-service-operator#219](https://github.com/project-koku/koku-service-operator/issues/219)).
Copy the opt-in template over your local settings:

```bash
cp scripts/demo-preprod.arm64.env scripts/demo-preprod.local.env
```

It points the three workload images at arm64 rebuilds under `quay.io/martin_povolny/*`
(Envoy `proxyv2-rhel9` and `oauth2-proxy-rhel9` are Red Hat multi-arch and are
left as-is). No flag auto-loads it. The image-architecture preflight hard-fails
an install whose images cannot run on the node — with the template in place it
passes.

### One-time: create the `crc` kube context

```bash
crc start -p ~/.crc-secret.json
oc login -u kubeadmin -p "$(crc console --credentials | sed -n 's/.*-p \([^ ]*\).*/\1/p' | tail -1)" \
    https://api.crc.testing:6443 --insecure-skip-tls-verify=true
oc config set-context crc --cluster=api-crc-testing:6443 \
    --user=kubeadmin/api-crc-testing:6443 --namespace=default
```

`oc login` refreshes the token; re-run it (not `set-context`) if the context
later reports `Unauthorized`.

### Run it

```bash
# uses this repo's scripts/deploy-rhbk.sh for Keycloak
./scripts/demo-preprod.sh --context crc --crc --dry-run     # show the plan
./scripts/demo-preprod.sh --context crc --crc               # tmux: steps + two klock panes
./scripts/demo-preprod.sh --context crc --crc --reset       # wipe instance + data first (infra kept Ready: fast re-install)
./scripts/demo-preprod.sh --context crc --crc --uninstall   # remove demo-owned namespaces, then stop
```

(`KUBE_CONTEXT=crc` pins the context — without it the demo uses whatever
context is current.) Override any image with a matching env var, e.g.
`DEMO_KOKU_IMAGE=quay.io/you/koku DEMO_KOKU_TAG=arm64`. Rebuilding the arm64
workload images: see [the arm64
template](../../scripts/demo-preprod.arm64.env) for the source repos.

## Prerequisites

- CRC installed (`brew install --cask crc` or from [developers.redhat.com](https://developers.redhat.com/products/openshift-local))
- Pull secret at `~/.crc-secret.json` (download from Red Hat console)
- `oc` CLI available (CRC ships one at `~/.crc/bin/oc/oc`)
- `skopeo` for pushing images (`brew install skopeo`)

## Start CRC

```bash
crc setup                          # first-time setup (downloads ~4 GB bundle)
crc start -p ~/.crc-secret.json    # start the cluster (~5–10 min)
```

Check status:

```bash
crc status
```

If the cluster becomes unreachable after being left running for a long time,
restart it:

```bash
crc stop && sleep 30 && crc start -p ~/.crc-secret.json
export KUBECONFIG=${HOME}/.crc/machines/crc/kubeconfig
oc get --raw /healthz
```

Nuclear option (loses cluster state):

```bash
pkill -f vfkit; pkill -f "crc daemon"
crc delete --force && crc setup && crc start -p ~/.crc-secret.json
```

## Log in

`eval "$(crc oc-env)"` may not export `KUBECONFIG` on all shells. Prefer:

```bash
export KUBECONFIG=${HOME}/.crc/machines/crc/kubeconfig
crc console --credentials          # prints kubeadmin password

oc login -u kubeadmin -p <password> https://api.crc.testing:6443 \
  --insecure-skip-tls-verify
```

## Install CRDs and RBAC

```bash
./scripts/deploy-dev.sh cost-onprem
# Alias (same script): ./scripts/deploy-crc.sh cost-onprem
# or: make crc-dev CRC_NAMESPACE=cost-onprem
```

This script installs the CRD and AllNamespaces RBAC: `manager-role` via a
**ClusterRoleBinding**, plus `manager-cluster-role` via a ClusterRoleBinding
(Ingress discovery, ConsoleLink, narrow NooBaa `noobaa-admin` Secret get). Run it once per CRC restart.

Alternatively, do it manually:

```bash
oc new-project cost-onprem
make install   # regenerates manifests and applies CRDs via config/crd kustomize
oc apply -f config/rbac/role.yaml
oc apply -f config/rbac/cluster_access_role.yaml
oc create clusterrolebinding koku-operator-dev \
  --clusterrole=manager-role \
  --serviceaccount=cost-onprem:default
oc create clusterrolebinding koku-operator-dev-cluster \
  --clusterrole=manager-cluster-role \
  --serviceaccount=cost-onprem:default
oc adm policy add-scc-to-user anyuid -z default -n cost-onprem
```

## Run the operator

Local dev `make run` pins the informer cache with `NAMESPACE`. Prefer
`NAMESPACE=… IMG=… make run` (`make run` passes `--dev` and `--operator-image=$(IMG)`):

```bash
make crc-operator-image CRC_NAMESPACE=cost-onprem
NAMESPACE=cost-onprem IMG=default-route-openshift-image-registry.apps-crc.testing/cost-onprem/koku-service-operator:dev make run
```

`--dev` skips admission webhook registration (no TLS certs needed for
local dev). `--operator-image` is **required** for wait-for init containers.

The operator reads `~/.kube/config` (set by `eval "$(crc oc-env)"`) and
restricts its informer cache to the `cost-onprem` namespace (`NAMESPACE`).
In-cluster OLM installs watch every namespace. See
[allnamespaces.md](allnamespaces.md).

**Cluster Bot / remote OpenShift:** do not use `make run` with BYOI
`*.svc.cluster.local` hosts — use [clusterbot.md](clusterbot.md) /
`./scripts/deploy-incluster.sh` instead.

## Apply a sample CR

The default `small` profile requests roughly 3.5 CPU and 11 Gi of memory across
the core operator-managed pods, so small CRC VMs may leave pods `Pending`; use
the `crc_minimal` sample or give the VM more CPU/memory.

| Goal | Sample |
|------|--------|
| Koku API + celery only (recommended on CRC) | `config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig_crc_minimal.yaml` |
| BYOI template — fill in external infra (Kafka, Keycloak, S3, UI secrets) before applying; rejected by admission unedited | `config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig.yaml` |
| External Postgres/Valkey + public images | `config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig_community.yaml` |
| BYOI smoke | `config/samples/byoi/app/costmanagementserviceconfig-smoke.yaml` |

```bash
eval "$(crc oc-env)"

# Provision external PostgreSQL/Valkey, then apply the public-image sample.
BYOI_NAMESPACE=byoi-infra COST_NAMESPACE=cost-onprem ./scripts/deploy-byoi-infra.sh
oc apply -n cost-onprem \
  -f config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig_community.yaml

# The default sample is a BYOI template with empty required fields and is
# rejected by admission until you fill them in — do not apply it unedited.

# Watch reconciliation
oc get cmsc -n cost-onprem -w
oc describe cmsc cost-onprem-community -n cost-onprem
```

### Do you need Kafka on CRC?

**No** for koku-only API tests (e.g. async source create). Kafka is required for
the listener and SaaS-style event paths. The minimal sample does **not** disable
the listener: the operator treats `listener.replicas: 0` (and `auth.envoy.replicas: 0`)
as **2** replicas (`internal/resources/koku.go`, `envoy.go`). Without a reachable
Kafka bootstrap, listener pods may **CrashLoopBackOff** and `KafkaReady` stays
False — that is expected for API/celery-only smoke tests.

If you do deploy Kafka on CRC, shrink it to single replicas and use small
PVCs. `CRC=1` alone does not change the node pools — the defaults are 3
brokers + 3 controllers, which exhausts a small single-node VM; pass the
replica variables explicitly:

```bash
STORAGE_CLASS=crc-csi-hostpath-provisioner CRC=1 \
  KAFKA_BROKER_REPLICAS=1 KAFKA_CONTROLLER_REPLICAS=1 \
  KAFKA_BROKER_STORAGE=20Gi KAFKA_CONTROLLER_STORAGE=20Gi \
  ./config/samples/byoi/deploy-kafka.sh
```

The deploy script sets `strimzi.io/node-pools: enabled` on the Kafka CR.
If a 3+3 cluster is already running, scale the node pools down directly:
`oc patch kafkanodepool broker -n <ns> --type merge -p '{"spec":{"replicas":1}}'`
(and the same for the controller pool).

### Push images to the CRC registry

Direct `docker push` to the registry Route often fails TLS verification on macOS.
Use the helper script (port-forward + skopeo):

```bash
./scripts/push-image-crc.sh <host>/<namespace>/<image>:<tag>
```

### Object storage mock on arm64 CRC

`scripts/deploy-s4-test.sh` pulls `quay.io/rh-aiservices-bu/s4:latest`, whose
image index has no `linux/arm64` entry — on an Apple Silicon CRC the pod stays
in `ImagePullBackOff`. MinIO's own images are not an alternative anymore: the
community edition was archived in early 2026 and its images were removed from
Docker Hub and Quay. A working arm64 route is a maintained MinIO mirror,
pulled locally and pushed to the internal registry:

```bash
docker pull --platform linux/arm64 docker.io/pgsty/minio:RELEASE.2026-08-04T00-00-00Z
docker tag docker.io/pgsty/minio:RELEASE.2026-08-04T00-00-00Z \
  default-route-openshift-image-registry.apps-crc.testing/cost-onprem/minio:smoke
# certificate-based kubeconfig: mint a ServiceAccount token with
# system:image-builder on cost-onprem first, then export REGISTRY_CREDS
# (see scripts/push-image-crc.sh)
REGISTRY_CREDS="regpush:<token>" ./scripts/push-image-crc.sh \
  default-route-openshift-image-registry.apps-crc.testing/cost-onprem/minio:smoke
```

Deploy it **in the CR namespace** (same-namespace ServiceAccounts pull their
own registry images out of the box), reference the in-cluster registry path
`image-registry.openshift-image-registry.svc:5000/cost-onprem/minio:smoke`,
source `MINIO_ROOT_USER` / `MINIO_ROOT_PASSWORD` from a Secret with keys
`access-key` / `secret-key` (the same keys `objectStorage.secretName`
expects), and give it a **PVC** — buckets on an `emptyDir` evaporate when the
pod is recreated. Then point `spec.objectStorage` at
`<service>.<namespace>.svc.cluster.local:9000` with `useSSL: false` and create
the bucket; the koku image ships boto3:

```python
s3 = boto3.client("s3", endpoint_url="http://<service>.<ns>.svc.cluster.local:9000",
                  aws_access_key_id="<access-key>", aws_secret_access_key="<secret-key>",
                  config=Config(s3={"addressing_style": "path"}))
s3.create_bucket(Bucket="koku-bucket")
```

### UI OAuth client Secret (Keycloak stays external)

Keycloak remains external. The UI needs a same-namespace Secret with keys
`client-id` and `client-secret`. Until it exists, `UIReady` stays False. The
**minimal CRC sample** sets `ui.replicaCount: 0` to skip UI.

## Image note: arm64 vs amd64

CRC on Apple Silicon runs an **arm64** node. Konflux koku images are often
**amd64-only** and crash with `Illegal instruction` or segfault.

Use an arm64 build:

```yaml
costManagement:
  api:
    image:
      repository: quay.io/martin_povolny/koku   # arm64 community build
      tag: "latest"
```

Note: older personal arm64 rebuilds (for example `768be82-arm64`) can crash
**inside the CRC VM** with `Illegal instruction` (in the `jwt` import chain)
while running fine on the host CPU — the VM exposes a reduced ARM feature set.
`koku:latest` currently works on the node; verify a build inside the cluster
with a simple import probe (`oc run … -i --image=… -- python -c "import jwt"`)
before pinning an older tag.

When building locally: `docker build --platform linux/arm64 …`

For **clusterbot / typical OpenShift** (amd64 nodes), build with
`--platform linux/amd64`. See [demo-preprod.sh.md](demo-preprod.sh.md).

## Storage

The operator does not use a StorageClass. Test infrastructure such as
PostgreSQL, Kafka, or S4 may create PVCs and needs a working cluster default;
the CRC default is `crc-csi-hostpath-provisioner`.

## CRC vs cluster-bot

| | CRC (local) | Cluster-bot |
|--|-------------|-------------|
| Best for | Operator dev, koku API/celery smoke | Full stack, amd64, UI/nginx E2E |
| arm64 Mac | Build/push arm64 images yourself | Uses amd64 nodes |
| Setup time | High first time; fragile under load | Queue + automated BYOI |
| Kafka/UI | Optional / skip with minimal sample | Usually included |

## Common issues

| Symptom | Cause | Fix |
|---------|-------|-----|
| `TLS handshake timeout` | CRC hung under load | `crc stop && crc start`; wait for `oc get --raw /healthz` → `ok` |
| `Missing or incomplete configuration` | `KUBECONFIG` not set | `export KUBECONFIG=$HOME/.crc/machines/crc/kubeconfig` |
| `ImagePullBackOff` on init container | `--operator-image` points to missing Quay tag | `make crc-operator-image` |
| `Illegal instruction` on migrate | amd64 koku image on arm64 CRC | arm64 image; `docker build --platform linux/arm64` |
| Registry push TLS / EOF | Route cert / podman VM networking | `./scripts/push-image-crc.sh` |
| Kafka brokers `Pending` forever | 100Gi PVC on CRC disk | `KAFKA_BROKER_STORAGE=20Gi` + `CRC=1` |
| Kafka pods never created | Missing `strimzi.io/node-pools: enabled` | Fixed in `deploy-kafka.sh` |
| BYOI CR `Progressing`, no pods | External DB/Kafka hosts don't exist | Delete stale CRs; configure the external endpoints used by the sample |
| `StorageReady` False | No S3/ODF on CRC | Expected for minimal dev; koku may still run migrations |
| Listener `CrashLoopBackOff` / `Available=False` | No Kafka on CRC minimal sample | Expected; koku API/celery can still run migrations and serve API |
| Migrate job not deleted after image patch | Wrong Job label selector | `oc delete job -n cost-onprem cost-management-koku-migrate --ignore-not-found` |
| Deployment still on old image after CR patch | Operator did not roll image | `oc set image deploy/... *=<new-image>` or delete Deployment |

Legacy fixes (already in operator):

| Symptom | Fix |
|---------|-----|
| `No module named listener` | Uses `python manage.py listener` |
| Django file log on read-only FS | `readOnlyRootFilesystem` not set on koku pods |
| BYOI probes fail under `make run` | `*.svc` not resolvable from local dev — use cluster-bot |

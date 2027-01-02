# Cost Management must-gather

A must-gather image for the on-prem Cost Management stack deployed by
koku-service-operator (COST-7891). Support asks for its output when a
customer reports a problem with the operator or the stack it manages.

```bash
oc adm must-gather --image=<must-gather image> --dest-dir=./cost-mg
# Logs from the last two hours only:
oc adm must-gather --image=<must-gather image> --since=2h
# Together with the default OpenShift must-gather:
oc adm must-gather --image=<must-gather image> --image-stream=openshift/must-gather
```

The image is not released yet. Until it is, build it from this repository
(see [Building](#building)).

## What is collected

| Output path | Content |
|---|---|
| `version` | Image name and version (`COST_MUST_GATHER_VERSION`) |
| `gather-progress.log` | Start, collector completion, publication or the reason nothing was published |
| `gather-debug.log` | What ran, what failed, `oc` errors |
| `cluster/` | ClusterVersion, nodes, Cost Management OLM objects (CSV, Subscription, InstallPlan), operator ConsoleLinks |
| `cluster-scoped-resources/` | `CostManagementServiceConfig` and `CostManagementMetricsConfig` CRDs |
| `namespaces/<operator ns>/` | koku-service-operator Deployment and pods (labelled `app.kubernetes.io/name=koku-service-operator`) |
| `operator/<ns>/<pod>/<container>/` | Operator logs: `current.log`, and `previous.log` after a restart. `oc adm inspect` collects logs only for whole namespaces, so they are fetched with `oc logs`. |
| `namespaces/<CR ns>/` | `oc adm inspect` of every namespace that has a `CostManagementServiceConfig`: workloads, pods and their logs (current and previous), events, ConfigMaps, Services, Routes, NetworkPolicies, Jobs, the CR itself |
| `cost-management/<ns>/<name>/conditions.txt` | One line per CR status condition |
| `cost-management/<ns>/<name>/masu-status.json` | Masu `status/` report: Celery workers and connection counts per database. Kept only if the request succeeds and returns valid JSON. |
| `namespaces/<ns>/costmanagement-metrics-cfg.openshift.io/` | `CostManagementMetricsConfig` CRs (Metrics Operator upload and source status) |

`--since` and `--since-time` limit the pod logs. Each collector is best
effort: a failure is logged in `gather-debug.log` and the gather goes on.

A collector still running after 7 minutes is stopped and its partial output is
published, because `oc adm must-gather` gives up after 10 minutes by default.
For a large installation, raise both limits (`COST_GATHER_DEADLINE` is in
seconds), or use `--since`:

```bash
oc adm must-gather --image=<must-gather image> --timeout=30m \
  -- env COST_GATHER_DEADLINE=1500 /usr/bin/gather
```

Collectors write to a staging directory under `$TMPDIR` (default `/tmp`),
not to `/must-gather`. `oc adm must-gather` copies `/must-gather` even when it
kills the gather (volume watchdog, `--timeout`), so data reaches it only after
redaction. A killed gather leaves just `version` and `gather-progress.log`.
If moving a redacted entry into `/must-gather` fails, `gather-progress.log`
says `publication incomplete` and names the entries that are missing.

## Reading the output

1. `gather-progress.log`: whether the gather is complete, and what was stopped,
   withheld or not published.
2. `cost-management/<ns>/<name>/conditions.txt`: which part of the stack is not
   ready.
3. `operator/<ns>/<pod>/<container>/current.log`: why the operator cannot make
   progress.
4. `namespaces/<ns>/`: events and pod logs of the failing component.

## What is not collected

- **Secret values.** `oc adm inspect` replaces each value with its length
  (certificates are kept). `gather_cost_redact` then makes two passes over the
  collected files:
  1. Known values: it reads the Secrets of every collected namespace and
     removes their values from all files, also base64-, URL-, HTML- and
     JSON-encoded. The values stay in memory. Identifiers (user names, hosts,
     buckets), values shorter than 8 characters and plain words of up to 15
     letters are skipped, because they also match ordinary text.
  2. Shapes: values of credential keys (`password`, `client_secret`,
     `S3_SECRET`, `token` and similar, also as `name`/`value` env entries),
     JWTs, `Authorization` headers, AWS access key IDs, passwords in URLs and
     PEM private keys.

  Files that are not text cannot be checked, so they are deleted and listed in
  `gather-progress.log`, as are namespaces whose Secrets could not be read. If
  redaction fails, nothing is published except `version` and
  `gather-progress.log`.

  Redaction is best effort. A credential in free text that is not in a Secret
  of a collected namespace can remain. Review the output before sharing it.
- **Database content.** No dumps, no queries against tenant data. The
  database is external (BYOI), so its server logs are not collected either.
- **External infrastructure** (PostgreSQL, Valkey, object storage, Keycloak)
  and namespaces without a `CostManagementServiceConfig`. Collect them with
  `oc adm inspect ns/<namespace>` when needed.
- **Metrics Operator logs.** A must-gather for that operator is COST-6871.

## Layout

| Path | Role |
|---|---|
| `collection-scripts/gather` | Entry point: staging directory, collectors in parallel, redaction, publication |
| `collection-scripts/gather_cost_common` | Shared names, `inspect` wrapper, `--since` handling |
| `collection-scripts/gather_cost_cluster` | Cluster-scoped context |
| `collection-scripts/gather_cost_operator` | Operator deployment, pods and logs |
| `collection-scripts/gather_cost_service` | Per-CR namespace, conditions, Masu status |
| `collection-scripts/gather_cost_metrics` | Metrics Operator CRs |
| `collection-scripts/gather_cost_redact` | Redaction pass (Python, stdlib only) |
| [`../Dockerfile.must-gather`](../Dockerfile.must-gather) | Image build |
| [`../scripts/must-gather_test.sh`](../scripts/must-gather_test.sh) | No-cluster tests (`make test-scripts`) |

The image builds on `registry.redhat.io/openshift4/ose-must-gather-rhel9`,
pinned by digest. It provides `oc`, `python3` and `rsync`. The collectors use
the `gather_cost_` prefix so they do not clash with the base image's scripts.

## Building

```bash
podman build -f Dockerfile.must-gather -t cost-must-gather:dev .
```

On a lab cluster whose nodes cannot pull from `registry.redhat.io`, build in
the cluster with the release payload's must-gather image as the base:

```bash
oc new-project cost-mg-lab
oc new-build --binary --strategy=docker --name=cost-must-gather \
  --build-arg=MUST_GATHER_BASE="$(oc adm release info --image-for=must-gather)"
oc patch bc/cost-must-gather --type=merge \
  -p '{"spec":{"strategy":{"dockerStrategy":{"dockerfilePath":"Dockerfile.must-gather"}}}}'
oc start-build cost-must-gather --from-dir=. --follow
# The gather pod runs in a temporary namespace and must be able to pull:
oc policy add-role-to-group system:image-puller system:serviceaccounts -n cost-mg-lab
oc adm must-gather \
  --image=image-registry.openshift-image-registry.svc:5000/cost-mg-lab/cost-must-gather:latest
```

## Release (not done yet)

1. Konflux component in `cost-mgmt-dev-tenant` with its own
   `.tekton/*-must-gather-*` pipelines, triggered by changes under
   `must-gather/` and `Dockerfile.must-gather`.
2. Release repository on `registry.redhat.io` (for example
   `costmanagement/costmanagement-must-gather-rhel9`) and its release mapping.
3. `operators.openshift.io/must-gather-image` in the bundle annotations
   (`hack/bundle/downstream.yaml`), pinned by digest. If the image is also a
   `relatedImage` for disconnected installs, it must pass the FIPS check.

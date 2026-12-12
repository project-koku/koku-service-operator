# Uninstall

Remove the `CostManagementServiceConfig` **before** the operator or the
namespace.

> **Demo installs:** `./scripts/demo-preprod.sh --uninstall --context <name>`
> removes the selected CMSC and the namespaces owned by that demo. Follow
> the manual procedure below for existing installations without a recorded
> namespace owner or for additional cleanup of cluster-wide resources.

The CR carries a finalizer
(`costmanagementserviceconfigs.service.costmanagement.openshift.io/cleanup`)
that deletes the cluster-scoped ConsoleLink. That cleanup runs **only while the
operator pod is still running**. Releases that supported ROS could also leave
Kruize ClusterRoles and ClusterRoleBindings; remove those legacy objects
manually when cleaning up an installation that used that feature.

So delete the CR **while the operator pod is still running**, wherever that pod
lives. Under AllNamespaces the manager runs cluster-wide and reconciles a CMSC
in any namespace — it need not share the CR's namespace. What matters is that
the pod is alive when the CR is deleted, so the finalizer can strip.

Colocating the operator and CR in one namespace (the recommended lab layout) is
the specific case where deleting that namespace also kills the manager: if you
delete the namespace (or the operator Deployment / CSV) first, the manager dies
before it can strip the finalizer, the namespace stays `Terminating`, and the
ConsoleLink leaks cluster-wide.

This does **not** delete your PostgreSQL, Kafka, object storage, or Keycloak.
Those stay until you remove them.

## Procedure

Replace the namespace and CR name with yours. The `if` gate is required: a
`--timeout` expiry still returns, and without `set -e` the next command would
delete the namespace while the finalizer is present.

```bash
export NAMESPACE=cost-onprem
export CR_NAME=cost-management-minimal

# Confirm the operator is still running
oc -n "$NAMESPACE" get deploy,pods

# Delete the CR and wait for finalizer cleanup
oc -n "$NAMESPACE" delete cmsc "$CR_NAME" --timeout=180s
# Fail closed: --ignore-not-found returns success + empty only when the CR is
# truly gone; a real query failure (auth, API down) is nonzero and must NOT
# fall through to deleting the namespace.
if ! remaining=$(oc -n "$NAMESPACE" get cmsc "$CR_NAME" --ignore-not-found -o name 2>/dev/null); then
  echo "Could not query the CMSC (oc get failed); not deleting the namespace." >&2
  exit 1
fi
if [ -n "$remaining" ]; then
  echo "CMSC still present; not deleting the namespace. See recovery below." >&2
  exit 1
fi

# Then remove the operator and/or the namespace
oc delete ns "$NAMESPACE"
```

If you installed via OLM, delete the CR (and confirm NotFound) **before** the
Subscription / CSV — not the other way around.

## Legacy demo installs without an owner annotation

Older demo installs do not have the namespace owner annotation, so
`demo-preprod.sh --uninstall` intentionally refuses to remove them. Do not add
the annotation just to bypass that guard. First complete the CMSC deletion
above while the operator is running, then inspect every namespace listed by
the dry-run plan. Include `--skip-prereqs` if the original demo used it:

```bash
export KUBE_CONTEXT=your-context
./scripts/demo-preprod.sh --dry-run --uninstall --context "$KUBE_CONTEXT"
# For an install that used external infrastructure, add --skip-prereqs above.

export NAMESPACE=cost-byoi
export INFRA_NAMESPACE=cost-byoi-infra
export KAFKA_NAMESPACE=kafka
export KEYCLOAK_NAMESPACE=keycloak

oc --context "$KUBE_CONTEXT" get all,pvc,secrets,configmaps,serviceaccounts,roles,rolebindings -n "$NAMESPACE"
oc --context "$KUBE_CONTEXT" get all,pvc,secrets,configmaps,serviceaccounts,roles,rolebindings -n "$INFRA_NAMESPACE"
oc --context "$KUBE_CONTEXT" get kafkas.kafka.strimzi.io,kafkanodepools.kafka.strimzi.io,kafkatopics.kafka.strimzi.io -n "$KAFKA_NAMESPACE"
oc --context "$KUBE_CONTEXT" get keycloaks.k8s.keycloak.org,keycloakrealmimports.k8s.keycloak.org -n "$KEYCLOAK_NAMESPACE"
```

The expected demo inventory includes `deploy/postgresql`, `deploy/valkey`,
`deploy/minio` and `job/minio-init` in the infrastructure namespace; the
configured Kafka cluster and its node pools/topics in the Kafka namespace; and
`Keycloak/keycloak` plus `KeycloakRealmImport/kubernetes-realm` in the
Keycloak namespace. Compare the full inventory, including PVCs, secrets, and
operator resources, with the manifests and settings used by that demo. These
names alone do not prove ownership.

Only delete a namespace if you have confirmed that every object in it belongs
to this demo. Namespace deletion removes all namespaced objects. If a namespace
contains shared or unfamiliar resources, keep the namespace and remove only
the individually verified demo objects by their exact names. Stop if ownership
is unclear. For a fully dedicated legacy demo, delete its verified namespaces
explicitly with the selected context. If the original install used
`--skip-prereqs`, set the array to the application namespace only:

```bash
DEMO_NAMESPACES=("$NAMESPACE" "$INFRA_NAMESPACE" "$KAFKA_NAMESPACE" "$KEYCLOAK_NAMESPACE")
# For --skip-prereqs installs, use instead:
# DEMO_NAMESPACES=("$NAMESPACE")
oc --context "$KUBE_CONTEXT" delete namespace "${DEMO_NAMESPACES[@]}"
```

Do not remove shared cluster-scoped CRDs, CatalogSources, ClusterRoles, or
operator installations as part of this manual cleanup.

## If the namespace is already Terminating

The operator is gone and the finalizer is stuck. Strip it, then delete the
leaked cluster-scoped objects:

```bash
export NAMESPACE=cost-onprem
export CR_NAME=cost-management-minimal

oc -n "$NAMESPACE" patch cmsc "$CR_NAME" --type=merge \
  -p '{"metadata":{"finalizers":[]}}'
oc delete consolelink "${CR_NAME}-cost-management" --ignore-not-found
oc delete clusterrole,clusterrolebinding \
  -l app.kubernetes.io/managed-by=koku-service-operator,app.kubernetes.io/instance="${CR_NAME}",app.kubernetes.io/component=ros-optimization \
  --ignore-not-found
```

The namespace should finish terminating within a few seconds.

If `oc patch` is denied with a webhook timeout, the operator Service is gone
but the cluster-scoped admission configs remain (`failurePolicy: Fail` on CMSC
CREATE/UPDATE). That is the OLM path; in-cluster `scripts/deploy-incluster.sh`
does not install those configs. Delete the Cost Management webhook
configurations (or the CSV, which owns them), then retry the patch:

```bash
oc get mutatingwebhookconfiguration,validatingwebhookconfiguration -o name \
  | grep costmanagementserviceconfig
# oc delete mutatingwebhookconfiguration/<name> validatingwebhookconfiguration/<name>
```

Then retry the `oc patch` above. Remove legacy Kruize RBAC only if it remains from a prior ROS-enabled release.

## Lab reset

`scripts/demo-preprod.sh --reset --context <name>` deletes the CMSC first
and waits for the operator's finalizer. It wipes the demo data, then
recreates the application namespace for reinstall. A failed wipe leaves the
application namespace available for retry. `--uninstall --context <name>`
removes the demo-owned infrastructure namespaces as well, then exits. Both
modes retain shared cluster resources. With `--skip-prereqs`, external
infrastructure stays in place.

`scripts/install-cmsc.sh` cleanup also deletes the CR first, but it does **not**
strip a stuck finalizer — if the operator is down, that path can still leave
the namespace `Terminating`. Use the recovery steps above.

Cluster Bot tear-down in [clusterbot.md](../development/clusterbot.md) follows
the CR-first order.

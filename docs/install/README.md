# Install and configure Cost Management (on-prem)

Customer-facing guides for the Cost Management service operator. You install
the operator, apply one `CostManagementServiceConfig` (short name `cmsc`), and
the operator deploys the application stack against **your** PostgreSQL, Kafka,
object storage, and OIDC.

The operator manages the Cost Management application stack against your
external infrastructure. ROS and Kruize workloads are not part of this
operator.

There is no OperatorHub catalog yet. The CSV advertises **AllNamespaces**
(suggested install NS `cost-onprem`). OwnNamespace is not supported. See
[quickstart.md](quickstart.md#install-the-operator).

## Upgrade note: reinstall required

This beta release does not support in-place upgrades from earlier operator
releases. There is no conversion webhook or automatic migration for the removed
CMSC fields, bundled database/cache workloads, ROS/Kruize, or Django
insights-rbac data. Do not approve an OLM update for an existing installation.
Delete the old `CostManagementServiceConfig` while its operator is running,
remove the old operator, then install this release as a new instance with
externally managed infrastructure. See the [uninstall guide](uninstall.md) for
the CR-first removal procedure.

Before uninstalling, save the CMSC configuration and Secrets. If you used the
operator-managed PostgreSQL, take a database backup before deleting the old
installation; this release will not copy that data into external PostgreSQL.
Provision external PostgreSQL and Valkey, configure their hosts and credentials
in the new CMSC, and restore any database content you need to keep. ROS and
Kruize workloads and recommendation data are not carried into the new
installation.

The old Django insights-rbac groups, policies, bindings, and custom roles are
not imported into rbac-mini. The old Django records are not automatically
deleted from PostgreSQL, but the new backend does not read them. Recreate the
required assignments through rbac-mini after installation. Keep the
`costonprem_rbac` database: rbac-mini uses it. Remove only Django-specific
tables after confirming they are no longer needed.

The removed CMSC fields include `spec.database.{deploy,image,storage,resources}`,
`spec.cache.{deploy,image,persistence,resources}`, `spec.global.storageClass`,
`spec.ros`, `spec.kruize`, `spec.objectStorage.buckets.ros`, and
`spec.rbac.{image,worker,backend}`. These fields are no longer in the CRD and
may be pruned if an old CR is written. The new CMSC must set external database
and cache connection details.

If ROS was enabled, Kruize's cluster-scoped RBAC objects have no owner reference
and survive uninstall. List the objects for the old CMSC, verify their names,
then delete only those objects:

```bash
export CR_NAME=cost-management-minimal
oc get clusterrole,clusterrolebinding -o name | grep -F -- "${CR_NAME}-kruize-"
```

Review the returned names, then use `oc delete` with the exact matching
`clusterrole/<name>` and `clusterrolebinding/<name>` resources for this CMSC.

The external `costonprem_ros` and `costonprem_kruize` databases and the old
Django RBAC tables can be removed after you have confirmed that you no longer
need their contents. Do not delete `costonprem_rbac`, which rbac-mini uses.

| Guide | Use when |
|-------|----------|
| [Prerequisites](prerequisites.md) | You need the external services, buckets, Kafka topic, and Secret key names |
| [Keycloak](keycloak.md) | You need realm, clients, audience mappers, and JWT claims for Envoy |
| [Quickstart](quickstart.md) | Prerequisites and the operator are ready; you want a working CR in under 30 minutes |
| [First use](first-use.md) | The stack is `Available` and you need data, cost models, and beta UI expectations |
| [Production](production.md) | You are sizing, hardening TLS, and planning backup for a lasting deploy |
| [Uninstall](uninstall.md) | You need to remove a CR, the operator, or the namespace without getting stuck in `Terminating` |
| [CMMO](cmmo.md) | You need reporting clusters to upload metrics into this instance |
| [RBAC cache flush](../operations/rbac-cache.md) | Permission changes need immediate effect (skip 300s TTL) |

Each guide is self-contained. The quickstart clock starts **after**
prerequisites and the operator are in place.

## Not these guides

Contributor and lab paths (Cluster Bot, CRC external Postgres/Valkey, `demo-preprod.sh`)
live under [docs/development/](../development/).

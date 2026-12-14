# Profile sizing maps (`spec.profile`)

The `small`, `medium`, `large`, and `xlarge` profiles set resource requests and
limits, selected replica counts, ingress upload limits, and gateway timeouts for
the Cost workloads managed by this operator. The table is implemented in
[`internal/resources/profiles.go`](../../internal/resources/profiles.go).

The operator connects to externally managed PostgreSQL, Valkey, Kafka, and
object storage. It does not deploy bundled database/cache pods, ROS, or
Kruize. The rbac-mini API remains supported, but its replica and resource
settings are configured directly under `spec.rbac.api`; they are not part of
the profile table.

## Profile behavior

- An empty or unknown profile resolves to `small`.
- An explicit component `resources` block wins as a whole when it contains any
  request or limit entries. The profile does not merge missing keys into it.
- An explicit replica pointer wins, including `0`. Otherwise the profile value
  is used when the workload has one, and the builder's default applies when it
  does not.
- Profile sizing applies at render time, so changing `spec.profile` updates
  desired workloads on reconciliation.

## Small profile

CPU values are requests/limits; memory values are requests/limits.

| Workload | Replicas | CPU | Memory |
|----------|----------|-----|--------|
| Koku API | 1 | 250m / 1 | 1Gi / 2Gi |
| Masu | 1 | 250m / 500m | 1Gi / 2Gi |
| Listener | 2 | 150m / 300m | 300Mi / 600Mi |
| Celery Beat | 1 | 50m / 100m | 200Mi / 400Mi |
| Celery worker `default` | 1 | 100m / 200m | 1Gi / 2Gi |
| Celery worker `priority` | 1 | 250m / 500m | 1Gi / 2Gi |
| Celery worker `refresh` | 0 | 100m / 200m | 1Gi / 2Gi |
| Celery worker `summary` | 2 | 250m / 500m | 1Gi / 2Gi |
| Celery worker `download` | 0 | 200m / 400m | 1Gi / 2Gi |
| Celery worker `ocp` | 2 | 250m / 500m | 512Mi / 1Gi |
| Celery worker `cost_model` | 1 | 100m / 200m | 1Gi / 2Gi |
| Keycloak sync CronJob | — | 100m / 250m | 256Mi / 512Mi |
| Envoy gateway | 2 | 100m / 500m | 128Mi / 256Mi |
| UI auth proxy (`ui-auth-proxy`) | 1 | 50m / 100m | 64Mi / 128Mi |
| UI app container | Shares UI pod | 50m / 100m | 64Mi / 128Mi |
| Ingress | 1 | 500m / 1 | 1Gi / 1Gi |

The four workers `default`, `cost_model`, `refresh`, and `download` use 1Gi/2Gi
memory. This is higher than the legacy chart values because those limits caused
current Koku images to OOM during startup.

## Larger profiles

Each tier inherits the previous tier's values except for these changes:

| Workload | Medium | Large | Xlarge |
|----------|--------|-------|--------|
| Listener | Memory 1Gi / 2Gi | 3 replicas; memory 2Gi / 4Gi | Same as large |
| Celery worker `ocp` | CPU 250m / 1000m; memory 512Mi / 2Gi | 3 replicas; CPU 500m / 1000m; memory 1Gi / 2Gi | CPU 1000m / 2000m; memory 2Gi / 4Gi |
| Celery worker `summary` | CPU 250m / 1000m | 3 replicas; CPU 500m / 1000m | CPU 1000m / 2000m |
| Ingress | Memory 1Gi / 2Gi | Memory 2Gi / 4Gi | Same as large |

## Non-resource settings

| Profile | Max upload size | Max in-memory upload | Envoy ingress timeout | Envoy per-try timeout | HAProxy route timeout |
|---------|-----------------|----------------------|-----------------------|-----------------------|------------------------|
| Small | 100 MiB | 32 MiB | 180s | 60s | 180s |
| Medium | 200 MiB | 64 MiB | 180s | 180s | 180s |
| Large | 500 MiB | 128 MiB | 600s | 300s | 600s |
| Xlarge | 500 MiB | 128 MiB | 600s | 300s | 600s |

If the explicit Envoy ingress timeout exceeds the HAProxy route timeout, set
`spec.gatewayRoute.annotations["haproxy.router.openshift.io/timeout"]` to at
least the same value so the router does not cut uploads off first.

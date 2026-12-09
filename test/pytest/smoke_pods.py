"""Operator-CI smoke: which pods must be Ready."""


def critical_smoke_components():
    """Return (name, label) pairs for TestE2ESmoke.test_all_critical_pods_running.

    The operator creates the ingress workload and expects external database/cache
    services; it no longer deploys database, cache, ROS, or Kruize workloads.
    """
    return [("ingress", "app.kubernetes.io/component=ingress")]

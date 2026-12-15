"""Operator-CI smoke: which pods must be Ready."""


def critical_smoke_components():
    """Return (name, label) pairs for TestE2ESmoke.test_all_critical_pods_running.

    The Koku API serves uploads since the ingress workload was retired with
    Kafka (COST-8653). The operator expects external database/cache services; it
    does not deploy database, cache, ROS, or Kruize workloads.
    """
    return [("koku-api", "app.kubernetes.io/component=cost-management-api")]

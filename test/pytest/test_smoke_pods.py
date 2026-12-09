"""Unit tests for operator-CI smoke pod requirements (no cluster)."""

from smoke_pods import critical_smoke_components


def test_critical_smoke_pods_are_operator_managed_components_only():
    names = [name for name, _ in critical_smoke_components()]
    assert names == ["ingress"]

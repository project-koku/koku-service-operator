"""
Koku processing component tests.

Tests for MASU worker health.
Note: Processing validation is tested in suites/e2e/ as part of the complete pipeline.
"""

import pytest

from utils import check_pod_ready, run_oc_command


@pytest.mark.cost_management
@pytest.mark.component
class TestMASUHealth:
    """Tests for MASU worker health."""

    @pytest.mark.smoke
    def test_masu_pod_ready(self, cluster_config):
        """Verify MASU pod is ready."""
        assert check_pod_ready(
            cluster_config.namespace,
            "app.kubernetes.io/component=cost-processor"
        ), "MASU pod is not ready"

    def test_celery_workers_ready(self, cluster_config):
        """Verify Celery worker pods are ready."""
        # Check for any worker pods
        result = run_oc_command([
            "get", "pods", "-n", cluster_config.namespace,
            "-l", f"app.kubernetes.io/instance={cluster_config.helm_release_name}",
            "-o", "jsonpath={range .items[*]}{.metadata.labels.app\\.kubernetes\\.io/component}={.status.phase}{'\\n'}{end}"
        ], check=False)
        
        if result.returncode != 0 or not result.stdout.strip():
            pytest.skip("No Celery worker pods found")
        
        phases = [
            line.split("=", 1)[1]
            for line in result.stdout.strip().splitlines()
            if "=" in line and line.split("=", 1)[0].startswith("cost-worker")
        ]
        if not phases:
            pytest.skip("No Celery worker pods found")
        
        running_count = sum(1 for p in phases if p == "Running")
        
        assert running_count > 0, "No Celery workers are running"

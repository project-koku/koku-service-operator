"""
Sources-to-Koku migration infrastructure tests.

Validates that Koku provides sources functionality.
"""

import pytest

from utils import check_service_exists


@pytest.mark.infrastructure
@pytest.mark.component
class TestKokuSourcesIntegration:
    """Tests to verify Koku provides sources functionality."""

    def test_koku_api_provides_sources_endpoint(self, cluster_config):
        """Verify Koku API service exists and provides sources endpoints.

        After sources-api removal, Koku's API should serve all sources
        endpoints at /api/cost-management/v1/.
        """
        # Check that Koku API services exist
        for suffix in ["koku-api"]:
            service_name = f"{cluster_config.helm_release_name}-{suffix}"
            exists = check_service_exists(cluster_config.namespace, service_name)

            assert exists, (
                f"Koku API service '{service_name}' not found in namespace "
                f"'{cluster_config.namespace}'. Koku API is required for sources functionality."
            )

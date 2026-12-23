"""Run the harness unit tests without a cluster.

The root conftest.py has session-scoped autouse fixtures that talk to the
cluster (S3 bucket preflight, Keycloak lab users, RBAC bootstrap). A fixture
of the same name here overrides them for this directory only, so
``pytest suites/unit`` works on a laptop or in CI without a kubeconfig, and
the full suite still runs these tests alongside the cluster tests.
"""

import pytest


@pytest.fixture(scope="session", autouse=True)
def s3_bucket_preflight():
    """No S3 preflight for unit tests."""


@pytest.fixture(scope="session", autouse=True)
def _ensure_keycloak_password_grant_lab_users():
    """No Keycloak lab users for unit tests."""


@pytest.fixture(scope="session", autouse=True)
def _rbac_bootstrap():
    """No RBAC bootstrap for unit tests."""

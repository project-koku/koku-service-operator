"""
RBAC behavior through the public API gateway (Envoy + Keycloak JWT).

Exercises real JWT → Envoy → Koku/rbac-mini flows through the public gateway.
"""

from __future__ import annotations

import json
import os

import pytest
import requests

from conftest import _DEFAULT_ACCOUNT_NUMBER, obtain_password_grant_token
from jwt_forge import forge_expired_jwt, forge_jwt_missing_sub
from rbac_keycloak_users import (
    ensure_realm_user_with_password,
    fetch_keycloak_master_admin_token,
)
from suites.auth.test_gateway_auth import _check_gateway_reachable
from utils import (
    get_route_url,
    run_oc_command,
    wait_for_deployment_replicas,
)


@pytest.fixture(scope="module")
def _provision_gateway_nobody_user(
    cluster_config,
    keycloak_config,
    org_id: str,
    rbac_gateway_test_user_password: str,
):
    """Ensure ``nobody-unassigned`` exists in Keycloak (no RBAC group membership)."""
    admin_token = fetch_keycloak_master_admin_token(
        keycloak_config.url,
        cluster_config.keycloak_namespace,
    )
    if not admin_token:
        pytest.skip("Could not obtain Keycloak master admin token (secret or API)")

    try:
        ensure_realm_user_with_password(
            keycloak_base_url=keycloak_config.url,
            realm=keycloak_config.realm,
            admin_token=admin_token,
            username="nobody-unassigned",
            password=rbac_gateway_test_user_password,
            org_id=org_id,
            account_number="7890123",
            email="nobody-unassigned@rbac-gateway.test",
        )
    except RuntimeError as exc:
        pytest.skip(f"Keycloak user provisioning failed: {exc}")

    yield


@pytest.fixture
def gateway_nobody_user_jwt(
    cluster_config,
    keycloak_config,
    rbac_gateway_test_user_password: str,
    _provision_gateway_nobody_user,
):
    """Fresh password-grant JWT for ``nobody-unassigned``."""
    return obtain_password_grant_token(
        "nobody-unassigned",
        rbac_gateway_test_user_password,
        keycloak_config,
        cluster_config,
    )


@pytest.mark.auth
@pytest.mark.integration
class TestRBACGateway:
    """RBAC enforcement on routes reached through the Envoy gateway."""

    def test_gateway_openshift_costs_unauthenticated_returns_401(
        self, gateway_url: str, http_session: requests.Session
    ):
        """Protected Koku route rejects missing JWT."""
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        url = f"{gateway_url.rstrip('/')}/cost-management/v1/reports/openshift/costs/"
        response = http_session.get(url, timeout=20)
        assert response.status_code == 401, (
            f"Expected 401 without Authorization, got {response.status_code}: "
            f"{response.text[:200]}"
        )

    def test_gateway_rbac_status_unauthenticated_returns_401(
        self, gateway_url: str, http_session: requests.Session
    ):
        """RBAC admin API is JWT-gated at the gateway."""
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        url = f"{gateway_url.rstrip('/')}/rbac/v1/status/"
        response = http_session.get(url, timeout=20)
        assert response.status_code == 401, (
            f"Expected 401 without Authorization on RBAC status, got "
            f"{response.status_code}: {response.text[:200]}"
        )

    def test_gateway_openshift_costs_user_without_rbac_returns_403(
        self,
        gateway_url: str,
        http_session: requests.Session,
        gateway_nobody_user_jwt,
    ):
        """Authenticated user with no cost-management permissions receives 403."""
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        url = f"{gateway_url.rstrip('/')}/cost-management/v1/reports/openshift/costs/"
        response = http_session.get(
            url,
            headers=gateway_nobody_user_jwt.authorization_header,
            timeout=90,
        )
        assert response.status_code in (403, 424), (
            f"Expected 403 (RBAC deny) or 424 (RBAC dependency failure), "
            f"got {response.status_code}: {response.text[:300]}"
        )

    def test_gateway_rbac_groups_unauthenticated_returns_401(
        self, gateway_url: str, http_session: requests.Session
    ):
        """RBAC IAM ``/groups/`` requires JWT at the gateway."""
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        url = f"{gateway_url.rstrip('/')}/rbac/v1/groups/?limit=1"
        response = http_session.get(url, timeout=20)
        assert response.status_code == 401, (
            f"Expected 401 without Authorization on RBAC groups, got "
            f"{response.status_code}: {response.text[:200]}"
        )

    def test_gateway_rbac_groups_user_without_iam_returns_403(
        self,
        gateway_url: str,
        http_session: requests.Session,
        gateway_nobody_user_jwt,
    ):
        """User with no ``rbac`` application permissions cannot list groups."""
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        url = f"{gateway_url.rstrip('/')}/rbac/v1/groups/?limit=1"
        response = http_session.get(
            url,
            headers=gateway_nobody_user_jwt.authorization_header,
            timeout=60,
        )
        assert response.status_code in (403, 424), (
            f"Expected 403 or 424 for RBAC groups without IAM perms, "
            f"got {response.status_code}: {response.text[:300]}"
        )

@pytest.mark.auth
@pytest.mark.integration
def test_rbac_migration_job_completed(cluster_config):
    """RBAC Helm hook migration job finished successfully (cluster sanity)."""
    gateway_route = f"{cluster_config.helm_release_name}-api"
    if not get_route_url(cluster_config.namespace, gateway_route):
        pytest.skip("API route not found — cluster not deployed for this suite")

    result = run_oc_command(
        [
            "get",
            "jobs",
            "-n",
            cluster_config.namespace,
            "-l",
            "app.kubernetes.io/component=rbac-migration",
            "-o",
            "json",
        ],
        check=False,
    )
    if result.returncode != 0:
        pytest.skip(f"oc get jobs failed: {result.stderr}")

    data = json.loads(result.stdout or "{}")
    items = data.get("items") or []
    if not items:
        pytest.skip("No rbac-migration job found (chart without RBAC or hook removed)")

    status = items[0].get("status") or {}
    if status.get("active"):
        pytest.skip("rbac-migration job still running")
    if status.get("failed"):
        pytest.fail(
            f"rbac-migration job failed: {json.dumps(status, indent=2)[:800]}"
        )
    assert status.get("succeeded") == 1, (
        f"Expected rbac-migration job succeeded=1, got: {json.dumps(status)[:800]}"
    )


@pytest.mark.auth
@pytest.mark.integration
class TestRBACSecurityBoundaries:
    """Security boundary tests for RBAC authorization enforcement.

    These tests validate fail-closed behavior, token validation, and tenant
    isolation to prevent authorization bypass and data leakage.
    """

    def test_rbac_service_unavailable_denies_access_fail_closed(
        self,
        cluster_config,
        gateway_url: str,
        http_session: requests.Session,
        gateway_nobody_user_jwt,
    ):
        """CRITICAL: When RBAC API is down, requests MUST fail-closed (deny access).

        This validates that the system fails securely when the authorization
        backend is unreachable. A 424 (Failed Dependency) or 503 is acceptable
        only if it denies data access. A 200 with data would be a P0 security bug.
        """
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        # Scale RBAC deployment to 0 to simulate service outage
        scale_result = run_oc_command(
            [
                "scale",
                "deployment",
                "-n",
                cluster_config.namespace,
                "-l",
                "app.kubernetes.io/component=rbac-api",
                "--replicas=0",
            ],
            check=False,
        )
        if scale_result.returncode != 0:
            pytest.skip(f"Could not scale RBAC deployment: {scale_result.stderr}")

        rbac_label = "app.kubernetes.io/component=rbac-api"

        try:
            # Wait for replicas to reach 0 (pods terminated)
            if not wait_for_deployment_replicas(
                cluster_config.namespace, rbac_label, expected_replicas=0, timeout=30
            ):
                pytest.skip("RBAC deployment did not scale to 0 within timeout")

            # Attempt authenticated request - should fail-closed
            url = f"{gateway_url.rstrip('/')}/cost-management/v1/reports/openshift/costs/"
            response = http_session.get(
                url,
                headers=gateway_nobody_user_jwt.authorization_header,
                timeout=60,
                verify=False,
            )

            # CRITICAL: Must NOT return 200 with data
            assert response.status_code != 200, (
                f"SECURITY VIOLATION: RBAC service down but request succeeded "
                f"with status {response.status_code}. This is fail-open behavior "
                f"and exposes data without authorization checks. Response: {response.text[:400]}"
            )

            # Expected: 424 (Failed Dependency), 503 (Service Unavailable), or 403 (Forbidden)
            assert response.status_code in (403, 424, 503, 504), (
                f"Expected fail-closed response (403/424/503/504) when RBAC down, "
                f"got {response.status_code}: {response.text[:300]}"
            )

        finally:
            # Restore RBAC service
            restore_result = run_oc_command(
                [
                    "scale",
                    "deployment",
                    "-n",
                    cluster_config.namespace,
                    "-l",
                    rbac_label,
                    "--replicas=1",
                ],
                check=False,
            )
            # Wait for RBAC to be ready again (readyReplicas=1)
            if restore_result.returncode == 0:
                wait_for_deployment_replicas(
                    cluster_config.namespace, rbac_label, expected_replicas=1, timeout=60
                )

    def test_expired_jwt_rejected(
        self,
        gateway_url: str,
        http_session: requests.Session,
        org_id: str,
    ):
        """Expired JWTs (exp claim in the past) MUST be rejected with 401."""
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        url = f"{gateway_url.rstrip('/')}/cost-management/v1/status/"
        expired_jwt = forge_expired_jwt(org_id=org_id)
        response = http_session.get(
            url,
            headers={"Authorization": f"Bearer {expired_jwt}"},
            timeout=30,
            verify=False,
        )
        assert response.status_code == 401, (
            f"Expected 401 for expired/forged JWT, got {response.status_code}: "
            f"{response.text[:200]}"
        )

    @pytest.mark.parametrize(
        "malicious_org_id,expected_status",
        [
            ("", 400),  # Empty org_id should be rejected by validation
            ("999999999999999999999999", 403),  # Numeric overflow - wrong tenant
            ("../../../etc/passwd", 403),  # Path traversal attempt
            ("1' OR '1'='1", 403),  # SQL injection attempt
            ("other-tenant-org-id", 403),  # Different tenant
        ],
        ids=["empty", "overflow", "path-traversal", "sql-injection", "wrong-tenant"],
    )
    def test_org_id_tenant_isolation_boundary_cases(
        self,
        gateway_url: str,
        http_session: requests.Session,
        cluster_config,
        keycloak_config,
        rbac_gateway_test_user_password: str,
        malicious_org_id: str,
        expected_status: int,
        request,
    ):
        """Malicious org_id in a valid Keycloak JWT must not yield cost report data.

        Envoy accepts the JWT (valid signature); Lua embeds org_id into
        ``X-Rh-Identity``; Koku/RBAC must reject the request.
        """
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        param_id = request.node.callspec.id
        username = f"orgid-test-{param_id}"
        admin_token = fetch_keycloak_master_admin_token(
            keycloak_config.url,
            cluster_config.keycloak_namespace,
        )
        if not admin_token:
            pytest.skip("Could not obtain Keycloak master admin token")

        account_number = os.environ.get("TEST_ACCOUNT_NUMBER", _DEFAULT_ACCOUNT_NUMBER)
        try:
            ensure_realm_user_with_password(
                keycloak_base_url=keycloak_config.url,
                realm=keycloak_config.realm,
                admin_token=admin_token,
                username=username,
                password=rbac_gateway_test_user_password,
                org_id=malicious_org_id,
                account_number=account_number,
                email=f"{username}@rbac-gateway.test",
            )
        except RuntimeError as exc:
            pytest.skip(f"Keycloak user for org_id case {param_id!r}: {exc}")

        token = obtain_password_grant_token(
            username,
            rbac_gateway_test_user_password,
            keycloak_config,
            cluster_config,
        )
        url = f"{gateway_url.rstrip('/')}/cost-management/v1/reports/openshift/costs/"
        response = http_session.get(
            url,
            headers=token.authorization_header,
            timeout=90,
            verify=False,
        )
        # 401 = Envoy/Lua rejects bad org_id before Koku; 400/403/424 = backend deny
        allowed = {expected_status, 400, 401, 403, 424}
        assert response.status_code in allowed, (
            f"org_id case {param_id!r} ({malicious_org_id!r}): expected one of "
            f"{sorted(allowed)}, got {response.status_code}: {response.text[:300]}"
        )
        assert response.status_code != 200, (
            f"SECURITY: malicious org_id {malicious_org_id!r} must not return 200"
        )

    def test_jwt_without_required_claims_rejected(
        self,
        gateway_url: str,
        http_session: requests.Session,
        org_id: str,
    ):
        """JWTs missing required claims (e.g. sub) must be rejected with 401."""
        if not _check_gateway_reachable(gateway_url, http_session):
            pytest.skip("Gateway service not available")

        url = f"{gateway_url.rstrip('/')}/cost-management/v1/status/"
        no_sub_jwt = forge_jwt_missing_sub(org_id=org_id)
        response = http_session.get(
            url,
            headers={"Authorization": f"Bearer {no_sub_jwt}"},
            timeout=30,
            verify=False,
        )
        assert response.status_code == 401, (
            f"Expected 401 for JWT missing sub, got {response.status_code}: "
            f"{response.text[:200]}"
        )

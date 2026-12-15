"""
UI tests for Keycloak logout flow.

These tests validate the OAuth/OIDC logout flow through the browser,
ensuring users are properly logged out via Keycloak and the SSO session
is fully terminated. The Envoy auth-proxy sidecar handles /logout: it
clears its session cookies and redirects to the Keycloak end_session
endpoint, which redirects back to / and then to the Keycloak login.

Verifies: FLPATH-2966 - Add logout to the UI
"""

import re

import pytest
from playwright.sync_api import Page, expect

# Session cookies the Envoy auth-proxy sidecar (oauth2 filter) sets after login.
SESSION_COOKIES = ("BearerToken", "OauthHMAC", "OauthExpires", "IdToken", "RefreshToken")


def _session_cookie_names(page: Page) -> set:
    return {c["name"] for c in page.context.cookies()} & set(SESSION_COOKIES)


@pytest.mark.ui
@pytest.mark.auth
class TestLogoutFlow:
    """Test the Keycloak OAuth logout flow."""

    @pytest.mark.smoke
    def test_logout_redirects_to_login(
        self, authenticated_page: Page, ui_url: str, keycloak_config
    ):
        """Verify /logout goes through Keycloak end_session back to the Keycloak login."""
        authenticated_page.goto(ui_url)
        authenticated_page.wait_for_load_state("networkidle")

        end_session_requests = []
        authenticated_page.on(
            "request",
            lambda req: end_session_requests.append(req.url)
            if "/protocol/openid-connect/logout" in req.url
            else None,
        )

        # Navigate to logout endpoint
        authenticated_page.goto(f"{ui_url}/logout")

        # Should ultimately land on the Keycloak login page
        authenticated_page.wait_for_url(
            f"**/{keycloak_config.realm}/**", timeout=15000
        )
        expect(authenticated_page).to_have_url(
            re.compile(f".*{keycloak_config.realm}.*")
        )

        # Login form should be visible (session fully terminated)
        expect(authenticated_page.locator('input[name="username"]')).to_be_visible()

        assert end_session_requests, "Expected /logout to redirect to the Keycloak end_session endpoint"
        assert "id_token_hint=" in end_session_requests[0], (
            f"end_session redirect lacks id_token_hint: {end_session_requests[0]}"
        )
        assert "post_logout_redirect_uri=" in end_session_requests[0], (
            f"end_session redirect lacks post_logout_redirect_uri: {end_session_requests[0]}"
        )

    def test_session_invalidated_after_logout(
        self, authenticated_page: Page, ui_url: str, keycloak_config
    ):
        """Verify accessing a protected page after logout requires re-authentication.

        This confirms the Keycloak SSO session is destroyed (via id_token_hint),
        not just the local auth-proxy session cookies.
        """
        authenticated_page.goto(ui_url)
        authenticated_page.wait_for_load_state("networkidle")

        # Logout
        authenticated_page.goto(f"{ui_url}/logout")
        authenticated_page.wait_for_url(
            f"**/{keycloak_config.realm}/**", timeout=15000
        )

        # Now try accessing a protected page directly
        authenticated_page.goto(ui_url)

        # Must redirect to Keycloak login — NOT auto-authenticate
        authenticated_page.wait_for_url(
            f"**/{keycloak_config.realm}/**", timeout=15000
        )
        expect(authenticated_page.locator('input[name="username"]')).to_be_visible()

    def test_session_cookies_cleared_after_logout(
        self, authenticated_page: Page, ui_url: str, keycloak_config
    ):
        """Verify the auth-proxy session cookies are removed after logout."""
        authenticated_page.goto(ui_url)
        authenticated_page.wait_for_load_state("networkidle")

        before = _session_cookie_names(authenticated_page)
        assert {"BearerToken", "OauthHMAC"} <= before, (
            f"Expected BearerToken and OauthHMAC session cookies before logout, got {sorted(before)}"
        )

        authenticated_page.goto(f"{ui_url}/logout")
        authenticated_page.wait_for_url(
            f"**/{keycloak_config.realm}/**", timeout=15000
        )

        after = _session_cookie_names(authenticated_page)
        assert not after, (
            f"Expected auth-proxy session cookies to be cleared after logout, still set: {sorted(after)}"
        )

    def test_back_button_after_logout_does_not_restore_session(
        self, authenticated_page: Page, ui_url: str, keycloak_config
    ):
        """Verify pressing back after logout does not restore an authenticated session."""
        authenticated_page.goto(ui_url)
        authenticated_page.wait_for_load_state("networkidle")

        authenticated_page.goto(f"{ui_url}/logout")
        authenticated_page.wait_for_url(
            f"**/{keycloak_config.realm}/**", timeout=15000
        )

        authenticated_page.go_back()
        authenticated_page.wait_for_load_state("networkidle")

        # Should still be on the login page or redirected back to it
        authenticated_page.wait_for_url(
            f"**/{keycloak_config.realm}/**", timeout=15000
        )
        expect(authenticated_page.locator('input[name="username"]')).to_be_visible()


@pytest.mark.ui
@pytest.mark.auth
class TestLogoutBoundary:
    """Test logout edge cases and boundary conditions."""

    def test_unauthenticated_logout_no_error(
        self, page: Page, ui_url: str
    ):
        """Verify /logout from an unauthenticated session does not produce a 500."""
        response = page.goto(f"{ui_url}/logout")

        # Should not be a server error
        assert response is not None
        assert response.status < 500, (
            f"Unauthenticated /logout returned server error: {response.status}"
        )

    def test_double_logout_no_error(
        self, authenticated_page: Page, ui_url: str, keycloak_config
    ):
        """Verify logging out twice does not produce an error."""
        authenticated_page.goto(ui_url)
        authenticated_page.wait_for_load_state("networkidle")

        # First logout
        authenticated_page.goto(f"{ui_url}/logout")
        authenticated_page.wait_for_url(
            f"**/{keycloak_config.realm}/**", timeout=15000
        )

        # Second logout while already logged out
        response = authenticated_page.goto(f"{ui_url}/logout")
        assert response is not None
        assert response.status < 500, (
            f"Double /logout returned server error: {response.status}"
        )

"""Unit tests for Keycloak test-user provisioning (no cluster required).

RHBK's default user profile drops unmanaged user attributes, so ``org_id`` and
``account_number`` set on a user never reach the JWT. Real users get them from
the ``org-<org_id>`` group's attributes. A test user outside that group gets a
JWT without ``org_id`` and the gateway answers 401 before RBAC runs, which hid
the 403 the RBAC gateway tests expect for a user without RBAC access.
"""

from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import patch

import pytest

import rbac_keycloak_users as kc

pytestmark = pytest.mark.unit

BASE = "https://keycloak.example.test"
REALM = "kubernetes"
ORG_ID = "1234567"


class FakeKeycloak:
    """Minimal Keycloak admin API: users, groups and group membership."""

    def __init__(self, groups=None):
        self.users = {}
        self.groups = dict(groups or {})
        self.memberships = set()

    def _resp(self, status, body=None):
        return SimpleNamespace(status_code=status, json=lambda: body, text="")

    def get(self, url, params=None, **_):
        path = url[len(f"{BASE}/admin/realms/{REALM}") :]
        if path == "/users":
            name = (params or {}).get("username")
            return self._resp(
                200,
                [{"id": uid, "username": u} for u, uid in self.users.items() if u == name],
            )
        if path == "/groups":
            name = (params or {}).get("search")
            return self._resp(
                200,
                [{"id": gid, "name": g} for g, gid in self.groups.items() if g == name],
            )
        raise AssertionError(f"unexpected GET {url}")

    def post(self, url, json=None, **_):
        path = url[len(f"{BASE}/admin/realms/{REALM}") :]
        if path == "/users":
            self.users[json["username"]] = f"user-{json['username']}"
            return self._resp(201)
        if path == "/groups":
            self.groups[json["name"]] = f"group-{json['name']}"
            return self._resp(201)
        raise AssertionError(f"unexpected POST {url}")

    def put(self, url, json=None, **_):
        path = url[len(f"{BASE}/admin/realms/{REALM}") :]
        parts = path.strip("/").split("/")
        if parts[0] == "users" and len(parts) == 4 and parts[2] == "groups":
            self.memberships.add((parts[1], parts[3]))
            return self._resp(204)
        if parts[0] == "users":
            return self._resp(204)
        raise AssertionError(f"unexpected PUT {url}")


def _provision(fake, username):
    with patch.object(kc, "_http", fake):
        kc.ensure_realm_user_with_password(
            keycloak_base_url=BASE,
            realm=REALM,
            admin_token="token",
            username=username,
            password="secret",
            org_id=ORG_ID,
            account_number="7890123",
            email=f"{username}@example.test",
        )


def test_new_user_joins_the_org_group():
    fake = FakeKeycloak()
    _provision(fake, "nobody-unassigned")
    assert ("user-nobody-unassigned", f"group-org-{ORG_ID}") in fake.memberships


def test_existing_org_group_is_reused():
    fake = FakeKeycloak(groups={f"org-{ORG_ID}": "existing-org-group"})
    _provision(fake, "alice")
    assert fake.groups == {f"org-{ORG_ID}": "existing-org-group"}
    assert ("user-alice", "existing-org-group") in fake.memberships

"""Unit tests for waiting on an on-prem source's provider (no cluster required).

Since koku#6285, on-prem Koku creates the provider for a new source in a
Celery task: ``POST /sources`` answers 201 before the provider exists. Until
it does, uploads for the cluster get 409 "No ready source", ``GET /sources/{id}``
reports ``paused=False`` whatever was PATCHed, and a DELETE waits behind the
creation. Tests have to wait for ``provider_linked`` first.
"""

from __future__ import annotations

from types import SimpleNamespace
from unittest.mock import patch

import e2e_helpers
from e2e_helpers import wait_for_source_provider_linked

URL = "https://koku.example.test/api/cost-management/v1"


class FakeSession:
    def __init__(self, replies):
        self.replies = list(replies)
        self.urls = []

    def get(self, url, **_):
        self.urls.append(url)
        status, body = self.replies.pop(0)
        return SimpleNamespace(status_code=status, ok=status == 200, json=lambda: body)


def test_returns_true_once_the_provider_is_linked():
    session = FakeSession(
        [
            (200, {"provider_linked": False}),
            (503, None),
            (200, {"provider_linked": True}),
        ]
    )
    with patch.object(e2e_helpers.time, "sleep"):
        assert wait_for_source_provider_linked(session, URL, 42, timeout=60, interval=1)
    assert session.urls == [f"{URL}/sources/42/"] * 3


def test_returns_false_when_the_provider_never_appears():
    session = FakeSession([(200, {"provider_linked": False})] * 100)
    clock = iter(range(0, 1000, 10))
    with patch.object(e2e_helpers.time, "sleep"), patch.object(
        e2e_helpers.time, "monotonic", lambda: next(clock)
    ):
        assert not wait_for_source_provider_linked(session, URL, 42, timeout=30, interval=1)

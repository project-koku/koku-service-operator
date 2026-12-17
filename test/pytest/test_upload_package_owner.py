"""Unit tests for upload archive ownership (no cluster required).

OpenShift runs pods with assigned UIDs such as 1000680000. Python's tarfile writes
owner IDs that do not fit the USTAR field as PAX uid and gid records, and the
on-prem Koku upload endpoint rejects those records with 400 "Invalid report
archive or manifest". The upload helpers must not copy the local owner into the
archive.
"""

from __future__ import annotations

import os
import tarfile
from unittest.mock import patch

import pytest

from utils import create_upload_package, create_upload_package_from_files

OPENSHIFT_UID = 1000680000


@pytest.fixture
def openshift_owner():
    """Make every file added to an archive look owned by an OpenShift pod UID."""
    original_gettarinfo = tarfile.TarFile.gettarinfo

    def gettarinfo(archive, *args, **kwargs):
        tarinfo = original_gettarinfo(archive, *args, **kwargs)
        tarinfo.uid = tarinfo.gid = OPENSHIFT_UID
        tarinfo.uname = tarinfo.gname = "openshift"
        return tarinfo

    with patch.object(tarfile.TarFile, "gettarinfo", autospec=True, side_effect=gettarinfo):
        yield


def _assert_no_owner(tar_path: str) -> None:
    with tarfile.open(tar_path, "r:gz") as archive:
        members = archive.getmembers()
    assert members
    for member in members:
        assert (member.uid, member.gid, member.uname, member.gname) == (0, 0, "", ""), member.name
        assert not {"uid", "gid", "uname", "gname"} & member.pax_headers.keys(), member.name


def test_create_upload_package_drops_owner(openshift_owner):
    tar_path = create_upload_package("namespace,usage\nexample,1\n", "cluster-0000-owner")
    try:
        _assert_no_owner(tar_path)
    finally:
        os.remove(tar_path)


def test_create_upload_package_from_files_drops_owner(openshift_owner, tmp_path):
    pod = tmp_path / "pod_usage.csv"
    node = tmp_path / "node_labels.csv"
    namespace = tmp_path / "namespace_labels.csv"
    for path in (pod, node, namespace):
        path.write_text("a,b\n1,2\n")

    tar_path = create_upload_package_from_files(
        [str(pod)],
        "cluster-0000-owner",
        node_label_files=[str(node)],
        namespace_label_files=[str(namespace)],
    )
    try:
        with tarfile.open(tar_path, "r:gz") as archive:
            names = sorted(archive.getnames())
        assert names == ["manifest.json", "namespace_labels.csv", "node_labels.csv", "pod_usage.csv"]
        _assert_no_owner(tar_path)
    finally:
        os.remove(tar_path)

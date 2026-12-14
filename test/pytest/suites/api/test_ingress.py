"""
External API tests for the upload endpoint.

These tests validate the data upload API contract by making direct HTTP calls
through the gateway with JWT authentication. The gateway routes
/api/ingress/v1/upload to the Koku API (koku/api/onprem_upload.py); the
insights-ingress-go service was retired with Kafka (COST-8653).

Jira Test Cases:
- FLPATH-3171: Verify ingress upload endpoint accepts valid payloads
- FLPATH-3172: Verify ingress upload rejects invalid payloads
"""

import io
import tarfile
import json
import uuid
from datetime import datetime, timezone

import pytest
import requests


# Report media type the Koku upload endpoint accepts (REPORT_MEDIA_TYPE in
# koku/api/onprem_upload.py); the cost-management-metrics-operator sends it.
UPLOAD_MIME_TYPE = "application/vnd.redhat.hccm.tar+tgz"


def create_upload_package(cluster_id: str) -> bytes:
    """Create a valid upload tarball matching the format the Koku API expects.
    
    The upload endpoint expects:
    - MIME type: application/vnd.redhat.hccm.tar+tgz
    - Tarball containing manifest.json and CSV files
    - Manifest with specific fields including cluster_id, files, start, end
    
    Args:
        cluster_id: Unique cluster identifier
        
    Returns:
        bytes: Gzipped tarball content
    """
    now = datetime.now(timezone.utc)
    
    # CSV with required columns for OCP cost data
    csv_content = f"""report_period_start,report_period_end,interval_start,interval_end,namespace,pod,node
{now.isoformat()},{now.isoformat()},{now.isoformat()},{now.isoformat()},test-ns,test-pod,test-node
"""
    
    # Manifest matching the format used by cost-management-operator
    manifest = {
        "uuid": str(uuid.uuid4()),
        "cluster_id": cluster_id,
        "cluster_alias": f"api-test-{cluster_id[-8:]}",
        "date": now.isoformat(),
        "files": ["openshift_usage_report.csv"],
        "certified": True,
        "operator_version": "1.0.0",
        "daily_reports": False,
        "start": now.isoformat(),
        "end": now.isoformat(),
    }
    
    # Create tarball in memory
    buffer = io.BytesIO()
    with tarfile.open(fileobj=buffer, mode="w:gz") as tar:
        # Add manifest
        manifest_bytes = json.dumps(manifest).encode("utf-8")
        manifest_info = tarfile.TarInfo(name="manifest.json")
        manifest_info.size = len(manifest_bytes)
        tar.addfile(manifest_info, io.BytesIO(manifest_bytes))
        
        # Add CSV file (name must match manifest.files)
        csv_bytes = csv_content.encode("utf-8")
        csv_info = tarfile.TarInfo(name="openshift_usage_report.csv")
        csv_info.size = len(csv_bytes)
        tar.addfile(csv_info, io.BytesIO(csv_bytes))
    
    buffer.seek(0)
    return buffer.read()


@pytest.mark.api
@pytest.mark.component
class TestIngressUpload:
    """Test the upload endpoint via the external gateway route."""

    def test_upload_endpoint_accessible(
        self,
        authenticated_session: requests.Session,
        gateway_url: str,
    ):
        """Verify the upload endpoint validates a well-formed report.
        
        FLPATH-3171: Verify the upload endpoint accepts valid payloads
        
        The Koku API stages a report only for a cluster with a ready source
        and answers 409 Conflict otherwise; ingress-go accepted any cluster.
        This test sends a valid archive for an unregistered cluster, so 409
        proves the request passed the media-type and archive/manifest checks
        (those fail with 415 and 400). The 202 path with a registered source
        is covered by suites/e2e/test_complete_flow.py (test_03).
        
        Tests:
        - Endpoint parses a valid tarball with the correct MIME type
        - Returns 409 Conflict for a cluster without a source
        """
        cluster_id = f"api-test-{uuid.uuid4().hex[:8]}"
        payload = create_upload_package(cluster_id)
        
        response = authenticated_session.post(
            f"{gateway_url}/ingress/v1/upload",
            files={"file": ("cost-mgmt.tar.gz", payload, UPLOAD_MIME_TYPE)},
            timeout=60,
        )
        
        assert response.status_code == 409, (
            f"Expected 409 Conflict (no source for {cluster_id}), got "
            f"{response.status_code}: {response.text}"
        )



@pytest.mark.api
@pytest.mark.component
class TestIngressValidation:
    """Test upload request validation."""

    def test_upload_invalid_content_type(
        self,
        authenticated_session: requests.Session,
        gateway_url: str,
    ):
        """Verify upload with invalid content type is rejected.
        
        FLPATH-3172: Verify the upload endpoint rejects invalid payloads
        
        The Koku API returns 415 Unsupported Media Type when the request is
        not a multipart form (ingress-go returned 400 here).
        
        Tests:
        - Invalid content type is rejected
        - Returns 415 Unsupported Media Type
        """
        response = authenticated_session.post(
            f"{gateway_url}/ingress/v1/upload",
            data="not a tarball",
            headers={"Content-Type": "text/plain"},
            timeout=60,
        )
        
        assert response.status_code == 415, (
            f"Expected 415 Unsupported Media Type, got {response.status_code}: {response.text}"
        )

    def test_upload_wrong_mime_type(
        self,
        authenticated_session: requests.Session,
        gateway_url: str,
    ):
        """Verify upload with wrong MIME type is rejected.
        
        The Koku API returns 415 Unsupported Media Type when a file is
        submitted with an incorrect MIME type (application/gzip instead of
        the required application/vnd.redhat.hccm.tar+tgz).
        
        Tests:
        - Invalid MIME type is rejected
        - Returns 415 Unsupported Media Type
        """
        response = authenticated_session.post(
            f"{gateway_url}/ingress/v1/upload",
            files={"file": ("test.tar.gz", b"fake content", "application/gzip")},
            timeout=60,
        )
        
        assert response.status_code == 415, (
            f"Expected 415 Unsupported Media Type, got {response.status_code}: {response.text}"
        )

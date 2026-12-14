import contextlib
import importlib.util
import io
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import Mock, patch


SPEC = importlib.util.spec_from_file_location(
    "update_release_cves", Path(__file__).with_name("update-release-cves.py"))
updater = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(updater)


class StagingInventoryTests(unittest.TestCase):
    def setUp(self):
        directory = tempfile.TemporaryDirectory()
        self.addCleanup(directory.cleanup)
        self.release = Path(directory.name) / "release.yaml"
        self.release.write_text("kind: Release\n", encoding="utf-8")
        self.update = Mock(return_value="Updated")
        self.stderr = io.StringIO()

    def run_updater(self, amd64, arm64, *options):
        prod_url = "https://catalog.redhat.com/image"
        stage_url = "https://catalog.stage.redhat.com/image"
        repository = "example/frontend"
        prod_images = [{"architecture": "amd64", "_id": "prod-amd64"}]
        stage_images = [{"architecture": "amd64", "_id": "stage-amd64"},
                        {"architecture": "arm64", "_id": "stage-arm64"}]
        resolutions = [(prod_url, repository, prod_images), (stage_url, repository, stage_images)]
        draft = {"spec": {"data": {"releaseNotes": {"cves": [{"component": "frontend"}]}}}}
        production = [
            {"cve_id": "CVE-2026-1000", "severity": "Critical", "affected_packages": [{"name": "nginx"}]},
            {"cve_id": "CVE-2026-1001", "severity": "Moderate", "affected_packages": [{"name": "glib2"}]},
            {"cve_id": "CVE-2026-1002", "severity": "Low", "affected_packages": [{"name": "curl"}]},
        ]
        args = ["update-release-cves.py", prod_url, stage_url, str(self.release), *options]
        with patch.object(sys, "argv", args), \
                patch.object(updater, "parse_release", return_value=draft), \
                patch.object(updater, "resolve_images", side_effect=resolutions), \
                patch.object(updater, "fetch_pages", side_effect=[production, amd64, arm64]), \
                patch.object(updater, "update_release", self.update), \
                contextlib.redirect_stdout(io.StringIO()), contextlib.redirect_stderr(self.stderr):
            updater.main()

    def test_empty_inventory_for_either_architecture_stops_update(self):
        findings = [{"cve_id": "CVE-2026-1001"}]
        for arch, amd64, arm64 in (("amd64", [], findings), ("arm64", findings, [])):
            with self.subTest(architecture=arch):
                with self.assertRaises(SystemExit) as raised:
                    self.run_updater(amd64, arm64)
                self.assertEqual(raised.exception.code, 1)
                self.assertIn(f"--confirm-clean-stage {arch}", self.stderr.getvalue())
                self.update.assert_not_called()

    def test_confirmation_for_one_empty_architecture_does_not_cover_the_other(self):
        with self.assertRaises(SystemExit) as raised:
            self.run_updater([], [], "--confirm-clean-stage", "amd64")
        self.assertEqual(raised.exception.code, 1)
        self.assertIn("--confirm-clean-stage arm64", self.stderr.getvalue())
        self.update.assert_not_called()

    def test_confirmed_empty_architecture_keeps_other_staging_findings(self):
        self.run_updater([], [{"cve_id": "CVE-2026-1001"}], "--confirm-clean-stage", "amd64")
        self.update.assert_called_once()
        self.assertEqual(self.update.call_args.args[3], [
            {"key": "CVE-2026-1000", "component": "frontend", "packages": ["nginx"]},
        ])

    def test_confirmation_can_be_repeated_for_two_verified_empty_architectures(self):
        self.run_updater([], [], "--confirm-clean-stage", "amd64", "--confirm-clean-stage", "arm64")
        self.update.assert_called_once()
        self.assertEqual([entry["key"] for entry in self.update.call_args.args[3]], [
            "CVE-2026-1000", "CVE-2026-1001",
        ])


if __name__ == "__main__":
    unittest.main()

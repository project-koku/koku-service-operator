#!/usr/bin/env python3
"""Update a Konflux Release from Red Hat Ecosystem Catalog URLs.

Requires curl and Mike Farah yq v4. A repository URL without a version uses the
image selected by the catalog page. Use ?image=<tag>&architecture=<arch> to pin
a version. All architectures of the selected staging manifest list are checked.
"""

import argparse
from collections import Counter
from copy import deepcopy
import difflib
import json
from pathlib import Path
import re
import stat
import subprocess
import tempfile
from urllib.parse import parse_qs, quote, urlencode, urlsplit


PYXIS_ROOTS = {
    "catalog.redhat.com": "https://catalog.redhat.com/api/containers/v1",
    "catalog.stage.redhat.com": "https://catalog.stage.redhat.com/api/upstream/pyxis/v1",
}
CATALOG_PATH = re.compile(
    r"/(?:[^/]+/)?software/containers/(?P<repository>[^/]+/[^/]+)"
    r"(?:/(?P<repository_id>[0-9a-f]{24}))?/?"
)
CVE_ID = re.compile(r"CVE-(\d{4})-(\d{4,})")
CVE_URL = "https://access.redhat.com/security/cve/"
SEVERITIES = ("Critical", "Important", "Moderate")


def run_text(command, input_text=None):
    result = subprocess.run(command, input=input_text, capture_output=True, text=True, encoding="utf-8")
    if result.returncode:
        raise ValueError(f"{command[0]} failed: {result.stderr.strip()}")
    return result.stdout


def fetch(url):
    return run_text(["curl", "-fsSL", "--proto", "=https", "--proto-redir", "=https", "--max-time", "25", url])


def fetch_pages(endpoint):
    rows = {}
    total = None
    page = 0
    while True:
        params = urlencode({"page": page, "page_size": 100, "sort_by": "_id"})
        response = json.loads(fetch(f"{endpoint}?{params}"))
        data = response["data"]
        if total is None:
            total = response["total"]
        if response["page"] != page or response["total"] != total or not isinstance(data, list):
            raise ValueError(f"Inconsistent Pyxis pagination for {endpoint}")
        for row in data:
            if row["_id"] in rows:
                raise ValueError(f"Repeated Pyxis record for {endpoint}")
            rows[row["_id"]] = row
        if len(rows) == total:
            return list(rows.values())
        if not data or len(rows) > total:
            raise ValueError(f"Incomplete Pyxis response for {endpoint}")
        page += 1


def catalog_selection(page):
    # The repository page embeds the selected image in a JSON stream.
    chunks = re.findall(r"self\.__next_f\.push\((\[1,.*?\])\)</script>", page, re.DOTALL)
    stream = "".join(json.loads(chunk)[1] for chunk in chunks)
    decoder = json.JSONDecoder()
    images = {}
    for match in re.finditer(r'"currentTag":\s*(?=\{)', stream):
        image, _ = decoder.raw_decode(stream, match.end())
        images[image["_id"]] = image
    if len(images) != 1:
        raise ValueError("Could not resolve the selected image from the catalog page. Use a versioned URL with ?image=<tag>.")
    return next(iter(images.values()))


def tagged_images(root, registry, repository, tag):
    return fetch_pages(f"{root}/repositories/registry/{quote(registry, safe='')}"
                       f"/repository/{quote(repository, safe='/')}/tag/{quote(tag, safe='')}")


def resolve_images(url, expected_host, *, all_architectures=False):
    parts = urlsplit(url)
    path = CATALOG_PATH.fullmatch(parts.path)
    if parts.scheme != "https" or parts.netloc != expected_host or path is None:
        raise ValueError(f"Expected a container catalog URL on {expected_host}")
    root = PYXIS_ROOTS[expected_host]
    repository = path["repository"]
    query = parse_qs(parts.query)
    version = query.get("image", [None])[0]
    architecture = query.get("architecture", [None])[0]
    matches = []
    if version:
        registry = "registry.access.redhat.com"
        if path["repository_id"]:
            repo = json.loads(fetch(f"{root}/repositories/id/{path['repository_id']}"))
            if repo["repository"] != repository:
                raise ValueError(f"Catalog URL and Pyxis repository disagree for {url}")
            registry = repo["registry"]
        candidates = tagged_images(root, registry, repository, version.removeprefix("sha256:"))
        matches = [candidate for candidate in candidates
                   if architecture is None or candidate["architecture"] == architecture]
        if not matches:
            raise ValueError(f"No image matches the tag and architecture in {url}")
        if len(matches) > 1 and not all_architectures:
            raise ValueError(f"Multiple production images match {url}. Pin a tag or digest and architecture.")
        image = matches[0]
    else:
        image = catalog_selection(fetch(parts._replace(fragment="").geturl()))
        if architecture and image["architecture"] != architecture:
            raise ValueError(f"The catalog selected {image['architecture']} for {url}. Specify both image and architecture in the URL.")

    manifest = next((entry for entry in image["repositories"] if entry["repository"] == repository), None)
    if manifest is None:
        raise ValueError(f"Selected image does not belong to {repository}")

    images = [image]
    digest = manifest.get("manifest_list_digest")
    if all_architectures and digest:
        variants = tagged_images(root, manifest["registry"], repository, digest.removeprefix("sha256:"))
        images = [variant for variant in variants if any(
            entry["repository"] == repository and entry.get("manifest_list_digest") == digest
            for entry in variant["repositories"]
        )]
        variant_ids = {variant["_id"] for variant in images}
        if image["_id"] not in variant_ids:
            raise ValueError(f"Could not verify staging architectures for {digest}")
        if any(candidate["_id"] not in variant_ids for candidate in matches):
            raise ValueError(f"Multiple staging builds match {url}. Pin a manifest-list digest.")
    elif len(matches) > 1:
        raise ValueError(f"The staging tag resolves to multiple builds for {url}. Pin a digest in the URL.")
    return root, repository, images


def fetch_staging_cves(root, images, confirmed_clean):
    staging = []
    for image in images:
        architecture, image_id = image["architecture"], image["_id"]
        rows = fetch_pages(f"{root}/images/id/{image_id}/vulnerabilities")
        if not rows:
            if architecture not in confirmed_clean:
                raise ValueError(
                    f"The staging inventory for {architecture} image {image_id} is empty. "
                    f"Verify that its scan is complete and clean, then use --confirm-clean-stage {architecture}."
                )
            print(f"Using explicitly confirmed clean staging inventory for {architecture} image {image_id}")
        staging.extend(rows)
    return staging


def release_cves(production, staging, component):
    still_flagged = {row["cve_id"] for row in staging}
    if any(not CVE_ID.fullmatch(cve) for cve in still_flagged):
        raise ValueError("Invalid CVE ID in staging inventory")
    grouped = {}
    excluded = set()
    for row in production:
        cve, severity = row["cve_id"], row["severity"]
        if not CVE_ID.fullmatch(cve) or severity not in (*SEVERITIES, "Low"):
            raise ValueError(f"Invalid CVE ID or severity in production record for {cve}")
        if severity == "Low":
            continue
        if cve in still_flagged:
            excluded.add(cve)
            continue
        names = {package["name"] for package in row.get("affected_packages") or []}
        if not names or any(not isinstance(name, str) or not name.strip() for name in names):
            raise ValueError(f"Missing affected package names for {cve}")
        rank, packages = grouped.setdefault(cve, (SEVERITIES.index(severity), set()))
        if rank != SEVERITIES.index(severity):
            raise ValueError(f"Production advisories disagree on the severity of {cve}")
        packages.update(names)

    ordered = sorted(grouped, key=lambda cve: (grouped[cve][0], *map(int, cve.split("-")[1:])))
    cves = [{"key": cve, "component": component, "packages": sorted(grouped[cve][1])} for cve in ordered]
    counts = Counter(SEVERITIES[rank] for rank, _ in grouped.values())
    return cves, counts, sorted(excluded)


def updated_references(previous, cves):
    first_cve = next((index for index, link in enumerate(previous) if link.startswith(CVE_URL)), len(previous))
    other_links = [link for link in previous if not link.startswith(CVE_URL)]
    return other_links[:first_cve] + [CVE_URL + entry["key"] for entry in cves] + other_links[first_cve:]


def parse_release(text):
    document = json.loads(run_text(["yq", "eval", "-o=json", ".", "-"], text))
    if not isinstance(document, dict) or document.get("kind") != "Release":
        raise ValueError("Expected a single Konflux Release YAML document")
    return document


def update_release(path, original, document, cves, *, dry_run):
    original_notes = document["spec"]["data"]["releaseNotes"]
    references = updated_references(original_notes.get("references") or [], cves)
    fields = {"cves": cves, "references": references}
    if all(original_notes.get(key) == value for key, value in fields.items()):
        return "Already up to date"

    with tempfile.TemporaryDirectory(prefix="release-cves-") as directory:
        field_file = Path(directory, "fields.json")
        field_file.write_text(json.dumps(fields), encoding="utf-8")
        updated = run_text([
            "yq", "eval-all",
            "select(fileIndex == 0) as $r | select(fileIndex == 1) as $n | $r | "
            '.spec.data.releaseNotes.cves = ($n.cves | (... style = "")) | '
            '.spec.data.releaseNotes.references = ($n.references | (... style = ""))',
            "-", str(field_file),
        ], original)

    expected = deepcopy(document)
    expected["spec"]["data"]["releaseNotes"].update(fields)
    if parse_release(updated) != expected:
        raise ValueError("The generated YAML did not round-trip with the expected release fields")
    if dry_run:
        print("".join(difflib.unified_diff(original.splitlines(keepends=True), updated.splitlines(keepends=True),
                                        fromfile=str(path), tofile=str(path))), end="")
        return "Would update"

    with tempfile.TemporaryDirectory(prefix=".release-cves-", dir=path.parent) as directory:
        candidate = Path(directory) / path.name
        candidate.write_text(updated, encoding="utf-8")
        candidate.chmod(stat.S_IMODE(path.stat().st_mode))
        if path.read_text(encoding="utf-8") != original:
            raise ValueError(f"{path} changed during the update. Run the command again.")
        candidate.replace(path)
    return "Updated"


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("prod_url", help="production container catalog URL")
    parser.add_argument("stage_url", help="staging container catalog URL")
    parser.add_argument("release_yaml", type=Path, help="path to the Konflux Release YAML")
    parser.add_argument("--component", help="component name for a manifest with an empty CVE list")
    parser.add_argument("--confirm-clean-stage", action="append", default=[], metavar="ARCH",
                        help="accept an empty CVE list for a verified clean staging architecture (repeatable)")
    parser.add_argument("--dry-run", action="store_true", help="print the proposed diff")
    args = parser.parse_args()

    try:
        path = args.release_yaml.resolve(strict=True)
        original = path.read_text(encoding="utf-8")
        document = parse_release(original)
        notes = document["spec"]["data"]["releaseNotes"]
        components = {entry["component"] for entry in notes.get("cves") or []}
        component = args.component or (next(iter(components)) if len(components) == 1 else None)
        if not component or components - {component}:
            raise ValueError("Expected one component in releaseNotes.cves. Supply --component for an empty list.")

        prod_root, prod_repo, prod_images = resolve_images(args.prod_url, "catalog.redhat.com")
        stage_root, stage_repo, stage_images = resolve_images(
            args.stage_url, "catalog.stage.redhat.com", all_architectures=True)
        if prod_repo != stage_repo:
            raise ValueError(f"Production and staging URLs refer to different repositories: {prod_repo}, {stage_repo}")
        for label, images in (("Production", prod_images), ("Staging", stage_images)):
            identities = ", ".join(f"{image['architecture']} {image['_id']}" for image in images)
            print(f"{label} images: {identities}")

        production = fetch_pages(f"{prod_root}/images/id/{prod_images[0]['_id']}/vulnerabilities")
        staging = fetch_staging_cves(stage_root, stage_images, set(args.confirm_clean_stage))
        cves, counts, excluded = release_cves(production, staging, component)
        result = update_release(path, original, document, cves, dry_run=args.dry_run)
        by_severity = ", ".join(f"{counts[severity]} {severity}" for severity in SEVERITIES)
        print(f"{result}: {args.release_yaml} ({len(cves)} CVEs: {by_severity})")
        if excluded:
            print(f"Still flagged in staging ({len(excluded)}): {', '.join(excluded)}")
    except (KeyError, OSError, TypeError, ValueError) as error:
        parser.exit(1, f"error: {error}\n")


if __name__ == "__main__":
    main()

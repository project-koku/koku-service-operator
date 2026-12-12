# Component image releases

Use [`update-release-cves.py`](scripts/update-release-cves.py) to refresh the
security release notes in an existing Konflux `Release` YAML. The script works
with one component per manifest and requires Python 3.9 or later, `curl`, and
Mike Farah `yq` v4.

## Refresh CVE release notes

From the repository root, set the production and staging Red Hat Ecosystem
Catalog URLs for the same image repository. Use the production build you are
replacing and the staging build you are preparing to release.

```sh
prod_url='https://catalog.redhat.com/en/software/containers/<namespace>/<repository>/<repository-id>#security'
stage_url='https://catalog.stage.redhat.com/en/software/containers/<namespace>/<repository>/<repository-id>#security'
release_yaml='releases/<component>/<release-file>.yaml'

./releases/scripts/update-release-cves.py --dry-run "$prod_url" "$stage_url" "$release_yaml"
```

A repository URL uses the catalog's current image selection. To pin a specific
build, add `?image=<tag>&architecture=<arch>` before `#security`. Check the image
IDs and architectures shown in the preview before applying the update.

The script reads the component name from `spec.data.releaseNotes.cves`. When
starting with an empty CVE list, pass `--component <component-name>` to both
the preview and update commands.

Apply the change after reviewing the preview.

```sh
./releases/scripts/update-release-cves.py "$prod_url" "$stage_url" "$release_yaml"
```

## Empty staging inventories

If the catalog returns an empty CVE list for any staging architecture, the
updater stops before generating release notes. Check that the scan for the
reported image and architecture has completed and found zero CVEs. After that
check, pass `--confirm-clean-stage <arch>` for each verified clean architecture
when previewing or applying the update.

```sh
./releases/scripts/update-release-cves.py --dry-run --confirm-clean-stage arm64 \
  "$prod_url" "$stage_url" "$release_yaml"
```

## How the CVE list is built

- The script uses the production image selected by the URL and keeps Red Hat
  Critical, Important, and Moderate CVEs.
- It excludes a CVE if the selected staging build still lists it on any
  architecture, regardless of the staging severity rating.
- It combines package names from duplicate production advisory rows into one
  release-note entry per CVE.
- It refreshes `spec.data.releaseNotes.cves` and the matching CVE links in
  `spec.data.releaseNotes.references`, preserving general advisory links.

The updater writes the manifest after fetching the complete inventories and
validating the generated YAML. A failed catalog lookup or a retained CVE with
missing package names stops the update.

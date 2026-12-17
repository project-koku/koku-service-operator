# Publishing the community operator

The first community release is `koku-service-operator.v0.9.1` on `beta` for
OpenShift 4.22 and 5.0. The development version 0.0.1 has no community upgrade
edge. The [community repository](https://github.com/redhat-openshift-ecosystem/community-operators-prod)
owns the catalog mapping, FBC template, reviewers and version-specific
`release-config.yaml`. The operator repository publishes the images and
supplies the SDK bundle.

For a published operator, `make bundle` derives the operator tag from
`VERSION`. Operand versions are independent and come from `images.json`.
Before the tag exists, use `IMAGE_SHA` with the tracked operator digest as
shown below. For offline development use `IMG` (tag or digest) or a custom
`IMAGE_TAG_BASE`. These keep the embedded operand tags and cannot be combined
with `IMAGE_SHA`.

## Prepare a release

1. Set `VERSION` at the top of the Makefile. The generated CSV and the
   versioned Quay tags use that value. The downstream Konflux task changes
   the package, annotations and images but inherits the CSV version. Check
   the separate downstream image labels when coordinating a release.
2. Set public Quay or Docker Hub version tags in `internal/release/images.json`.
   Install jq and Skopeo for anonymous multi-architecture resolution. Keep every key required by `internal/release/images.go`
   until its workload and release requirement are removed together.
3. Regenerate the tracked bundle using a verified operator index digest and review the diff. The final community bundle uses the operator digest published for the new tag.

```sh
make yq
csv=bundle/manifests/koku-service-operator.clusterserviceversion.yaml
# Use the tracked digest if it is a verified multi-architecture index.
# Otherwise pass the full reference to a verified operator index.
make bundle IMAGE_SHA="$(bin/yq -r '.metadata.annotations.containerImage' "$csv")"
go test ./internal/release
```

The preparation command resolves the operand tags to Linux amd64/arm64
index digests in both `relatedImages` and the manager environment. CI repeats
this lookup and fails on CSV drift, including moved tags. Release CI pulls
the reviewed digests. Local runs without `RELATED_IMAGE_*` still use embedded
tags. Compute upgrade source IDs from the installed release's effective map,
since the tagged development and pinned OLM maps have distinct IDs.

## Publish the operator when ready

Wait for the final operand images and the reviewed source to land on
`main`. Confirm the release commit and the remote with `git remote -v`.
Only when ready to publish, create the matching tag on that commit and
push just that tag to `origin`. For example, from the approved commit:

```sh
git tag v0.9.1
git push origin refs/tags/v0.9.1
```

Creating the tag on GitHub has the same effect. CI checks that the tag
matches the generated CSV and that the operands are pinned. It builds and
verifies the operator candidate, checks anonymous Linux amd64 and arm64
pulls, then promotes the verified index to
`quay.io/project-koku/koku-service-operator:v0.9.1`. A retry accepts an existing tag only when its
digest matches the verified candidate. Rerun the failed promotion job to
reuse that candidate. Protect version tags against overwrites in Quay.

Ordinary pushes to main continue to publish development images with
`latest`, `main` and short commit tags. The tag workflow publishes only
the operator. Wait for the operator release job to succeed before continuing.

## Generate the community bundle

Use a clean checkout of the exact Git tag with the SDK build prerequisites
and Skopeo installed. Do not set `IMG`, `IMAGE_TAG_BASE` or `IMAGE_SHA`.

```sh
make bundle
go test ./internal/release
```

Make checks the operand digests against the reviewed CSV before writing the
release bundle. It resolves the versioned operator tag anonymously, checks both platforms
and pins the index digest in the manager image, helper argument, CSV
annotation and operator related image. Compare that digest with the
verified candidate in the CI logs. The SDK validates the final files.
Use the generated `bundle/` for the community PR. Preserve the source tag.

## Qualify and submit

- Exercise the generated bundle with a staging catalog before submission.
  Test both advertised architectures. Check OLMv0 with a Subscription and
  OLMv1 with the [ClusterExtension sample](../../config/samples/olmv1/clusterextension.yaml)
  on supported clusters. Provide the namespace and installation service
  account with appropriate permissions. Keep AllNamespaces and omit
  `watchNamespace`. Verify admission, webhook certificates and reconciliation
  outside the operator namespace.
- Install only one distribution and one `CostManagementServiceConfig` per
  cluster. Use the [OperatorHub example](../../config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig.yaml)
  with the [external prerequisites](../install/prerequisites.md) filled in.
  Leave the images omitted under `FollowOperator`. Explicit sample pins
  override the defaults. Verify Ready, uploads, UI login and actual workload
  and init-container digests. On upgrade, repeat with existing data and check
  migrations and recovery before accepting the edge.
- Copy `bundle/manifests/`, `bundle/metadata/` and `bundle/tests/` into `operators/koku-service-operator/0.9.1/`
  in the community checkout alongside its existing `release-config.yaml`.
  Leave `replaces` unset for the first release. For the next release, create
  the new version directory and set `replaces` to the verified predecessor
  in the beta channel, for example `koku-service-operator.v0.9.1`.
  Submit one signed-off bundle change.
- Follow the [FBC auto-release](https://redhat-openshift-ecosystem.github.io/operator-pipelines/users/fbc_autorelease/)
  PR. The pipeline adds the published bundle to the template. Check the
  package, channel head, predecessor and `olm.csv.metadata` in both generated
  catalogs. In the community repository run the following on the populated PR.

```sh
for catalog in v4.22 v5.0; do
  opm validate "catalogs/$catalog/koku-service-operator" || exit 1
done
```

After publication, verify OperatorHub discovery and repeat installation and
upgrade checks from the published catalog. Record the source revision, image
digests, target platforms and observed results.

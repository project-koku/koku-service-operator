# RBAC service (rbac-mini)

The operator runs the RBAC API, migration Job, and optional Keycloak sync
CronJob with `/usr/local/bin/rbac-mini` from the operator image. There is no
separate RBAC image or Django worker. The service uses PostgreSQL and does not
connect to Valkey.

For how requests are authenticated and authorized end to end (Keycloak, Envoy,
Koku, rbac-mini) and which CR fields reach which workload, see
[identity-and-rbac.md](../design/identity-and-rbac.md).

Configure API replicas and resources under `spec.rbac.api`. Enable periodic
Keycloak membership sync with `spec.rbac.keycloakSync`; its `clientSecretRef`
must point to a Secret containing the client secret. List reporting clients
under `spec.rbac.reportingClients`; the `<cr>-rbac-bootstrap` Job runs
`rbac-mini bootstrap` for each one (see
[CMMO setup](../install/cmmo.md#register-a-reporting-client)). The binary is built into
the operator image, so an operator image update also updates the RBAC service.

## Updating the rbac-mini source

1. Select an rbac-mini commit with passing CI and native FIPS support.
2. Set `RBAC_MINI_REF` in the [Dockerfile](../../Dockerfile) to the full commit
   SHA.
3. Build the operator image and run `make verify-fips` with the same `IMG`.
4. Ship the updated operator image.

The builder uses rbac-mini's own `go.mod` and `go.sum`. Konflux reads the pinned
commit from the Dockerfile. To build a local checkout for development:

```bash
make docker-build IMG=... RBAC_MINI_LOCAL_DIR=../rbac-mini
make crc-operator-image RBAC_MINI_LOCAL_DIR=../rbac-mini
```

Leaving `RBAC_MINI_LOCAL_DIR` unset clears any staged source and builds the
Dockerfile pin.

The current pin includes service-account group membership
([rbac-mini PR #23](https://github.com/project-koku/rbac-mini/pull/23)),
upstream membership parity and principal type matching
([PR #24](https://github.com/project-koku/rbac-mini/pull/24)), and the
RBAC-on-RBAC authorization from
[PR #19](https://github.com/project-koku/rbac-mini/pull/19). Bootstrap grants
Sources administrator only. Confirm whether the IQE cost-model cases need an
additional least-privilege Cost Management role.

## Existing Django RBAC data

rbac-mini uses its own tables in the existing `costonprem_rbac` database.
Running its migrations and seed does not import Django groups, policies, or
custom roles; the two table sets coexist. This beta release requires a fresh
installation, so there is no in-place Django RBAC upgrade or automatic data
migration. Recreate required groups, policies, bindings, and custom roles after
reinstallation. The operator does not drop the legacy tables.

## Resources

The RBAC API defaults to `250m` CPU request, `500m` CPU limit, `64Mi` memory
request, and `128Mi` memory limit. Set `spec.rbac.api.resources` to override
these values. Replica count is controlled by `spec.rbac.api.replicas`.

## Keycloak sync

The CronJob invokes `/usr/local/bin/rbac-mini sync` and receives the
`KEYCLOAK_*` and `SYNC_*` environment values from the operator configuration.
The default schedule is every 15 minutes. `orgGroupPrefix` and
`orgAdminSubgroup` configure organization group discovery and org-admin
membership; `pruneOrphans` defaults to `true`.

## FIPS

`/usr/local/bin/rbac-mini` is built and verified with the same native Go FIPS
contract as `/manager` and `/wait-for`. See [fips.md](fips.md).

# RBAC cache flush

RBAC permission checks are cached in the configured Valkey/Redis service.
After a permission change, wait for the cache TTL or flush it when the change
must take effect immediately.

## Bundled Valkey

Run from the repository root with `oc` or `kubectl` connected to the cluster:

```bash
./scripts/flush-rbac-cache.sh cost-onprem
./scripts/flush-rbac-cache.sh cost-onprem --instance cost-onprem
./scripts/flush-rbac-cache.sh cost-onprem --dry-run
```

The script finds the bundled Valkey pod and runs `valkey-cli FLUSHALL`, with a
`redis-cli` fallback. When no bundled pod exists, it prints manual instructions
and exits successfully.

## External Valkey/Redis

Use the credentials from `spec.cache.auth.secretName` and connect to the
external endpoint. `REDISCLI_AUTH` avoids putting the password in command-line
arguments or shell history:

```bash
export REDISCLI_AUTH="$(oc get secret <secret> -n <namespace> \
  -o jsonpath='{.data.redis-password}' | base64 -d)"
valkey-cli -h <host> -p <port> FLUSHALL
unset REDISCLI_AUTH
```

Add the appropriate TLS options when `spec.cache.tls.enabled` is true. If the
cache is shared, coordinate a maintenance window or wait for the cache TTL
instead of flushing every database.

## Warning

`FLUSHALL` removes every key on that Valkey/Redis instance, including Celery
metadata. Use it only when the instance is dedicated to this Cost Management
stack. For a shared production cache, wait for expiry or coordinate a
maintenance window with its owner.

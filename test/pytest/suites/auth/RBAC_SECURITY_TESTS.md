# RBAC gateway security tests

**Module:** `suites/auth/test_rbac_gateway.py`<br>
**Flow:** Keycloak JWT → Envoy gateway → Koku and rbac-mini

The module exercises gateway authentication and denial behavior using the
public API. It does not inspect the RBAC database or execute Django management
commands.

## Coverage

| Area | Assertions |
|------|------------|
| Missing authentication | Protected Koku and RBAC routes return `401` |
| Unassigned user | Valid JWT without RBAC access is denied on protected routes |
| RBAC outage | Scaling the RBAC Deployment to zero never grants Koku access |
| JWT validation | Expired tokens, missing required claims, and malformed tenant identities are rejected |
| Migration job | The RBAC migration Job completes successfully |

## Running

```bash
pytest suites/auth/test_rbac_gateway.py -v
```

The suite requires a deployed operator stack, Keycloak credentials, and an
active cluster connection. The RBAC outage case needs permission to scale the
RBAC Deployment.

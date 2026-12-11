# Cost Management On-Premise Scripts

Automation scripts for deploying the operator and its test infrastructure, and for testing Cost Management On-Premise (CoP) with JWT authentication and TLS certificate handling. The operator replaced the cost-onprem Helm chart; these scripts do not install the chart.

## 📋 Available Scripts

| Script | Purpose | Environment |
|--------|---------|-------------|
| `deploy-test-cost-onprem.sh` | Test infrastructure (RHBK, Kafka, S4, TLS) and test orchestration | OpenShift |
| `run-pytest.sh` | Run pytest test suite | All environments |
| `deploy-kafka.sh` | Deploy Kafka infrastructure | All environments |
| `deploy-rhbk.sh` | Deploy Red Hat Build of Keycloak | OpenShift |
| `setup-cost-mgmt-tls.sh` | Configure TLS certificates | OpenShift |
| `flush-rbac-cache.sh` | Flush the RBAC response cache in Valkey/Redis | OpenShift |
| `deploy-byoi.sh` | Deploy BYOI infrastructure, Keycloak, and application Secrets | OpenShift |
| `deploy-dev.sh` | Install CRDs and development RBAC for a local or lab namespace | OpenShift |
| `deploy-incluster.sh` | Deploy the operator in-cluster with webhook TLS | OpenShift |
| `deploy-test-operator.sh` | Orchestrate operator, infrastructure, CMSC, and optional pytest tests | OpenShift |
| `clusterbot-smoke.sh` | Provision the Cluster Bot Redpanda smoke path | OpenShift |
| `demo-preprod.sh` | Full pre-prod demo installer: prereqs + operator + UI. Sources `registry\|local\|manual` (default: latest stable from quay), version/arch discovery, `--prereqs-only`, `--skip-prereqs --cr-file`, `--profile=single-node`, `--watch`/`--console`, `--reset` | OpenShift / CRC |
| `deploy-crc.sh` | Compatibility alias for `deploy-dev.sh` | CRC |
| `push-image-crc.sh` | Push an operator image to the CRC registry | CRC |
| `ci/e2e.sh` | Run the Prow BYOI and CMSC end-to-end path | OpenShift CI |

The no-cluster checks for these workflows run together with:

```bash
make test-scripts
```

This covers the pre-production demos, operator orchestration, issuer injection,
pytest marker handling, and RHBK helper tests. Shared implementation files live
under `lib/`; environment examples and CI-specific helpers are kept beside the
scripts they support.

## 🚀 Quick Start

### Operator deployment on a fresh cluster
```bash
# RHBK + AMQ Streams + S4 → in-cluster operator → CostManagementServiceConfig → pytest
IMG=quay.io/<you>/koku-service-operator:<tag> \
  ./scripts/deploy-test-operator.sh --namespace cost-onprem --deploy-s4
```

### Infrastructure only, then the operator
```bash
# 1. Deploy Keycloak, Kafka and S4 (no tests)
./scripts/deploy-test-cost-onprem.sh --deploy-s4 --skip-chart-tests --skip-tls

# 2. Deploy the operator into the target namespace
IMG=quay.io/<you>/koku-service-operator:<tag> ./scripts/deploy-incluster.sh cost-onprem

# 3. Apply the CostManagementServiceConfig and wait for Available=True
#    (procedure: docs/development/clusterbot-operator-pytest.md)

# 4. Validate the deployment
NAMESPACE=cost-onprem ./scripts/run-pytest.sh
```

## 📖 Script Documentation

### `deploy-rhbk.sh`
Deploy Red Hat Build of Keycloak (RHBK) with CoP integration.

**What it creates:**
- RHBK Operator in target namespace
- PostgreSQL 16 for Keycloak (`registry.redhat.io/rhel10/postgresql-16:10.1`; requires pull access to `registry.redhat.io`)
- Keycloak instance with `kubernetes` realm
- `cost-management-operator` client
- OpenShift OIDC integration

**Usage:**
```bash
# Deploy to default namespace (keycloak)
./deploy-rhbk.sh

# Deploy to custom namespace
RHBK_NAMESPACE=my-keycloak ./deploy-rhbk.sh

# Validate existing deployment
./deploy-rhbk.sh validate

# Clean up deployment
./deploy-rhbk.sh cleanup
```

---

### `setup-cost-mgmt-tls.sh`
Configure Cost Management Metrics Operator with comprehensive CA certificate support.

**Features:**
- Extracts CA certificates from 15+ sources (routers, Keycloak, system CAs, custom CAs)
- Creates consolidated CA bundle for self-signed certificate environments
- Configures Cost Management Metrics Operator with proper TLS settings

**Usage:**
```bash
# Complete setup (recommended for all environments)
./setup-cost-mgmt-tls.sh

# Custom namespace with verbose output
./setup-cost-mgmt-tls.sh -n my-cost-mgmt -v

# Dry-run to preview actions
./setup-cost-mgmt-tls.sh --dry-run
```

**Best for:** All OpenShift environments, especially those with self-signed certificates

---

### `deploy-kafka.sh`
Deploy AMQ Streams (Streams for Apache Kafka) operator via OLM and a KRaft-based Kafka cluster.

**What it creates:**
- AMQ Streams Operator via OLM (channel: `amq-streams-3.1.x`)
- Kafka 4.1.0 cluster in KRaft mode (no ZooKeeper) with separate controller and broker node pools
- Persistent JBOD storage for both controllers and brokers
- Required Kafka topics for Cost Management On-Premise

**Usage:**
```bash
# Basic deployment
./deploy-kafka.sh

# Deploy with custom storage class
STORAGE_CLASS=gp2 ./deploy-kafka.sh

# Deploy into a specific namespace
KAFKA_NAMESPACE=my-kafka ./deploy-kafka.sh

# Use existing external Kafka
KAFKA_BOOTSTRAP_SERVERS=my-kafka:9092 ./deploy-kafka.sh

# Validate existing deployment
./deploy-kafka.sh validate

# Cleanup
./deploy-kafka.sh cleanup
```

**Environment variables:**
- `OPERATOR_NAMESPACE`: Namespace for AMQ Streams operator Subscription (default: `openshift-operators`)
- `KAFKA_NAMESPACE`: Namespace for Kafka instances (default: `kafka`)
- `KAFKA_CLUSTER_NAME`: Kafka cluster name (default: `cost-onprem-kafka`)
- `KAFKA_VERSION`: Kafka version (default: `4.1.0`)
- `AMQ_STREAMS_CHANNEL`: OLM subscription channel (default: `amq-streams-3.1.x`)
- `STORAGE_CLASS`: Storage class name (auto-detected if empty)
- `KAFKA_BROKER_REPLICAS`: Number of broker nodes (default: `3`)
- `KAFKA_BROKER_STORAGE`: Broker persistent volume size (default: `100Gi`)
- `KAFKA_CONTROLLER_REPLICAS`: Number of controller nodes (default: `3`)
- `KAFKA_CONTROLLER_STORAGE`: Controller persistent volume size (default: `20Gi`)
- `KAFKA_BOOTSTRAP_SERVERS`: Use external Kafka (skips deployment)

---

### `deploy-test-cost-onprem.sh`
Deploys the test infrastructure and runs the test suites against an operator deployment. It does not install Cost Management.

**What it does:**
1. Deploys Red Hat Build of Keycloak (RHBK)
2. Deploys Kafka/AMQ Streams infrastructure
3. Optionally deploys S4 (`--deploy-s4`)
4. Configures TLS certificates
5. **Runs pytest via `scripts/run-pytest.sh`** (CI mode - excludes extended tests)
6. Optionally runs IQE integration tests
7. Optionally saves deployment version info

**Operator path (Cluster Bot / COST-8121):** use this script for infra only
(`--deploy-s4 --skip-chart-tests --skip-tls`), then deploy the operator with
`scripts/deploy-incluster.sh` and apply the CMSC — see
[docs/development/clusterbot-operator-pytest.md](../docs/development/clusterbot-operator-pytest.md).
`--skip-helm` is still accepted for existing invocations and has no effect.

**Common workflows:**
```bash
# Full deployment + pytest suite (default)
./deploy-test-cost-onprem.sh

# Full deployment + pytest suite + IQE tests
./deploy-test-cost-onprem.sh --run-iqe --iqe-profile smoke

# Run only IQE tests against an existing deployment
./deploy-test-cost-onprem.sh --iqe-only --iqe-profile smoke

# Run only the pytest suite against an existing deployment
./deploy-test-cost-onprem.sh --skip-deploy

# Deploy without running any tests
./deploy-test-cost-onprem.sh --skip-chart-tests

# Skip specific deployment steps
./deploy-test-cost-onprem.sh --skip-rhbk --skip-kafka

# Dry run to preview what would execute
./deploy-test-cost-onprem.sh --dry-run --verbose
```

**Flag interaction matrix:**

| Flags | Deploy | Pytest | IQE Tests |
|-------|--------|-------------|-----------|
| *(none)* | yes | yes | no |
| `--run-iqe` | yes | yes | yes |
| `--skip-chart-tests` | yes | no | no |
| `--skip-chart-tests --run-iqe` | yes | no | yes |
| `--skip-deploy` | no | yes | no |
| `--skip-deploy --run-iqe` | no | yes | yes |
| `--iqe-only` | no | no | yes |

**Flag aliases** for backward compatibility:

| Preferred | Alias | Description |
|-----------|-------|-------------|
| `--skip-deploy` | `--tests-only` | Skip all deployment steps |
| `--skip-chart-tests` | `--skip-test` | Skip the pytest suite |
| `--iqe-only` | `--tests-only --skip-test --run-iqe` | Run only IQE tests |

**Version tracking:** The `--save-versions` flag generates a `version_info.json` file containing:
- Git SHA and branch
- Deployment timestamp
- Component image details

**Best for:** CI/CD pipelines, complete E2E deployment and validation

---

### `run-pytest.sh`
Run the pytest test suite for JWT authentication and data flow validation.

**Default CI Execution:**
```bash
# What OpenShift CI runs (via deploy-test-cost-onprem.sh):
NAMESPACE=cost-onprem ./scripts/run-pytest.sh

# Equivalent to:
pytest -m "not extended" --junit-xml=reports/junit.xml
```

**CI runs ~88 tests in ~3 minutes** (excludes extended tests that require ODF/S3).

**Suite options:**
- `--auth` - JWT authentication tests
- `--infrastructure` - Infrastructure health tests (DB, S3, Kafka)
- `--cost-management` - Cost Management (Koku) pipeline tests
- `--e2e` - End-to-end data flow tests

**Filter options:**
- `--smoke` - Quick smoke tests only
- `--extended` - Run E2E tests including extended Koku processing checks
- `--all` - Run ALL tests including extended

**Test type markers:**
- `-m component` - Single-component tests
- `-m integration` - Multi-component tests

**Usage:**
```bash
# Run all tests (excludes extended by default)
./run-pytest.sh

# Run specific test suites
./run-pytest.sh --auth
./run-pytest.sh --e2e

# Run E2E with extended Koku processing checks
./run-pytest.sh --extended

# Run ALL tests including extended
./run-pytest.sh --all

# Run tests matching a pattern
./run-pytest.sh -k "test_jwt"

# Run only component tests
./run-pytest.sh -m component

# Setup environment only
./run-pytest.sh --setup-only
```

**Output:** JUnit XML report at `tests/reports/junit.xml`

**Requirements:**
- Python 3.10+
- OpenShift CLI (`oc`) logged in
- Cost On-Prem deployed with JWT authentication

**See also:** [Test Suite Documentation](../tests/README.md)

---

### `flush-rbac-cache.sh`
Flush the Cost Management RBAC response cache after permission changes.

**Usage:**
```bash
./flush-rbac-cache.sh cost-onprem
./flush-rbac-cache.sh cost-onprem --instance cost-onprem
./flush-rbac-cache.sh cost-onprem --dry-run
```

See [docs/operations/rbac-cache.md](../docs/operations/rbac-cache.md) for BYOI/external cache notes.

**Best for:** Immediate effect after RBAC role/group changes (when 300s TTL is too slow)

---

## 🧪 Test Strategy

### For CI/CD Pipelines
Use the orchestration script for comprehensive E2E deployment and validation:

**Cost Management Validation (recommended):**
```bash
# Full deployment + tests (recommended)
./deploy-test-cost-onprem.sh

# Or validate an existing operator deployment (~3 minutes)
NAMESPACE=cost-onprem ./run-pytest.sh || exit 1
```

The pytest test suite validates:
- ✅ Sources API → Kafka → Sources Listener integration
- ✅ OCP provider creation via production flow
- ✅ S3 upload → Kafka → MASU processing
- ✅ PostgreSQL data tables populated
- ✅ PostgreSQL summary aggregation
- ✅ Cost calculations match expected values

**JWT Authentication Validation (if Keycloak enabled):**
```bash
# Run pytest authentication tests
NAMESPACE=cost-onprem ./run-pytest.sh --auth

# Or run the pytest suite only on an existing deployment (no redeploy)
./deploy-test-cost-onprem.sh --skip-deploy

# Or run full pytest suite
NAMESPACE=cost-onprem ./run-pytest.sh
```

The pytest test suite validates:
- ✅ Keycloak connectivity and JWT token generation
- ✅ JWT authentication on ingress and backend APIs
- ✅ Data upload with JWT authentication
- ✅ Full data flow (ingress → processor → Koku API)

**Test output:** JUnit XML report at `tests/reports/junit.xml`

**See also:** [Test Suite Documentation](../tests/README.md)

---

## 🔧 Common Environment Variables

Most scripts support these variables:

| Variable | Description | Default |
|----------|-------------|---------|
| `NAMESPACE` | Target namespace | `cost-onprem` |
| `VERBOSE` | Enable detailed logging | `false` |
| `DRY_RUN` | Preview without executing | `false` |
| `JWT_AUTH_ENABLED` | Enable JWT authentication | Auto-detect |

## 🚨 Troubleshooting

### Common Issues

**TLS Certificate Errors**
```bash
# Run comprehensive TLS setup
./setup-cost-mgmt-tls.sh --verbose
```

**JWT Authentication Failures**
```bash
# Run auth tests with verbose output
NAMESPACE=cost-onprem ./run-pytest.sh --auth -v

# Check centralized gateway logs
oc logs -n cost-onprem -l app.kubernetes.io/component=gateway
```

**Cost Management Metrics Operator Issues**
```bash
# Check operator logs
oc logs -n costmanagement-metrics-operator deployment/costmanagement-metrics-operator

```


## 📚 Related Documentation

- **[Installation Guide](../docs/install/README.md)** - Operator installation
- **[JWT Authentication](../docs/install/keycloak.md)** - JWT setup and configuration
- **[CMMO](../docs/install/cmmo.md)** - Cost Management Metrics Operator upload configuration

## 📝 Script Maintenance

### Dependencies
- `oc` (OpenShift CLI)
- `jq` (JSON processor)
- `curl` (HTTP client)
- `openssl` (Certificate tools)
- `python3` (Python 3 interpreter - required for pytest tests)
- `python3-venv` (Virtual environment module - required for pytest tests)

### Logging Conventions
All scripts use color-coded output:
- 🟢 **SUCCESS**: Green for successful operations
- 🔵 **INFO**: Blue for informational messages
- 🟡 **WARNING**: Yellow for warnings
- 🔴 **ERROR**: Red for errors and failures

---

**Last Updated**: April 2026
**Maintainer**: CoP Engineering Team
**Supported Platform**: OpenShift 4.18+
**Tested With**: OpenShift 4.18.24

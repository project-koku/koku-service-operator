# Performance Documentation

This directory contains performance material for the Koku service operator and
the legacy Helm chart (COST-8147, ported from FLPATH-4036 / COST-7567).

ROS/Kruize and Django insights-rbac performance tests have been removed from
the operator path, and so were the Kafka throughput suite and Listener checks
when Kafka was retired (COST-8653). Chart findings and older chart measurements
remain as historical records.

## Contents

| Document | Description |
|----------|-------------|
| [performance-testing-plan.md](performance-testing-plan.md) | Historical chart testing strategy and results |
| [TEST-MATRIX.md](TEST-MATRIX.md) | Historical chart test matrix; not a list of current operator suites |
| [CHART-FINDINGS.md](CHART-FINDINGS.md) | Product issues discovered during chart performance testing (Jira-ready summaries) |
| [OPERATOR-FINDINGS.md](OPERATOR-FINDINGS.md) | Operator-specific findings from operator path performance testing |
| [sizing-guide.md](sizing-guide.md) | Historical Helm chart resource sizing recommendations |
| [operator-profile-crd-mapping.md](operator-profile-crd-mapping.md) | Archived mapping superseded by the current profile design |
| [OBSERVABILITY.md](OBSERVABILITY.md) | Metrics collection, S3 archival, and report generation |
## Running Performance Tests

```bash
# All performance suites (excludes stress/soak)
./scripts/run-pytest.sh --performance

# Individual suites
./scripts/run-pytest.sh --perf-ingestion
./scripts/run-pytest.sh --perf-api
./scripts/run-pytest.sh --perf-scale
./scripts/run-pytest.sh --perf-valkey
./scripts/run-pytest.sh --perf-db  # observe the external database during ingestion
./scripts/run-pytest.sh --perf-celery

# Long-running
./scripts/run-pytest.sh --perf-soak
./scripts/run-pytest.sh --perf-stress

# 7-day soak loop with S3 checkpoints
SOAK_TESTS=true ./scripts/soak-loop.sh --days 7 \
  --s3-bucket "$S3_BUCKET" --s3-endpoint "$S3_ENDPOINT"
```

The old PostgreSQL CPU and memory sweep tests patched the operator-managed
`<release>-database` StatefulSet. They were removed with managed database
support. Historical chart measurements remain in `CHART-FINDINGS.md`; they do
not describe BYOI database sizing. `--perf-db` now runs only the observation
test for an external database during ingestion.

## Tracking Findings

When you discover a performance issue:

1. **Document immediately** in `CHART-FINDINGS.md` (chart path) or `OPERATOR-FINDINGS.md` (operator path) with evidence (logs, metrics),
   root cause analysis, and a proposed fix.
2. **Create a Jira ticket** for actionable items.
3. **Update status** as fixes are implemented.

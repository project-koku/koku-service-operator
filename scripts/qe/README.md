# QE Scripts

## Scripts

### `run-iqe-loop.sh`

Runs the IQE tests in a loop, cleaning up between iterations. It has no CI
use; use it locally to check tests for flakiness.

```bash
# Run delta tests 10 times
./scripts/qe/run-iqe-loop.sh --iterations 10 --filter "test_api_ocp_compute_deltas_percentages"

# Clean up stale test sources
./scripts/qe/run-iqe-loop.sh --cleanup-only

# Run smoke tests 3 times with verbose output
./scripts/qe/run-iqe-loop.sh --iterations 3 --filter "smoke" --verbose
```

`./scripts/qe/run-iqe-loop.sh --help` lists every option.

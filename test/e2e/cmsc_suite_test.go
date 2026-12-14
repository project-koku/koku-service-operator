//go:build cluster_e2e

/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package e2e

import (
	"fmt"
	"os"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

// TestCMSCE2E runs operator lifecycle scenarios (COST-7698) against a pre-deployed
// reconciled stack. Skipped unless E2E_CLUSTER=1 (Kind manager smoke stays in TestE2E).
//
// Prerequisites and env vars: docs/development/cmsc-e2e.md
func TestCMSCE2E(t *testing.T) {
	if os.Getenv("E2E_CLUSTER") != "1" {
		t.Skip("skipping cluster CMSC e2e (set E2E_CLUSTER=1 against a reconciled cost-onprem stack)")
	}
	RegisterFailHandler(Fail)
	_, _ = fmt.Fprintf(GinkgoWriter, "Starting CMSC operator lifecycle e2e (COST-7698)\n")
	RunSpecs(t, "CMSC operator lifecycle e2e")
}

var _ = BeforeSuite(func() {
	initCMSCTestEnv()
	waitCMSCHealthyGate()
	recordCMSCBaseline()
})

// Specs run in random order, so each must leave the stack exactly as the next
// one expects it: Available=True, Phase=Ready, no Upgrade.Operation, baseline
// spec. A spec's own defer restores its injection; this hook is the safety net
// for a spec that failed or crashed before (or while) restoring. It collects
// forensics first so a failure's evidence is not erased by the recovery.
//
// Circuit breaker: if the recovery itself cannot settle the stack, every later
// spec would burn another full recovery budget on a stack that is already broken.
// The hook trips cmscStackBroken and calls AbortSuite, which Ginkgo permits in an
// AfterEach node: the spec is reported aborted and every remaining spec is skipped
// (the abort replaces the spec's reported failure, so its message is repeated in
// the abort message). A passing run never reaches this path.
var _ = AfterEach(func() {
	report := CurrentSpecReport()
	specFailure := ""
	if report.Failed() {
		collectCMSCForensics()
		specFailure = report.Failure.Message
		// A failed spec may have left the CR paused. Passing specs must not clear
		// it: the Ordered pause container keeps it between OP-E2E-001 and 002.
		removeCMSCPauseAnnotation()
	}
	const budget = cmscMigrationWait + cmscMigrationDeadline
	ok, why := recoverCMSCToReady(budget)
	if ok {
		return
	}
	cmscStackBroken.trip(why)
	if specFailure == "" {
		// The spec passed, so nothing has dumped forensics for this failure yet.
		collectCMSCForensics()
	}
	AbortSuite(cmscBrokenMessage(report.LeafNodeText, specFailure, why, budget))
})

// Last gate: the suite must end on the same Ready state it started from. When the
// breaker has tripped the stack already failed to recover, so waiting the long
// budget again would only delay the report: take one non-waiting snapshot, still
// remove a leaked pause annotation, and return.
var _ = AfterSuite(func() {
	removeCMSCPauseAnnotation()
	if reason, broken := cmscStackBroken.tripped(); broken {
		_, _ = fmt.Fprintf(GinkgoWriter, "CMSC stack was left broken (%s); skipping the final recovery wait and gate\n", reason)
		logCMSCSnapshot()
		return
	}
	const budget = cmscMigrationWait + cmscMigrationDeadline
	if ok, why := recoverCMSCToReady(budget); !ok {
		cmscStackBroken.trip(why)
		logCMSCSnapshot()
		Fail(cmscBrokenMessage("AfterSuite", "", why, budget))
	}
	waitCMSCHealthyGate()
})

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
	. "github.com/onsi/ginkgo/v2"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

var _ = Describe("CMSC dependency failure conditions", Label("cmsc", "dependency"), func() {
	BeforeEach(func() {
		ensureCMSCNotPaused()
	})

	// OP-E2E-007 — external DB probe failure (BYOI validation path).
	// The database host/port IS a migration input, but the upgrade planner checks
	// reachability before planning (COST-8548, databaseEndpointHeld in
	// internal/controller/upgrade_lifecycle.go). An unreachable endpoint is held:
	// no upgrade operation is planned, koku-api keeps serving at its replica count,
	// the ordinary validation pass reports the dependency failure, and restoring the
	// original host returns to Ready with no recovery request (the target identity
	// equals the installed one again). A reachable replacement database, which does
	// plan a quiesced migration, is covered by controller tests, not a live spec.
	It("OP-E2E-007: database failure sets DatabaseReady=False", func() {
		apiReplicas := deploymentReplicas(kokuAPIDeploymentName())
		restore := injectExternalDatabaseUnreachable()
		defer func() {
			restore()
			waitCMSCCondition(
				costv1alpha1.ConditionDatabaseReady, string(metav1.ConditionTrue), cmscMigrationWait,
				"DatabaseAvailable", "DatabaseReachable",
			)
			waitCMSCHealthyAfterDependencyRestore(cmscMigrationWait)
		}()

		By("pointing CMSC at unreachable external database (validation TCP probe)")
		waitCMSCCondition(
			costv1alpha1.ConditionDatabaseReady, string(metav1.ConditionFalse), cmscDependencyWait,
			"DatabaseUnreachable",
		)
		waitCMSCBlockingDependencyFailure(cmscDependencyWait)
		assertNoUpgradeOperationPlanned(cmscPlanSettleWait, apiReplicas)
	})

	// OP-E2E-008 — external cache probe failure. The cache host is runtime-only
	// for the migration execution identity, so this never plans an upgrade.
	It("OP-E2E-008: cache failure sets CacheReady=False", func() {
		apiReplicas := deploymentReplicas(kokuAPIDeploymentName())
		restore := injectExternalCacheUnreachable()
		defer func() {
			restore()
			waitCMSCCondition(
				costv1alpha1.ConditionCacheReady, string(metav1.ConditionTrue), cmscMigrationWait,
				"CacheAvailable", "CacheReachable",
			)
			waitCMSCHealthyAfterDependencyRestore(cmscMigrationWait)
		}()

		By("pointing CMSC at unreachable external cache (validation TCP probe)")
		waitCMSCCondition(
			costv1alpha1.ConditionCacheReady, string(metav1.ConditionFalse), cmscDependencyWait,
			"CacheUnreachable",
		)
		waitCMSCBlockingDependencyFailure(cmscDependencyWait)
		assertNoUpgradeOperationPlanned(cmscPlanSettleWait, apiReplicas)
	})

})

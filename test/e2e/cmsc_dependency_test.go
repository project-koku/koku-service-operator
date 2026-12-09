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
	It("OP-E2E-007: database failure sets DatabaseReady=False", func() {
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
	})

	// OP-E2E-008 — external cache probe failure.
	It("OP-E2E-008: cache failure sets CacheReady=False", func() {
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
	})

})

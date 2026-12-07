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
	"os"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

var _ = Describe("CMSC upgrade sequencing", Label("cmsc", "upgrade"), func() {
	BeforeEach(func() {
		ensureCMSCNotPaused()
	})

	// OP-E2E-005 — upgrade: migrate Job completes, then Deployment rolls forward.
	It("OP-E2E-005: Koku upgrade migration before API rollout", func() {
		upgradeTag := os.Getenv("E2E_KOKU_UPGRADE_TAG")
		if upgradeTag == "" {
			Skip("set E2E_KOKU_UPGRADE_TAG to a newer lab image tag (must differ from current CMSC tag)")
		}

		cfg := getCMSC()
		originalTag := cfg.Spec.CostManagement.API.Image.Tag
		if originalTag == upgradeTag {
			Skip("E2E_KOKU_UPGRADE_TAG must differ from current CMSC tag")
		}
		repo := cfg.Spec.CostManagement.API.Image.Repository
		depName := kokuAPIDeploymentName()
		originalImage := deploymentContainerImage(depName, "koku-api")

		defer restoreKokuImageTag(repo, originalTag)

		By("patching CMSC Koku API image tag (upgrade)")
		patchCMSCImageKoku(repo, upgradeTag)

		waitMigrationJobStarted(kokuMigrationJobName(), upgradeTag)
		assertRolloutBlockedDuringMigration(kokuMigrationJobName(), upgradeTag, depName, "koku-api", originalImage)

		By("waiting for successful migration Job completion")
		Eventually(migrationJobCompleteForTag, cmscMigrationWait, 15*time.Second).
			WithArguments(kokuMigrationJobName(), upgradeTag).Should(BeTrue())
		waitCMSCCondition(costv1alpha1.ConditionSchemaUpToDate, string(metav1.ConditionTrue), cmscMigrationWait, "MigrationComplete")

		By("verifying Deployment rolled to upgraded image")
		Eventually(func(g Gomega) {
			g.Expect(deploymentContainerImage(depName, "koku-api")).To(ContainSubstring(upgradeTag))
		}, cmscMigrationWait, 15*time.Second).Should(Succeed())
	})

	// OP-E2E-005b — downgrade: migration must gate rollout (COST-7693 contract).
	// On lab clusters, 768be82 -> 5432d06 fails its migration Job (schema downgrade
	// is unsupported). Because a migration may have committed DDL, the operator
	// does NOT serve either revision: it records UpgradeFailed, parks the
	// operation in RecoveryRequired and holds koku-api at zero replicas with the
	// failed target retained. The way out is explicit and bound to the operation:
	//   1. ResumePrevious attests the source is safe -> RolledBack (source serves,
	//      Available=True, but still Degraded with the failed target reported);
	//   2. a bound Retry of the restored source spec clears the hold -> Ready.
	// If the lab database accepts the downgrade, the migration succeeds and the
	// rollout simply completes on the older image.
	It("OP-E2E-005b: Koku downgrade gates rollout (success, or UpgradeFailed + recovery)", func() {
		downgradeTag := os.Getenv("E2E_KOKU_DOWNGRADE_TAG")
		if downgradeTag == "" {
			downgradeTag = "5432d06"
		}

		cfg := getCMSC()
		originalTag := cfg.Spec.CostManagement.API.Image.Tag
		if originalTag == downgradeTag {
			Skip("downgrade tag must differ from current CMSC tag")
		}
		repo := cfg.Spec.CostManagement.API.Image.Repository
		depName := kokuAPIDeploymentName()
		originalImage := deploymentContainerImage(depName, "koku-api")

		// Safety net: leaves the stack Ready even if an assertion below fails
		// mid-recovery (restores the tag, then Retries any held operation).
		defer restoreKokuImageTag(repo, originalTag)

		By("patching CMSC Koku API image tag (downgrade)")
		patchCMSCImageKoku(repo, downgradeTag)

		waitMigrationJobStarted(kokuMigrationJobName(), downgradeTag)
		assertRolloutBlockedDuringMigration(kokuMigrationJobName(), downgradeTag, depName, "koku-api", originalImage)

		By("waiting for migration Job to finish (success or failure)")
		Eventually(migrationJobTerminalForTag, cmscMigrationWait+cmscMigrationDeadline, 15*time.Second).
			WithArguments(kokuMigrationJobName(), downgradeTag).Should(BeTrue())

		if migrationJobCompleteForTag(kokuMigrationJobName(), downgradeTag) {
			By("downgrade migration succeeded — rollout completes on the older image")
			waitCMSCCondition(costv1alpha1.ConditionSchemaUpToDate, string(metav1.ConditionTrue), cmscMigrationWait, "MigrationComplete")
			Eventually(func(g Gomega) {
				g.Expect(deploymentContainerImage(depName, "koku-api")).To(ContainSubstring(downgradeTag))
			}, cmscMigrationWait, 15*time.Second).Should(Succeed())
			waitForCMSCReadyAndNoUpgradeOperation(cmscMigrationWait)
			waitCMSCCondition(costv1alpha1.ConditionSchemaUpToDate, string(metav1.ConditionTrue), cmscMigrationWait)
			return
		}

		By("downgrade migration failed — UpgradeFailed, operation held in RecoveryRequired")
		Expect(migrationJobFailedForTag(kokuMigrationJobName(), downgradeTag)).To(BeTrue())
		op := waitCMSCUpgradeStage(costv1alpha1.UpgradeStageRecoveryRequired, cmscMigrationWait)
		Expect(op.SchemaMutationPossible).To(BeTrue(), "a started migration must be recorded as possibly mutating the schema")
		Expect(op.Source).NotTo(BeNil())
		Expect(op.Source.Images["koku"]).To(Equal(originalImage), "the journal must retain the source revision")
		waitCMSCCondition(costv1alpha1.ConditionUpgradeFailed, string(metav1.ConditionTrue), cmscMigrationWait, "UpgradeFailed")
		waitCMSCCondition(costv1alpha1.ConditionRecoveryRequired, string(metav1.ConditionTrue), cmscMigrationWait, "RecoveryRequired")
		waitCMSCCondition(costv1alpha1.ConditionAvailable, string(metav1.ConditionFalse), cmscMigrationWait,
			costv1alpha1.UpgradeStageRecoveryRequired)
		waitCMSCCondition(costv1alpha1.ConditionDegraded, string(metav1.ConditionTrue), cmscMigrationWait, "UpgradeFailed")
		Expect(getCMSC().Status.Phase).To(Equal(costv1alpha1.PhaseDegraded))
		By("verifying koku-api is held at zero replicas with the failed target retained")
		Eventually(func(g Gomega) {
			g.Expect(deploymentReplicas(depName)).To(BeZero(), "no revision may run against an unknown schema")
			g.Expect(deploymentContainerImage(depName, "koku-api")).To(ContainSubstring(downgradeTag),
				"failed target images are retained on the stopped Deployment")
		}, cmscMigrationWait, 15*time.Second).Should(Succeed())

		By("recovering explicitly: ResumePrevious serves the recorded source revision")
		requestUpgradeRecovery(costv1alpha1.RecoveryResumePrevious, nil)
		waitCMSCUpgradeStage(costv1alpha1.UpgradeStageRolledBack, cmscMigrationWait)
		waitCMSCCondition(costv1alpha1.ConditionAvailable, string(metav1.ConditionTrue), cmscMigrationWait)
		waitCMSCCondition(costv1alpha1.ConditionUpgradeFailed, string(metav1.ConditionTrue), cmscMigrationWait, "UpgradeFailed")
		Eventually(func(g Gomega) {
			g.Expect(deploymentContainerImage(depName, "koku-api")).To(Equal(originalImage))
			g.Expect(deploymentReplicas(depName)).To(BeNumerically(">", 0))
		}, cmscMigrationWait, 15*time.Second).Should(Succeed())

		By("clearing the RolledBack hold: restore the source tag and submit a bound Retry")
		requestUpgradeRecovery(costv1alpha1.RecoveryRetry, func(c *costv1alpha1.CostManagementServiceConfig) {
			c.Spec.CostManagement.API.Image.Tag = originalTag
		})
		waitForCMSCReadyAndNoUpgradeOperation(cmscMigrationWait + cmscMigrationDeadline)
		waitCMSCCondition(costv1alpha1.ConditionSchemaUpToDate, string(metav1.ConditionTrue), cmscMigrationWait)
		waitCMSCCondition(costv1alpha1.ConditionUpgradeFailed, string(metav1.ConditionFalse), cmscMigrationWait)
		waitCMSCCondition(costv1alpha1.ConditionRecoveryRequired, string(metav1.ConditionFalse), cmscMigrationWait)
		Expect(deploymentContainerImage(depName, "koku-api")).To(Equal(originalImage))
	})

	// OP-E2E-006 — RBAC migrate Job sequencing.
	It("OP-E2E-006: RBAC migration before RBAC API rollout", func() {
		upgradeTag := os.Getenv("E2E_RBAC_UPGRADE_TAG")
		if upgradeTag == "" {
			Skip("set E2E_RBAC_UPGRADE_TAG to a newer lab image tag to run RBAC upgrade sequencing")
		}

		cfg := getCMSC()
		currentTag := cfg.Spec.RBAC.Image.Tag
		if currentTag == upgradeTag {
			Skip("E2E_RBAC_UPGRADE_TAG must differ from current CMSC tag")
		}
		repo := cfg.Spec.RBAC.Image.Repository
		depName := cmscName + "-rbac-api"
		if !deploymentExists(depName) {
			Skip("rbac-api Deployment not found")
		}
		oldImage := deploymentContainerImage(depName, "rbac-api")

		defer restoreRBACImageTag(repo, currentTag)

		By("patching CMSC RBAC image tag")
		patchCMSCImageRBAC(repo, upgradeTag)

		waitMigrationJobStarted(rbacMigrationJobName(), rbacMigrationJobImageTag(upgradeTag))
		assertRolloutBlockedDuringMigration(rbacMigrationJobName(), rbacMigrationJobImageTag(upgradeTag), depName, "rbac-api", oldImage)

		Eventually(migrationJobCompleteForTag, cmscMigrationWait, 15*time.Second).
			WithArguments(rbacMigrationJobName(), rbacMigrationJobImageTag(upgradeTag)).Should(BeTrue())

		Eventually(func(g Gomega) {
			g.Expect(deploymentContainerImage(depName, "rbac-api")).To(ContainSubstring(upgradeTag))
		}, cmscMigrationWait, 15*time.Second).Should(Succeed())
	})
})

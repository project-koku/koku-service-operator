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
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

var _ = Describe("CMSC drift correction", Label("cmsc", "drift"), func() {
	BeforeEach(func() {
		ensureCMSCNotPaused()
	})

	// OP-E2E-003 — the operator's server-side apply reverts manual Deployment edits.
	//
	// Drift correction is event-driven: the controller owns the Deployment, so
	// the edit triggers a reconcile and is reverted in well under a second on an
	// idle stack (measured ~0.5-1.0s). The periodic requeueDrift (5m) is only the
	// backstop, and cmscDriftWait is the upper bound for the revert.
	//
	// Because the revert can win the race against any follow-up API read, the
	// spec never re-reads the Deployment to confirm the manual edit. It proves
	// the edit landed from the Update response (spec + metadata.generation), and
	// proves the operator (not the edit failing to stick) reverted it by checking
	// that metadata.generation advanced again past the post-edit generation.
	It("OP-E2E-003: reverts manual Deployment scale", func() {
		depName := kokuAPIDeploymentName()
		if !deploymentExists(depName) {
			Skip("koku-api Deployment not found in namespace")
		}

		cmsc := getCMSC()
		desired := desiredAPIReplicas(cmsc)
		driftReplicas := desired + 2

		By("recording desired replica count from CMSC spec")
		before := getDeployment(depName)
		Expect(deploymentReplicasOf(before)).To(Equal(desired), "stack should match CMSC before drift test")

		By("manually scaling Deployment away from desired state")
		scaled := scaleDeployment(depName, driftReplicas)
		Expect(deploymentReplicasOf(scaled)).To(Equal(driftReplicas), "Update response must carry the drifted replica count")
		Expect(scaled.Generation).To(BeNumerically(">", before.Generation), "manual edit must bump metadata.generation")

		By("waiting for the operator to revert the manual edit (event-driven; requeueDrift is the backstop)")
		Eventually(func(g Gomega) {
			dep := getDeployment(depName)
			g.Expect(deploymentReplicasOf(dep)).To(Equal(desired))
			g.Expect(dep.Generation).To(BeNumerically(">", scaled.Generation),
				"operator must rewrite the spec after the manual edit")
		}, cmscDriftWait, 2*time.Second).Should(Succeed())

		waitCMSCCondition(costv1alpha1.ConditionAvailable, string(metav1.ConditionTrue), cmscMigrationWait)
	})
})

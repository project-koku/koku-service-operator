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
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/resources"
	"github.com/project-koku/koku-service-operator/test/utils"
)

const (
	cmscPauseAnnotation = "costmanagementserviceconfigs.service.costmanagement.openshift.io/pause"
	cmscPauseValue      = "true"

	// requeueDrift in the reconciler is 5 minutes; add buffer for CI/lab jitter.
	cmscDriftWait         = 6 * time.Minute
	cmscMigrationWait     = 10 * time.Minute
	cmscMigrationDeadline = 10 * time.Minute // matches resources.MigrationDeadlineSeconds
	cmscDependencyWait    = 3 * time.Minute
	cmscPauseSettleWait   = 2 * time.Minute
	// A planned upgrade operation is persisted on the first reconcile after a
	// spec edit; observing none for this long proves a dependency-only change.
	cmscPlanSettleWait = 45 * time.Second

	// Hostname with no endpoints — validation TCP probe fails quickly (BYOI path).
	cmscUnreachableHost = "cmsc-e2e-dep-unreachable.invalid"
)

var (
	cmscNamespace string
	cmscName      string
	cmscK8s       client.Client
	cmscCtx       context.Context
)

func cmscKubectl(args ...string) (string, error) {
	bin := os.Getenv("KUBECTL")
	if bin == "" {
		bin = "kubectl"
	}
	cmd := exec.Command(bin, args...)
	return utils.Run(cmd)
}

func initCMSCTestEnv() {
	cmscCtx = context.Background()
	cmscNamespace = os.Getenv("NAMESPACE")
	if cmscNamespace == "" {
		cmscNamespace = "cost-onprem"
	}
	cmscName = os.Getenv("CMSC_NAME")
	if cmscName == "" {
		cmscName = os.Getenv("CR_NAME")
	}
	if cmscName == "" {
		cmscName = "cost-onprem"
	}

	Expect(costv1alpha1.AddToScheme(scheme.Scheme)).To(Succeed())
	Expect(batchv1.AddToScheme(scheme.Scheme)).To(Succeed())
	cfg, err := clientcmdOrInClusterConfig()
	Expect(err).NotTo(HaveOccurred(), "load kubeconfig for cluster e2e")

	cmscK8s, err = client.New(cfg, client.Options{Scheme: scheme.Scheme})
	Expect(err).NotTo(HaveOccurred())

	By("verifying CMSC CRD is installed")
	_, err = cmscKubectl("get", "crd", "costmanagementserviceconfigs.service.costmanagement.openshift.io")
	Expect(err).NotTo(HaveOccurred(), "CMSC CRD must exist (install operator first)")
}

func kokuAPIDeploymentName() string {
	return cmscName + "-koku-api"
}

func kokuMigrationJobName() string {
	return cmscName + "-koku-migrate"
}

// updateCMSC applies mut to a fresh copy and updates it, retrying on conflict:
// the operator patches status continuously, so a read-modify-write can race it.
func updateCMSC(mut func(*costv1alpha1.CostManagementServiceConfig)) {
	err := retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		cfg := getCMSC()
		mut(cfg)
		return cmscK8s.Update(cmscCtx, cfg)
	})
	Expect(err).NotTo(HaveOccurred(), "update CMSC %s/%s", cmscNamespace, cmscName)
}

func waitCMSCCondition(condType, status string, timeout time.Duration, allowedReasons ...string) {
	Eventually(func(g Gomega) {
		cond := findCMSCCondition(getCMSC(), condType)
		g.Expect(cond).NotTo(BeNil(), "condition %s should exist", condType)
		g.Expect(string(cond.Status)).To(Equal(status), "condition %s status", condType)
		if len(allowedReasons) > 0 {
			g.Expect(allowedReasons).To(ContainElement(cond.Reason),
				"condition %s reason (got %q)", condType, cond.Reason)
		}
	}, timeout, 10*time.Second).Should(Succeed())
}

func injectExternalDatabaseUnreachable() func() {
	cfg := getCMSC()
	saved := cfg.Spec.Database
	port := saved.Port
	if port == 0 {
		port = 5432
	}
	secretName := saved.SecretName
	if secretName == "" {
		secretName = cmscName + "-db-credentials"
	}
	updateCMSC(func(c *costv1alpha1.CostManagementServiceConfig) {
		c.Spec.Database.Host = cmscUnreachableHost
		c.Spec.Database.Port = port
		c.Spec.Database.SecretName = secretName
	})
	return func() {
		updateCMSC(func(c *costv1alpha1.CostManagementServiceConfig) {
			c.Spec.Database = saved
		})
	}
}

func ensureCacheCredentialsSecret(name string) bool {
	secret := &corev1.Secret{}
	err := cmscK8s.Get(cmscCtx, types.NamespacedName{Namespace: cmscNamespace, Name: name}, secret)
	if err == nil {
		return false
	}
	secret = &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cmscNamespace,
		},
		StringData: map[string]string{
			"redis-password": "e2e-placeholder",
		},
	}
	Expect(cmscK8s.Create(cmscCtx, secret)).To(Succeed())
	return true
}

func injectExternalCacheUnreachable() func() {
	cfg := getCMSC()
	saved := cfg.Spec.Cache
	port := saved.Port
	if port == 0 {
		port = 6379
	}
	secretName := saved.Auth.SecretName
	createdSecret := false
	if secretName == "" {
		secretName = cmscName + "-cache-credentials"
		createdSecret = ensureCacheCredentialsSecret(secretName)
	}
	updateCMSC(func(c *costv1alpha1.CostManagementServiceConfig) {
		c.Spec.Cache.Host = cmscUnreachableHost
		c.Spec.Cache.Port = port
		c.Spec.Cache.Auth.SecretName = secretName
	})
	return func() {
		updateCMSC(func(c *costv1alpha1.CostManagementServiceConfig) {
			c.Spec.Cache = saved
		})
		if createdSecret {
			Expect(client.IgnoreNotFound(cmscK8s.Delete(cmscCtx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: secretName, Namespace: cmscNamespace},
			}))).To(Succeed())
		}
	}
}

func getCMSC() *costv1alpha1.CostManagementServiceConfig {
	cfg := &costv1alpha1.CostManagementServiceConfig{}
	err := cmscK8s.Get(cmscCtx, types.NamespacedName{Namespace: cmscNamespace, Name: cmscName}, cfg)
	Expect(err).NotTo(HaveOccurred(), "get CMSC %s/%s", cmscNamespace, cmscName)
	return cfg
}

func findCMSCCondition(cfg *costv1alpha1.CostManagementServiceConfig, condType string) *metav1.Condition {
	return apimeta.FindStatusCondition(cfg.Status.Conditions, condType)
}

// waitCMSCHealthyGate is the day-one / end-of-run gate. A paused CR counts as
// settled for AfterEach (markPaused leaves Phase and Available untouched, and the
// Ordered pause container relies on that), so the gate is where a leftover pause is
// caught: the annotation must be absent (failing fast, since nothing here removes
// it) and the controller must no longer report Paused=True.
func waitCMSCHealthyGate() {
	By("checking the CMSC is not paused")
	Expect(cmscPaused(getCMSC())).To(BeFalse(),
		"CMSC carries the pause annotation %s; remove it before the suite can start or end", cmscPauseAnnotation)
	waitCMSCNotPaused(cmscMigrationWait)
	By("waiting for day-one CMSC gate (SchemaUpToDate=True, Available=True)")
	waitCMSCCondition(costv1alpha1.ConditionSchemaUpToDate, string(metav1.ConditionTrue), cmscMigrationWait)
	waitCMSCCondition(costv1alpha1.ConditionAvailable, string(metav1.ConditionTrue), cmscMigrationWait)
	// Start only from a clean, reconciled stack. A leftover RecoveryRequired or
	// RolledBack hold from an earlier run must be cleared deliberately, not
	// recorded as the baseline every later spec self-heals back to.
	waitForCMSCReadyAndNoUpgradeOperation(cmscMigrationWait)
}

// cmscSettledReason reports whether the CR is in the terminal state every spec
// must start from and leave behind: the controller has observed the current spec
// (status.observedGeneration == metadata.generation), Available=True, Phase=Ready
// and no Upgrade.Operation. The generation check comes first because a spec edit
// bumps metadata.generation immediately while status keeps the previous
// Ready/Available/no-operation until the controller reconciles, so without it a
// stale status would look settled before the edit's migration is even planned.
// A completed RolledBack hold serves traffic (Available=True) but is Phase=Degraded
// and keeps its Operation, so it is deliberately not settled.
// When it is not settled, the second value says why.
func cmscSettledReason(cfg *costv1alpha1.CostManagementServiceConfig) (bool, string) {
	if cfg.Status.ObservedGeneration != cfg.Generation {
		return false, fmt.Sprintf("status observedGeneration %d, want generation %d", cfg.Status.ObservedGeneration, cfg.Generation)
	}
	if op := cfg.Status.Upgrade.Operation; op != nil {
		return false, fmt.Sprintf("upgrade operation %s still present in stage %s", op.ID, op.Stage)
	}
	if cfg.Status.Phase != costv1alpha1.PhaseReady {
		return false, fmt.Sprintf("phase is %q, want Ready", cfg.Status.Phase)
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionAvailable) {
		return false, "Available is not True"
	}
	return true, ""
}

// waitForCMSCReadyAndNoUpgradeOperation waits for Available=True, Phase=Ready and
// no Upgrade.Operation. Use it after restoring a degrading injection that must
// not need explicit recovery (dependency outages, completed upgrades).
func waitForCMSCReadyAndNoUpgradeOperation(timeout time.Duration) {
	By("waiting for CMSC to be Ready (Available=True, Phase=Ready) with no upgrade operation")
	Eventually(func(g Gomega) {
		ok, why := cmscSettledReason(getCMSC())
		g.Expect(ok).To(BeTrue(), "CMSC not settled: %s", why)
	}, timeout, 10*time.Second).Should(Succeed())
}

// assertNoUpgradeOperationPlanned asserts that an unreachable dependency does not
// plan a migration upgrade and leaves koku-api serving at its prior replica count.
// An unreachable database endpoint is held by the planner's reachability gate
// (databaseEndpointHeld in internal/controller/upgrade_lifecycle.go); the cache
// endpoint is runtime-only for the migration identity.
func assertNoUpgradeOperationPlanned(duration time.Duration, wantAPIReplicas int32) {
	By("verifying the dependency failure planned no upgrade operation and koku-api was not quiesced")
	Consistently(func(g Gomega) {
		cfg := getCMSC()
		g.Expect(cfg.Status.Upgrade.Operation).To(BeNil(),
			"a dependency-only change must not plan an upgrade operation")
		schema := findCMSCCondition(cfg, costv1alpha1.ConditionSchemaUpToDate)
		if schema != nil {
			g.Expect(schema.Reason).NotTo(Equal("MigrationPending"))
		}
		g.Expect(deploymentReplicas(kokuAPIDeploymentName())).To(Equal(wantAPIReplicas),
			"koku-api must stay at its serving replica count")
	}, duration, 5*time.Second).Should(Succeed())
}

// waitCMSCUpgradeStage waits for Upgrade.Operation to reach stage and returns it.
func waitCMSCUpgradeStage(stage string, timeout time.Duration) *costv1alpha1.UpgradeOperation {
	var op *costv1alpha1.UpgradeOperation
	Eventually(func(g Gomega) {
		cur := getCMSC().Status.Upgrade.Operation
		g.Expect(cur).NotTo(BeNil(), "an upgrade operation should exist")
		g.Expect(cur.Stage).To(Equal(stage), "upgrade operation stage")
		op = cur.DeepCopy()
	}, timeout, 10*time.Second).Should(Succeed())
	return op
}

// requestUpgradeRecovery submits a recovery request bound to the live
// Upgrade.Operation (the only supported way out of RecoveryRequired/RolledBack).
// mutate may adjust the requested spec in the same write, e.g. restore an image
// tag before a Retry. Each call uses a fresh request ID so it is never mistaken
// for an already-consumed request.
func requestUpgradeRecovery(action string, mutate func(*costv1alpha1.CostManagementServiceConfig)) {
	requestID := fmt.Sprintf("e2e-%s-%d", action, time.Now().UnixNano())
	updateCMSC(func(c *costv1alpha1.CostManagementServiceConfig) {
		op := c.Status.Upgrade.Operation
		Expect(op).NotTo(BeNil(), "recovery needs an upgrade operation to bind to")
		if mutate != nil {
			mutate(c)
		}
		c.Spec.Upgrade.Recovery = &costv1alpha1.UpgradeRecoveryRequest{
			OperationID: op.ID, RequestID: requestID, Action: action,
		}
	})
}

// upgradeRecoveryPending reports a request the operator has not accepted yet.
func upgradeRecoveryPending(cfg *costv1alpha1.CostManagementServiceConfig) bool {
	op, req := cfg.Status.Upgrade.Operation, cfg.Spec.Upgrade.Recovery
	return op != nil && req != nil && req.OperationID == op.ID && req.RequestID != "" && req.RequestID != op.RecoveryRequestID
}

func upgradeHoldStage(stage string) bool {
	return stage == costv1alpha1.UpgradeStageRecoveryRequired || stage == costv1alpha1.UpgradeStageRolledBack
}

// waitCMSCReadyOrRecoveryAndRecover waits for the settled state (Available=True,
// Phase=Ready, no Upgrade.Operation). If the operation parks in a hold stage
// (UpgradeFailed -> RecoveryRequired, or a completed RolledBack hold) it submits
// an explicit bound Retry of the CURRENTLY REQUESTED spec, so the caller must
// have restored the intended spec first. An image-only Retry (no schema mutation
// recorded, unchanged migration identities, matching completed receipts) goes
// straight to RollingOut with no drain and no Job. Any other Retry drains the
// applications, then removes failed migration Jobs and re-runs only failed or
// changed ones (completed, matching receipts are kept).
func waitCMSCReadyOrRecoveryAndRecover(timeout time.Duration) {
	if ok, why := tryCMSCReadyOrRecoveryAndRecover(timeout); !ok {
		Fail(fmt.Sprintf("CMSC did not return to Ready within %s: %s", timeout, why))
	}
}

// tryCMSCReadyOrRecoveryAndRecover is waitCMSCReadyOrRecoveryAndRecover returning
// the outcome instead of failing, so the suite hooks can trip the circuit breaker
// and abort with a clear message. On timeout it returns false and the last reason
// the CR was not settled.
func tryCMSCReadyOrRecoveryAndRecover(timeout time.Duration) (bool, string) {
	By("waiting for CMSC Ready, recovering explicitly if an upgrade is held")
	deadline := time.Now().Add(timeout)
	lastWhy := ""
	for time.Now().Before(deadline) {
		cfg := getCMSC()
		ok, why := cmscSettledReason(cfg)
		if ok {
			return true, ""
		}
		lastWhy = why
		if op := cfg.Status.Upgrade.Operation; op != nil && upgradeHoldStage(op.Stage) && !upgradeRecoveryPending(cfg) {
			By(fmt.Sprintf("operation %s is held in %s — submitting explicit Retry", op.ID, op.Stage))
			requestUpgradeRecovery(costv1alpha1.RecoveryRetry, nil)
		}
		time.Sleep(10 * time.Second)
	}
	return false, lastWhy
}

// cmscBaselineSpec is the reconciled spec the suite starts from. Specs mutate and
// restore it; recoverCMSCToReady uses it to self-heal after a failed spec.
var cmscBaselineSpec *costv1alpha1.CostManagementServiceConfigSpec

func recordCMSCBaseline() {
	cmscBaselineSpec = getCMSC().Spec.DeepCopy()
}

// recoverCMSCToReady returns the stack to the settled state after a spec: it
// puts the baseline spec back (keeping the live recovery request so a consumed
// one is not replayed), then recovers an upgrade hold if one remains. It does not
// touch the pause annotation. It restores nothing when the spec is unchanged and
// returns at once when the stack is already settled. It reports (false, why) when
// the stack did not settle within timeout instead of failing, so the caller can
// trip the circuit breaker (cmscStackBroken).
func recoverCMSCToReady(timeout time.Duration) (bool, string) {
	if cmscBaselineSpec == nil {
		return true, ""
	}
	if cfg := getCMSC(); !apiequality.Semantic.DeepEqual(specWithoutRecovery(&cfg.Spec), specWithoutRecovery(cmscBaselineSpec)) {
		By("restoring the baseline CMSC spec")
		updateCMSC(func(c *costv1alpha1.CostManagementServiceConfig) {
			recovery := c.Spec.Upgrade.Recovery
			c.Spec = *cmscBaselineSpec.DeepCopy()
			c.Spec.Upgrade.Recovery = recovery
		})
	}
	return tryCMSCReadyOrRecoveryAndRecover(timeout)
}

func specWithoutRecovery(spec *costv1alpha1.CostManagementServiceConfigSpec) costv1alpha1.CostManagementServiceConfigSpec {
	cp := *spec.DeepCopy()
	cp.Upgrade.Recovery = nil
	return cp
}

func waitCMSCBlockingDependencyFailure(timeout time.Duration) {
	waitCMSCCondition(costv1alpha1.ConditionAvailable, string(metav1.ConditionFalse), timeout, "DependencyNotReady")
	waitCMSCCondition(costv1alpha1.ConditionDegraded, string(metav1.ConditionTrue), timeout, "DependencyUnreachable")
}

func waitCMSCHealthyAfterDependencyRestore(timeout time.Duration) {
	waitCMSCCondition(costv1alpha1.ConditionAvailable, string(metav1.ConditionTrue), timeout)
	waitCMSCCondition(costv1alpha1.ConditionDegraded, string(metav1.ConditionFalse), timeout)
	waitForCMSCReadyAndNoUpgradeOperation(timeout)
}

// cmscPaused reports whether the pause annotation is set on cfg.
func cmscPaused(cfg *costv1alpha1.CostManagementServiceConfig) bool {
	_, ok := cfg.Annotations[cmscPauseAnnotation]
	return ok
}

// removeCMSCPauseAnnotation removes the pause annotation without waiting for the
// controller. It retries on conflict (the operator writes the CR constantly, and
// a lost write would leave the CR paused) and does nothing when the annotation is
// already absent. Failed-spec and suite cleanup use it so a run cannot end paused;
// it is deliberately NOT part of recoverCMSCToReady, because the Ordered pause
// container needs the annotation to survive between OP-E2E-001 and 002.
func removeCMSCPauseAnnotation() {
	if !cmscPaused(getCMSC()) {
		return
	}
	By("removing the leftover pause annotation")
	updateCMSC(func(c *costv1alpha1.CostManagementServiceConfig) {
		delete(c.Annotations, cmscPauseAnnotation)
	})
}

// waitCMSCNotPaused waits until the controller no longer reports Paused=True. The
// condition may be absent (the CR was never observed paused) or False/Resumed.
func waitCMSCNotPaused(timeout time.Duration) {
	Eventually(func(g Gomega) {
		cond := findCMSCCondition(getCMSC(), costv1alpha1.ConditionPaused)
		if cond == nil {
			return
		}
		g.Expect(string(cond.Status)).To(Equal(string(metav1.ConditionFalse)), "Paused condition status (reason %q)", cond.Reason)
		g.Expect(cond.Reason).To(Equal("Resumed"), "Paused condition reason")
	}, timeout, 5*time.Second).Should(Succeed())
}

func ensureCMSCNotPaused() {
	if !cmscPaused(getCMSC()) {
		return
	}
	removeCMSCPauseAnnotation()
	waitCMSCNotPaused(cmscDriftWait)
}

func setCMSCPaused(paused bool) {
	updateCMSC(func(c *costv1alpha1.CostManagementServiceConfig) {
		if paused {
			if c.Annotations == nil {
				c.Annotations = map[string]string{}
			}
			c.Annotations[cmscPauseAnnotation] = cmscPauseValue
		} else {
			delete(c.Annotations, cmscPauseAnnotation)
		}
	})
}

func getDeployment(name string) *appsv1.Deployment {
	dep := &appsv1.Deployment{}
	err := cmscK8s.Get(cmscCtx, types.NamespacedName{Namespace: cmscNamespace, Name: name}, dep)
	Expect(err).NotTo(HaveOccurred(), "get Deployment %s", name)
	return dep
}

func deploymentExists(name string) bool {
	dep := &appsv1.Deployment{}
	err := cmscK8s.Get(cmscCtx, types.NamespacedName{Namespace: cmscNamespace, Name: name}, dep)
	return err == nil
}

func deploymentReplicas(name string) int32 {
	return deploymentReplicasOf(getDeployment(name))
}

// deploymentReplicasOf returns spec.replicas of dep, defaulting to 1 like the API server.
func deploymentReplicasOf(dep *appsv1.Deployment) int32 {
	if dep.Spec.Replicas == nil {
		return 1
	}
	return *dep.Spec.Replicas
}

// scaleDeployment sets spec.replicas and returns the Deployment exactly as the
// API server stored it (the Update response). Callers assert the edit landed
// from that response — its spec and metadata.generation — rather than
// re-reading from the API, because a running operator may already have
// reverted the edit by the time a second read happens. The Get+Update is
// retried on conflict: Deployment status writes during a rollout bump the
// resourceVersion between the two calls.
func scaleDeployment(name string, replicas int32) *appsv1.Deployment {
	var updated *appsv1.Deployment
	Expect(retry.RetryOnConflict(retry.DefaultRetry, func() error {
		dep := getDeployment(name)
		dep.Spec.Replicas = &replicas
		if err := cmscK8s.Update(cmscCtx, dep); err != nil {
			return err
		}
		updated = dep
		return nil
	})).To(Succeed(), "scale Deployment %s to %d", name, replicas)
	return updated
}

func deploymentContainerImage(name, container string) string {
	dep := getDeployment(name)
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name == container {
			return c.Image
		}
	}
	if len(dep.Spec.Template.Spec.Containers) > 0 {
		return dep.Spec.Template.Spec.Containers[0].Image
	}
	return ""
}

func getMigrationJob(jobName string) (*batchv1.Job, error) {
	job := &batchv1.Job{}
	err := cmscK8s.Get(cmscCtx, types.NamespacedName{Namespace: cmscNamespace, Name: jobName}, job)
	return job, err
}

func migrationJobHasImageTag(job *batchv1.Job, wantTag string) bool {
	if job == nil {
		return false
	}
	return job.Annotations[resources.MigrationImageTagAnnotation] == wantTag
}

func migrationJobActiveForTag(jobName, wantTag string) bool {
	job, err := getMigrationJob(jobName)
	if err != nil || !migrationJobHasImageTag(job, wantTag) {
		return false
	}
	return job.Status.Active > 0
}

func migrationJobCompleteForTag(jobName, wantTag string) bool {
	job, err := getMigrationJob(jobName)
	if err != nil || !migrationJobHasImageTag(job, wantTag) {
		return false
	}
	return job.Status.Succeeded > 0
}

func migrationJobFailedForTag(jobName, wantTag string) bool {
	job, err := getMigrationJob(jobName)
	if err != nil || !migrationJobHasImageTag(job, wantTag) {
		return false
	}
	return job.Status.Failed > 0
}

func migrationJobTerminalForTag(jobName, wantTag string) bool {
	return migrationJobCompleteForTag(jobName, wantTag) || migrationJobFailedForTag(jobName, wantTag)
}

// waitMigrationJobStarted waits for the operator to recreate the stable-name migration
// Job for wantTag and observe it running. A prior succeeded Job for an older tag does
// not satisfy this helper. Since COST-7693 the Job only starts after the operator has
// quiesced the application Deployments and their Pods have drained, so the budget is
// the migration wait, not the dependency wait.
func waitMigrationJobStarted(jobName, wantTag string) {
	Eventually(func(g Gomega) {
		job, err := getMigrationJob(jobName)
		g.Expect(err).NotTo(HaveOccurred(), "migration Job %s should exist", jobName)
		g.Expect(job.Annotations[resources.MigrationImageTagAnnotation]).To(Equal(wantTag),
			"migration Job %s should be recreated for image tag %s", jobName, wantTag)
		g.Expect(job.Status.Active).To(BeNumerically(">", 0),
			"replacement migration Job %s should be running", jobName)
	}, cmscMigrationWait, 10*time.Second).Should(Succeed())
}

// assertRolloutBlockedDuringMigration waits for the tag-scoped migration Job to finish
// while asserting the Deployment image stays on wantImage whenever that Job is active.
func assertRolloutBlockedDuringMigration(jobName, wantTag, depName, container, wantImage string) {
	By("verifying Deployment does not roll while migration Job is active")
	Eventually(func(g Gomega) {
		if migrationJobActiveForTag(jobName, wantTag) {
			g.Expect(deploymentContainerImage(depName, container)).To(Equal(wantImage),
				"Deployment must not roll while migration Job %s is running", jobName)
			cond := findCMSCCondition(getCMSC(), costv1alpha1.ConditionSchemaUpToDate)
			g.Expect(cond).NotTo(BeNil())
			g.Expect(cond.Status).To(Equal(metav1.ConditionFalse))
			g.Expect(cond.Reason).To(Equal("MigrationRunning"))
		}
		g.Expect(migrationJobTerminalForTag(jobName, wantTag)).To(BeTrue(),
			"migration Job %s should reach a terminal state for image tag %s", jobName, wantTag)
	}, cmscMigrationWait+cmscMigrationDeadline, 2*time.Second).Should(Succeed())
}

// restoreKokuImageTag puts the Koku image back and waits for the settled state,
// recovering an upgrade that a spec left held (COST-7693) with an explicit Retry.
func restoreKokuImageTag(repo, tag string) {
	patchCMSCImageKoku(repo, tag)
	waitCMSCReadyOrRecoveryAndRecover(cmscMigrationWait + cmscMigrationDeadline)
	waitCMSCCondition(costv1alpha1.ConditionSchemaUpToDate, string(metav1.ConditionTrue), cmscMigrationWait)
}

func patchCMSCImageKoku(repository, tag string) {
	patch := fmt.Sprintf(
		`{"spec":{"costManagement":{"api":{"image":{"repository":%q,"tag":%q}}}}}`,
		repository, tag,
	)
	patchCMSCJSON(patch)
}

func patchCMSCJSON(patch string) {
	_, err := cmscKubectl(
		"patch", "cmsc", cmscName,
		"-n", cmscNamespace,
		"--type", "merge",
		"-p", patch,
	)
	Expect(err).NotTo(HaveOccurred(), "patch CMSC: %s", patch)
}

// logCMSCSnapshot prints the CMSC phase, conditions and upgrade operation once,
// without waiting or asserting. The broken-stack path uses it so AfterSuite never
// blocks on a stack that already failed to recover.
func logCMSCSnapshot() {
	cfg := &costv1alpha1.CostManagementServiceConfig{}
	if err := cmscK8s.Get(cmscCtx, types.NamespacedName{Namespace: cmscNamespace, Name: cmscName}, cfg); err != nil {
		_, _ = fmt.Fprintf(GinkgoWriter, "CMSC snapshot unavailable: %v\n", err)
		return
	}
	_, _ = fmt.Fprintf(GinkgoWriter, "=== CMSC snapshot (no wait): phase=%q generation=%d observedGeneration=%d paused-annotation=%v ===\n",
		cfg.Status.Phase, cfg.Generation, cfg.Status.ObservedGeneration, cmscPaused(cfg))
	if op := cfg.Status.Upgrade.Operation; op != nil {
		_, _ = fmt.Fprintf(GinkgoWriter, "upgrade operation %s stage=%s schemaMutationPossible=%v failure=%q\n",
			op.ID, op.Stage, op.SchemaMutationPossible, op.Failure)
	}
	for _, c := range cfg.Status.Conditions {
		_, _ = fmt.Fprintf(GinkgoWriter, "condition %s=%s reason=%s message=%q\n", c.Type, c.Status, c.Reason, c.Message)
	}
}

func collectCMSCForensics() {
	_, _ = fmt.Fprintln(GinkgoWriter, "=== CMSC e2e forensics ===")

	if out, err := cmscKubectl("get", "cmsc", cmscName, "-n", cmscNamespace, "-o", "yaml"); err == nil {
		_, _ = fmt.Fprintf(GinkgoWriter, "--- CMSC status ---\n%s\n", out)
	} else {
		_, _ = fmt.Fprintf(GinkgoWriter, "CMSC fetch failed: %v\n", err)
	}

	if out, err := cmscKubectl(
		"get", "events", "-n", cmscNamespace,
		"--field-selector", fmt.Sprintf("involvedObject.name=%s", cmscName),
		"--sort-by=.lastTimestamp",
	); err == nil {
		_, _ = fmt.Fprintf(GinkgoWriter, "--- CMSC events ---\n%s\n", out)
	}

	if out, err := collectOperatorLogs(); err == nil {
		_, _ = fmt.Fprintf(GinkgoWriter, "--- operator logs (tail 200) ---\n%s\n", out)
	} else {
		_, _ = fmt.Fprintf(GinkgoWriter, "operator logs failed: %v\n", err)
	}
}

func collectOperatorLogs() (string, error) {
	for _, name := range []string{
		"koku-service-operator-controller-manager", // OLM CSV deployment name
		"koku-service-operator",                    // deploy-incluster.sh
	} {
		if out, err := cmscKubectl("logs", "deploy/"+name, "-n", cmscNamespace, "--tail=200"); err == nil {
			return out, nil
		}
	}
	return cmscKubectl(
		"logs", "-l", "control-plane=controller-manager",
		"-n", cmscNamespace, "--tail=200",
	)
}

// desiredAPIReplicas returns the effective koku-api replica count: the explicit
// spec value when set (including 0), otherwise the profile default.
func desiredAPIReplicas(cfg *costv1alpha1.CostManagementServiceConfig) int32 {
	return resources.ProfileReplicas(cfg, resources.WorkloadKokuAPI, cfg.Spec.CostManagement.API.Replicas)
}

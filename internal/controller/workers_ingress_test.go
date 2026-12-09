package controller

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/resources"
)

func TestReconcileWorkers_IngressNotReady(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	r := &CostManagementServiceConfigReconciler{
		Client:   fakeClientWithApplySupport(scheme),
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}
	result, err := r.reconcileWorkers(context.Background(), cfg)
	if err != nil {
		t.Fatalf("reconcileWorkers: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected requeue while Ingress Deployment is not ready")
	}
	mustExist(t, r.Client, testNamespace, resources.NameIngress(cfg), &appsv1.Deployment{})
	cond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionIngressReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "WaitingForIngress" {
		t.Fatalf("expected IngressReady=False WaitingForIngress, got %+v", cond)
	}
	// The wait goes through notReadyWait: Available drops with the
	// Ingress-specific reason instead of a stale AllComponentsReady (COST-8570).
	avail := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if avail == nil || avail.Status != metav1.ConditionFalse || avail.Reason != reasonWaitingForIngress {
		t.Fatalf("expected Available=False %s, got %+v", reasonWaitingForIngress, avail)
	}
}

func TestReconcileWorkers_IngressReady(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}
	if _, err := r.reconcileWorkers(context.Background(), cfg); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	markDeploymentReady(t, c, testNamespace, resources.NameIngress(cfg))
	result, err := r.reconcileWorkers(context.Background(), cfg)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if !result.IsZero() {
		t.Fatalf("expected zero result once Ingress is ready, got %+v", result)
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionIngressReady) {
		t.Fatal("expected IngressReady=True")
	}
}

// An Ingress wait older than readinessTimeout must degrade naming the Ingress.
func TestReconcileWorkers_IngressTimeout_Degrades(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	r := &CostManagementServiceConfigReconciler{
		Client:   fakeClientPreservingStatus(scheme),
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	// The Ingress has been waiting for 6 minutes.
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionFalse,
		Reason: reasonWaitingForIngress, Message: msgWaitingForIngress,
		LastTransitionTime: metav1.NewTime(time.Now().Add(-6 * time.Minute)),
	})

	result, err := r.reconcileWorkers(context.Background(), cfg)
	if err != nil {
		t.Fatalf("reconcileWorkers: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected backoff requeue after the readiness timeout")
	}
	deg := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionDegraded)
	if deg == nil || deg.Status != metav1.ConditionTrue || deg.Reason != reasonDeploymentNotReady || deg.Message != "Ingress is not ready" {
		t.Fatalf("expected Degraded=True %s naming the Ingress, got %+v", reasonDeploymentNotReady, deg)
	}
	if cfg.Status.Phase != costv1alpha1.PhaseDegraded {
		t.Fatalf("expected Phase=Degraded, got %q", cfg.Status.Phase)
	}
}

// Cluster-observed misreport: after Ready, the Ingress upload Deployment
// crash-looped while the CR kept Available=True AllComponentsReady. A drift
// pass must flip Available to False with the Ingress-specific reason.
func TestReconcileWorkers_DriftPass_IngressCrash_ClearsAvailable(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileWorkers(context.Background(), cfg); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	markDeploymentReady(t, c, testNamespace, resources.NameIngress(cfg))
	if _, err := r.reconcileWorkers(context.Background(), cfg); err != nil {
		t.Fatalf("ready pass: %v", err)
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionIngressReady) {
		t.Fatal("expected IngressReady=True once the Deployment is ready")
	}
	r.markReady(cfg, costv1alpha1.PhaseProgressing, false)

	markDeploymentNotReady(t, c, testNamespace, resources.NameIngress(cfg))
	result, err := r.reconcileWorkers(context.Background(), cfg)
	if err != nil {
		t.Fatalf("drift pass: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected requeue while the Ingress Deployment is down")
	}
	if !apimeta.IsStatusConditionFalse(cfg.Status.Conditions, costv1alpha1.ConditionIngressReady) {
		t.Fatal("IngressReady must not stay True while the Ingress Deployment is down")
	}
	avail := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if avail == nil || avail.Status != metav1.ConditionFalse || avail.Reason != reasonWaitingForIngress {
		t.Fatalf("expected Available=False %s on the drift pass, got %+v", reasonWaitingForIngress, avail)
	}
}

// An Ingress wait older than readinessTimeout must survive the core-services
// pass that runs before Workers (no clock reset) and degrade naming Ingress.
func TestReconcileWorkers_IngressTimeout_DegradesAcrossCorePass(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	// Core services exist; core is ready, the Ingress is not.
	if _, err := r.reconcileCoreServices(context.Background(), cfg); err != nil {
		t.Fatalf("core first pass: %v", err)
	}
	for _, name := range []string{
		resources.NameRBACAPI(cfg), resources.NameKokuAPI(cfg),
		resources.NameMasu(cfg), resources.NameListener(cfg),
	} {
		markDeploymentReady(t, c, testNamespace, name)
	}
	if _, err := r.reconcileWorkers(context.Background(), cfg); err != nil {
		t.Fatalf("workers first pass: %v", err)
	}

	// The Ingress has been waiting for 6 minutes.
	started := metav1.NewTime(time.Now().Add(-6 * time.Minute).Truncate(time.Second))
	apimeta.RemoveStatusCondition(&cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionFalse,
		Reason: reasonWaitingForIngress, Message: msgWaitingForIngress, LastTransitionTime: started,
	})

	// Next full pass: core first, then Workers.
	if _, err := r.reconcileCoreServices(context.Background(), cfg); err != nil {
		t.Fatalf("core pass: %v", err)
	}
	if _, err := r.reconcileWorkers(context.Background(), cfg); err != nil {
		t.Fatalf("workers pass: %v", err)
	}

	avail := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if avail == nil || avail.Reason != reasonWaitingForIngress || !avail.LastTransitionTime.Equal(&started) {
		t.Fatalf("expected Available=False %s with the original wait clock %s, got %+v", reasonWaitingForIngress, started, avail)
	}
	deg := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionDegraded)
	if deg == nil || deg.Status != metav1.ConditionTrue || deg.Reason != reasonDeploymentNotReady || deg.Message != "Ingress is not ready" {
		t.Fatalf("expected Degraded=True %s naming the Ingress, got %+v", reasonDeploymentNotReady, deg)
	}
}

// Once the Ingress wait has degraded, a later core pass must not clear
// Degraded only for the workers wait to set it again: Degraded's
// LastTransitionTime stays stable while the Ingress is still down.
func TestReconcileWorkers_IngressDegraded_StableAcrossCorePass(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileCoreServices(context.Background(), cfg); err != nil {
		t.Fatalf("core first pass: %v", err)
	}
	for _, name := range []string{
		resources.NameRBACAPI(cfg), resources.NameKokuAPI(cfg),
		resources.NameMasu(cfg), resources.NameListener(cfg),
	} {
		markDeploymentReady(t, c, testNamespace, name)
	}
	if _, err := r.reconcileWorkers(context.Background(), cfg); err != nil {
		t.Fatalf("workers first pass: %v", err)
	}
	apimeta.RemoveStatusCondition(&cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionFalse,
		Reason: reasonWaitingForIngress, Message: msgWaitingForIngress,
		LastTransitionTime: metav1.NewTime(time.Now().Add(-6 * time.Minute)),
	})
	degradedSince := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionDegraded, Status: metav1.ConditionTrue,
		Reason: reasonDeploymentNotReady, Message: "Ingress is not ready", LastTransitionTime: degradedSince,
	})

	if _, err := r.reconcileCoreServices(context.Background(), cfg); err != nil {
		t.Fatalf("core pass: %v", err)
	}
	if _, err := r.reconcileWorkers(context.Background(), cfg); err != nil {
		t.Fatalf("workers pass: %v", err)
	}

	deg := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionDegraded)
	if deg == nil || deg.Status != metav1.ConditionTrue || !deg.LastTransitionTime.Equal(&degradedSince) {
		t.Fatalf("expected Degraded=True with stable LastTransitionTime %s, got %+v", degradedSince, deg)
	}
}

// The core stage keys off this list to leave a later phase's wait alone; the
// Ingress, Envoy gateway and cluster-domain reasons must all be recognized.
func TestHoldingWorkerReadinessWait_EdgeGates(t *testing.T) {
	cfg := minimalCR(testCRName, testNamespace)
	for _, reason := range []string{
		reasonWaitingForIngress, reasonWaitingForGateway, reasonClusterDomainPending,
	} {
		apimeta.RemoveStatusCondition(&cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
		apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
			Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionFalse,
			Reason: reason, Message: "x",
		})
		if !holdingWorkerReadinessWait(cfg) {
			t.Fatalf("expected holdingWorkerReadinessWait to recognize %s", reason)
		}
	}

	apimeta.RemoveStatusCondition(&cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionFalse,
		Reason: reasonWaitingForAPI, Message: "",
	})
	if holdingWorkerReadinessWait(cfg) {
		t.Fatal("a core wait reason must not be held")
	}

	apimeta.RemoveStatusCondition(&cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionTrue,
		Reason: reasonWaitingForIngress, Message: "",
	})
	if holdingWorkerReadinessWait(cfg) {
		t.Fatal("Available=True must not be held")
	}
}

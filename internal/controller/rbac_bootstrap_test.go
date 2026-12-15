package controller

import (
	"context"
	"fmt"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/resources"
)

func bootstrapJob(t *testing.T, c client.Client, cfg *costv1alpha1.CostManagementServiceConfig) (*batchv1.Job, bool) {
	t.Helper()
	job := &batchv1.Job{}
	err := c.Get(context.Background(), types.NamespacedName{Namespace: cfg.Namespace, Name: resources.NameRBACBootstrap(cfg)}, job)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatalf("get bootstrap job: %v", err)
	}
	return job, true
}

func bootstrapClients(job *batchv1.Job) string {
	for _, e := range job.Spec.Template.Spec.Containers[0].Env {
		if e.Name == "RBAC_REPORTING_CLIENTS" {
			return e.Value
		}
	}
	return ""
}

func TestReconcileCoreServices_ReportingClientBootstrapLifecycle(t *testing.T) {
	old := resources.OperatorImage
	resources.OperatorImage = "quay.io/test/koku-service-operator:test"
	t.Cleanup(func() { resources.OperatorImage = old })

	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Spec.RBAC.ReportingClients = []costv1alpha1.ReportingClientSpec{
		{ClientID: "cost-management-operator", OrgID: "100001", AccountNumber: "1111111"},
	}
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{Client: c, Scheme: scheme, Recorder: record.NewFakeRecorder(32)}
	ctx := context.Background()
	reconcile := func(step string) Result {
		t.Helper()
		result, err := r.reconcileCoreServices(ctx, cfg)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		return result
	}

	// The RBAC API is not ready yet: no bootstrap Job.
	reconcile("rbac not ready")
	if _, ok := bootstrapJob(t, c, cfg); ok {
		t.Fatal("bootstrap Job created before the RBAC API was ready")
	}
	markAllDeploymentsReady(t, c, testNamespace)

	// RBAC ready: the Job is created and the pipeline continues to the later
	// phases in the same pass. The Job watch brings the next reconcile.
	laterPhaseRan := false
	result, err := runPhases([]PhaseFn{
		func() (Result, error) { return r.reconcileCoreServices(ctx, cfg) },
		func() (Result, error) { laterPhaseRan = true; return Result{}, nil },
	})
	if err != nil || !result.IsZero() || !laterPhaseRan {
		t.Fatalf("a running bootstrap must not stop the pipeline: result=%+v err=%v laterPhaseRan=%v", result, err, laterPhaseRan)
	}
	job, ok := bootstrapJob(t, c, cfg)
	if !ok || bootstrapClients(job) != "100001 1111111 cost-management-operator" {
		t.Fatalf("bootstrap Job missing or wrong clients: %+v", job)
	}
	if core := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionCoreServicesReady); core == nil || core.Status != metav1.ConditionTrue {
		t.Fatalf("a running bootstrap must not block core readiness: %+v", core)
	}

	// Complete: nothing more to do.
	markJobComplete(t, c, testNamespace, job.Name)
	if result := reconcile("complete"); !result.IsZero() {
		t.Fatalf("expected zero Result after the bootstrap completed, got %+v", result)
	}

	// A new client changes the inputs: the completed Job is replaced.
	cfg.Spec.RBAC.ReportingClients = append(cfg.Spec.RBAC.ReportingClients,
		costv1alpha1.ReportingClientSpec{ClientID: "cluster-b", OrgID: "100002", AccountNumber: "2222222"})
	reconcile("replace stale")
	reconcile("recreate")
	job, ok = bootstrapJob(t, c, cfg)
	if !ok || !strings.Contains(bootstrapClients(job), "100002 2222222 cluster-b") {
		t.Fatalf("bootstrap Job not recreated with the new client: %+v", job)
	}

	// A running Job is never replaced, even when the inputs change again.
	cfg.Spec.RBAC.ReportingClients = cfg.Spec.RBAC.ReportingClients[:1]
	reconcile("running")
	if running, ok := bootstrapJob(t, c, cfg); !ok || running.UID != job.UID {
		t.Fatal("a running bootstrap Job was replaced")
	}
	cfg.Spec.RBAC.ReportingClients = append(cfg.Spec.RBAC.ReportingClients,
		costv1alpha1.ReportingClientSpec{ClientID: "cluster-b", OrgID: "100002", AccountNumber: "2222222"})

	// Failure: RBACReady=False with one Warning event; the pipeline continues.
	drainEvents(r)
	markJobFailed(t, c, testNamespace, job.Name)
	for i := range 2 {
		if result := reconcile("failed"); !result.IsZero() {
			t.Fatalf("pass %d: a failed bootstrap must not requeue or block, got %+v", i, result)
		}
	}
	rbac := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionRBACReady)
	if rbac == nil || rbac.Status != metav1.ConditionFalse || rbac.Reason != reasonReportingClientBootstrapFailed {
		t.Fatalf("expected RBACReady=False/%s, got %+v", reasonReportingClientBootstrapFailed, rbac)
	}
	if warnings := countEvents(drainEvents(r), reasonReportingClientBootstrapFailed); warnings != 1 {
		t.Fatalf("expected one %s event across two passes, got %d", reasonReportingClientBootstrapFailed, warnings)
	}

	// An RBAC outage replaces the condition reason; once RBAC recovers, the
	// same failed Job is not reported again.
	r.setCondition(cfg, costv1alpha1.ConditionRBACReady, metav1.ConditionFalse, reasonWaitingForRBAC, msgWaitingForRBACAPI)
	reconcile("failed after rbac outage")
	if warnings := countEvents(drainEvents(r), reasonReportingClientBootstrapFailed); warnings != 0 {
		t.Fatalf("the same failed Job was reported again after an RBAC outage: %d events", warnings)
	}
	if _, ok := bootstrapJob(t, c, cfg); !ok {
		t.Fatal("the failed Job must stay for its logs while its inputs are unchanged")
	}

	// Removing every client removes the Job.
	cfg.Spec.RBAC.ReportingClients = nil
	reconcile("remove")
	if _, ok := bootstrapJob(t, c, cfg); ok {
		t.Fatal("bootstrap Job still present after all reporting clients were removed")
	}
}

// TestReconcileCoreServices_BootstrapErrorDoesNotStopRollout: when the Job
// cannot be created (quota, admission), the error goes to RBACReady, the
// pass continues and the end-of-pass requeue retries it.
func TestReconcileCoreServices_BootstrapErrorDoesNotStopRollout(t *testing.T) {
	old := resources.OperatorImage
	resources.OperatorImage = "quay.io/test/koku-service-operator:test"
	t.Cleanup(func() { resources.OperatorImage = old })

	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Spec.RBAC.ReportingClients = []costv1alpha1.ReportingClientSpec{
		{ClientID: "cost-management-operator", OrgID: "100001", AccountNumber: "1111111"},
	}
	inner := fakeClientPreservingStatus(scheme)
	rejectJobs := true
	c := interceptor.NewClient(inner.(client.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, cl client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if _, isJob := obj.(*batchv1.Job); isJob && rejectJobs {
				return fmt.Errorf("exceeded quota: count/jobs.batch")
			}
			return cl.Create(ctx, obj, opts...)
		},
	})
	r := &CostManagementServiceConfigReconciler{Client: c, Scheme: scheme, Recorder: record.NewFakeRecorder(32)}
	ctx := context.Background()
	if _, err := r.reconcileCoreServices(ctx, cfg); err != nil {
		t.Fatalf("rbac not ready: %v", err)
	}
	markAllDeploymentsReady(t, c, testNamespace)
	drainEvents(r)

	for i := range 2 {
		laterPhaseRan := false
		result, err := runPhases([]PhaseFn{
			func() (Result, error) { return r.reconcileCoreServices(ctx, cfg) },
			func() (Result, error) { laterPhaseRan = true; return Result{}, nil },
		})
		if err != nil || !result.IsZero() || !laterPhaseRan {
			t.Fatalf("pass %d: a bootstrap error must not stop the pipeline: result=%+v err=%v laterPhaseRan=%v", i, result, err, laterPhaseRan)
		}
	}
	rbac := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionRBACReady)
	if rbac == nil || rbac.Status != metav1.ConditionFalse || rbac.Reason != reasonReportingClientBootstrapError || !strings.Contains(rbac.Message, "exceeded quota") {
		t.Fatalf("expected RBACReady=False/%s with the error, got %+v", reasonReportingClientBootstrapError, rbac)
	}
	if core := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionCoreServicesReady); core == nil || core.Status != metav1.ConditionTrue {
		t.Fatalf("a bootstrap error must not block core readiness: %+v", core)
	}
	if warnings := countEvents(drainEvents(r), reasonReportingClientBootstrapError); warnings != 1 {
		t.Fatalf("expected one %s event across two passes, got %d", reasonReportingClientBootstrapError, warnings)
	}
	if got := bootstrapRetryRequeue(cfg); got != requeueSlow {
		t.Fatalf("expected the end-of-pass requeue to retry after %s, got %s", requeueSlow, got)
	}

	// The retry succeeds once Jobs are admitted again.
	rejectJobs = false
	if _, err := r.reconcileCoreServices(ctx, cfg); err != nil {
		t.Fatalf("retry: %v", err)
	}
	if _, ok := bootstrapJob(t, c, cfg); !ok {
		t.Fatal("bootstrap Job not created on retry")
	}
	if rbac := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionRBACReady); rbac == nil || rbac.Status != metav1.ConditionTrue {
		t.Fatalf("expected RBACReady=True after the retry, got %+v", rbac)
	}
	if got := bootstrapRetryRequeue(cfg); got != requeueDrift {
		t.Fatalf("expected the drift interval after recovery, got %s", got)
	}
}

// markAllDeploymentsReady marks every Deployment the reconcile created as
// ready, so the test does not depend on which components make up the core set.
func markAllDeploymentsReady(t *testing.T, c client.Client, ns string) {
	t.Helper()
	var list appsv1.DeploymentList
	if err := c.List(context.Background(), &list, client.InNamespace(ns)); err != nil {
		t.Fatalf("list deployments: %v", err)
	}
	if len(list.Items) == 0 {
		t.Fatal("expected the reconcile to create core Deployments")
	}
	for _, d := range list.Items {
		markDeploymentReady(t, c, ns, d.Name)
	}
}

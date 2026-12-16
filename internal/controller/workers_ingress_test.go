package controller

import (
	"context"
	"errors"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/resources"
)

// Uploads are served by the Koku API, so upload readiness follows its rollout
// and no separate Ingress workload is created.
func TestReconcileWorkers_UploadReadinessFollowsKokuAPI(t *testing.T) {
	cfg := minimalCR(testCRName, testNamespace)
	scheme := ownershipScheme(t)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{Client: c, Scheme: scheme, Recorder: &noopRecorder{}}
	ctx := context.Background()

	if err := r.apply(ctx, cfg, resources.KokuAPIDeployment(cfg)); err != nil {
		t.Fatal(err)
	}
	result, err := r.reconcileWorkers(ctx, cfg)
	if err != nil {
		t.Fatalf("reconcileWorkers: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected requeue while the Koku API rollout is unfinished")
	}
	if cond := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionIngressReady); cond == nil ||
		cond.Status != metav1.ConditionFalse || cond.Reason != "WaitingForKokuUpload" {
		t.Fatalf("IngressReady = %+v, want False/WaitingForKokuUpload", cond)
	}

	markDeploymentReady(t, c, cfg.Namespace, resources.NameKokuAPI(cfg))
	result, err = r.reconcileWorkers(ctx, cfg)
	if err != nil || !result.IsZero() {
		t.Fatalf("a finished Koku API rollout should make uploads ready, got %+v, %v", result, err)
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionIngressReady) {
		t.Fatal("expected IngressReady=True")
	}
	mustNotExist(t, c, cfg.Namespace, cfg.Name+"-ingress", &appsv1.Deployment{})
	mustNotExist(t, c, cfg.Namespace, cfg.Name+"-ingress", &corev1.Service{})
}

// An API scaled to 0 is a deliberate setting, but nothing accepts uploads, so
// upload readiness must say so instead of reporting ready.
func TestReconcileWorkers_ZeroAPIReplicasIsNotUploadReady(t *testing.T) {
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Spec.CostManagement.API.Replicas = ptr.To[int32](0)
	scheme := ownershipScheme(t)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{Client: c, Scheme: scheme, Recorder: &noopRecorder{}}
	ctx := context.Background()

	if err := r.apply(ctx, cfg, resources.KokuAPIDeployment(cfg)); err != nil {
		t.Fatal(err)
	}
	result, err := r.reconcileWorkers(ctx, cfg)
	if err != nil {
		t.Fatalf("reconcileWorkers: %v", err)
	}
	if !result.IsZero() {
		t.Errorf("a deliberate 0-replica API should not requeue, got %+v", result)
	}
	cond := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionIngressReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "KokuAPIScaledToZero" {
		t.Fatalf("IngressReady = %+v, want False/KokuAPIScaledToZero", cond)
	}
}

type failingAPIPolicyClient struct {
	client.Client
	policyName string
	failure    error
}

func (c failingAPIPolicyClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if policy, ok := obj.(*networkingv1.NetworkPolicy); ok && policy.Name == c.policyName {
		return c.failure
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func TestReconcileCoreServices_UploadPolicyFailurePreventsAPIChange(t *testing.T) {
	cfg := minimalCR(testCRName, testNamespace)
	scheme := ownershipScheme(t)
	base := fakeClientWithApplySupport(scheme)
	denied := errors.New("cannot apply API policy")
	r := &CostManagementServiceConfigReconciler{
		Client:   failingAPIPolicyClient{Client: base, policyName: resources.KokuAPINetworkPolicy(cfg).Name, failure: denied},
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileCoreServices(context.Background(), cfg); !errors.Is(err, denied) {
		t.Fatalf("expected network policy apply failure, got %v", err)
	}
	mustNotExist(t, base, cfg.Namespace, resources.NameKokuAPI(cfg), &appsv1.Deployment{})
}

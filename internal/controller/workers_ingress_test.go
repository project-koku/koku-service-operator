package controller

import (
	"context"
	"errors"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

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

func TestReconcileWorkers_OptInKokuUploadCutover(t *testing.T) {
	cfg := minimalCR(testCRName, testNamespace)
	scheme := ownershipScheme(t)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{Client: c, Scheme: scheme, Recorder: &noopRecorder{}}
	ctx := context.Background()

	if _, err := r.reconcileEdge(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcileWorkers(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	markDeploymentReady(t, c, cfg.Namespace, resources.NameIngress(cfg))
	legacy := resources.EnvoyYAML(cfg)

	cfg.Spec.Ingress.Backend = costv1alpha1.IngressBackendKoku
	result, err := r.reconcileWorkers(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if result.IsZero() {
		t.Fatal("expected an unready Koku upload deployment to hold the cutover")
	}
	live := &corev1.ConfigMap{}
	if err := c.Get(ctx, client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameEnvoyConfigMap(cfg)}, live); err != nil {
		t.Fatal(err)
	}
	if live.Data["envoy.yaml"] != legacy {
		t.Fatal("existing gateway configuration changed before the new backend was ready")
	}
	uploadName := resources.NameKokuUpload(cfg)
	mustExist(t, c, cfg.Namespace, uploadName, &networkingv1.NetworkPolicy{})
	mustExist(t, c, cfg.Namespace, uploadName, &corev1.Service{})
	mustExist(t, c, cfg.Namespace, resources.NameIngress(cfg), &corev1.Service{})
	markDeploymentReady(t, c, cfg.Namespace, uploadName)
	if result, err := r.reconcileWorkers(ctx, cfg); err != nil || !result.IsZero() {
		t.Fatalf("ready Koku upload should allow cutover, got %+v, %v", result, err)
	}
	if _, err := r.reconcileEdge(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(live), live); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(live.Data["envoy.yaml"], "koku-upload-backend") {
		t.Fatal("gateway configuration never switched to Koku")
	}

	cfg.Spec.Ingress.Backend = costv1alpha1.IngressBackendLegacy
	if result, err := r.reconcileWorkers(ctx, cfg); err != nil || !result.IsZero() {
		t.Fatalf("ready Ingress should allow rollback, got %+v, %v", result, err)
	}
	if _, err := r.reconcileEdge(ctx, cfg); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(ctx, client.ObjectKeyFromObject(live), live); err != nil {
		t.Fatal(err)
	}
	if live.Data["envoy.yaml"] != legacy {
		t.Fatal("rollback did not restore the original gateway configuration")
	}
	mustExist(t, c, cfg.Namespace, uploadName, &appsv1.Deployment{})
}

type failingUploadPolicyClient struct {
	client.Client
	policyName string
	failure    error
}

func (c failingUploadPolicyClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	if policy, ok := obj.(*networkingv1.NetworkPolicy); ok && policy.Name == c.policyName {
		return c.failure
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func TestReconcileWorkers_UploadPolicyFailurePreventsWorkload(t *testing.T) {
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Spec.Ingress.Backend = costv1alpha1.IngressBackendKoku
	scheme := ownershipScheme(t)
	base := fakeClientWithApplySupport(scheme)
	name := resources.NameKokuUpload(cfg)
	denied := errors.New("cannot apply upload policy")
	r := &CostManagementServiceConfigReconciler{
		Client:   failingUploadPolicyClient{Client: base, policyName: name, failure: denied},
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileWorkers(context.Background(), cfg); !errors.Is(err, denied) {
		t.Fatalf("expected network policy apply failure, got %v", err)
	}
	mustNotExist(t, base, cfg.Namespace, name, &appsv1.Deployment{})
	mustNotExist(t, base, cfg.Namespace, name, &corev1.Service{})
}

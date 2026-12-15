package controller

import (
	"context"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/resources"
)

func TestReconcileEdge_EnvoyNotReady(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	r := &CostManagementServiceConfigReconciler{
		Client:   fakeClientWithApplySupport(scheme),
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	result, err := r.reconcileEdge(context.Background(), cfg)
	if err != nil {
		t.Fatalf("reconcileEdge: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected non-zero RequeueAfter while Envoy is not ready")
	}

	mustExist(t, r.Client, testNamespace, resources.NameEnvoyConfigMap(cfg), &corev1.ConfigMap{})
	mustExist(t, r.Client, testNamespace, resources.NameEnvoy(cfg), &corev1.Service{})
	mustExist(t, r.Client, testNamespace, resources.NameEnvoy(cfg), &appsv1.Deployment{})

	// Isolation and cookie/nginx do not wait on Envoy readiness. UI Deploy does.
	mustIsolationNetworkPolicies(t, r.Client, cfg)
	mustExist(t, r.Client, testNamespace, resources.NameUICookieSecret(cfg), &corev1.Secret{})
	mustExist(t, r.Client, testNamespace, resources.NameUINginxConfigMap(cfg), &corev1.ConfigMap{})
	mustNotExist(t, r.Client, testNamespace, resources.NameUI(cfg), &appsv1.Deployment{})

	cond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "WaitingForGateway" {
		t.Fatalf("expected GatewayReady=False WaitingForGateway, got %+v", cond)
	}
	// The wait goes through notReadyWait: Available must not keep a stale
	// AllComponentsReady from a previous Ready pass (COST-8570).
	avail := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if avail == nil || avail.Status != metav1.ConditionFalse || avail.Reason != reasonWaitingForGateway {
		t.Fatalf("expected Available=False %s, got %+v", reasonWaitingForGateway, avail)
	}

	// D20: the last sized workload (Envoy) is applied, so the tier is reported
	// even though the gateway readiness gate (and the UI behind it) is unmet.
	if cfg.Status.Profile != costv1alpha1.ProfileSmall {
		t.Fatalf("status.profile = %q after Envoy applied, want small", cfg.Status.Profile)
	}
}

func TestReconcileEdge_EnvoyReady_NoClusterDomain(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	markDeploymentReady(t, c, testNamespace, resources.NameEnvoy(cfg))

	result, err := r.reconcileEdge(context.Background(), cfg)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected requeue when cluster domain is missing")
	}

	cond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "ClusterDomainPending" {
		t.Fatalf("expected GatewayReady=False ClusterDomainPending, got %+v", cond)
	}
	// A configuration gate carries no readiness clock, but Available must
	// still drop instead of keeping a stale AllComponentsReady (COST-8570).
	avail := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if avail == nil || avail.Status != metav1.ConditionFalse || avail.Reason != reasonClusterDomainPending {
		t.Fatalf("expected Available=False %s while the cluster domain is missing, got %+v", reasonClusterDomainPending, avail)
	}

	// Isolation and cookie/nginx do not wait on cluster domain. UI Deploy does.
	mustIsolationNetworkPolicies(t, r.Client, cfg)
	mustExist(t, r.Client, testNamespace, resources.NameUICookieSecret(cfg), &corev1.Secret{})
	mustExist(t, r.Client, testNamespace, resources.NameUINginxConfigMap(cfg), &corev1.ConfigMap{})
	mustNotExist(t, r.Client, testNamespace, resources.NameUI(cfg), &appsv1.Deployment{})
}

func TestReconcileEdge_EnvoyReady_WithDomain_NoOAuth(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	markDeploymentReady(t, c, testNamespace, resources.NameEnvoy(cfg))
	markRouteAdmitted(t, c, testNamespace, resources.NameAPIRoute(cfg))

	result, err := r.reconcileEdge(context.Background(), cfg)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected requeue while UIReady is False")
	}

	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady) {
		t.Fatal("expected GatewayReady=True once Envoy is ready and route is admitted")
	}
	if cfg.Status.Profile != costv1alpha1.ProfileSmall {
		t.Fatalf("status.profile = %q with UIReady=False, want small", cfg.Status.Profile)
	}
	gwCond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady)
	if gwCond == nil || gwCond.Reason != "GatewayReady" {
		t.Fatalf("expected GatewayReady reason GatewayReady, got %+v", gwCond)
	}

	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(routeGVK())
	mustExist(t, r.Client, testNamespace, resources.NameAPIRoute(cfg), route)

	mustExist(t, r.Client, testNamespace, resources.NameUICookieSecret(cfg), &corev1.Secret{})
	mustExist(t, r.Client, testNamespace, resources.NameUINginxConfigMap(cfg), &corev1.ConfigMap{})
	mustNotExist(t, r.Client, testNamespace, resources.NameUI(cfg), &appsv1.Deployment{})

	uiCond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionUIReady)
	if uiCond == nil || uiCond.Status != metav1.ConditionFalse || uiCond.Reason != "OAuthClientSecretMissing" {
		t.Fatalf("expected UIReady=False OAuthClientSecretMissing, got %+v", uiCond)
	}

	mustIsolationNetworkPolicies(t, r.Client, cfg)
}

func TestReconcileEdge_DoesNotOverwriteOIDCUnreachable(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type:   costv1alpha1.ConditionAuthReady,
		Status: metav1.ConditionFalse,
		Reason: "OIDCUnreachable",
	})
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{Client: c, Scheme: scheme, Recorder: &noopRecorder{}}

	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	markDeploymentReady(t, c, testNamespace, resources.NameEnvoy(cfg))
	markRouteAdmitted(t, c, testNamespace, resources.NameAPIRoute(cfg))
	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("second pass: %v", err)
	}

	auth := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAuthReady)
	if auth == nil || auth.Status != metav1.ConditionFalse || auth.Reason != "OIDCUnreachable" {
		t.Fatalf("AuthenticationReady must stay OIDCUnreachable, got %+v", auth)
	}
	gw := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady)
	if gw == nil || gw.Status != metav1.ConditionTrue || gw.Reason != "GatewayReady" {
		t.Fatalf("expected GatewayReady=True, got %+v", gw)
	}
}

func TestReconcileUI_ValidOAuthSecret(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}

	oauth := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resources.NameUIOAuthClientSecret(cfg),
			Namespace: testNamespace,
		},
		Data: map[string][]byte{
			"client-id":     []byte("cost-ui"),
			"client-secret": []byte("s3cret"),
		},
	}

	r := &CostManagementServiceConfigReconciler{
		Client:   fakeClientWithApplySupport(scheme, oauth),
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileUI(context.Background(), cfg); err != nil {
		t.Fatalf("reconcileUI: %v", err)
	}

	mustExist(t, r.Client, testNamespace, resources.NameUICookieSecret(cfg), &corev1.Secret{})
	mustExist(t, r.Client, testNamespace, resources.NameUINginxConfigMap(cfg), &corev1.ConfigMap{})
	mustExist(t, r.Client, testNamespace, resources.NameUI(cfg), &appsv1.Deployment{})
	mustExist(t, r.Client, testNamespace, resources.NameUI(cfg), &corev1.Service{})

	uiRoute := &unstructured.Unstructured{}
	uiRoute.SetGroupVersionKind(routeGVK())
	mustExist(t, r.Client, testNamespace, cfg.Name+"-ui", uiRoute)

	cl := &unstructured.Unstructured{}
	cl.SetGroupVersionKind(schema.GroupVersionKind{Group: "console.openshift.io", Version: "v1", Kind: "ConsoleLink"})
	mustNotExist(t, r.Client, "", resources.NameConsoleLink(cfg), cl)

	cond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionUIReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "RouteNotAdmitted" {
		t.Fatalf("expected UIReady=False RouteNotAdmitted until the UI Route is admitted, got %+v", cond)
	}
}

func TestReconcileUI_InvalidOAuthSecret(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}

	oauth := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resources.NameUIOAuthClientSecret(cfg),
			Namespace: testNamespace,
		},
		Data: map[string][]byte{
			"client-id": []byte("cost-ui"),
			// client-secret missing
		},
	}

	r := &CostManagementServiceConfigReconciler{
		Client:   fakeClientWithApplySupport(scheme, oauth),
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileUI(context.Background(), cfg); err != nil {
		t.Fatalf("reconcileUI should not error on invalid secret: %v", err)
	}

	mustExist(t, r.Client, testNamespace, resources.NameUICookieSecret(cfg), &corev1.Secret{})
	mustExist(t, r.Client, testNamespace, resources.NameUINginxConfigMap(cfg), &corev1.ConfigMap{})
	mustNotExist(t, r.Client, testNamespace, resources.NameUI(cfg), &appsv1.Deployment{})

	cond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionUIReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "OAuthClientSecretInvalid" {
		t.Fatalf("expected UIReady=False OAuthClientSecretInvalid, got %+v", cond)
	}
}

func TestReconcileEdge_RouteNotAdmitted_Requeues(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	markDeploymentReady(t, c, testNamespace, resources.NameEnvoy(cfg))

	result, err := r.reconcileEdge(context.Background(), cfg)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected RequeueAfter while the API Route is not admitted")
	}

	cond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady)
	if cond == nil || cond.Status != metav1.ConditionFalse || cond.Reason != "RouteNotAdmitted" {
		t.Fatalf("expected GatewayReady=False RouteNotAdmitted, got %+v", cond)
	}
	// A configuration gate carries no readiness clock, but Available must
	// still drop instead of keeping a stale AllComponentsReady (COST-8570).
	avail := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if avail == nil || avail.Status != metav1.ConditionFalse || avail.Reason != reasonRouteNotAdmitted {
		t.Fatalf("expected Available=False %s while the API Route is not admitted, got %+v", reasonRouteNotAdmitted, avail)
	}

	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(routeGVK())
	mustExist(t, r.Client, testNamespace, resources.NameAPIRoute(cfg), route)
	ingress, found, nerr := unstructured.NestedSlice(route.Object, "status", "ingress")
	if nerr != nil {
		t.Fatalf("NestedSlice status.ingress: %v", nerr)
	}
	if found && len(ingress) > 0 {
		t.Fatalf("expected empty status.ingress before admission, got %#v", ingress)
	}

	// Isolation and cookie/nginx apply before API Route admission. UI Deploy waits.
	mustIsolationNetworkPolicies(t, r.Client, cfg)
	mustExist(t, r.Client, testNamespace, resources.NameUICookieSecret(cfg), &corev1.Secret{})
	mustExist(t, r.Client, testNamespace, resources.NameUINginxConfigMap(cfg), &corev1.ConfigMap{})
	mustNotExist(t, r.Client, testNamespace, resources.NameUI(cfg), &appsv1.Deployment{})
}

func TestReconcileEdge_RouteAdmitted_GatewayReady(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	markDeploymentReady(t, c, testNamespace, resources.NameEnvoy(cfg))
	markRouteAdmitted(t, c, testNamespace, resources.NameAPIRoute(cfg))

	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("second pass: %v", err)
	}

	live := &unstructured.Unstructured{}
	live.SetGroupVersionKind(routeGVK())
	mustExist(t, r.Client, testNamespace, resources.NameAPIRoute(cfg), live)
	if !routeAdmitted(live) {
		t.Fatal("seeded API Route should be admitted")
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady) {
		t.Fatalf("expected GatewayReady=True after admission, got %+v",
			findCondition(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady))
	}
}

func TestReconcileEdge_UIRouteNotAdmitted(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}

	oauth := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resources.NameUIOAuthClientSecret(cfg),
			Namespace: testNamespace,
		},
		Data: map[string][]byte{
			"client-id":     []byte("cost-ui"),
			"client-secret": []byte("s3cret"),
		},
	}
	c := fakeClientPreservingStatus(scheme, oauth)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("first pass: %v", err)
	}
	markDeploymentReady(t, c, testNamespace, resources.NameEnvoy(cfg))
	markRouteAdmitted(t, c, testNamespace, resources.NameAPIRoute(cfg))

	result, err := r.reconcileEdge(context.Background(), cfg)
	if err != nil {
		t.Fatalf("second pass: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected RequeueAfter while the UI Route is not admitted")
	}

	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady) {
		t.Fatalf("expected GatewayReady=True, got %+v",
			findCondition(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady))
	}
	uiCond := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionUIReady)
	if uiCond == nil || uiCond.Status != metav1.ConditionFalse || uiCond.Reason != "RouteNotAdmitted" {
		t.Fatalf("expected UIReady=False RouteNotAdmitted, got %+v", uiCond)
	}

	uiRoute := &unstructured.Unstructured{}
	uiRoute.SetGroupVersionKind(routeGVK())
	mustExist(t, r.Client, testNamespace, cfg.Name+"-ui", uiRoute)
	mustExist(t, r.Client, testNamespace, resources.NameUI(cfg), &appsv1.Deployment{})
	cl := &unstructured.Unstructured{}
	cl.SetGroupVersionKind(schema.GroupVersionKind{Group: "console.openshift.io", Version: "v1", Kind: "ConsoleLink"})
	mustNotExist(t, r.Client, "", resources.NameConsoleLink(cfg), cl)
}

func TestReconcileUI_AdmittedRoute_SetsUIReady(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}

	oauth := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      resources.NameUIOAuthClientSecret(cfg),
			Namespace: testNamespace,
		},
		Data: map[string][]byte{
			"client-id":     []byte("cost-ui"),
			"client-secret": []byte("s3cret"),
		},
	}
	uiRoute := resources.UIRoute(cfg)
	if uiRoute == nil {
		t.Fatal("expected UI Route")
	}
	if err := unstructured.SetNestedSlice(uiRoute.Object, []any{
		map[string]any{
			"host": "ui.apps.example.com",
			"conditions": []any{
				map[string]any{"type": routeAdmittedType, "status": "True"},
			},
		},
	}, "status", "ingress"); err != nil {
		t.Fatalf("seed UI Route status: %v", err)
	}

	r := &CostManagementServiceConfigReconciler{
		Client:   fakeClientPreservingStatus(scheme, oauth, uiRoute),
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}
	if _, err := r.reconcileUI(context.Background(), cfg); err != nil {
		t.Fatalf("reconcileUI: %v", err)
	}
	// Route admitted, Deployment not ready yet: UIReady waits on the Deployment.
	if ui := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionUIReady); ui == nil || ui.Reason != reasonWaitingForUI {
		t.Fatalf("expected UIReady=False %s until the UI Deployment is ready, got %+v", reasonWaitingForUI, ui)
	}
	markDeploymentReady(t, r.Client, testNamespace, resources.NameUI(cfg))
	if _, err := r.reconcileUI(context.Background(), cfg); err != nil {
		t.Fatalf("reconcileUI after UI ready: %v", err)
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionUIReady) {
		t.Fatalf("expected UIReady=True after UI Route admission and Deployment ready, got %+v",
			findCondition(cfg.Status.Conditions, costv1alpha1.ConditionUIReady))
	}
	cl := &unstructured.Unstructured{}
	cl.SetGroupVersionKind(schema.GroupVersionKind{Group: "console.openshift.io", Version: "v1", Kind: "ConsoleLink"})
	mustExist(t, r.Client, "", resources.NameConsoleLink(cfg), cl)
}

func mustIsolationNetworkPolicies(t *testing.T, c client.Client, cfg *costv1alpha1.CostManagementServiceConfig) {
	t.Helper()
	for _, suffix := range []string{
		"-gateway", "-rbac-api", "-koku-api", "-ui", "-masu",
	} {
		mustExist(t, c, testNamespace, cfg.Name+suffix, &networkingv1.NetworkPolicy{})
	}
	for _, suffix := range []string{"-ingress", "-listener"} {
		mustNotExist(t, c, testNamespace, cfg.Name+suffix, &networkingv1.NetworkPolicy{})
	}
}

// An Envoy gateway wait older than readinessTimeout must degrade naming the
// gateway.
func TestReconcileEdge_EnvoyTimeout_Degrades(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	r := &CostManagementServiceConfigReconciler{
		Client:   fakeClientPreservingStatus(scheme),
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	// The Envoy gateway has been waiting for 6 minutes.
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionFalse,
		Reason: reasonWaitingForGateway, Message: msgWaitingForGateway,
		LastTransitionTime: metav1.NewTime(time.Now().Add(-6 * time.Minute)),
	})

	result, err := r.reconcileEdge(context.Background(), cfg)
	if err != nil {
		t.Fatalf("reconcileEdge: %v", err)
	}
	if result.RequeueAfter == 0 {
		t.Fatal("expected backoff requeue after the readiness timeout")
	}
	deg := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionDegraded)
	if deg == nil || deg.Status != metav1.ConditionTrue || deg.Reason != reasonDeploymentNotReady || deg.Message != "Envoy gateway is not ready" {
		t.Fatalf("expected Degraded=True %s naming the gateway, got %+v", reasonDeploymentNotReady, deg)
	}
}

// Cluster-observed misreport (COST-8570): after Ready, either the Envoy
// gateway crash-looped or the API Route lost admission while the CR kept
// Available=True AllComponentsReady. A drift pass must flip Available with
// the gate's own reason.
func TestReconcileEdge_DriftPass_ClearsAvailable(t *testing.T) {
	cases := []struct {
		name   string
		reason string
		break_ func(t *testing.T, c client.Client, cfg *costv1alpha1.CostManagementServiceConfig)
	}{
		{"envoy crash-loop", reasonWaitingForGateway, func(t *testing.T, c client.Client, cfg *costv1alpha1.CostManagementServiceConfig) {
			markDeploymentNotReady(t, c, testNamespace, resources.NameEnvoy(cfg))
		}},
		{"api route not admitted", reasonRouteNotAdmitted, func(t *testing.T, c client.Client, cfg *costv1alpha1.CostManagementServiceConfig) {
			// Domain present, Envoy ready, Route applied but never admitted.
			cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			scheme := ownershipScheme(t)
			cfg := minimalCR(testCRName, testNamespace)
			c := fakeClientPreservingStatus(scheme)
			r := &CostManagementServiceConfigReconciler{
				Client:   c,
				Scheme:   scheme,
				Recorder: &noopRecorder{},
			}

			// Bring the edge to its steady state before breaking it.
			if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
				t.Fatalf("first pass: %v", err)
			}
			markDeploymentReady(t, c, testNamespace, resources.NameEnvoy(cfg))
			tc.break_(t, c, cfg)
			// The stack was Ready and published Available=True.
			r.markReady(cfg, costv1alpha1.PhaseProgressing, false)

			result, err := r.reconcileEdge(context.Background(), cfg)
			if err != nil {
				t.Fatalf("drift pass: %v", err)
			}
			if result.RequeueAfter == 0 {
				t.Fatal("expected requeue on the drift pass")
			}
			gateway := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionGatewayReady)
			if gateway == nil || gateway.Status != metav1.ConditionFalse || gateway.Reason != tc.reason {
				t.Fatalf("expected GatewayReady=False %s, got %+v", tc.reason, gateway)
			}
			avail := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
			if avail == nil || avail.Status != metav1.ConditionFalse || avail.Reason != tc.reason {
				t.Fatalf("expected Available=False %s on the drift pass, got %+v", tc.reason, avail)
			}
		})
	}
}

// An Envoy gateway wait older than readinessTimeout must survive the
// core-services pass that runs before Edge (no clock reset) and degrade
// naming the gateway.
func TestReconcileEdge_Timeout_DegradesAcrossCorePass(t *testing.T) {
	scheme := ownershipScheme(t)
	cfg := minimalCR(testCRName, testNamespace)
	c := fakeClientPreservingStatus(scheme)
	r := &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: &noopRecorder{},
	}

	// Core services exist; core is ready, the Envoy gateway is not.
	if _, err := r.reconcileCoreServices(context.Background(), cfg); err != nil {
		t.Fatalf("core first pass: %v", err)
	}
	for _, name := range []string{
		resources.NameRBACAPI(cfg), resources.NameKokuAPI(cfg), resources.NameMasu(cfg),
	} {
		markDeploymentReady(t, c, testNamespace, name)
	}
	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("edge first pass: %v", err)
	}

	// The Envoy gateway has been waiting for 6 minutes.
	started := metav1.NewTime(time.Now().Add(-6 * time.Minute).Truncate(time.Second))
	apimeta.RemoveStatusCondition(&cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionFalse,
		Reason: reasonWaitingForGateway, Message: msgWaitingForGateway, LastTransitionTime: started,
	})

	// Next full pass: core first, then Edge.
	if _, err := r.reconcileCoreServices(context.Background(), cfg); err != nil {
		t.Fatalf("core pass: %v", err)
	}
	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("edge pass: %v", err)
	}

	avail := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if avail == nil || avail.Reason != reasonWaitingForGateway || !avail.LastTransitionTime.Equal(&started) {
		t.Fatalf("expected Available=False %s with the original wait clock %s, got %+v", reasonWaitingForGateway, started, avail)
	}
	deg := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionDegraded)
	if deg == nil || deg.Status != metav1.ConditionTrue || deg.Reason != reasonDeploymentNotReady || deg.Message != "Envoy gateway is not ready" {
		t.Fatalf("expected Degraded=True %s naming the gateway, got %+v", reasonDeploymentNotReady, deg)
	}
}

// Once the Envoy gateway wait has degraded, a later core pass must not clear
// Degraded only for the edge wait to set it again: Degraded's
// LastTransitionTime stays stable while the gateway is still down.
func TestReconcileEdge_Degraded_StableAcrossCorePass(t *testing.T) {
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
		resources.NameRBACAPI(cfg), resources.NameKokuAPI(cfg), resources.NameMasu(cfg),
	} {
		markDeploymentReady(t, c, testNamespace, name)
	}
	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("edge first pass: %v", err)
	}
	apimeta.RemoveStatusCondition(&cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionAvailable, Status: metav1.ConditionFalse,
		Reason: reasonWaitingForGateway, Message: msgWaitingForGateway,
		LastTransitionTime: metav1.NewTime(time.Now().Add(-6 * time.Minute)),
	})
	degradedSince := metav1.NewTime(time.Now().Add(-time.Minute).Truncate(time.Second))
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type: costv1alpha1.ConditionDegraded, Status: metav1.ConditionTrue,
		Reason: reasonDeploymentNotReady, Message: "Envoy gateway is not ready", LastTransitionTime: degradedSince,
	})

	if _, err := r.reconcileCoreServices(context.Background(), cfg); err != nil {
		t.Fatalf("core pass: %v", err)
	}
	if _, err := r.reconcileEdge(context.Background(), cfg); err != nil {
		t.Fatalf("edge pass: %v", err)
	}

	deg := findCondition(cfg.Status.Conditions, costv1alpha1.ConditionDegraded)
	if deg == nil || deg.Status != metav1.ConditionTrue || !deg.LastTransitionTime.Equal(&degradedSince) {
		t.Fatalf("expected Degraded=True with stable LastTransitionTime %s, got %+v", degradedSince, deg)
	}
}

// The core stage keys off this list to leave a later phase's wait alone; the
// Envoy gateway and cluster-domain reasons must both be recognized.
func TestHoldingWorkerReadinessWait_GatewayGates(t *testing.T) {
	cfg := minimalCR(testCRName, testNamespace)
	for _, reason := range []string{
		reasonWaitingForGateway, reasonClusterDomainPending,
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
		Reason: reasonWaitingForGateway, Message: "",
	})
	if holdingWorkerReadinessWait(cfg) {
		t.Fatal("Available=True must not be held")
	}
}

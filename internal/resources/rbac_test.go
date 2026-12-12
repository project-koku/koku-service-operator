package resources

import (
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

func TestRBACAPIDeploymentServiceAccount(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "test"},
	}
	dep := RBACAPIDeployment(cfg)
	if dep.Spec.Template.Spec.ServiceAccountName != NameRBACServiceAccount(cfg) {
		t.Errorf("ServiceAccountName = %q, want %q", dep.Spec.Template.Spec.ServiceAccountName, NameRBACServiceAccount(cfg))
	}
	if dep.Spec.Template.Spec.AutomountServiceAccountToken == nil || *dep.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Errorf("AutomountServiceAccountToken = %v, want false", dep.Spec.Template.Spec.AutomountServiceAccountToken)
	}
}

func TestRBACAPIDeploymentUsesMiniFromOperatorImage(t *testing.T) {
	old := OperatorImage
	OperatorImage = "quay.io/project-koku/koku-service-operator:test"
	t.Cleanup(func() { OperatorImage = old })

	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "test"},
	}
	c := RBACAPIDeployment(cfg).Spec.Template.Spec.Containers[0]
	if c.Image != OperatorImage {
		t.Errorf("Image = %q, want operator image %q", c.Image, OperatorImage)
	}
	if len(c.Command) != 2 || c.Command[0] != "/usr/local/bin/rbac-mini" || c.Command[1] != "serve" {
		t.Errorf("Command = %v, want [/usr/local/bin/rbac-mini serve]", c.Command)
	}
	if len(c.Args) != 2 || c.Args[0] != "--addr" || c.Args[1] != ":8080" {
		t.Errorf("Args = %v, want [--addr :8080]", c.Args)
	}
}

func TestRBACEnvRoleCreateAllowList(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{}
	var found bool
	for _, e := range rbacEnv(cfg) {
		if e.Name == "ROLE_CREATE_ALLOW_LIST" {
			found = true
			if e.Value != "cost-management,sources" {
				t.Fatalf("ROLE_CREATE_ALLOW_LIST = %q, want cost-management,sources", e.Value)
			}
		}
	}
	if !found {
		t.Fatal("ROLE_CREATE_ALLOW_LIST is not set")
	}
}

func TestRBACAPIService(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns-rbac"},
	}
	svc := RBACAPIService(cfg)
	if svc.Name != "test-rbac-api" || svc.Namespace != "ns-rbac" {
		t.Errorf("Service metadata = %s/%s", svc.Namespace, svc.Name)
	}
	if len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != 8080 {
		t.Errorf("Ports = %v, want single port 8080", svc.Spec.Ports)
	}
	if len(svc.Labels) == 0 || len(svc.Spec.Selector) == 0 {
		t.Error("service labels and selector must not be empty")
	}
}

func TestRBACAPIDefaultAndExplicitResources(t *testing.T) {
	old := OperatorImage
	OperatorImage = "test-operator:latest"
	t.Cleanup(func() { OperatorImage = old })

	cfg := &costv1alpha1.CostManagementServiceConfig{}
	r := RBACAPIDeployment(cfg).Spec.Template.Spec.Containers[0].Resources
	assertQuantity(t, "memory request", r.Requests[corev1.ResourceMemory], "64Mi")
	assertQuantity(t, "memory limit", r.Limits[corev1.ResourceMemory], "128Mi")
	assertQuantity(t, "cpu request", r.Requests[corev1.ResourceCPU], "250m")
	assertQuantity(t, "cpu limit", r.Limits[corev1.ResourceCPU], "500m")

	cfg.Spec.RBAC.API.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("10Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("20Mi")},
	}
	r = RBACAPIDeployment(cfg).Spec.Template.Spec.Containers[0].Resources
	assertQuantity(t, "explicit memory request", r.Requests[corev1.ResourceMemory], "10Mi")
	assertQuantity(t, "explicit memory limit", r.Limits[corev1.ResourceMemory], "20Mi")
}

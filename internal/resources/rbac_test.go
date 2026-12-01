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
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			RBAC: costv1alpha1.RBACConfig{
				Image: costv1alpha1.ImageSpec{Repository: "rbac", Tag: "test"},
			},
		},
	}
	dep := RBACAPIDeployment(cfg)
	if dep.Spec.Template.Spec.ServiceAccountName != NameRBACServiceAccount(cfg) {
		t.Errorf("ServiceAccountName = %q, want %q", dep.Spec.Template.Spec.ServiceAccountName, NameRBACServiceAccount(cfg))
	}
	if dep.Spec.Template.Spec.AutomountServiceAccountToken == nil || *dep.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Errorf("AutomountServiceAccountToken = %v, want false", dep.Spec.Template.Spec.AutomountServiceAccountToken)
	}
}

func TestRBACEnvAPIPathPrefix(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{}
	cfg.Name = "cost-onprem"
	cfg.Namespace = "cost-tests"

	var got string
	for _, e := range rbacEnv(cfg) {
		if e.Name == "API_PATH_PREFIX" {
			got = e.Value
			break
		}
	}
	// Must match cost-onprem-chart cost-onprem.rbac.apiPathPrefix (/api/rbac).
	if got != "/api/rbac" {
		t.Fatalf("API_PATH_PREFIX = %q, want /api/rbac", got)
	}
}

// TestRBACEnvRoleCreateAllowList verifies ROLE_CREATE_ALLOW_LIST is set
// non-empty. insights-rbac does `get("ROLE_CREATE_ALLOW_LIST", "").split(",")`,
// so an unset var becomes [""] and the custom-role wizard's
// GET /permissions/?allowed_only=true returns nothing (COST-8190).
func TestRBACEnvRoleCreateAllowList(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{}
	cfg.Name = "cost-onprem"
	cfg.Namespace = "cost-tests"

	found := false
	for _, e := range rbacEnv(cfg) {
		if e.Name == "ROLE_CREATE_ALLOW_LIST" {
			found = true
			if e.Value != "cost-management,sources" {
				t.Fatalf("ROLE_CREATE_ALLOW_LIST = %q, want cost-management,sources", e.Value)
			}
		}
	}
	if !found {
		t.Fatal("ROLE_CREATE_ALLOW_LIST not set on RBAC env (would evaluate to [\"\"] in insights-rbac)")
	}
}

// TestRBACEnvUsesConfiguredCachePort verifies that RBAC pods use the cache
// port from spec.cache.port rather than a hardcoded 6379. Users running
// Redis/Valkey on a non-default port would silently get the wrong connection.
func TestRBACEnvUsesConfiguredCachePort(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "test"},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			Cache: costv1alpha1.CacheConfig{
				Host: "my-redis.example.com",
				Port: 6380, // non-default port
			},
			RBAC: costv1alpha1.RBACConfig{
				Image: costv1alpha1.ImageSpec{Repository: "rbac", Tag: "test"},
			},
		},
	}

	dep := RBACAPIDeployment(cfg)
	var redisPort string
	for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
		if e.Name == "REDIS_PORT" {
			redisPort = e.Value
			break
		}
	}
	if redisPort != "6380" {
		t.Errorf("REDIS_PORT = %q, want %q (spec.cache.port is not honoured)", redisPort, "6380")
	}
}

// TestRBACEnvDefaultsCachePort verifies that when spec.cache.port is zero,
// REDIS_PORT defaults to 6379 (the standard Redis port).
func TestRBACEnvDefaultsCachePort(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "test"},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			Cache: costv1alpha1.CacheConfig{
				Host: "my-redis.example.com",
				// Port deliberately zero — should default to 6379
			},
			RBAC: costv1alpha1.RBACConfig{
				Image: costv1alpha1.ImageSpec{Repository: "rbac", Tag: "test"},
			},
		},
	}

	dep := RBACAPIDeployment(cfg)
	var redisPort string
	for _, e := range dep.Spec.Template.Spec.Containers[0].Env {
		if e.Name == "REDIS_PORT" {
			redisPort = e.Value
			break
		}
	}
	if redisPort != "6379" {
		t.Errorf("REDIS_PORT = %q, want default 6379 when spec.cache.port is unset", redisPort)
	}
}

func TestRBACAPIService(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "ns-rbac"},
	}
	svc := RBACAPIService(cfg)
	if svc.Name != "test-rbac-api" {
		t.Errorf("Name = %q, want test-rbac-api", svc.Name)
	}
	if svc.Namespace != "ns-rbac" {
		t.Errorf("Namespace = %q, want ns-rbac", svc.Namespace)
	}
	if len(svc.Spec.Ports) != 1 || svc.Spec.Ports[0].Port != 8080 {
		t.Errorf("Ports = %v, want single port 8080", svc.Spec.Ports)
	}
	if len(svc.Labels) == 0 {
		t.Error("Labels should not be empty")
	}
	if len(svc.Spec.Selector) == 0 {
		t.Error("Selector should not be empty")
	}
}

func TestRBACWorkerDeployment(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			RBAC: costv1alpha1.RBACConfig{
				Image: costv1alpha1.ImageSpec{Repository: "quay.io/test/rbac", Tag: "v1"},
			},
		},
	}

	dep := RBACWorkerDeployment(cfg)
	if dep.Name != "test-rbac-worker" {
		t.Errorf("Name = %q, want test-rbac-worker", dep.Name)
	}
	if dep.Spec.Template.Spec.ServiceAccountName != NameRBACServiceAccount(cfg) {
		t.Errorf("ServiceAccountName = %q, want %q", dep.Spec.Template.Spec.ServiceAccountName, NameRBACServiceAccount(cfg))
	}
	if dep.Spec.Template.Spec.AutomountServiceAccountToken == nil || *dep.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Errorf("AutomountServiceAccountToken = %v, want false", dep.Spec.Template.Spec.AutomountServiceAccountToken)
	}
	if len(dep.Spec.Template.Spec.Containers) != 1 {
		t.Fatalf("expected 1 container, got %d", len(dep.Spec.Template.Spec.Containers))
	}
	c := dep.Spec.Template.Spec.Containers[0]
	if c.Image != "quay.io/test/rbac:v1" {
		t.Errorf("Image = %q", c.Image)
	}
	if c.Command[0] != "celery" {
		t.Errorf("Command = %v, want celery", c.Command)
	}
}

func goBackendCfg() *costv1alpha1.CostManagementServiceConfig {
	return &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "test"},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			RBAC: costv1alpha1.RBACConfig{
				Image:   costv1alpha1.ImageSpec{Repository: "rbac-go", Tag: "v0.1.0"},
				Backend: "go",
			},
		},
	}
}

func TestRBACAPIDeploymentDjangoDefault(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "test"},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			RBAC: costv1alpha1.RBACConfig{
				Image: costv1alpha1.ImageSpec{Repository: "rbac", Tag: "test"},
			},
		},
	}
	c := RBACAPIDeployment(cfg).Spec.Template.Spec.Containers[0]
	if len(c.Command) != 1 || c.Command[0] != "gunicorn" {
		t.Errorf("Command = %v, want [gunicorn]", c.Command)
	}
	if c.WorkingDir != "/opt/rbac/rbac" {
		t.Errorf("WorkingDir = %q, want /opt/rbac/rbac", c.WorkingDir)
	}
}

func TestRBACAPIDeploymentGoBackend(t *testing.T) {
	old := OperatorImage
	OperatorImage = "quay.io/project-koku/koku-service-operator:test"
	t.Cleanup(func() { OperatorImage = old })

	cfg := goBackendCfg()
	c := RBACAPIDeployment(cfg).Spec.Template.Spec.Containers[0]
	if len(c.Command) != 2 || c.Command[0] != "/usr/local/bin/rbac-mini" || c.Command[1] != "serve" {
		t.Errorf("Command = %v, want [/usr/local/bin/rbac-mini serve]", c.Command)
	}
	if len(c.Args) != 2 || c.Args[0] != "--addr" || c.Args[1] != ":8080" {
		t.Errorf("Args = %v, want [--addr :8080]", c.Args)
	}
	if c.WorkingDir != "" {
		t.Errorf("WorkingDir = %q, want empty (image default)", c.WorkingDir)
	}
	if c.Image != OperatorImage {
		t.Errorf("Image = %q, want OperatorImage %q (ignore spec.rbac.image)", c.Image, OperatorImage)
	}
}

func TestRBACAPIDeploymentDjangoUsesSpecImage(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "test"},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			RBAC: costv1alpha1.RBACConfig{
				Image: costv1alpha1.ImageSpec{Repository: "quay.io/test/insights-rbac", Tag: "v1"},
			},
		},
	}
	c := RBACAPIDeployment(cfg).Spec.Template.Spec.Containers[0]
	if c.Image != "quay.io/test/insights-rbac:v1" {
		t.Errorf("Image = %q, want quay.io/test/insights-rbac:v1", c.Image)
	}
}

func TestRBACWorkloadImage(t *testing.T) {
	old := OperatorImage
	t.Cleanup(func() { OperatorImage = old })

	django := &costv1alpha1.CostManagementServiceConfig{
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			RBAC: costv1alpha1.RBACConfig{
				Image: costv1alpha1.ImageSpec{Repository: "quay.io/test/rbac", Tag: "v2"},
			},
		},
	}
	got, ok := rbacWorkloadImage(django)
	if !ok || got != "quay.io/test/rbac:v2" {
		t.Errorf("django rbacWorkloadImage = %q, %v; want quay.io/test/rbac:v2, true", got, ok)
	}

	OperatorImage = "quay.io/project-koku/koku-service-operator:dev"
	goCfg := goBackendCfg()
	got, ok = rbacWorkloadImage(goCfg)
	if !ok || got != OperatorImage {
		t.Errorf("go rbacWorkloadImage = %q, %v; want %q, true", got, ok, OperatorImage)
	}

	OperatorImage = ""
	if _, ok := rbacWorkloadImage(goCfg); ok {
		t.Error("go backend with empty OperatorImage must fail closed")
	}
}

// COST-8625: go backend defaults come from the rbac-mini footprint (7 MiB idle,
// ~20 MiB peak); django keeps the insights-rbac (gunicorn) sizing.

func rbacAPIContainerResources(cfg *costv1alpha1.CostManagementServiceConfig) corev1.ResourceRequirements {
	return RBACAPIDeployment(cfg).Spec.Template.Spec.Containers[0].Resources
}

func TestRBACAPIDeployment_GoBackendDefaultsMemoryRequest(t *testing.T) {
	old := OperatorImage
	OperatorImage = "test-operator:latest"
	t.Cleanup(func() { OperatorImage = old })

	for _, profile := range []costv1alpha1.Profile{
		"", costv1alpha1.ProfileSmall, costv1alpha1.ProfileMedium,
		costv1alpha1.ProfileLarge, costv1alpha1.ProfileXLarge,
	} {
		t.Run(string(profile), func(t *testing.T) {
			cfg := goBackendCfg()
			cfg.Spec.Profile = profile
			dep := RBACAPIDeployment(cfg)
			r := dep.Spec.Template.Spec.Containers[0].Resources

			assertQuantity(t, "memory request", r.Requests[corev1.ResourceMemory], "64Mi")
			assertQuantity(t, "memory limit", r.Limits[corev1.ResourceMemory], "128Mi")
			assertQuantity(t, "cpu request", r.Requests[corev1.ResourceCPU], "250m")
			assertQuantity(t, "cpu limit", r.Limits[corev1.ResourceCPU], "500m")

			req := r.Requests[corev1.ResourceMemory]
			if req.Cmp(resource.MustParse("50Mi")) < 0 || req.Cmp(resource.MustParse("100Mi")) > 0 {
				t.Errorf("memory request %s outside the 50-100Mi band", req.String())
			}
			lim := r.Limits[corev1.ResourceMemory]
			if lim.Cmp(req) < 0 {
				t.Errorf("memory limit %s < request %s", lim.String(), req.String())
			}
			if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 1 {
				t.Errorf("Replicas = %v, want 1", dep.Spec.Replicas)
			}
		})
	}
}

func TestRBACAPIDeployment_DjangoBackendKeepsExistingDefaults(t *testing.T) {
	for _, backend := range []string{"", "django"} {
		t.Run("backend="+backend, func(t *testing.T) {
			for _, profile := range []costv1alpha1.Profile{
				costv1alpha1.ProfileSmall, costv1alpha1.ProfileMedium,
				costv1alpha1.ProfileLarge, costv1alpha1.ProfileXLarge,
			} {
				cfg := &costv1alpha1.CostManagementServiceConfig{
					ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "test"},
					Spec: costv1alpha1.CostManagementServiceConfigSpec{
						Profile: profile,
						RBAC: costv1alpha1.RBACConfig{
							Image:   costv1alpha1.ImageSpec{Repository: "rbac", Tag: "test"},
							Backend: backend,
						},
					},
				}
				r := rbacAPIContainerResources(cfg)
				assertQuantity(t, string(profile)+" memory request", r.Requests[corev1.ResourceMemory], "512Mi")
				assertQuantity(t, string(profile)+" memory limit", r.Limits[corev1.ResourceMemory], "1Gi")
				assertQuantity(t, string(profile)+" cpu request", r.Requests[corev1.ResourceCPU], "250m")
				assertQuantity(t, string(profile)+" cpu limit", r.Limits[corev1.ResourceCPU], "500m")
			}
		})
	}
}

func TestRBACAPIDeployment_ExplicitResourcesOverrideBothBackends(t *testing.T) {
	old := OperatorImage
	OperatorImage = "test-operator:latest"
	t.Cleanup(func() { OperatorImage = old })

	explicit := corev1.ResourceRequirements{
		Requests: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("10m"),
			corev1.ResourceMemory: resource.MustParse("10Mi"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("20m"),
			corev1.ResourceMemory: resource.MustParse("20Mi"),
		},
	}
	for _, backend := range []string{"go", "django", ""} {
		t.Run("backend="+backend, func(t *testing.T) {
			cfg := goBackendCfg()
			cfg.Spec.RBAC.Backend = backend
			cfg.Spec.RBAC.API.Resources = *explicit.DeepCopy()
			r := rbacAPIContainerResources(cfg)
			assertQuantity(t, "memory request", r.Requests[corev1.ResourceMemory], "10Mi")
			assertQuantity(t, "memory limit", r.Limits[corev1.ResourceMemory], "20Mi")
			assertQuantity(t, "cpu request", r.Requests[corev1.ResourceCPU], "10m")
			assertQuantity(t, "cpu limit", r.Limits[corev1.ResourceCPU], "20m")
		})
	}
}

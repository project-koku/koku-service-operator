package resources

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

const rbacAPIPort = int32(8080)

// rbacEnv returns the database and role configuration used by rbac-mini.
func rbacEnv(cfg *costv1alpha1.CostManagementServiceConfig) []corev1.EnvVar {
	dbSecret := NameDBCredentials(cfg)
	host := DatabaseHost(cfg)
	port := cfg.Spec.Database.Port
	if port == 0 {
		port = 5432
	}
	sslMode := cfg.Spec.Database.SSLMode
	if sslMode == "" {
		sslMode = "disable"
	}
	env := []corev1.EnvVar{
		EnvVal("DATABASE_NAME", rbacDBName),
		EnvFromSecret("DATABASE_USER", dbSecret, "rbac-user"),
		EnvFromSecret("DATABASE_PASSWORD", dbSecret, "rbac-password"),
		EnvVal("DATABASE_HOST", host),
		EnvVal("DATABASE_PORT", int32String(port)),
		EnvVal("PGSSLMODE", sslMode),
		// These are the applications whose roles are available on-prem.
		EnvVal("ROLE_CREATE_ALLOW_LIST", "cost-management,sources"),
	}
	return env
}

// rbacAppContainerSC is used for RBAC API and sync containers.
func rbacAppContainerSC() *corev1.SecurityContext {
	f := false
	t := true
	return &corev1.SecurityContext{
		AllowPrivilegeEscalation: &f,
		Privileged:               &f,
		RunAsNonRoot:             &t,
		Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
	}
}

// rbacJobContainerSC is rbacAppContainerSC with a read-only root filesystem,
// for one-shot rbac-mini Jobs that write no files.
func rbacJobContainerSC() *corev1.SecurityContext {
	sc := rbacAppContainerSC()
	t := true
	sc.ReadOnlyRootFilesystem = &t
	return sc
}

// waitForRBACDB blocks until the database is ready to accept RBAC connections.
func waitForRBACDB(cfg *costv1alpha1.CostManagementServiceConfig) corev1.Container {
	host := DatabaseHost(cfg)
	port := cfg.Spec.Database.Port
	if port == 0 {
		port = 5432
	}
	return waitForPostgres(host, int32String(port))
}

// -----------------------------------------------------------------------------
// RBAC API
// -----------------------------------------------------------------------------

// rbacAPIResources provides the sizing defaults for rbac-mini. Explicit
// spec.rbac.api.resources values take precedence.
func rbacAPIResources(explicit corev1.ResourceRequirements) corev1.ResourceRequirements {
	if len(explicit.Requests) > 0 || len(explicit.Limits) > 0 {
		return explicit
	}
	return res("250m", "500m", "64Mi", "128Mi")
}

// RBACAPIDeployment builds the rbac-mini API Deployment.
// Koku delegates all permission checks to this service via HTTP.
func RBACAPIDeployment(cfg *costv1alpha1.CostManagementServiceConfig) *appsv1.Deployment {
	spec := cfg.Spec.RBAC
	image := OperatorImage
	replicas := int32(1)
	if spec.API.Replicas != nil {
		replicas = *spec.API.Replicas
	}
	falseVal := false
	selLabels := SelectorLabels(cfg, "rbac-api")
	allLabels := Labels(cfg, "rbac-api")
	d := &appsv1.Deployment{
		TypeMeta: metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameRBACAPI(cfg),
			Namespace: cfg.Namespace,
			Labels:    allLabels,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: selLabels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: allLabels},
				Spec: corev1.PodSpec{
					ServiceAccountName:           NameRBACServiceAccount(cfg),
					AutomountServiceAccountToken: &falseVal,
					SecurityContext:              nonRootPodSC(),
					ImagePullSecrets:             imagePullSecrets(cfg),
					InitContainers: []corev1.Container{
						waitForRBACDB(cfg),
					},
					Containers: []corev1.Container{{
						Name:            "rbac-api",
						Image:           image,
						ImagePullPolicy: pullPolicy(cfg),
						Command:         []string{"/usr/local/bin/rbac-mini", "serve"},
						Args:            []string{"--addr", ":8080"},
						Ports: []corev1.ContainerPort{
							{Name: "http", ContainerPort: rbacAPIPort, Protocol: corev1.ProtocolTCP},
						},
						Env: rbacEnv(cfg),
						LivenessProbe: &corev1.Probe{
							ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/api/rbac/v1/status/", Port: intstr.FromString("http")}},
							InitialDelaySeconds: 30, PeriodSeconds: 20, TimeoutSeconds: 5, FailureThreshold: 5,
						},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/api/rbac/v1/status/", Port: intstr.FromString("http")}},
							InitialDelaySeconds: 15, PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3,
						},
						Resources:       rbacAPIResources(spec.API.Resources),
						SecurityContext: rbacAppContainerSC(),
					}},
				},
			},
		},
	}
	return ApplicationRollout(d)
}

// RBACAPIService exposes the RBAC API inside the cluster.
func RBACAPIService(cfg *costv1alpha1.CostManagementServiceConfig) *corev1.Service {
	return &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameRBACAPI(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "rbac-api"),
		},
		Spec: corev1.ServiceSpec{
			Selector: SelectorLabels(cfg, "rbac-api"),
			Ports:    []corev1.ServicePort{{Name: "http", Port: rbacAPIPort, Protocol: corev1.ProtocolTCP}},
		},
	}
}

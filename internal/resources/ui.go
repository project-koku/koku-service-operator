package resources

import (
	"fmt"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/intstr"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

const (
	uiProxyPort = int32(8443)
	uiAppPort   = int32(8080)
)

// NameUINginxConfigMap returns the nginx ConfigMap name for the UI.
func NameUINginxConfigMap(cfg *costv1alpha1.CostManagementServiceConfig) string {
	return cfg.Name + "-ui-nginx-config"
}

// NameUICookieSecret returns the name of the cookie secret (operator-generated).
func NameUICookieSecret(cfg *costv1alpha1.CostManagementServiceConfig) string {
	return cfg.Name + "-ui-cookie-secret"
}

// NameUIOAuthClientSecret returns the name of the OAuth client secret (user-provided).
// Uses spec.ui.oauthClientSecretRef.name when set; otherwise {name}-ui-oauth-client.
func NameUIOAuthClientSecret(cfg *costv1alpha1.CostManagementServiceConfig) string {
	if name := cfg.Spec.UI.OAuthClientSecretRef.Name; name != "" {
		return name
	}
	return cfg.Name + "-ui-oauth-client"
}

// ValidateUIOAuthClientSecret checks that the Secret has non-empty client-id and
// client-secret keys required by the UI auth sidecar.
func ValidateUIOAuthClientSecret(secret *corev1.Secret) error {
	if secret == nil {
		return fmt.Errorf("secret is nil")
	}
	id := secret.Data["client-id"]
	sec := secret.Data["client-secret"]
	if len(id) == 0 || len(sec) == 0 {
		return fmt.Errorf("secret %q must contain non-empty keys client-id and client-secret", secret.Name)
	}
	return nil
}

// NameUITLSSecret returns the name of the TLS secret auto-created by the OpenShift service CA.
func NameUITLSSecret(cfg *costv1alpha1.CostManagementServiceConfig) string {
	return cfg.Name + "-ui-tls"
}

// NameConsoleLink is the cluster-scoped ConsoleLink resource name.
func NameConsoleLink(cfg *costv1alpha1.CostManagementServiceConfig) string {
	return cfg.Name + "-cost-management"
}

// UICookieSecret generates the random HMAC key the UI auth sidecar uses to sign
// (and, on Envoy >= 1.39, derive the key that encrypts) its session cookies.
// It is created once and never regenerated (COST-7694 rotation is out of scope here).
func UICookieSecret(cfg *costv1alpha1.CostManagementServiceConfig) *corev1.Secret {
	return &corev1.Secret{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Secret"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameUICookieSecret(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "ui"),
		},
		StringData: map[string]string{
			"session-secret": randomPassword(),
		},
	}
}

// UINginxConfigMap builds the nginx config used by the UI app container.
// API calls are proxied to the Envoy gateway; static files are served locally.
// /api/me reads the identity headers the auth sidecar sets from the validated
// token; the sidecar handles /logout before requests reach nginx.
func UINginxConfigMap(cfg *costv1alpha1.CostManagementServiceConfig) *corev1.ConfigMap {
	gatewayService := NameEnvoy(cfg)

	nginx := fmt.Sprintf(`location /api/me {
  default_type application/json;
  set $is_org_admin false;
  if ($http_x_auth_request_org_admin = "true") {
    set $is_org_admin true;
  }
  return 200 "{\"username\":\"$http_x_auth_request_preferred_username\", \"email\":\"$http_x_forwarded_email\", \"is_org_admin\":$is_org_admin}";
}

location /api/ {
  proxy_pass http://%s:80;
  proxy_set_header Host $host;
  proxy_set_header X-Real-IP $remote_addr;
  proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
  proxy_http_version 1.1;
  proxy_set_header Connection "";
  proxy_read_timeout 60s;
  proxy_send_timeout 60s;
}

location / {
  root /opt/app-root/src/onprem;
  try_files $uri $uri/ /index.html;
  add_header X-Frame-Options "SAMEORIGIN";
  add_header X-Content-Type-Options "nosniff";
  add_header Referrer-Policy "strict-origin-when-cross-origin";
}

# The app shell must be revalidated on every load: a cached copy never reaches
# the auth sidecar, so a browser without a valid session would loop through
# /api/me (401) and the sign-out instead of being sent to the Keycloak login.
# Every try_files fallback above and below ends here. add_header in this
# location replaces the inherited headers, so they are repeated.
location = /index.html {
  root /opt/app-root/src/onprem;
  add_header Cache-Control "no-cache" always;
  add_header X-Frame-Options "SAMEORIGIN";
  add_header X-Content-Type-Options "nosniff";
  add_header Referrer-Policy "strict-origin-when-cross-origin";
}

location /costManagement/ {
  alias /opt/app-root/src/costManagement/;
  try_files $uri $uri/ /index.html;
}

location /sources/ {
  alias /opt/app-root/src/sources/;
  try_files $uri $uri/ /index.html;
}

location /rbac/ {
  alias /opt/app-root/src/rbac/;
  try_files $uri $uri/ /index.html;
}
`, gatewayService)

	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameUINginxConfigMap(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "ui"),
		},
		Data: map[string]string{"nginx.conf": nginx},
	}
}

// UIDeployment builds the UI Deployment: the Envoy auth sidecar (TLS, login,
// session, bearer forwarding) in front of the nginx app. clientID is the
// client-id from the UI OAuth client Secret; it is part of the sidecar config
// whose hash rolls the pods on change.
func UIDeployment(cfg *costv1alpha1.CostManagementServiceConfig, clientID string) *appsv1.Deployment {
	spec := cfg.Spec.UI
	selLabels := SelectorLabels(cfg, "ui")
	allLabels := Labels(cfg, "ui")
	replicas := ProfileReplicas(cfg, WorkloadUIAuthProxy, spec.ReplicaCount)

	authImage, _ := ImageRef(cfg.Spec.Auth.Envoy.Image)
	appImage, _ := ImageRef(spec.App.Image)

	authResources := ProfileResources(cfg, WorkloadUIAuthProxy, spec.OAuthProxy.Resources)
	appResources := ProfileResources(cfg, WorkloadUIApp, spec.App.Resources)

	vols := []corev1.Volume{
		{
			Name: "proxy-tls",
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{SecretName: NameUITLSSecret(cfg)},
			},
		},
		{
			Name: "ui-auth-config",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: NameUIAuthConfigMap(cfg)},
				},
			},
		},
		{
			Name: "ui-auth-secrets",
			VolumeSource: corev1.VolumeSource{
				Projected: &corev1.ProjectedVolumeSource{
					DefaultMode: new(int32(0o440)),
					Sources: []corev1.VolumeProjection{
						{Secret: &corev1.SecretProjection{
							LocalObjectReference: corev1.LocalObjectReference{Name: NameUIOAuthClientSecret(cfg)},
							Items:                []corev1.KeyToPath{{Key: "client-secret", Path: "client-secret"}},
						}},
						{Secret: &corev1.SecretProjection{
							LocalObjectReference: corev1.LocalObjectReference{Name: NameUICookieSecret(cfg)},
							Items:                []corev1.KeyToPath{{Key: "session-secret", Path: "hmac"}},
						}},
					},
				},
			},
		},
		{
			Name: "nginx-config",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: NameUINginxConfigMap(cfg)},
				},
			},
		},
		// Keycloak trust: system store + service CA + auth.keycloak.tls.caCertSecretName,
		// combined by the same init container the gateway uses.
		{
			Name: "ca-scripts",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: NameCACombineConfigMap(cfg)},
					Items: []corev1.KeyToPath{
						{Key: "combine-ca.sh", Path: "combine-ca.sh", Mode: new(int32(0o755))},
					},
				},
			},
		},
		{
			Name: "ca-source",
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: NameServiceCAConfigMap(cfg)},
				},
			},
		},
		{Name: "combined-ca-bundle", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		// Writable paths for nginx under readOnlyRootFilesystem.
		{Name: "nginx-tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "nginx-log", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "nginx-run", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		{Name: "tmp", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
	}
	if extra := UserCAExtraVolume(cfg); extra != nil {
		vols = append(vols, *extra)
	}

	probe := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path:   uiAuthProbePath,
				Port:   intstr.FromString("https"),
				Scheme: corev1.URISchemeHTTPS,
			},
		},
		InitialDelaySeconds: 5, PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3,
	}

	d := &appsv1.Deployment{
		TypeMeta:   metav1.TypeMeta{APIVersion: "apps/v1", Kind: "Deployment"},
		ObjectMeta: metav1.ObjectMeta{Name: NameUI(cfg), Namespace: cfg.Namespace, Labels: allLabels},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: selLabels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: allLabels,
					Annotations: map[string]string{
						"koku.costmanagement.io/ui-auth-config-hash": uiAuthConfigHash(cfg, clientID),
					},
				},
				Spec: corev1.PodSpec{
					SecurityContext:              nonRootPodSC(),
					ServiceAccountName:           NameUIServiceAccount(cfg),
					AutomountServiceAccountToken: new(false),
					ImagePullSecrets:             imagePullSecrets(cfg),
					InitContainers:               []corev1.Container{CACombineInitContainer(cfg)},
					Containers: []corev1.Container{
						{
							Name:            UIAuthContainerName,
							Image:           authImage,
							ImagePullPolicy: pullPolicy(cfg),
							Command:         []string{"/usr/local/bin/envoy"},
							Args: []string{
								"-c", uiAuthConfigDir + "/envoy.yaml",
								"--concurrency", uiAuthConcurrency,
								"--log-level", "info",
							},
							Ports:          []corev1.ContainerPort{{Name: "https", ContainerPort: uiProxyPort}},
							LivenessProbe:  probe,
							ReadinessProbe: probe,
							Resources:      authResources,
							VolumeMounts: []corev1.VolumeMount{
								{Name: "proxy-tls", MountPath: "/etc/tls/private", ReadOnly: true},
								{Name: "ui-auth-config", MountPath: uiAuthConfigDir, ReadOnly: true},
								{Name: "ui-auth-secrets", MountPath: uiAuthSecretsDir, ReadOnly: true},
								{Name: "combined-ca-bundle", MountPath: "/etc/ca-certificates", ReadOnly: true},
								{Name: "tmp", MountPath: "/tmp"},
							},
							SecurityContext: restrictedContainerSC(),
						},
						{
							Name:            "app",
							Image:           appImage,
							ImagePullPolicy: pullPolicy(cfg),
							Command:         []string{"nginx", "-g", "daemon off;"},
							Ports:           []corev1.ContainerPort{{Name: "http", ContainerPort: uiAppPort}},
							LivenessProbe: &corev1.Probe{
								ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/", Port: intstr.FromString("http")}},
								InitialDelaySeconds: 30, PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3,
							},
							ReadinessProbe: &corev1.Probe{
								ProbeHandler:        corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/", Port: intstr.FromString("http")}},
								InitialDelaySeconds: 30, PeriodSeconds: 10, TimeoutSeconds: 5, FailureThreshold: 3,
							},
							Resources: appResources,
							VolumeMounts: []corev1.VolumeMount{
								{Name: "nginx-config", MountPath: "/opt/app-root/etc/nginx.default.d/nginx.conf", SubPath: "nginx.conf"},
								{Name: "nginx-tmp", MountPath: "/var/lib/nginx/tmp"},
								{Name: "nginx-log", MountPath: "/var/log/nginx"},
								// pid /run/nginx.pid from the image's nginx.conf
								{Name: "nginx-run", MountPath: "/run"},
								{Name: "tmp", MountPath: "/tmp"},
							},
							SecurityContext: uiAppContainerSC(),
						},
					},
					Volumes: vols,
				},
			},
		},
	}
	return ApplicationRollout(d)
}

// UIService exposes the UI auth sidecar on HTTPS.
// The annotation triggers OpenShift's service CA to auto-create the TLS secret.
func UIService(cfg *costv1alpha1.CostManagementServiceConfig) *corev1.Service {
	return &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameUI(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "ui"),
			Annotations: map[string]string{
				// OpenShift service CA creates NameUITLSSecret automatically.
				"service.beta.openshift.io/serving-cert-secret-name": NameUITLSSecret(cfg),
			},
		},
		Spec: corev1.ServiceSpec{
			Selector: SelectorLabels(cfg, "ui"),
			Ports: []corev1.ServicePort{
				{Name: "https", Port: uiProxyPort, TargetPort: intstr.FromString("https"), Protocol: corev1.ProtocolTCP},
			},
		},
	}
}

// UIRoute builds the OpenShift Route that exposes the UI externally.
// TLS is reencrypt (chart parity): the router presents a valid *.apps cert to
// the browser, then re-encrypts to the auth sidecar on 8443 (service CA). Passthrough
// would expose the service-CA cert on the public hostname, so OIDC callback
// from Keycloak never completes in real browsers / Playwright.
func UIRoute(cfg *costv1alpha1.CostManagementServiceConfig) *unstructured.Unstructured {
	host := UIHost(cfg)
	if host == "" {
		return nil // defer until cluster domain is discovered or set on spec.global
	}

	route := &unstructured.Unstructured{}
	route.SetGroupVersionKind(schema.GroupVersionKind{
		Group: "route.openshift.io", Version: "v1", Kind: "Route",
	})
	route.SetName(cfg.Name + "-ui")
	route.SetNamespace(cfg.Namespace)
	route.SetLabels(Labels(cfg, "ui"))

	_ = unstructured.SetNestedField(route.Object, host, "spec", "host")
	// RouteTargetReference has no "port" field — use spec.port.targetPort (same as GatewayAPIRoute).
	_ = unstructured.SetNestedMap(route.Object, map[string]any{
		"kind":   "Service",
		"name":   NameUI(cfg),
		"weight": int64(100),
	}, "spec", "to")
	_ = unstructured.SetNestedField(route.Object, "https", "spec", "port", "targetPort")
	_ = unstructured.SetNestedMap(route.Object, map[string]any{
		"termination":                   "reencrypt",
		"insecureEdgeTerminationPolicy": "Redirect",
	}, "spec", "tls")
	return route
}

// ConsoleLink builds the cluster-scoped ConsoleLink that adds Cost Management
// to the OpenShift Application Menu.
// NOTE: cluster-scoped — no ownerRef; cleaned up via the CR finalizer (COST-7681).
func ConsoleLink(cfg *costv1alpha1.CostManagementServiceConfig) *unstructured.Unstructured {
	href := ""
	if host := UIHost(cfg); host != "" {
		href = "https://" + host + "/"
	}

	cl := &unstructured.Unstructured{}
	cl.SetGroupVersionKind(schema.GroupVersionKind{
		Group: "console.openshift.io", Version: "v1", Kind: "ConsoleLink",
	})
	cl.SetName(NameConsoleLink(cfg))
	cl.SetLabels(Labels(cfg, "ui"))

	_ = unstructured.SetNestedField(cl.Object, "ApplicationMenu", "spec", "location")
	_ = unstructured.SetNestedField(cl.Object, "Cost Management", "spec", "text")
	_ = unstructured.SetNestedField(cl.Object, href, "spec", "href")
	_ = unstructured.SetNestedField(cl.Object, map[string]any{
		"section":  "Red Hat Applications",
		"imageURL": "static/assets/public/imgs/logos/redhat.svg",
	}, "spec", "applicationMenu")

	return cl
}

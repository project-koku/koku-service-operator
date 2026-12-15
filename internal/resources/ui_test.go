package resources

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

const testUIClientID = "cost-management-ui"

func uiTestCfg() *costv1alpha1.CostManagementServiceConfig {
	cfg := testCfg()
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.example.com"}
	cfg.Spec.UI = costv1alpha1.UIConfig{
		ReplicaCount: ptr.To[int32](1),
		App: costv1alpha1.UIAppSpec{
			Image: costv1alpha1.ImageSpec{
				Repository: "quay.io/insights-onprem/koku-ui-onprem",
				Tag:        "2f23c646581028bd385856b6713e6bf367baf953",
			},
		},
	}
	return cfg
}

func TestUIDeploymentServiceAccount(t *testing.T) {
	dep := UIDeployment(uiTestCfg(), testUIClientID)
	spec := dep.Spec.Template.Spec
	if spec.ServiceAccountName != NameUIServiceAccount(uiTestCfg()) {
		t.Errorf("ServiceAccountName = %q, want %q", spec.ServiceAccountName, NameUIServiceAccount(uiTestCfg()))
	}
	if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
		t.Errorf("AutomountServiceAccountToken = %v, want false", spec.AutomountServiceAccountToken)
	}
}

func TestUIDeploymentAuthProxyUsesGatewayImage(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Spec.UI.OAuthProxy.Image = costv1alpha1.ImageSpec{Repository: "registry.redhat.io/rhceph/oauth2-proxy-rhel9", Tag: "v7.6.0"} //nolint:staticcheck // SA1019: asserts the deprecated field is ignored
	dep := UIDeployment(cfg, testUIClientID)
	want, _ := ImageRef(cfg.Spec.Auth.Envoy.Image)
	auth := containerByName(t, dep.Spec.Template.Spec.Containers, "auth-proxy")
	if auth.Image != want {
		t.Errorf("auth-proxy image = %q, want gateway image %q (deprecated oauthProxy.image ignored)", auth.Image, want)
	}
	for _, c := range dep.Spec.Template.Spec.Containers {
		if c.Name == "oauth-proxy" {
			t.Fatal("oauth-proxy container must be gone")
		}
	}
	if !slices.Equal(auth.Command, []string{"/usr/local/bin/envoy"}) {
		t.Errorf("command = %q", auth.Command)
	}
	if !slices.Contains(auth.Args, "/etc/envoy/envoy.yaml") || !slices.Contains(auth.Args, "--concurrency") {
		t.Errorf("args = %q, want -c /etc/envoy/envoy.yaml and --concurrency", auth.Args)
	}
}

func TestUIDeployment_EmptyGatewayImageHasNoFallback(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Spec.Auth.Envoy.Image = costv1alpha1.ImageSpec{}
	auth := containerByName(t, UIDeployment(cfg, testUIClientID).Spec.Template.Spec.Containers, "auth-proxy")
	if auth.Image != "" {
		t.Errorf("empty gateway image = %q, want empty (no catalog default)", auth.Image)
	}
}

func TestUIDeploymentAuthProxySecurityContext(t *testing.T) {
	auth := containerByName(t, UIDeployment(uiTestCfg(), testUIClientID).Spec.Template.Spec.Containers, "auth-proxy")
	sc := auth.SecurityContext
	if sc == nil {
		t.Fatal("auth-proxy SecurityContext is nil")
		return
	}
	// RunAsUser must be absent — restricted-v2 SCC injects the namespace UID.
	if sc.RunAsUser != nil {
		t.Errorf("auth-proxy RunAsUser = %d; want nil (no hardcoded UID)", *sc.RunAsUser)
	}
	if sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem {
		t.Error("auth-proxy must use a read-only root filesystem")
	}
	if sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Error("auth-proxy must not allow privilege escalation")
	}
}

// TestUIDeploymentAuthProxyMounts checks the sidecar gets its config, the
// serving cert, the combined Keycloak CA bundle, and only the two Secret keys
// it needs (client-secret, cookie HMAC) — never the whole Secrets.
func TestUIDeploymentAuthProxyMounts(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Spec.UI.OAuthClientSecretRef = corev1.LocalObjectReference{Name: "custom-oauth"}
	cfg.Spec.Auth.Keycloak.TLS.CACertSecretName = "keycloak-ingress-ca"
	dep := UIDeployment(cfg, testUIClientID)
	auth := containerByName(t, dep.Spec.Template.Spec.Containers, "auth-proxy")
	mounts := map[string]string{}
	for _, m := range auth.VolumeMounts {
		mounts[m.MountPath] = m.Name
	}
	for path, vol := range map[string]string{
		"/etc/envoy": "ui-auth-config", "/etc/ui-auth": "ui-auth-secrets",
		"/etc/tls/private": "proxy-tls", "/etc/ca-certificates": "combined-ca-bundle", "/tmp": "tmp",
	} {
		if mounts[path] != vol {
			t.Errorf("mount %s = %q, want %q", path, mounts[path], vol)
		}
	}

	vols := map[string]corev1.Volume{}
	for _, v := range dep.Spec.Template.Spec.Volumes {
		vols[v.Name] = v
	}
	if cm := vols["ui-auth-config"].ConfigMap; cm == nil || cm.Name != NameUIAuthConfigMap(cfg) {
		t.Errorf("ui-auth-config volume = %+v", vols["ui-auth-config"])
	}
	proj := vols["ui-auth-secrets"].Projected
	if proj == nil || len(proj.Sources) != 2 {
		t.Fatalf("ui-auth-secrets must project two Secret keys, got %+v", vols["ui-auth-secrets"])
	}
	got := map[string]string{}
	for _, src := range proj.Sources {
		if src.Secret == nil || len(src.Secret.Items) != 1 {
			t.Fatalf("projection must select exactly one key: %+v", src)
		}
		it := src.Secret.Items[0]
		got[it.Path] = src.Secret.Name + "/" + it.Key
	}
	if got["client-secret"] != "custom-oauth/client-secret" || got["hmac"] != NameUICookieSecret(cfg)+"/session-secret" {
		t.Errorf("projected secrets = %v", got)
	}
	if vols[caExtraVolumeName].Projected == nil {
		t.Error("auth.keycloak.tls.caCertSecretName must be projected for the CA bundle")
	}
	inits := dep.Spec.Template.Spec.InitContainers
	if len(inits) != 1 || inits[0].Name != "prepare-ca-bundle" {
		t.Errorf("init containers = %+v, want prepare-ca-bundle", inits)
	}
}

func TestUIDeploymentAuthProxyProbe(t *testing.T) {
	auth := containerByName(t, UIDeployment(uiTestCfg(), testUIClientID).Spec.Template.Spec.Containers, "auth-proxy")
	for name, p := range map[string]*corev1.Probe{"readiness": auth.ReadinessProbe, "liveness": auth.LivenessProbe} {
		if p == nil || p.HTTPGet == nil || p.HTTPGet.Path != "/ping" || p.HTTPGet.Scheme != corev1.URISchemeHTTPS {
			t.Errorf("%s probe = %+v, want HTTPS GET /ping", name, p)
		}
	}
}

// TestUIDeploymentConfigHashTracksClientID verifies a new client ID (or any
// rendered config change) rolls the UI pods; Envoy reads its bootstrap once.
func TestUIDeploymentConfigHashTracksClientID(t *testing.T) {
	cfg := uiTestCfg()
	const key = "koku.costmanagement.io/ui-auth-config-hash"
	a := UIDeployment(cfg, "client-a").Spec.Template.Annotations[key]
	b := UIDeployment(cfg, "client-b").Spec.Template.Annotations[key]
	if a == "" || a == b {
		t.Errorf("config hash a=%q b=%q, want non-empty and different", a, b)
	}
	cfg.Spec.Auth.Keycloak.IssuerURL = "https://keycloak.apps.example.com"
	if c := UIDeployment(cfg, "client-a").Spec.Template.Annotations[key]; c == a {
		t.Error("issuer change must change the config hash")
	}
}

func TestUIDeploymentAppHasWritableNginxPaths(t *testing.T) {
	dep := UIDeployment(uiTestCfg(), testUIClientID)
	app := containerByName(t, dep.Spec.Template.Spec.Containers, "app")

	mounts := map[string]string{}
	for _, m := range app.VolumeMounts {
		mounts[m.MountPath] = m.Name
	}
	for _, path := range []string{"/var/lib/nginx/tmp", "/var/log/nginx", "/tmp", "/run"} {
		if mounts[path] == "" {
			t.Errorf("app missing VolumeMount for %s (needed with readOnlyRootFilesystem)", path)
		}
	}

	vols := map[string]bool{}
	for _, v := range dep.Spec.Template.Spec.Volumes {
		if v.EmptyDir != nil {
			vols[v.Name] = true
		}
	}
	for _, name := range []string{mounts["/var/lib/nginx/tmp"], mounts["/var/log/nginx"], mounts["/tmp"]} {
		if name == "" {
			continue
		}
		if !vols[name] {
			t.Errorf("volume %q for nginx writable path is not emptyDir", name)
		}
	}

	sc := app.SecurityContext
	if sc == nil {
		t.Error("app SecurityContext is nil")
	} else if sc.RunAsUser != nil {
		t.Errorf("app RunAsUser = %d; want nil (no hardcoded UID)", *sc.RunAsUser)
	}
}

func TestNameUIOAuthClientSecretDefaultAndOverride(t *testing.T) {
	cfg := uiTestCfg()
	if got := NameUIOAuthClientSecret(cfg); got != "cost-management-ui-oauth-client" {
		t.Errorf("default NameUIOAuthClientSecret = %q", got)
	}
	cfg.Spec.UI.OAuthClientSecretRef = corev1.LocalObjectReference{Name: "my-ui-oauth"}
	if got := NameUIOAuthClientSecret(cfg); got != "my-ui-oauth" {
		t.Errorf("override NameUIOAuthClientSecret = %q", got)
	}
}

func TestValidateUIOAuthClientSecret(t *testing.T) {
	if err := ValidateUIOAuthClientSecret(nil); err == nil {
		t.Fatal("expected error for nil secret")
	}
	empty := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "s"}, Data: map[string][]byte{}}
	if err := ValidateUIOAuthClientSecret(empty); err == nil {
		t.Fatal("expected error for missing keys")
	}
	partial := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "s"},
		Data:       map[string][]byte{"client-id": []byte("id")},
	}
	if err := ValidateUIOAuthClientSecret(partial); err == nil {
		t.Fatal("expected error for missing client-secret")
	}
	ok := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "s"},
		Data: map[string][]byte{
			"client-id":     []byte("id"),
			"client-secret": []byte("sec"),
		},
	}
	if err := ValidateUIOAuthClientSecret(ok); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUIDeploymentProfileResources(t *testing.T) {
	tests := []struct {
		name       string
		profile    costv1alpha1.Profile
		wantCPUReq string
		wantMemReq string
		wantCPULim string
		wantMemLim string
	}{
		{"unset", "", "50m", "64Mi", "100m", "128Mi"},
		{"small", costv1alpha1.ProfileSmall, "50m", "64Mi", "100m", "128Mi"},
		{"medium", costv1alpha1.ProfileMedium, "50m", "64Mi", "100m", "128Mi"},
		{"large", costv1alpha1.ProfileLarge, "50m", "64Mi", "100m", "128Mi"},
		{"xlarge", costv1alpha1.ProfileXLarge, "50m", "64Mi", "100m", "128Mi"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := uiTestCfg()
			cfg.Spec.Profile = tt.profile
			dep := UIDeployment(cfg, testUIClientID)
			for _, name := range []string{"auth-proxy", "app"} {
				c := containerByName(t, dep.Spec.Template.Spec.Containers, name)
				assertQuantity(t, name+" cpu request", c.Resources.Requests[corev1.ResourceCPU], tt.wantCPUReq)
				assertQuantity(t, name+" memory request", c.Resources.Requests[corev1.ResourceMemory], tt.wantMemReq)
				assertQuantity(t, name+" cpu limit", c.Resources.Limits[corev1.ResourceCPU], tt.wantCPULim)
				assertQuantity(t, name+" memory limit", c.Resources.Limits[corev1.ResourceMemory], tt.wantMemLim)
			}
		})
	}
}

func TestUIDeploymentHonorsResourceOverrides(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Spec.Profile = costv1alpha1.ProfileLarge
	cfg.Spec.UI.OAuthProxy.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("200m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("300m"), corev1.ResourceMemory: resource.MustParse("512Mi")},
	}
	cfg.Spec.UI.App.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("10m"), corev1.ResourceMemory: resource.MustParse("32Mi")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("20m"), corev1.ResourceMemory: resource.MustParse("64Mi")},
	}
	dep := UIDeployment(cfg, testUIClientID)
	proxy := containerByName(t, dep.Spec.Template.Spec.Containers, "auth-proxy")
	assertQuantity(t, "auth-proxy cpu request", proxy.Resources.Requests[corev1.ResourceCPU], "200m")
	assertQuantity(t, "auth-proxy cpu limit", proxy.Resources.Limits[corev1.ResourceCPU], "300m")
	app := containerByName(t, dep.Spec.Template.Spec.Containers, "app")
	assertQuantity(t, "app cpu request", app.Resources.Requests[corev1.ResourceCPU], "10m")
	assertQuantity(t, "app cpu limit", app.Resources.Limits[corev1.ResourceCPU], "20m")
}

func TestUIDeploymentHonorsRequestsOnlyOverride(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Spec.Profile = costv1alpha1.ProfileLarge
	cfg.Spec.UI.OAuthProxy.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("200m"), corev1.ResourceMemory: resource.MustParse("256Mi")},
	}
	dep := UIDeployment(cfg, testUIClientID)
	proxy := containerByName(t, dep.Spec.Template.Spec.Containers, "auth-proxy")
	assertQuantity(t, "auth-proxy cpu request", proxy.Resources.Requests[corev1.ResourceCPU], "200m")
	assertQuantity(t, "auth-proxy memory request", proxy.Resources.Requests[corev1.ResourceMemory], "256Mi")
	if len(proxy.Resources.Limits) != 0 {
		t.Errorf("auth-proxy limits = %v, want empty (do not fill profile limits)", proxy.Resources.Limits)
	}
}

func assertQuantity(t *testing.T, label string, got resource.Quantity, want string) {
	t.Helper()
	if got.Cmp(resource.MustParse(want)) != 0 {
		t.Errorf("%s = %s, want %s", label, got.String(), want)
	}
}

func TestUICookieSecret(t *testing.T) {
	cfg := uiTestCfg()
	secret := UICookieSecret(cfg)
	if secret.Name != NameUICookieSecret(cfg) {
		t.Errorf("Name = %q, want %q", secret.Name, NameUICookieSecret(cfg))
	}
	if secret.Labels[labelComponent] != "ui" {
		t.Errorf("component label = %q", secret.Labels[labelComponent])
	}
	val := secret.StringData["session-secret"]
	if val == "" {
		t.Error("session-secret must be non-empty")
	}
}

func TestUINginxConfigMap(t *testing.T) {
	cfg := uiTestCfg()
	cm := UINginxConfigMap(cfg)
	nginx := cm.Data["nginx.conf"]
	wantProxy := fmt.Sprintf("proxy_pass http://%s:80", NameEnvoy(cfg))
	if !strings.Contains(nginx, wantProxy) {
		t.Errorf("nginx config missing %q", wantProxy)
	}
	if !strings.Contains(nginx, "location /api/") {
		t.Error("nginx config missing /api/ location")
	}
	if !strings.Contains(nginx, "$http_x_auth_request_preferred_username") || !strings.Contains(nginx, "$http_x_forwarded_email") {
		t.Error("nginx /api/me must read the identity headers set by the auth sidecar")
	}
	for _, want := range []string{
		"set $is_org_admin false;",
		`if ($http_x_auth_request_org_admin = "true")`,
		"set $is_org_admin true;",
		`\"is_org_admin\":$is_org_admin}`,
	} {
		if !strings.Contains(nginx, want) {
			t.Errorf("nginx /api/me missing %q", want)
		}
	}
	// The app shell is revalidated on every load, with the security headers
	// repeated (add_header in a location replaces the inherited ones).
	shell := nginx[strings.Index(nginx, "location = /index.html {"):]
	shell = shell[:strings.Index(shell, "}")]
	for _, want := range []string{
		`add_header Cache-Control "no-cache" always;`,
		`add_header X-Frame-Options "SAMEORIGIN";`,
		`add_header X-Content-Type-Options "nosniff";`,
		`add_header Referrer-Policy "strict-origin-when-cross-origin";`,
		"root /opt/app-root/src/onprem;",
	} {
		if !strings.Contains(shell, want) {
			t.Errorf("index.html location missing %q:\n%s", want, shell)
		}
	}
	if strings.Contains(nginx, "/logout") || strings.Contains(nginx, "/oauth2/") {
		t.Error("nginx must not handle /logout or /oauth2/*: the auth sidecar intercepts them")
	}
}

func TestUIService(t *testing.T) {
	cfg := uiTestCfg()
	svc := UIService(cfg)
	if svc.Name != NameUI(cfg) {
		t.Errorf("Name = %q", svc.Name)
	}
	if len(svc.Spec.Ports) != 1 {
		t.Fatalf("ports = %+v", svc.Spec.Ports)
	}
	port := svc.Spec.Ports[0]
	if port.Name != "https" || port.Port != uiProxyPort {
		t.Errorf("port = %+v, want https/%d", port, uiProxyPort)
	}
	wantAnnot := NameUITLSSecret(cfg)
	if got := svc.Annotations["service.beta.openshift.io/serving-cert-secret-name"]; got != wantAnnot {
		t.Errorf("serving-cert annotation = %q, want %q", got, wantAnnot)
	}
}

func TestUIRoute_NilWithoutClusterDomain(t *testing.T) {
	cfg := testCfg()
	if UIRoute(cfg) != nil {
		t.Error("expected nil Route when cluster domain is missing")
	}
}

func TestUIRoute_GlobalClusterDomainFallback(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Status.DiscoveredConfig = nil
	cfg.Spec.Global.ClusterDomain = "apps.from-spec.example.com"

	route := UIRoute(cfg)
	if route == nil {
		t.Fatal("expected Route when spec.global.clusterDomain is set")
	}
	wantHost := fmt.Sprintf("%s-ui-%s.%s", cfg.Name, cfg.Namespace, "apps.from-spec.example.com")
	host, found, err := unstructured.NestedString(route.Object, "spec", "host")
	if err != nil || !found {
		t.Fatalf("spec.host missing: found=%v err=%v", found, err)
	}
	if host != wantHost {
		t.Errorf("spec.host = %q, want %q", host, wantHost)
	}
	term, _, _ := unstructured.NestedString(route.Object, "spec", "tls", "termination")
	if term != "reencrypt" {
		t.Errorf("tls.termination = %q, want reencrypt", term)
	}

	cl := ConsoleLink(cfg)
	href, found, err := unstructured.NestedString(cl.Object, "spec", "href")
	if err != nil || !found {
		t.Fatalf("ConsoleLink spec.href missing: found=%v err=%v", found, err)
	}
	wantHref := fmt.Sprintf("https://%s/", wantHost)
	if href != wantHref {
		t.Errorf("ConsoleLink href = %q, want %q", href, wantHref)
	}

	wantRedirect := "https://" + wantHost + "/oauth2/callback"
	if got := oauth2Config(t, UIAuthYAML(cfg, testUIClientID))["redirect_uri"]; got != wantRedirect {
		t.Errorf("auth sidecar redirect_uri = %v, want %q", got, wantRedirect)
	}

	// Discovered domain wins over spec.global when both are set.
	cfg.Status.DiscoveredConfig = &costv1alpha1.DiscoveredConfig{ClusterDomain: "apps.discovered.example.com"}
	route = UIRoute(cfg)
	host, _, _ = unstructured.NestedString(route.Object, "spec", "host")
	wantDiscovered := fmt.Sprintf("%s-ui-%s.%s", cfg.Name, cfg.Namespace, "apps.discovered.example.com")
	if host != wantDiscovered {
		t.Errorf("discovered must win: spec.host = %q, want %q", host, wantDiscovered)
	}
}

func TestUIRoute_Spec(t *testing.T) {
	cfg := uiTestCfg()
	route := UIRoute(cfg)
	if route == nil {
		t.Fatal("expected Route when cluster domain is set")
		return
	}
	if route.GroupVersionKind() != routeGVK {
		t.Errorf("GVK = %v, want %v", route.GroupVersionKind(), routeGVK)
	}
	wantHost := fmt.Sprintf("%s-ui-%s.%s", cfg.Name, cfg.Namespace, cfg.Status.DiscoveredConfig.ClusterDomain)
	host, _, _ := unstructured.NestedString(route.Object, "spec", "host")
	if host != wantHost {
		t.Errorf("spec.host = %q, want %q", host, wantHost)
	}
	svc, _, _ := unstructured.NestedString(route.Object, "spec", "to", "name")
	if svc != NameUI(cfg) {
		t.Errorf("spec.to.name = %q, want %q", svc, NameUI(cfg))
	}
	targetPort, _, _ := unstructured.NestedString(route.Object, "spec", "port", "targetPort")
	if targetPort != "https" {
		t.Errorf("spec.port.targetPort = %q, want https", targetPort)
	}
	term, _, _ := unstructured.NestedString(route.Object, "spec", "tls", "termination")
	if term != "reencrypt" {
		t.Errorf("tls.termination = %q, want reencrypt", term)
	}
}

func containerByName(t *testing.T, containers []corev1.Container, name string) corev1.Container {
	t.Helper()
	for i := range containers {
		if containers[i].Name == name {
			return containers[i]
		}
	}
	t.Fatalf("container %q not found", name)
	return corev1.Container{}
}

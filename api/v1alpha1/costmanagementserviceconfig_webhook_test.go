package v1alpha1

import (
	"strings"
	"testing"
)

func TestCostManagementServiceConfigValidate_RequiresAuthKeycloakURL(t *testing.T) {
	t.Parallel()

	cfg := &CostManagementServiceConfig{}
	err := cfg.validateCostManagementServiceConfig()
	if err == nil {
		t.Fatal("expected validation error for missing spec.auth.keycloak.url")
	}
	if !strings.Contains(err.Error(), "spec.auth.keycloak.url") {
		t.Fatalf("expected auth.keycloak.url validation error, got %v", err)
	}
}

func TestCostManagementServiceConfigValidate_RejectsAuthKeycloakURLWithoutScheme(t *testing.T) {
	t.Parallel()

	cfg := &CostManagementServiceConfig{
		Spec: CostManagementServiceConfigSpec{
			Auth: AuthConfig{
				Keycloak: KeycloakSpec{
					URL: "keycloak.example.com",
				},
			},
		},
	}
	err := cfg.validateCostManagementServiceConfig()
	if err == nil {
		t.Fatal("expected validation error for auth.keycloak.url without scheme")
	}
	if !strings.Contains(err.Error(), "spec.auth.keycloak.url") {
		t.Fatalf("expected auth.keycloak.url validation error, got %v", err)
	}
}

func TestCostManagementServiceConfigValidate_RequiresKeycloakSyncSecretNameWhenEnabled(t *testing.T) {
	t.Parallel()

	cfg := &CostManagementServiceConfig{
		Spec: CostManagementServiceConfigSpec{
			Auth: AuthConfig{
				Keycloak: KeycloakSpec{
					URL: "https://keycloak.example.com",
				},
			},
			RBAC: RBACConfig{
				KeycloakSync: KeycloakSyncSpec{
					Enabled: true,
				},
			},
		},
	}
	err := cfg.validateCostManagementServiceConfig()
	if err == nil {
		t.Fatal("expected validation error for missing rbac.keycloakSync.clientSecretRef.name")
	}
	if !strings.Contains(err.Error(), "spec.rbac.keycloakSync.clientSecretRef.name") {
		t.Fatalf("expected keycloakSync clientSecretRef.name validation error, got %v", err)
	}
}

func TestCostManagementServiceConfigValidate_RequiresObjectStorageEndpointAndBucketWhenSecretProvided(t *testing.T) {
	t.Parallel()

	cfg := &CostManagementServiceConfig{
		Spec: CostManagementServiceConfigSpec{
			Auth: AuthConfig{
				Keycloak: KeycloakSpec{
					URL: "https://keycloak.example.com",
				},
			},
			ObjectStorage: ObjectStorageConfig{
				SecretName: "my-s3-credentials",
			},
		},
	}

	err := cfg.validateCostManagementServiceConfig()
	if err == nil {
		t.Fatal("expected validation error for incomplete explicit object storage config")
	}
	if !strings.Contains(err.Error(), "spec.objectStorage.endpoint") {
		t.Fatalf("expected objectStorage.endpoint validation error, got %v", err)
	}
	if !strings.Contains(err.Error(), "spec.objectStorage.buckets.koku") {
		t.Fatalf("expected objectStorage.buckets.koku validation error, got %v", err)
	}
	// buckets.ingress is optional (inherits koku), so it must NOT be required here.
	if strings.Contains(err.Error(), "spec.objectStorage.buckets.ingress") {
		t.Fatalf("buckets.ingress must be optional, but validation required it: %v", err)
	}
}

func TestCostManagementServiceConfigValidate_AcceptsValidBYOIConfigWithoutIngressBucket(t *testing.T) {
	t.Parallel()

	// A complete BYOI object-storage config that omits buckets.ingress must be
	// accepted: ingress uploads inherit buckets.koku. This is the positive
	// counterpart to the "ingress is optional" assertion and guards against
	// future validation that over-tightens and rejects valid BYOI CRs.
	cfg := &CostManagementServiceConfig{
		Spec: CostManagementServiceConfigSpec{
			Auth: AuthConfig{
				Keycloak: KeycloakSpec{
					URL: "https://keycloak.example.com",
				},
			},
			ObjectStorage: ObjectStorageConfig{
				Endpoint:   "s3.example.com",
				SecretName: "my-s3-credentials",
				Buckets: ObjectStorageBucketsSpec{
					Koku: "koku-bucket",
				},
			},
		},
	}

	if err := cfg.validateCostManagementServiceConfig(); err != nil {
		t.Fatalf("valid BYOI config with buckets.ingress omitted must pass, got %v", err)
	}
}

func TestCostManagementServiceConfigValidate_KeycloakURLProducesSingleError(t *testing.T) {
	t.Parallel()

	// Regression guard: validateKeycloakURL is the single canonical check. A
	// prior duplicate inline block reported the same missing URL twice; assert
	// the path appears exactly once so that duplication cannot silently return.
	cfg := &CostManagementServiceConfig{}
	err := cfg.validateCostManagementServiceConfig()
	if err == nil {
		t.Fatal("expected validation error for missing spec.auth.keycloak.url")
	}
	if got := strings.Count(err.Error(), "spec.auth.keycloak.url"); got != 1 {
		t.Fatalf("expected exactly one spec.auth.keycloak.url error, got %d: %v", got, err)
	}
}

func TestCostManagementServiceConfigWebhook_WarnsOnDeprecatedOAuthProxyImage(t *testing.T) {
	t.Parallel()

	cfg := &CostManagementServiceConfig{}
	cfg.Spec.Auth.Keycloak.URL = "https://keycloak.example.com"
	// The CRD defaults the cookie fields; they must not produce a warning on
	// every update.
	cfg.Spec.UI.OAuthProxy.CookieExpire, cfg.Spec.UI.OAuthProxy.CookieRefresh = "720h", "4m"
	warnings, err := cfg.ValidateUpdate(t.Context(), cfg, cfg)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("cookie fields only: warnings=%v err=%v, want none", warnings, err)
	}

	cfg.Spec.UI.OAuthProxy.Image = ImageSpec{Repository: "registry.redhat.io/rhceph/oauth2-proxy-rhel9", Tag: "v7.6.0"}
	for name, validate := range map[string]func() ([]string, error){
		"create": func() ([]string, error) { return cfg.ValidateCreate(t.Context(), cfg) },
		"update": func() ([]string, error) { return cfg.ValidateUpdate(t.Context(), cfg, cfg) },
	} {
		warnings, err := validate()
		if err != nil {
			t.Fatalf("%s: unexpected error %v", name, err)
		}
		if len(warnings) != 1 || !strings.Contains(warnings[0], "spec.ui.oauthProxy.image") {
			t.Errorf("%s warnings = %v, want one oauthProxy.image deprecation warning", name, warnings)
		}
	}
}

// The UI auth sidecar runs spec.auth.envoy.image and needs Envoy >= 1.39. An
// explicit image overrides the release image under every policy, so admission
// warns about known-older images.
func TestCostManagementServiceConfigWebhook_WarnsOnEnvoyTooOldForUI(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		repo, tag string
		warn      bool
	}{
		{"registry.redhat.io/openshift-service-mesh/proxyv2-rhel9", "2.6", true},
		{"docker.io/envoyproxy/envoy", "v1.32.13", true},
		{"envoyproxy/envoy", "distroless-v1.38.2", true},
		{"docker.io/envoyproxy/envoy", "v1.39.6", false},
		{"registry.redhat.io/openshift-service-mesh/istio-proxyv2-rhel9", "1.31.4", false},
		{"", "", false},
	} {
		cfg := &CostManagementServiceConfig{}
		cfg.Spec.Auth.Keycloak.URL = "https://keycloak.example.com"
		cfg.Spec.Auth.Envoy.Image = ImageSpec{Repository: tc.repo, Tag: tc.tag}
		warnings, err := cfg.ValidateCreate(t.Context(), cfg)
		if err != nil {
			t.Fatalf("%s:%s: unexpected error %v", tc.repo, tc.tag, err)
		}
		got := len(warnings) == 1 && strings.Contains(warnings[0], "spec.auth.envoy.image")
		if got != tc.warn || (!tc.warn && len(warnings) != 0) {
			t.Errorf("%s:%s warnings = %v, want warning=%v", tc.repo, tc.tag, warnings, tc.warn)
		}
	}
}

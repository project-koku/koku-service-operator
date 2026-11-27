package resources

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

// assertValidYAMLWithStringAudiences unmarshals the full EnvoyYAML output,
// walks the YAML to find the audiences list, and asserts every entry is a
// plain string — not a map (which would indicate YAML injection turned a
// list entry like "evil:" into {evil: nil}).
func assertValidYAMLWithStringAudiences(t *testing.T, yamlStr string) {
	t.Helper()

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(yamlStr), &doc); err != nil {
		t.Fatalf("EnvoyYAML output is not valid YAML: %v", err)
	}

	// Walk: static_resources → listeners[0] → filter_chains[0] → filters[0]
	//       → typed_config → http_filters → (jwt_authn) → typed_config
	//       → providers → keycloak → audiences
	audiences := yamlWalk(doc,
		"static_resources", "listeners", 0, "filter_chains", 0,
		"filters", 0, "typed_config", "http_filters",
	)
	if audiences == nil {
		t.Fatal("could not walk YAML to http_filters")
		return
	}

	filters, ok := audiences.([]any)
	if !ok {
		t.Fatalf("http_filters is %T, want []any", audiences)
	}

	for _, f := range filters {
		fm, ok := f.(map[string]any)
		if !ok {
			continue
		}
		tc, ok := fm["typed_config"].(map[string]any)
		if !ok {
			continue
		}
		providers, ok := tc["providers"].(map[string]any)
		if !ok {
			continue
		}
		kc, ok := providers["keycloak"].(map[string]any)
		if !ok {
			continue
		}
		audList, ok := kc["audiences"].([]any)
		if !ok {
			t.Fatalf("audiences is %T, want []any", kc["audiences"])
		}
		for i, a := range audList {
			if _, ok := a.(string); !ok {
				t.Errorf("audiences[%d] is %T (%v), want string — YAML injection turned a list entry into a map", i, a, a)
			}
		}
		return
	}
	t.Fatal("could not find keycloak provider with audiences in YAML")
}

// yamlWalk navigates a nested map/slice structure by keys (string) and
// indices (int). Returns nil if any step fails.
func yamlWalk(v any, path ...any) any {
	for _, step := range path {
		switch s := step.(type) {
		case string:
			m, ok := v.(map[string]any)
			if !ok {
				return nil
			}
			v = m[s]
		case int:
			sl, ok := v.([]any)
			if !ok || s >= len(sl) {
				return nil
			}
			v = sl[s]
		default:
			return nil
		}
	}
	return v
}

func testCfg() *costv1alpha1.CostManagementServiceConfig {
	return &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "cost-onprem"},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			Auth: costv1alpha1.AuthConfig{
				Keycloak: costv1alpha1.KeycloakSpec{
					URL:       "https://keycloak.keycloak.svc.cluster.local:8443",
					Realm:     "kubernetes",
					Audiences: []string{"cost-management-operator", "cost-management-ui"},
				},
				Envoy: costv1alpha1.EnvoySpec{
					Replicas: ptr.To[int32](2),
					Image: costv1alpha1.ImageSpec{
						Repository: "registry.redhat.io/openshift-service-mesh/proxyv2-rhel9",
						Tag:        "2.6",
					},
				},
			},
		},
	}
}

func TestKeycloakIssuerAndJWKS(t *testing.T) {
	cfg := testCfg()
	wantIssuer := "https://keycloak.keycloak.svc.cluster.local:8443/realms/kubernetes"
	if got := KeycloakIssuerURL(cfg); got != wantIssuer {
		t.Errorf("KeycloakIssuerURL = %q, want %q", got, wantIssuer)
	}
	wantJWKS := wantIssuer + "/protocol/openid-connect/certs"
	if got := KeycloakJWKSURL(cfg); got != wantJWKS {
		t.Errorf("KeycloakJWKSURL = %q, want %q", got, wantJWKS)
	}
}

func TestKeycloakIssuerURLOverrideKeepsInClusterJWKS(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Keycloak.URL = "http://keycloak-service.keycloak.svc.cluster.local:8080"
	cfg.Spec.Auth.Keycloak.IssuerURL = "https://keycloak.apps.example.com"
	cfg.Spec.Auth.Keycloak.Realm = "kubernetes"

	wantIssuer := "https://keycloak.apps.example.com/realms/kubernetes"
	if got := KeycloakIssuerURL(cfg); got != wantIssuer {
		t.Errorf("KeycloakIssuerURL = %q, want %q", got, wantIssuer)
	}
	wantJWKS := "http://keycloak-service.keycloak.svc.cluster.local:8080/realms/kubernetes/protocol/openid-connect/certs"
	if got := KeycloakJWKSURL(cfg); got != wantJWKS {
		t.Errorf("KeycloakJWKSURL = %q, want %q", got, wantJWKS)
	}

	yaml := EnvoyYAML(cfg)
	if !strings.Contains(yaml, "issuer: "+wantIssuer) {
		t.Errorf("EnvoyYAML missing issuer %q", wantIssuer)
	}
	if !strings.Contains(yaml, "uri: "+wantJWKS) {
		t.Errorf("EnvoyYAML missing JWKS uri %q", wantJWKS)
	}
	// JWKS cluster must target the in-cluster Service, not the public hostname.
	if !strings.Contains(yaml, "address: keycloak-service.keycloak.svc.cluster.local") {
		t.Error("EnvoyYAML JWKS cluster should use in-cluster Keycloak Service host")
	}
	if strings.Contains(yaml, "transport_socket:") {
		t.Error("in-cluster http JWKS should not enable upstream TLS")
	}

	// Full issuer override (includes /realms/) is used as-is.
	cfg.Spec.Auth.Keycloak.IssuerURL = "https://keycloak.apps.example.com/realms/custom"
	if got := KeycloakIssuerURL(cfg); got != "https://keycloak.apps.example.com/realms/custom" {
		t.Errorf("full IssuerURL = %q", got)
	}
}

func TestKeycloakDefaults(t *testing.T) {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cm", Namespace: "ns"},
	}
	if got := KeycloakURL(cfg); got != "" {
		t.Errorf("KeycloakURL empty spec = %q, want empty (no silent default)", got)
	}
	const oldDefault = "https://keycloak.keycloak.svc.cluster.local"
	if KeycloakURL(cfg) == oldDefault {
		t.Error("KeycloakURL must not fall back to the old in-cluster default")
	}

	cfg.Spec.Auth.Keycloak.URL = "  https://keycloak.example.svc:8080/  "
	if got := KeycloakURL(cfg); got != "https://keycloak.example.svc:8080" {
		t.Errorf("KeycloakURL trimmed = %q, want https://keycloak.example.svc:8080", got)
	}

	if got := KeycloakRealm(cfg); got != defaultKeycloakRealm {
		t.Errorf("KeycloakRealm default = %q, want %q", got, defaultKeycloakRealm)
	}
	aud := KeycloakAudiences(cfg)
	if len(aud) != 2 || aud[0] != "cost-management-operator" {
		t.Errorf("KeycloakAudiences default = %v", aud)
	}
}

func TestEnvoyLuaFilterExactJWTClaims(t *testing.T) {
	for _, want := range []string{`jwt_data["org_id"]`, `jwt_data["account_number"]`} {
		if !strings.Contains(envoyLuaFilter, want) {
			t.Errorf("envoyLuaFilter missing %s", want)
		}
	}
	for _, banned := range []string{"organization_id", "tenant_id", "account_id"} {
		if strings.Contains(envoyLuaFilter, banned) {
			t.Errorf("envoyLuaFilter must not use Helm claim fallback %q", banned)
		}
	}
	// O1/D13: account_number must be optional (OSAC Keycloak tokens do not emit it),
	// while non-empty account_number values remain validated.
	if strings.Contains(envoyLuaFilter, "Missing account_number") {
		t.Error("envoyLuaFilter must not reject tokens missing account_number")
	}
	if !strings.Contains(envoyLuaFilter, `validate_identifier(account_number, "account_number")`) {
		t.Error("envoyLuaFilter must still validate non-empty account_number claims")
	}
}

// The reporting identity path is a privilege boundary: a token marked by the
// rh_service_account mapper must become a ServiceAccount carrying its client,
// issuer and subject, and must never fall back to the User path, where a
// realm org-admin role would grant org-admin.
func TestEnvoyLuaFilterReportingIdentity(t *testing.T) {
	for _, want := range []string{
		`jwt_data["rh_service_account"]`,
		`if machine ~= nil then`,
		`if machine == true then`,
		`"Unauthorized: Invalid reporting identity claims"`,
		`"type":"ServiceAccount","service_account":{"username":"%s","client_id":"%s","issuer":"%s","subject":"%s"}`,
		`local client_id = jwt_data["azp"]`,
		`local issuer = jwt_data["iss"]`,
		`local subject = jwt_data["sub"]`,
	} {
		if !strings.Contains(envoyLuaFilter, want) {
			t.Errorf("envoyLuaFilter missing %s", want)
		}
	}
	reporting := envoyLuaFilter[strings.Index(envoyLuaFilter, "local function build_reporting_identity"):strings.Index(envoyLuaFilter, "local function build_xrhid_json")]
	if strings.Contains(reporting, "has_realm_role") || strings.Contains(reporting, "is_org_admin") {
		t.Error("the reporting identity must not carry realm roles or org-admin")
	}
	marked := envoyLuaFilter[strings.Index(envoyLuaFilter, "if machine ~= nil then"):strings.Index(envoyLuaFilter, "    else\n      local username")]
	if strings.Contains(marked, "build_xrhid_json") {
		t.Error("a marked token must not fall back to the User identity")
	}
	// Control characters are escaped as \u00XX so no claim can end its JSON string.
	if !strings.Contains(envoyLuaFilter, `'[%z\1-\31\\"]'`) {
		t.Error("escape_json must escape quotes, backslashes and control characters")
	}
}

func TestEnvoyYAMLContainsIssuerAudiencesAndServiceClusters(t *testing.T) {
	cfg := testCfg()
	yaml := EnvoyYAML(cfg)

	checks := []string{
		"issuer: https://keycloak.keycloak.svc.cluster.local:8443/realms/kubernetes",
		"uri: https://keycloak.keycloak.svc.cluster.local:8443/realms/kubernetes/protocol/openid-connect/certs",
		"- cost-management-operator",
		"- cost-management-ui",
		"name: koku-api-backend",
		"address: cost-management-koku-api.cost-onprem.svc.cluster.local",
		"port_value: 8000",
		"name: rbac-api-backend",
		"port_value: 8080",
		"X-Rh-Identity",
		"X-Bearer-Token",
		"address: keycloak.keycloak.svc.cluster.local",
		"port_value: 8443",
		"transport_socket:",
	}
	for _, want := range checks {
		if !strings.Contains(yaml, want) {
			t.Errorf("EnvoyYAML missing %q", want)
		}
	}
	for _, tok := range []string{"__HTTP_PORT__", "__ISSUER__", "__LUA__", "__KOKU_HOST__", "__COST_EVENTS_ROUTE__", "__COST_EVENTS_CLUSTER__", "__KC_TLS__"} {
		if strings.Contains(yaml, tok) {
			t.Errorf("EnvoyYAML left unsubstituted token %q", tok)
		}
	}
}

type envoyConfigDoc struct {
	StaticResources struct {
		Listeners []struct {
			Name         string `yaml:"name"`
			FilterChains []struct {
				Filters []struct {
					Name        string `yaml:"name"`
					TypedConfig struct {
						RouteConfig struct {
							VirtualHosts []struct {
								Name   string `yaml:"name"`
								Routes []struct {
									Match struct {
										Prefix string `yaml:"prefix"`
										Path   string `yaml:"path"`
									} `yaml:"match"`
									Route struct {
										Cluster       string `yaml:"cluster"`
										Timeout       string `yaml:"timeout"`
										PrefixRewrite string `yaml:"prefix_rewrite"`
									} `yaml:"route"`
								} `yaml:"routes"`
							} `yaml:"virtual_hosts"`
						} `yaml:"route_config"`
					} `yaml:"typed_config"`
				} `yaml:"filters"`
			} `yaml:"filter_chains"`
		} `yaml:"listeners"`
		Clusters []struct {
			Name           string `yaml:"name"`
			LoadAssignment struct {
				ClusterName string `yaml:"cluster_name"`
				Endpoints   []struct {
					LBEndpoints []struct {
						Endpoint struct {
							Address struct {
								SocketAddress struct {
									Address   string `yaml:"address"`
									PortValue int    `yaml:"port_value"`
								} `yaml:"socket_address"`
							} `yaml:"address"`
						} `yaml:"endpoint"`
					} `yaml:"lb_endpoints"`
				} `yaml:"endpoints"`
			} `yaml:"load_assignment"`
			TransportSocket *struct {
				Name        string         `yaml:"name"`
				TypedConfig map[string]any `yaml:"typed_config"`
			} `yaml:"transport_socket"`
		} `yaml:"clusters"`
	} `yaml:"static_resources"`
}

func TestEnvoyYAMLOmitsCostEventsWhenDisabled(t *testing.T) {
	markers := []string{
		"/api/cost-events/",
		"cost-events-backend",
		"__COST_EVENTS_ROUTE__",
		"__COST_EVENTS_CLUSTER__",
	}
	for _, tc := range []struct {
		name    string
		enabled *bool
	}{
		{"omitted (nil)", nil},
		{"explicitly false", new(false)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Spec.CostEvents.Enabled = tc.enabled
			out := EnvoyYAML(cfg)
			assertValidYAMLWithStringAudiences(t, out)
			for _, m := range markers {
				if strings.Contains(out, m) {
					t.Errorf("EnvoyYAML should omit %q when costEvents.enabled is %s", m, tc.name)
				}
			}
			if got := CostEventsURL(cfg); got != "" {
				t.Errorf("CostEventsURL = %q, want empty when disabled", got)
			}
		})
	}
}

func TestEnvoyCostEventsRouteAndCluster(t *testing.T) {
	assertRouteAndCluster := func(t *testing.T, yamlStr string, wantAddress string, wantPort int, wantTLS bool) map[string]any {
		t.Helper()
		assertValidYAMLWithStringAudiences(t, yamlStr)
		var doc envoyConfigDoc
		if err := yaml.Unmarshal([]byte(yamlStr), &doc); err != nil {
			t.Fatalf("yaml.Unmarshal EnvoyYAML: %v", err)
		}
		if len(doc.StaticResources.Listeners) == 0 ||
			len(doc.StaticResources.Listeners[0].FilterChains) == 0 ||
			len(doc.StaticResources.Listeners[0].FilterChains[0].Filters) == 0 {
			t.Fatal("EnvoyYAML missing listener filter chain")
		}
		vhosts := doc.StaticResources.Listeners[0].FilterChains[0].Filters[0].TypedConfig.RouteConfig.VirtualHosts
		if len(vhosts) == 0 {
			t.Fatal("EnvoyYAML missing virtual_hosts")
		}

		var targetCluster string
		foundRoute := false
		for _, r := range vhosts[0].Routes {
			if r.Match.Prefix == "/api/cost-events/" {
				foundRoute = true
				if r.Route.PrefixRewrite != "/api/" {
					t.Errorf("cost-events route prefix_rewrite = %q, want %q", r.Route.PrefixRewrite, "/api/")
				}
				if r.Route.Cluster != "cost-events-backend" {
					t.Errorf("cost-events route cluster = %q, want %q", r.Route.Cluster, "cost-events-backend")
				}
				if r.Route.Timeout != "60s" {
					t.Errorf("cost-events route timeout = %q, want %q", r.Route.Timeout, "60s")
				}
				targetCluster = r.Route.Cluster
				break
			}
		}
		if !foundRoute {
			t.Fatal("EnvoyYAML missing route with prefix /api/cost-events/")
		}

		for _, c := range doc.StaticResources.Clusters {
			if c.Name != targetCluster {
				continue
			}
			if len(c.LoadAssignment.Endpoints) == 0 || len(c.LoadAssignment.Endpoints[0].LBEndpoints) == 0 {
				t.Fatalf("cluster %q has no lb_endpoints", targetCluster)
			}
			sock := c.LoadAssignment.Endpoints[0].LBEndpoints[0].Endpoint.Address.SocketAddress
			if sock.Address != wantAddress {
				t.Errorf("cluster %q address = %q, want %q", targetCluster, sock.Address, wantAddress)
			}
			if sock.PortValue != wantPort {
				t.Errorf("cluster %q port_value = %d, want %d", targetCluster, sock.PortValue, wantPort)
			}
			if wantTLS {
				if c.TransportSocket == nil || c.TransportSocket.Name != "envoy.transport_sockets.tls" {
					t.Fatalf("cluster %q expected envoy.transport_sockets.tls, got %#v", targetCluster, c.TransportSocket)
				}
				return c.TransportSocket.TypedConfig
			}
			if c.TransportSocket != nil {
				t.Errorf("cluster %q unexpected transport_socket when TLS disabled", targetCluster)
			}
			return nil
		}
		t.Fatalf("EnvoyYAML missing cluster %q referenced by cost-events route", targetCluster)
		return nil
	}

	const defaultHost = "cost-event-consumer.cost-onprem.svc.cluster.local"

	// Default host/port when enabled
	cfg := testCfg()
	cfg.Spec.CostEvents.Enabled = new(true)
	assertRouteAndCluster(t, EnvoyYAML(cfg), defaultHost, 8020, false)
	if got := CostEventsURL(cfg); got != "http://"+defaultHost+":8020" {
		t.Errorf("CostEventsURL default = %q", got)
	}
	if envoyConfigHash(testCfg()) == envoyConfigHash(cfg) {
		t.Error("envoyConfigHash must change when spec.costEvents.enabled flips true")
	}

	// Empty namespace fallback
	if got := CostEventsHost(nil, ""); got != "cost-event-consumer.cost-mgmt.svc.cluster.local" {
		t.Errorf("CostEventsHost(nil, \"\") = %q", got)
	}
	if got := CostEventsPort(nil); got != 8020 {
		t.Errorf("CostEventsPort(nil) = %d, want 8020", got)
	}

	// Custom valid host and port override
	cfg.Spec.CostEvents.Host = "my-custom-events.cost-mgmt.svc.cluster.local"
	cfg.Spec.CostEvents.Port = 8443
	assertRouteAndCluster(t, EnvoyYAML(cfg), "my-custom-events.cost-mgmt.svc.cluster.local", 8443, false)

	// Malformed host values (YAML injection defense-in-depth) must fall back to defaultHost
	for _, invalid := range []string{
		"evil: value",
		"evil.example.com\nport_value: 9999",
		"http://not-a-hostname:8020",
		"-leading-hyphen.example.com",
		"trailing-hyphen-.example.com",
		strings.Repeat("a", 64) + ".example.com",
		strings.Repeat("a.", 127) + "a",
	} {
		cfg.Spec.CostEvents.Host = invalid
		cfg.Spec.CostEvents.Port = 8020
		assertRouteAndCluster(t, EnvoyYAML(cfg), defaultHost, 8020, false)
	}

	// Upstream TLS with trusted CA (default verification)
	cfg.Spec.CostEvents.Host = "cost-event-consumer.cost-mgmt.svc.cluster.local"
	cfg.Spec.CostEvents.Port = 8443
	cfg.Spec.CostEvents.TLS.Enabled = true
	if got := CostEventsURL(cfg); got != "https://cost-event-consumer.cost-mgmt.svc.cluster.local:8443" {
		t.Errorf("CostEventsURL https = %q", got)
	}
	tlsTC := assertRouteAndCluster(t, EnvoyYAML(cfg), "cost-event-consumer.cost-mgmt.svc.cluster.local", 8443, true)
	vc, _ := yamlWalk(tlsTC, "common_tls_context", "validation_context").(map[string]any)
	if got := yamlWalk(vc, "trusted_ca", "filename"); got != "/etc/ca-certificates/ca-bundle.crt" {
		t.Errorf("trusted_ca.filename = %v, want /etc/ca-certificates/ca-bundle.crt", got)
	}

	// Upstream TLS with insecureSkipVerify (no caCertSecretName)
	cfg.Spec.CostEvents.TLS.InsecureSkipVerify = true
	tlsTC = assertRouteAndCluster(t, EnvoyYAML(cfg), "cost-event-consumer.cost-mgmt.svc.cluster.local", 8443, true)
	vc, _ = yamlWalk(tlsTC, "common_tls_context", "validation_context").(map[string]any)
	if got := vc["trust_chain_verification"]; got != "ACCEPT_UNTRUSTED" {
		t.Errorf("trust_chain_verification = %v, want ACCEPT_UNTRUSTED", got)
	}

	// caCertSecretName wins over insecureSkipVerify and mounts into Envoy ca-extra volume
	cfg.Spec.CostEvents.TLS.CACertSecretName = "cost-events-ca"
	tlsTC = assertRouteAndCluster(t, EnvoyYAML(cfg), "cost-event-consumer.cost-mgmt.svc.cluster.local", 8443, true)
	vc, _ = yamlWalk(tlsTC, "common_tls_context", "validation_context").(map[string]any)
	if _, ok := vc["trust_chain_verification"]; ok {
		t.Error("caCertSecretName must win over insecureSkipVerify on cost-events-backend")
	}
	dep := EnvoyDeployment(cfg)
	if !volumeProjectsSecret(dep.Spec.Template.Spec.Volumes, "cost-events-ca", "cost-events-ca.crt") {
		t.Error("EnvoyDeployment missing projected volume for costEvents.tls.caCertSecretName")
	}
}

func TestEnvoyYAMLHTTPKeycloakOmitsTLS(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Keycloak.URL = "http://keycloak.keycloak.svc.cluster.local:8080"
	yaml := EnvoyYAML(cfg)
	if strings.Contains(yaml, "transport_socket:") {
		t.Error("expected no TLS transport_socket for http:// Keycloak")
	}
	if !strings.Contains(yaml, "port_value: 8080") {
		t.Error("expected Keycloak port 8080")
	}
}

func TestEnvoyResourceNames(t *testing.T) {
	cfg := testCfg()
	cm := EnvoyConfigMap(cfg)
	if cm.Name != "cost-management-gateway-envoy-config" {
		t.Errorf("ConfigMap name = %q", cm.Name)
	}
	svc := EnvoyService(cfg)
	if svc.Name != "cost-management-gateway" {
		t.Errorf("Service name = %q", svc.Name)
	}
	if len(svc.Spec.Ports) != 2 || svc.Spec.Ports[0].Port != 80 {
		t.Errorf("Service ports = %+v", svc.Spec.Ports)
	}
	d := EnvoyDeployment(cfg)
	if d.Name != "cost-management-gateway" {
		t.Errorf("Deployment name = %q", d.Name)
	}
	if d.Spec.Template.Spec.ServiceAccountName != NameGatewayServiceAccount(cfg) {
		t.Errorf("ServiceAccountName = %q, want %q", d.Spec.Template.Spec.ServiceAccountName, NameGatewayServiceAccount(cfg))
	}
	if d.Spec.Template.Spec.AutomountServiceAccountToken == nil || *d.Spec.Template.Spec.AutomountServiceAccountToken {
		t.Errorf("AutomountServiceAccountToken = %v, want false", d.Spec.Template.Spec.AutomountServiceAccountToken)
	}
	if d.Spec.Template.Spec.Containers[0].Image != "registry.redhat.io/openshift-service-mesh/proxyv2-rhel9:2.6" {
		t.Errorf("image = %q", d.Spec.Template.Spec.Containers[0].Image)
	}
	if len(d.Spec.Template.Spec.InitContainers) != 1 || d.Spec.Template.Spec.InitContainers[0].Name != "prepare-ca-bundle" {
		t.Error("expected CA combine init container")
	}
}

func TestEnvoyDeployment_EmptyImageHasNoFallback(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Envoy.Image = costv1alpha1.ImageSpec{}
	d := EnvoyDeployment(cfg)
	if got := d.Spec.Template.Spec.Containers[0].Image; got != "" {
		t.Errorf("empty envoy image = %q, want empty (no catalog default)", got)
	}
}

// TestEnvoyDeploymentHasConfigHash verifies that EnvoyDeployment includes a
// content hash of the ConfigMap in the pod template annotations. Without this,
// Envoy pods are never restarted when the ConfigMap changes (e.g., OIDC URL
// update), so the gateway keeps running with stale JWT configuration.
func TestEnvoyDeploymentHasConfigHash(t *testing.T) {
	cfg := testCfg()
	cm := EnvoyConfigMap(cfg)
	dep := EnvoyDeployment(cfg)

	const hashAnnotation = "koku.costmanagement.io/envoy-config-hash"
	hash, ok := dep.Spec.Template.Annotations[hashAnnotation]
	if !ok {
		t.Fatalf("EnvoyDeployment pod template missing annotation %q — "+
			"ConfigMap changes will not trigger pod restarts", hashAnnotation)
	}
	if hash == "" {
		t.Fatalf("annotation %q is empty", hashAnnotation)
	}

	// Changing the ConfigMap content must change the hash.
	cfg2 := testCfg()
	cfg2.Spec.Auth.Keycloak.URL = "https://other-keycloak.example.com"
	cm2 := EnvoyConfigMap(cfg2)
	dep2 := EnvoyDeployment(cfg2)

	if cm.Data["envoy.yaml"] == cm2.Data["envoy.yaml"] {
		t.Skip("test configs produced identical ConfigMap content — adjust testCfg()")
	}

	hash2 := dep2.Spec.Template.Annotations[hashAnnotation]
	if hash == hash2 {
		t.Errorf("hash did not change when ConfigMap content changed: both = %q", hash)
	}
}

// TestEnvoyDeploymentMountsKeycloakCACert verifies that when
// auth.keycloak.tls.caCertSecretName is set, the Envoy Deployment mounts
// that Secret as an additional CA source so Envoy can verify the Keycloak
// Route certificate (router CA, not the service CA).
func TestEnvoyDeploymentMountsKeycloakCACert(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Keycloak.TLS.CACertSecretName = "my-router-ca"

	dep := EnvoyDeployment(cfg)

	if !volumeProjectsSecret(dep.Spec.Template.Spec.Volumes, "my-router-ca", "keycloak-ca.crt") {
		t.Errorf("EnvoyDeployment missing projected volume for keycloak caCertSecretName=%q — "+
			"Envoy will fail to verify Keycloak Route certificates", "my-router-ca")
	}
}

func TestEnvoyInitMountsKeycloakCAAtCaExtra(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Keycloak.TLS.CACertSecretName = "my-router-ca"
	dep := EnvoyDeployment(cfg)
	if len(dep.Spec.Template.Spec.InitContainers) == 0 {
		t.Fatal("missing prepare-ca-bundle init container")
	}
	init := dep.Spec.Template.Spec.InitContainers[0]
	found := false
	for _, m := range init.VolumeMounts {
		if m.MountPath == "/ca-extra" {
			found = true
			if m.Name != caExtraVolumeName {
				t.Errorf("ca-extra mount name = %q, want %q", m.Name, caExtraVolumeName)
			}
		}
	}
	if !found {
		t.Fatal("prepare-ca-bundle must mount /ca-extra so combine-ca.sh can merge user CAs")
	}
}

func TestEnvoyInitOmitsCaExtraWithoutCASecret(t *testing.T) {
	cfg := testCfg()
	dep := EnvoyDeployment(cfg)
	init := dep.Spec.Template.Spec.InitContainers[0]
	for _, m := range init.VolumeMounts {
		if m.MountPath == "/ca-extra" {
			t.Fatal("prepare-ca-bundle must not mount /ca-extra when caCertSecretName is empty")
		}
	}
}

func TestEnvoyYAMLSkipVerifyOmitsSANMatch(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Keycloak.URL = "https://keycloak.apps.example.com"
	cfg.Spec.Auth.Keycloak.TLS.InsecureSkipVerify = true
	y := EnvoyYAML(cfg)

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(y), &doc); err != nil {
		t.Fatalf("EnvoyYAML is not valid YAML: %v", err)
	}
	vc := keycloakJWKSValidationContext(t, doc)
	if got, _ := vc["trust_chain_verification"].(string); got != "ACCEPT_UNTRUSTED" {
		t.Fatalf("trust_chain_verification = %v, want ACCEPT_UNTRUSTED", vc["trust_chain_verification"])
	}
	if _, ok := vc["match_typed_subject_alt_names"]; ok {
		t.Fatal("SAN match must not be required when skipping verify")
	}
}

func TestEnvoyYAMLCASecretWinsOverSkipVerify(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Keycloak.URL = "https://keycloak.apps.example.com"
	cfg.Spec.Auth.Keycloak.TLS.InsecureSkipVerify = true
	cfg.Spec.Auth.Keycloak.TLS.CACertSecretName = "my-router-ca"
	y := EnvoyYAML(cfg)

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(y), &doc); err != nil {
		t.Fatalf("EnvoyYAML is not valid YAML: %v", err)
	}
	vc := keycloakJWKSValidationContext(t, doc)
	if _, ok := vc["trust_chain_verification"]; ok {
		t.Fatal("caCertSecretName must win over insecureSkipVerify")
	}
	trusted, ok := vc["trusted_ca"].(map[string]any)
	if !ok {
		t.Fatalf("expected trusted_ca map, got %T", vc["trusted_ca"])
	}
	if trusted["filename"] != "/etc/ca-certificates/ca-bundle.crt" {
		t.Fatalf("trusted_ca.filename = %v", trusted["filename"])
	}
}

func keycloakJWKSValidationContext(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	clusters, ok := yamlWalk(doc, "static_resources", "clusters").([]any)
	if !ok {
		t.Fatalf("clusters is %T", yamlWalk(doc, "static_resources", "clusters"))
	}
	var cluster map[string]any
	for _, c := range clusters {
		m, ok := c.(map[string]any)
		if ok && m["name"] == "keycloak_jwks" {
			cluster = m
			break
		}
	}
	if cluster == nil {
		t.Fatal("keycloak_jwks cluster not found")
	}
	vc := yamlWalk(cluster, "transport_socket", "typed_config", "common_tls_context", "validation_context")
	m, ok := vc.(map[string]any)
	if !ok {
		t.Fatalf("validation_context is %T (%v)", vc, vc)
	}
	return m
}

// TestEnvoyYAMLRejectsInjectedAudience verifies that audience values containing
// control characters cannot inject YAML structure into Envoy's JWT filter config.
// Without escaping, a line-breaking control character breaks out of the audience
// list and the injected content becomes new YAML keys — which could override the
// remote_jwks endpoint and route token validation to an attacker-controlled server.
//
// Best practice is structural YAML generation (not string templates); this test
// guards the current escape-at-interpolation approach as defense-in-depth.
func TestEnvoyYAMLRejectsInjectedAudience(t *testing.T) {
	cases := []struct {
		name    string
		payload string
		banned  string
	}{
		{
			name:    "newline",
			payload: "evil\nremote_jwks:\n  http_uri:\n    uri: http://attacker.example.com/jwks",
			banned:  "\nremote_jwks:",
		},
		{
			name:    "carriage-return",
			payload: "evil\rremote_jwks:\r  http_uri:\r    uri: http://attacker.example.com/jwks",
			banned:  "\rremote_jwks:",
		},
		{
			name:    "nul-byte",
			payload: "evil\x00remote_jwks:\x00  http_uri:\x00    uri: http://attacker.example.com/jwks",
			banned:  "\x00remote_jwks:",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Spec.Auth.Keycloak.Audiences = []string{"legit-audience", tc.payload}
			out := EnvoyYAML(cfg)
			if strings.Contains(out, tc.banned) {
				t.Errorf("audience injection succeeded via %s: bare 'remote_jwks:' key in Envoy YAML", tc.name)
			}
			assertValidYAMLWithStringAudiences(t, out)
		})
	}
}

// TestEnvoyYAMLRejectsInjectedIssuer verifies the issuer URL is YAML-escaped.
// A newline in issuerURL injects structure into the JWT provider config block.
func TestEnvoyYAMLRejectsInjectedIssuer(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Keycloak.IssuerURL = "https://legit.example.com\nremote_jwks:\n  http_uri:\n    uri: http://attacker.example.com/jwks"

	out := EnvoyYAML(cfg)

	if strings.Contains(out, "\nremote_jwks:") {
		t.Error("issuer injection succeeded: bare 'remote_jwks:' key injected into Envoy YAML")
	}
	assertValidYAMLWithStringAudiences(t, out)
}

// TestEnvoyYAMLRejectsInjectedJWKSURI verifies the JWKS URI is YAML-escaped.
// The URI appears as a plain scalar in the remote_jwks http_uri block; a newline
// in auth.keycloak.url could inject arbitrary YAML keys at that indentation level.
func TestEnvoyYAMLRejectsInjectedJWKSURI(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Keycloak.URL = "https://keycloak.example.com\ncluster: attacker-controlled\naddress:"

	out := EnvoyYAML(cfg)

	if strings.Contains(out, "\ncluster: attacker-controlled") {
		t.Error("JWKS URI injection succeeded: bare YAML key injected via keycloak.url")
	}
	assertValidYAMLWithStringAudiences(t, out)
}

// TestEnvoyYAMLRejectsInjectedKCHost verifies the Keycloak cluster host is YAML-escaped.
// The extracted hostname appears in socket_address.address and in the TLS block's
// sni/match fields; a newline in auth.keycloak.url that fails url.Parse triggers the
// TrimPrefix fallback, which preserves the raw bytes — including any embedded newline.
func TestEnvoyYAMLRejectsInjectedKCHost(t *testing.T) {
	cfg := testCfg()
	// A literal \n causes url.Parse to return an error; keycloakHostPort() falls
	// back to strings.TrimPrefix, which does not URL-decode and returns the raw
	// string (including the newline) as kcHost.
	cfg.Spec.Auth.Keycloak.URL = "https://keycloak.example.com\ntype: LOGICAL_DNS\n"

	out := EnvoyYAML(cfg)

	if strings.Contains(out, "\ntype: LOGICAL_DNS") {
		t.Error("KC_HOST injection succeeded: bare YAML key injected via keycloak.url hostname")
	}
	assertValidYAMLWithStringAudiences(t, out)
}

// TestEnvoyYAMLEscapesColonSpace verifies that a colon+space or trailing colon
// in any CR-derived scalar is quoted. Without quoting, ": " or a bare ":" at
// end-of-value creates a YAML mapping-value indicator — silently turning a list
// entry into a one-key map, or causing a hard parse error in a scalar position.
// A trailing colon is equally dangerous because the template places a newline
// immediately after every interpolated value (yaml-cpp's EndScalar() trigger).
func TestEnvoyYAMLEscapesColonSpace(t *testing.T) {
	cases := []struct {
		name     string
		audience string
		banned   string
	}{
		{
			name:     "colon-space",
			audience: "evil: value",
			banned:   "\n                        - evil: value\n",
		},
		{
			name:     "trailing-colon",
			audience: "evil:",
			banned:   "\n                        - evil:\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Spec.Auth.Keycloak.Audiences = []string{tc.audience}
			out := EnvoyYAML(cfg)
			if strings.Contains(out, tc.banned) {
				t.Errorf("audience %q appeared as unquoted plain scalar in YAML", tc.audience)
			}
			assertValidYAMLWithStringAudiences(t, out)
		})
	}
}

func TestEnvoyDeployment_DefaultReplicas(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.Auth.Envoy.Replicas = nil
	d := EnvoyDeployment(cfg)
	if d.Spec.Replicas == nil || *d.Spec.Replicas != 2 {
		t.Errorf("replicas = %v, want 2", d.Spec.Replicas)
	}
}

func envoyHCM(t *testing.T, cfg *costv1alpha1.CostManagementServiceConfig) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(EnvoyYAML(cfg)), &doc); err != nil {
		t.Fatalf("invalid YAML: %v", err)
	}
	hcm, ok := yamlWalk(doc, "static_resources", "listeners", 0, "filter_chains", 0,
		"filters", 0, "typed_config").(map[string]any)
	if !ok {
		t.Fatal("could not walk to HCM typed_config")
	}
	return hcm
}

func ingressRoute(t *testing.T, hcm map[string]any) map[string]any {
	t.Helper()
	routes, _ := yamlWalk(hcm, "route_config", "virtual_hosts", 0, "routes").([]any)
	for _, r := range routes {
		if yamlWalk(r, "match", "path") == kokuUploadPath {
			return yamlWalk(r, "route").(map[string]any)
		}
	}
	t.Fatal("ingress route not found")
	return nil
}

func TestEnvoyYAML_IngressRouteProfileTimeouts(t *testing.T) {
	for _, tc := range []struct {
		name            string
		profile         costv1alpha1.Profile
		timeout, perTry string
		wantT, wantP    string
	}{
		{"small", costv1alpha1.ProfileSmall, "", "", "180s", "60s"},
		{"medium", costv1alpha1.ProfileMedium, "", "", "180s", "180s"},
		{"large", costv1alpha1.ProfileLarge, "", "", "600s", "300s"},
		{"explicit", costv1alpha1.ProfileSmall, "900s", "400s", "900s", "400s"},
		{"go duration normalized", costv1alpha1.ProfileSmall, "10m", "1m30s", "600s", "90s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Spec.Profile = tc.profile
			cfg.Spec.Auth.Envoy.IngressTimeout = tc.timeout
			cfg.Spec.Auth.Envoy.IngressPerTryTimeout = tc.perTry
			route := ingressRoute(t, envoyHCM(t, cfg))
			if got := route["timeout"]; got != tc.wantT {
				t.Errorf("timeout = %v, want %s", got, tc.wantT)
			}
			if got := yamlWalk(route, "retry_policy", "per_try_timeout"); got != tc.wantP {
				t.Errorf("per_try_timeout = %v, want %s", got, tc.wantP)
			}
		})
	}
}

func TestEnvoyYAML_HCMParityWithChart(t *testing.T) {
	hcm := envoyHCM(t, testCfg())
	if _, ok := hcm["request_timeout"]; ok {
		t.Error("HCM must not set request_timeout (chart parity)")
	}
	if hcm["stream_idle_timeout"] != "300s" {
		t.Errorf("stream_idle_timeout = %v, want 300s", hcm["stream_idle_timeout"])
	}
	if got := yamlWalk(hcm, "common_http_protocol_options", "idle_timeout"); got != "300s" {
		t.Errorf("idle_timeout = %v, want 300s", got)
	}
	if got := yamlWalk(hcm, "common_http_protocol_options", "max_connection_duration"); got != "600s" {
		t.Errorf("max_connection_duration = %v, want 600s", got)
	}
}

func TestEnvoyConfigHashChangesWithProfile(t *testing.T) {
	small, large := testCfg(), testCfg()
	small.Spec.Profile = costv1alpha1.ProfileSmall
	large.Spec.Profile = costv1alpha1.ProfileLarge
	if envoyConfigHash(small) == envoyConfigHash(large) {
		t.Error("envoy config hash must differ between small and large profiles")
	}
}

func TestEnvoyDuration(t *testing.T) {
	cases := []struct {
		name, explicit, def, want string
	}{
		{"hours and minutes", "1h30m", "180s", "5400s"},
		{"milliseconds", "500ms", "180s", "0.5s"},
		{"minutes", "10m", "180s", "600s"},
		{"seconds", "300s", "180s", "300s"},
		{"empty uses default", "", "180s", "180s"},
		// Defensive only: the CRD rejects these before the builders run.
		{"zero falls back", "0s", "180s", "180s"},
		{"garbage falls back", "abc", "60s", "60s"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := envoyDuration(c.explicit, c.def); got != c.want {
				t.Errorf("envoyDuration(%q, %q) = %q, want %q", c.explicit, c.def, got, c.want)
			}
		})
	}
}

func TestEnvoyYAML_KokuUploadRoutes(t *testing.T) {
	cfg := testCfg()
	directHCM := envoyHCM(t, cfg)
	routes := yamlWalk(directHCM, "route_config", "virtual_hosts", 0, "routes").([]any)
	upload, ready := -1, -1
	for i, route := range routes {
		switch yamlWalk(route, "match", "path") {
		case "/api/ingress/v1/upload":
			upload = i
			// Every method reaches Koku, which answers 405 with Allow: POST.
			if headers := yamlWalk(route, "match", "headers"); headers != nil {
				t.Errorf("upload route should not filter by method, got %v", headers)
			}
			if got := yamlWalk(route, "route", "cluster"); got != "koku-api-backend" {
				t.Errorf("upload cluster = %v, want the Koku API", got)
			}
			if got := yamlWalk(route, "route", "timeout"); got != envoyDuration("", ProfileKnobsFor(cfg).EnvoyIngressTimeout) {
				t.Errorf("upload timeout = %v, want the Ingress upload timeout", got)
			}
			// The route timeout starts after the request body arrives, so only the
			// stream duration bounds a slow upload's total time on the shared API.
			if got := yamlWalk(route, "route", "max_stream_duration", "max_stream_duration"); got != envoyDuration("", ProfileKnobsFor(cfg).EnvoyIngressTimeout) {
				t.Errorf("upload max stream duration = %v, want the Ingress upload timeout", got)
			}
		case "/api/ingress/ready":
			ready = i
			if got := yamlWalk(route, "route", "cluster"); got != "koku-api-health" {
				t.Errorf("readiness cluster = %v", got)
			}
			if got := yamlWalk(route, "route", "prefix_rewrite"); got != "/readyz" {
				t.Errorf("readiness path = %v", got)
			}
		}
		if yamlWalk(route, "match", "prefix") == "/api/ingress/" || yamlWalk(route, "route", "cluster") == "ingress-backend" {
			t.Errorf("retired Ingress route is still present: %v", route)
		}
	}
	if upload < 0 || ready < 0 {
		t.Fatalf("upload and readiness routes are required, got %d, %d", upload, ready)
	}

	var doc map[string]any
	if err := yaml.Unmarshal([]byte(EnvoyYAML(cfg)), &doc); err != nil {
		t.Fatal(err)
	}
	var health any
	for _, c := range yamlWalk(doc, "static_resources", "clusters").([]any) {
		if yamlWalk(c, "name") == "koku-api-health" {
			health = c
		}
	}
	address := yamlWalk(health, "load_assignment", "endpoints", 0, "lb_endpoints", 0, "endpoint", "address", "socket_address")
	if yamlWalk(address, "address") != serviceFQDN(NameKokuAPI(cfg), cfg.Namespace) || yamlWalk(address, "port_value") != 9000 {
		t.Errorf("readiness cluster should target the Koku API probe server, got %v", address)
	}
}

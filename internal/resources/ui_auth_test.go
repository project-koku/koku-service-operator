package resources

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func parseUIAuth(t *testing.T, y string) map[string]any {
	t.Helper()
	var doc map[string]any
	if err := yaml.Unmarshal([]byte(y), &doc); err != nil {
		t.Fatalf("UI auth YAML does not parse: %v\n%s", err, y)
	}
	return doc
}

// uiAuthFilter returns the typed_config of the named HTTP filter.
func uiAuthFilter(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()
	filters, _ := yamlWalk(doc, "static_resources", "listeners", 0, "filter_chains", 0,
		"filters", 0, "typed_config", "http_filters").([]any)
	for _, f := range filters {
		if yamlWalk(f, "name") == name {
			cfg, _ := yamlWalk(f, "typed_config").(map[string]any)
			return cfg
		}
	}
	t.Fatalf("filter %s not found", name)
	return nil
}

func oauth2Config(t *testing.T, y string) map[string]any {
	t.Helper()
	cfg, _ := uiAuthFilter(t, parseUIAuth(t, y), "envoy.filters.http.oauth2")["config"].(map[string]any)
	return cfg
}

func uiAuthCluster(t *testing.T, doc map[string]any, name string) map[string]any {
	t.Helper()
	clusters, _ := yamlWalk(doc, "static_resources", "clusters").([]any)
	for _, c := range clusters {
		if yamlWalk(c, "name") == name {
			m, _ := c.(map[string]any)
			return m
		}
	}
	t.Fatalf("cluster %s not found", name)
	return nil
}

func TestUIAuthFilterOrder(t *testing.T) {
	doc := parseUIAuth(t, UIAuthYAML(uiTestCfg(), testUIClientID))
	filters, _ := yamlWalk(doc, "static_resources", "listeners", 0, "filter_chains", 0,
		"filters", 0, "typed_config", "http_filters").([]any)
	got := make([]string, 0, len(filters))
	for _, f := range filters {
		got = append(got, yamlWalk(f, "name").(string))
	}
	want := []string{"envoy.filters.http.lua", "envoy.filters.http.oauth2", "envoy.filters.http.jwt_authn",
		"org-admin-header", "envoy.filters.http.router"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("filter order = %v, want %v (strip forged headers, login, validate, then derive org admin)", got, want)
	}
}

func TestUIAuthOAuth2Config(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Spec.Auth.Keycloak.IssuerURL = "https://keycloak.apps.example.com"
	oc := oauth2Config(t, UIAuthYAML(cfg, testUIClientID))

	oidc := "https://keycloak.apps.example.com/realms/kubernetes/protocol/openid-connect"
	checks := map[string]any{
		"authorization_endpoint": oidc + "/auth",
		"end_session_endpoint":   oidc + "/logout",
		"redirect_uri":           "https://cost-management-ui-cost-onprem.apps.example.com/oauth2/callback",
		"forward_bearer_token":   true,
		"use_refresh_token":      true,
	}
	for k, want := range checks {
		if oc[k] != want {
			t.Errorf("%s = %v, want %v", k, oc[k], want)
		}
	}
	if got := yamlWalk(oc, "token_endpoint", "uri"); got != oidc+"/token" {
		t.Errorf("token_endpoint.uri = %v", got)
	}
	if got := yamlWalk(oc, "token_endpoint", "cluster"); got != "keycloak" {
		t.Errorf("token_endpoint.cluster = %v", got)
	}
	if got := yamlWalk(oc, "redirect_path_matcher", "path", "exact"); got != "/oauth2/callback" {
		t.Errorf("redirect_path_matcher = %v", got)
	}
	if got := yamlWalk(oc, "signout_path", "path", "exact"); got != "/logout" {
		t.Errorf("signout_path = %v", got)
	}
	if got := yamlWalk(oc, "credentials", "client_id"); got != testUIClientID {
		t.Errorf("client_id = %v", got)
	}
	if got := yamlWalk(oc, "credentials", "token_secret", "sds_config", "path_config_source", "path"); got != "/etc/envoy/sds-token.yaml" {
		t.Errorf("token_secret sds path = %v", got)
	}
	if got := yamlWalk(oc, "credentials", "hmac_secret", "sds_config", "path_config_source", "path"); got != "/etc/envoy/sds-hmac.yaml" {
		t.Errorf("hmac_secret sds path = %v", got)
	}
	// Expired XHR calls must get 401, not a login redirect the browser cannot
	// follow (the COST-8202 reload loop).
	if got := yamlWalk(oc, "deny_redirect_matcher", 0, "string_match", "prefix"); got != "/api/" {
		t.Errorf("deny_redirect_matcher prefix = %v, want /api/", got)
	}
	if got := yamlWalk(oc, "pass_through_matcher", 0, "string_match", "exact"); got != "/ping" {
		t.Errorf("pass_through_matcher = %v, want /ping", got)
	}
	cookies, _ := oc["cookie_configs"].(map[string]any)
	if len(cookies) != 7 {
		t.Errorf("cookie_configs has %d entries, want all 7 cookies", len(cookies))
	}
	for name := range cookies {
		if yamlWalk(cookies, name, "same_site") != "LAX" {
			t.Errorf("cookie %s same_site = %v, want LAX", name, yamlWalk(cookies, name, "same_site"))
		}
	}
}

func TestUIAuthJWTClaimsToNginxHeaders(t *testing.T) {
	cfg := uiTestCfg()
	jwt := uiAuthFilter(t, parseUIAuth(t, UIAuthYAML(cfg, testUIClientID)), "envoy.filters.http.jwt_authn")
	p := yamlWalk(jwt, "providers", "keycloak")
	if got := yamlWalk(p, "issuer"); got != KeycloakIssuerURL(cfg) {
		t.Errorf("issuer = %v, want %v (same as the gateway)", got, KeycloakIssuerURL(cfg))
	}
	if got := yamlWalk(p, "remote_jwks", "async_fetch"); got == nil {
		t.Error("remote_jwks.async_fetch must be set so sessions survive a Keycloak outage")
	}
	auds, _ := yamlWalk(p, "audiences").([]any)
	if len(auds) != len(KeycloakAudiences(cfg)) {
		t.Errorf("audiences = %v", auds)
	}
	headers := map[string]string{}
	for _, h := range yamlWalk(p, "claim_to_headers").([]any) {
		headers[yamlWalk(h, "header_name").(string)] = yamlWalk(h, "claim_name").(string)
	}
	if headers["x-auth-request-preferred-username"] != "preferred_username" || headers["x-forwarded-email"] != "email" {
		t.Errorf("claim_to_headers = %v", headers)
	}
	lua := yamlWalk(uiAuthFilter(t, parseUIAuth(t, UIAuthYAML(cfg, testUIClientID)), "envoy.filters.http.lua"),
		"default_source_code", "inline_string").(string)
	for h := range headers {
		if !strings.Contains(lua, `remove("`+h+`")`) {
			t.Errorf("Lua filter must strip client-supplied %s", h)
		}
	}
	rules, _ := yamlWalk(jwt, "rules").([]any)
	if yamlWalk(rules, 0, "match", "path") != "/ping" || yamlWalk(rules, 0, "requires") != nil {
		t.Errorf("first rule must exempt /ping: %v", rules[0])
	}
	if yamlWalk(rules, 1, "requires", "provider_name") != "keycloak" {
		t.Errorf("second rule must require keycloak: %v", rules[1])
	}
}

func TestUIAuthKeycloakClusterTLS(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Spec.Auth.Keycloak.IssuerURL = "https://keycloak.apps.example.com"
	c := uiAuthCluster(t, parseUIAuth(t, UIAuthYAML(cfg, testUIClientID)), "keycloak")
	if got := yamlWalk(c, "load_assignment", "endpoints", 0, "lb_endpoints", 0, "endpoint", "address", "socket_address", "address"); got != "keycloak.apps.example.com" {
		t.Errorf("keycloak cluster address = %v, want the issuer host", got)
	}
	tls := yamlWalk(c, "transport_socket", "typed_config")
	if yamlWalk(tls, "sni") != "keycloak.apps.example.com" {
		t.Errorf("sni = %v", yamlWalk(tls, "sni"))
	}
	if yamlWalk(tls, "common_tls_context", "validation_context", "trusted_ca", "filename") != "/etc/ca-certificates/ca-bundle.crt" {
		t.Errorf("trusted_ca = %v", yamlWalk(tls, "common_tls_context", "validation_context"))
	}

	cfg.Spec.Auth.Keycloak.TLS.InsecureSkipVerify = true
	c = uiAuthCluster(t, parseUIAuth(t, UIAuthYAML(cfg, testUIClientID)), "keycloak")
	if got := yamlWalk(c, "transport_socket", "typed_config", "common_tls_context", "validation_context", "trust_chain_verification"); got != "ACCEPT_UNTRUSTED" {
		t.Errorf("insecureSkipVerify: trust_chain_verification = %v", got)
	}
}

func TestUIAuthPlainHTTPIssuerHasNoTLS(t *testing.T) {
	cfg := uiTestCfg()
	cfg.Spec.Auth.Keycloak.URL = "http://keycloak-service.keycloak.svc.cluster.local:8080"
	c := uiAuthCluster(t, parseUIAuth(t, UIAuthYAML(cfg, testUIClientID)), "keycloak")
	if c["transport_socket"] != nil {
		t.Error("http issuer must not configure upstream TLS")
	}
	if got := yamlWalk(c, "load_assignment", "endpoints", 0, "lb_endpoints", 0, "endpoint", "address", "socket_address", "port_value"); got != 8080 {
		t.Errorf("port = %v, want 8080", got)
	}
}

// TestUIAuthClientIDIsYAMLSafe guards against a client-id from the user Secret
// changing the config structure.
func TestUIAuthClientIDIsYAMLSafe(t *testing.T) {
	for _, id := range []string{"ui: injected\nadmin: {}", "12345", "true", "ui #2", "#ui", "@ui", "*ui", "[ui]", "{ui}"} {
		if got := yamlWalk(oauth2Config(t, UIAuthYAML(uiTestCfg(), id)), "credentials", "client_id"); got != id {
			t.Errorf("client_id %q rendered as %#v, want the literal string", id, got)
		}
	}
}

func TestUIAuthListenerAndProbe(t *testing.T) {
	doc := parseUIAuth(t, UIAuthYAML(uiTestCfg(), testUIClientID))
	if doc["admin"] != nil {
		t.Error("the UI auth sidecar must not expose an admin listener")
	}
	l := yamlWalk(doc, "static_resources", "listeners", 0)
	if yamlWalk(l, "address", "socket_address", "port_value") != int(uiProxyPort) {
		t.Errorf("listener port = %v", yamlWalk(l, "address", "socket_address", "port_value"))
	}
	certs := yamlWalk(l, "filter_chains", 0, "transport_socket", "typed_config", "common_tls_context", "tls_certificates", 0)
	if yamlWalk(certs, "certificate_chain", "filename") != "/etc/tls/private/tls.crt" {
		t.Errorf("listener cert = %v", certs)
	}
	routes, _ := yamlWalk(l, "filter_chains", 0, "filters", 0, "typed_config", "route_config", "virtual_hosts", 0, "routes").([]any)
	if yamlWalk(routes, 0, "match", "path") != "/ping" || yamlWalk(routes, 0, "direct_response", "status") != 200 {
		t.Errorf("first route must answer /ping directly: %v", routes[0])
	}
	if yamlWalk(uiAuthCluster(t, doc, "ui_app"), "load_assignment", "endpoints", 0, "lb_endpoints", 0, "endpoint", "address", "socket_address", "port_value") != int(uiAppPort) {
		t.Error("ui_app cluster must target nginx on localhost")
	}
	logFmt := yamlWalk(l, "filter_chains", 0, "filters", 0, "typed_config", "access_log", 0, "typed_config", "log_format", "text_format_source", "inline_string")
	if s, _ := logFmt.(string); !strings.Contains(s, "%PATH(WQ)%") {
		t.Error("access log must drop query strings (the callback carries the authorization code)")
	}
}

func TestUIAuthConfigMapSDS(t *testing.T) {
	cfg := uiTestCfg()
	cm := UIAuthConfigMap(cfg, testUIClientID)
	if cm.Name != NameUIAuthConfigMap(cfg) {
		t.Errorf("name = %q", cm.Name)
	}
	for key, want := range map[string]string{"sds-token.yaml": "/etc/ui-auth/client-secret", "sds-hmac.yaml": "/etc/ui-auth/hmac"} {
		var sds map[string]any
		if err := yaml.Unmarshal([]byte(cm.Data[key]), &sds); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if got := yamlWalk(sds, "resources", 0, "generic_secret", "secret", "filename"); got != want {
			t.Errorf("%s filename = %v, want %s", key, got, want)
		}
	}
	if cm.Data["envoy.yaml"] != UIAuthYAML(cfg, testUIClientID) {
		t.Error("envoy.yaml must be the rendered sidecar config")
	}
}

// The UI's /api/me reports is_org_admin; the RBAC UI shows org-admin-only
// pages from it. The sidecar derives it from the validated token's org-admin
// realm role (as the gateway does) and never trusts a client-supplied value.
func TestUIAuthOrgAdminHeader(t *testing.T) {
	doc := parseUIAuth(t, UIAuthYAML(uiTestCfg(), testUIClientID))
	jwt := uiAuthFilter(t, doc, "envoy.filters.http.jwt_authn")
	if got := yamlWalk(jwt, "providers", "keycloak", "payload_in_metadata"); got != "keycloak" {
		t.Errorf("payload_in_metadata = %v, want keycloak", got)
	}
	strip := yamlWalk(uiAuthFilter(t, doc, "envoy.filters.http.lua"), "default_source_code", "inline_string").(string)
	if !strings.Contains(strip, `remove("x-auth-request-org-admin")`) {
		t.Error("the strip filter must remove a client-supplied x-auth-request-org-admin")
	}
	lua := yamlWalk(uiAuthFilter(t, doc, "org-admin-header"), "default_source_code", "inline_string").(string)
	for _, want := range []string{
		`dynamicMetadata():get("envoy.filters.http.jwt_authn")`,
		`jwt["keycloak"]`,
		`role == "org-admin"`,
		`replace("x-auth-request-org-admin", is_org_admin(handle) and "true" or "false")`,
	} {
		if !strings.Contains(lua, want) {
			t.Errorf("org-admin filter missing %q", want)
		}
	}
}

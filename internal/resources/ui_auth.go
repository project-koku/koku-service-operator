package resources

import (
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

// The UI auth sidecar is Envoy (the gateway image) with the oauth2 filter. It
// terminates TLS for the UI Route, runs the Keycloak authorization-code flow
// with PKCE, keeps the session in encrypted cookies, refreshes the access
// token, forwards it as Authorization: Bearer, and sets the identity headers
// nginx serves on /api/me. /logout ends the Keycloak session.
const (
	uiAuthConfigDir  = "/etc/envoy"
	uiAuthSecretsDir = "/etc/ui-auth"
	uiAuthCallback   = "/oauth2/callback"
	uiAuthSignout    = "/logout"
	uiAuthProbePath  = "/ping"
	// uiAuthConcurrency caps Envoy worker threads; the default (one per node
	// CPU) wastes memory for a per-pod UI sidecar.
	uiAuthConcurrency = "2"
	// UIAuthContainerName is the UI Deployment container that runs the sidecar.
	UIAuthContainerName = "auth-proxy"
)

// NameUIAuthConfigMap returns the ConfigMap holding the UI auth sidecar config.
func NameUIAuthConfigMap(cfg *costv1alpha1.CostManagementServiceConfig) string {
	return cfg.Name + "-ui-auth-config"
}

// UIHost returns the UI Route hostname, or "" until the cluster domain is known.
func UIHost(cfg *costv1alpha1.CostManagementServiceConfig) string {
	domain := clusterDomain(cfg)
	if domain == "" {
		return ""
	}
	return fmt.Sprintf("%s-ui-%s.%s", cfg.Name, cfg.Namespace, domain)
}

// UIAuthConfigMap renders the sidecar config and its file-based SDS sources.
// The SDS files only point at mounted Secret keys; no secret value is stored
// in the ConfigMap. clientID comes from the UI OAuth client Secret.
func UIAuthConfigMap(cfg *costv1alpha1.CostManagementServiceConfig, clientID string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameUIAuthConfigMap(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "ui"),
		},
		Data: map[string]string{
			"envoy.yaml":     UIAuthYAML(cfg, clientID),
			"sds-token.yaml": uiAuthSDS("token", uiAuthSecretsDir+"/client-secret"),
			"sds-hmac.yaml":  uiAuthSDS("hmac", uiAuthSecretsDir+"/hmac"),
		},
	}
}

func uiAuthSDS(name, path string) string {
	return `resources:
- "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.Secret
  name: ` + name + `
  generic_secret:
    secret:
      filename: ` + path + `
`
}

// uiAuthConfigHash is set on the UI pod template so config changes (issuer,
// client ID, audiences) roll the pods; Envoy reads its bootstrap only at start.
func uiAuthConfigHash(cfg *costv1alpha1.CostManagementServiceConfig, clientID string) string {
	h := sha256.Sum256([]byte(UIAuthYAML(cfg, clientID)))
	return fmt.Sprintf("%x", h[:8])
}

// UIAuthYAML renders the Envoy bootstrap for the UI auth sidecar.
//
// Browser-facing endpoints (authorize, end_session) and the token/JWKS calls
// all use the issuer URL, as oauth2-proxy did via OIDC discovery: Keycloak
// derives the token iss from the host it is called on unless its hostname is
// fixed, and jwt_authn validates iss against the same issuer as the gateway.
// Values from the CR and the OAuth Secret are always double-quoted: a bare
// client-id such as 12345 or "ui #2" would otherwise change type or be cut.
func UIAuthYAML(cfg *costv1alpha1.CostManagementServiceConfig, clientID string) string {
	issuer := KeycloakIssuerURL(cfg)
	oidc := issuer + "/protocol/openid-connect"
	kcHost, kcPort, useTLS := urlHostPort(issuer)
	kcHost = strconv.Quote(kcHost)
	tlsBlock := ""
	if useTLS {
		tlsBlock = keycloakUpstreamTLS(cfg, kcHost)
	}

	var audYAML strings.Builder
	for _, a := range KeycloakAudiences(cfg) {
		audYAML.WriteString("                  - ")
		audYAML.WriteString(strconv.Quote(a))
		audYAML.WriteByte('\n')
	}

	replacer := strings.NewReplacer(
		"__NODE_CLUSTER__", strconv.Quote(NameUI(cfg)),
		"__PORT__", strconv.Itoa(int(uiProxyPort)),
		"__APP_PORT__", strconv.Itoa(int(uiAppPort)),
		"__PROBE__", uiAuthProbePath,
		"__CALLBACK__", uiAuthCallback,
		"__SIGNOUT__", uiAuthSignout,
		"__REDIRECT_URI__", strconv.Quote("https://"+UIHost(cfg)+uiAuthCallback),
		"__TOKEN_URI__", strconv.Quote(oidc+"/token"),
		"__AUTHORIZE_URI__", strconv.Quote(oidc+"/auth"),
		"__END_SESSION_URI__", strconv.Quote(oidc+"/logout"),
		"__JWKS_URI__", strconv.Quote(oidc+"/certs"),
		"__ISSUER__", strconv.Quote(issuer),
		"__AUDIENCES__", audYAML.String(),
		"__CLIENT_ID__", strconv.Quote(clientID),
		"__CONFIG_DIR__", uiAuthConfigDir,
		"__KC_HOST__", kcHost,
		"__KC_PORT__", strconv.Itoa(int(kcPort)),
		"__KC_TLS__", tlsBlock,
	)
	return replacer.Replace(uiAuthYAMLTemplate)
}

// Filter order matters: the Lua filter drops client-supplied identity headers
// before jwt_authn sets them from the validated token; oauth2 runs before
// jwt_authn so a refreshed token is the one validated and forwarded.
const uiAuthYAMLTemplate = `node:
  id: ui-auth
  cluster: __NODE_CLUSTER__
static_resources:
  listeners:
  - name: ui_https
    address:
      socket_address:
        address: 0.0.0.0
        port_value: __PORT__
    per_connection_buffer_limit_bytes: 32768
    filter_chains:
    - transport_socket:
        name: envoy.transport_sockets.tls
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.transport_sockets.tls.v3.DownstreamTlsContext
          common_tls_context:
            tls_params:
              tls_minimum_protocol_version: TLSv1_2
            tls_certificates:
            - certificate_chain:
                filename: /etc/tls/private/tls.crt
              private_key:
                filename: /etc/tls/private/tls.key
      filters:
      - name: envoy.filters.network.http_connection_manager
        typed_config:
          "@type": type.googleapis.com/envoy.extensions.filters.network.http_connection_manager.v3.HttpConnectionManager
          stat_prefix: ui_auth
          codec_type: AUTO
          stream_idle_timeout: 300s
          common_http_protocol_options:
            idle_timeout: 300s
          access_log:
          - name: envoy.access_loggers.file
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.access_loggers.file.v3.FileAccessLog
              path: /dev/stdout
              log_format:
                text_format_source:
                  inline_string: "[%START_TIME%] \"%REQ(:METHOD)% %PATH(WQ)% %PROTOCOL%\" %RESPONSE_CODE% %RESPONSE_FLAGS% %BYTES_SENT% %DURATION% \"%REQ(X-FORWARDED-FOR)%\" \"%REQ(USER-AGENT)%\"\n"
          route_config:
            name: ui
            virtual_hosts:
            - name: ui
              domains: ["*"]
              routes:
              - match:
                  path: "__PROBE__"
                direct_response:
                  status: 200
                  body:
                    inline_string: OK
              - match:
                  prefix: "/"
                route:
                  cluster: ui_app
                  timeout: 60s
          http_filters:
          - name: envoy.filters.http.lua
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.filters.http.lua.v3.Lua
              default_source_code:
                inline_string: |
                  function envoy_on_request(handle)
                    local headers = handle:headers()
                    headers:remove("x-auth-request-preferred-username")
                    headers:remove("x-auth-request-email")
                    headers:remove("x-forwarded-email")
                    headers:remove("x-auth-request-org-admin")
                  end
          - name: envoy.filters.http.oauth2
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.filters.http.oauth2.v3.OAuth2
              config:
                token_endpoint:
                  cluster: keycloak
                  uri: __TOKEN_URI__
                  timeout: 5s
                authorization_endpoint: __AUTHORIZE_URI__
                end_session_endpoint: __END_SESSION_URI__
                redirect_uri: __REDIRECT_URI__
                redirect_path_matcher:
                  path:
                    exact: "__CALLBACK__"
                signout_path:
                  path:
                    exact: "__SIGNOUT__"
                forward_bearer_token: true
                use_refresh_token: true
                auth_scopes:
                - openid
                - profile
                - email
                pass_through_matcher:
                - name: ":path"
                  string_match:
                    exact: "__PROBE__"
                deny_redirect_matcher:
                - name: ":path"
                  string_match:
                    prefix: "/api/"
                cookie_configs:
                  bearer_token_cookie_config: {same_site: LAX}
                  oauth_hmac_cookie_config: {same_site: LAX}
                  oauth_expires_cookie_config: {same_site: LAX}
                  id_token_cookie_config: {same_site: LAX}
                  refresh_token_cookie_config: {same_site: LAX}
                  oauth_nonce_cookie_config: {same_site: LAX}
                  code_verifier_cookie_config: {same_site: LAX}
                credentials:
                  client_id: __CLIENT_ID__
                  token_secret:
                    name: token
                    sds_config:
                      path_config_source:
                        path: __CONFIG_DIR__/sds-token.yaml
                  hmac_secret:
                    name: hmac
                    sds_config:
                      path_config_source:
                        path: __CONFIG_DIR__/sds-hmac.yaml
          - name: envoy.filters.http.jwt_authn
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.filters.http.jwt_authn.v3.JwtAuthentication
              providers:
                keycloak:
                  issuer: __ISSUER__
                  audiences:
__AUDIENCES__                  remote_jwks:
                    http_uri:
                      uri: __JWKS_URI__
                      cluster: keycloak
                      timeout: 5s
                    cache_duration:
                      seconds: 300
                    async_fetch: {}
                  forward: true
                  payload_in_metadata: keycloak
                  claim_to_headers:
                  - header_name: x-auth-request-preferred-username
                    claim_name: preferred_username
                  - header_name: x-forwarded-email
                    claim_name: email
              rules:
              - match:
                  path: "__PROBE__"
              - match:
                  prefix: "/"
                requires:
                  provider_name: keycloak
          # /api/me reports is_org_admin from the org-admin realm role, the
          # same rule the gateway uses for the identity header.
          - name: org-admin-header
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.filters.http.lua.v3.Lua
              default_source_code:
                inline_string: |
                  local function is_org_admin(handle)
                    local jwt = handle:streamInfo():dynamicMetadata():get("envoy.filters.http.jwt_authn")
                    local payload = jwt and jwt["keycloak"]
                    local realm_access = payload and payload["realm_access"]
                    local roles = realm_access and realm_access["roles"]
                    if type(roles) ~= "table" then return false end
                    for _, role in ipairs(roles) do
                      if role == "org-admin" then return true end
                    end
                    return false
                  end
                  function envoy_on_request(handle)
                    handle:headers():replace("x-auth-request-org-admin", is_org_admin(handle) and "true" or "false")
                  end
          - name: envoy.filters.http.router
            typed_config:
              "@type": type.googleapis.com/envoy.extensions.filters.http.router.v3.Router
  clusters:
  - name: ui_app
    connect_timeout: 5s
    type: STATIC
    load_assignment:
      cluster_name: ui_app
      endpoints:
      - lb_endpoints:
        - endpoint:
            address:
              socket_address:
                address: 127.0.0.1
                port_value: __APP_PORT__
  - name: keycloak
    connect_timeout: 5s
    type: STRICT_DNS
    load_assignment:
      cluster_name: keycloak
      endpoints:
      - lb_endpoints:
        - endpoint:
            address:
              socket_address:
                address: __KC_HOST__
                port_value: __KC_PORT____KC_TLS__
`

// Command envoy renders the operator's Envoy configs (API gateway and UI auth
// sidecar) for representative CRs into a directory, one subdirectory per
// scenario, so scripts/verify-envoy-config.sh can run `envoy --mode validate`
// against the pinned gateway images.
package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/resources"
)

func baseCR() *costv1alpha1.CostManagementServiceConfig {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-management", Namespace: "cost-onprem"},
	}
	cfg.Spec.Global.ClusterDomain = "apps.example.com"
	cfg.Spec.Auth.Keycloak.URL = "https://keycloak-service.keycloak.svc.cluster.local:8443"
	cfg.Spec.Auth.Keycloak.IssuerURL = "https://keycloak-keycloak.apps.example.com"
	cfg.Spec.Auth.Keycloak.Realm = "kubernetes"
	cfg.Spec.Auth.Keycloak.Audiences = []string{"cost-management-operator", "cost-management-ui"}
	cfg.Spec.Auth.Keycloak.TLS.CACertSecretName = "keycloak-ingress-ca"
	return cfg
}

func main() {
	out := flag.String("out", "", "output directory")
	flag.Parse()
	if *out == "" {
		fmt.Fprintln(os.Stderr, "usage: envoy -out DIR")
		os.Exit(2)
	}

	verified := baseCR()
	insecure := baseCR()
	insecure.Spec.Auth.Keycloak.TLS.CACertSecretName = ""
	insecure.Spec.Auth.Keycloak.TLS.InsecureSkipVerify = true
	plain := baseCR()
	plain.Spec.Auth.Keycloak.URL = "http://keycloak-service.keycloak.svc.cluster.local:8080"
	plain.Spec.Auth.Keycloak.IssuerURL = ""
	plain.Spec.Auth.Keycloak.TLS.CACertSecretName = ""

	scenarios := map[string]*costv1alpha1.CostManagementServiceConfig{
		"tls-verified": verified, "tls-insecure": insecure, "plain-http": plain,
	}
	for name, cfg := range scenarios {
		files := map[string]string{"gateway/envoy.yaml": resources.EnvoyYAML(cfg)}
		for key, data := range resources.UIAuthConfigMap(cfg, "cost-management-ui").Data {
			files["ui-auth/"+key] = data
		}
		for rel, data := range files {
			path := filepath.Join(*out, name, rel)
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				fmt.Fprintln(os.Stderr, err)
				os.Exit(1)
			}
		}
	}
}

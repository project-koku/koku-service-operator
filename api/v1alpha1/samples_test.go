package v1alpha1

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"
)

const (
	sampleDefault    = "service.costmanagement_v1alpha1_costmanagementserviceconfig.yaml"
	sampleMinimal    = "service.costmanagement_v1alpha1_costmanagementserviceconfig_minimal.yaml"
	sampleProduction = "service.costmanagement_v1alpha1_costmanagementserviceconfig_production.yaml"
	sampleCommunity  = "service.costmanagement_v1alpha1_costmanagementserviceconfig_community.yaml"

	redhatRegistry = "registry.redhat.io"
)

func samplePath(name string) string {
	return filepath.Join("..", "..", "config", "samples", name)
}

func loadSampleCR(t *testing.T, name string) *CostManagementServiceConfig {
	t.Helper()
	data, err := os.ReadFile(samplePath(name))
	if err != nil {
		t.Fatalf("read %s: %v", name, err)
	}
	var cfg CostManagementServiceConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatalf("unmarshal %s: %v", name, err)
	}
	if cfg.APIVersion != "service.costmanagement.openshift.io/v1alpha1" {
		t.Fatalf("%s apiVersion = %q", name, cfg.APIVersion)
	}
	if cfg.Kind != "CostManagementServiceConfig" {
		t.Fatalf("%s kind = %q", name, cfg.Kind)
	}
	return &cfg
}

func TestSampleCRs_EnvoyImages(t *testing.T) {
	t.Parallel()
	for name, wantRepo := range map[string]string{
		sampleProduction: redhatRegistry + "/openshift-service-mesh/istio-proxyv2-rhel9",
		sampleCommunity:  "docker.io/envoyproxy/envoy",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := loadSampleCR(t, name)
			if got := cfg.Spec.Auth.Envoy.Image.Repository; got != wantRepo {
				t.Errorf("envoy repository = %q, want %q", got, wantRepo)
			}
		})
	}
}

// spec.ui.oauthProxy.image is deprecated (the UI auth sidecar runs the Envoy
// gateway image), so no sample may set it.
func TestSampleCRs_OmitDeprecatedOAuthProxyImage(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		sampleDefault,
		sampleMinimal,
		sampleProduction,
		sampleCommunity,
		"service.costmanagement_v1alpha1_costmanagementserviceconfig_byoi.yaml",
		"service.costmanagement_v1alpha1_costmanagementserviceconfig_crc_minimal.yaml",
		filepath.Join("byoi", "app", "costmanagementserviceconfig.yaml"),
		filepath.Join("byoi", "app", "costmanagementserviceconfig-smoke.yaml"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			data, err := os.ReadFile(samplePath(name))
			if err != nil {
				t.Fatal(err)
			}
			var doc map[string]any
			if err := yaml.Unmarshal(data, &doc); err != nil {
				t.Fatalf("unmarshal %s: %v", name, err)
			}
			if ui := optionalMap(doc, "spec", "ui"); ui != nil {
				if op, ok := ui["oauthProxy"].(map[string]any); ok {
					if _, ok := op["image"]; ok {
						t.Errorf("%s sets deprecated spec.ui.oauthProxy.image", name)
					}
				}
			}
		})
	}
}

func TestSampleCRs_DefaultLeavesExternalDBCacheValuesBlank(t *testing.T) {
	t.Parallel()
	cfg := loadSampleCR(t, sampleDefault)
	if cfg.Spec.Database.Host != "" {
		t.Errorf("default sample database.host = %q, want empty string", cfg.Spec.Database.Host)
	}
	if cfg.Spec.Database.SecretName != "" {
		t.Errorf("default sample database.secretName = %q, want empty string", cfg.Spec.Database.SecretName)
	}
	if cfg.Spec.Cache.Host != "" {
		t.Errorf("default sample cache.host = %q, want empty string", cfg.Spec.Cache.Host)
	}
	if cfg.Spec.Cache.Auth.SecretName != "" {
		t.Errorf("default sample cache.auth.secretName = %q, want empty string", cfg.Spec.Cache.Auth.SecretName)
	}
}

func TestSampleCRs_DefaultLeavesAuthKeycloakURLBlank(t *testing.T) {
	t.Parallel()
	cfg := loadSampleCR(t, sampleDefault)
	if cfg.Spec.Auth.Keycloak.URL != "" {
		t.Fatalf("default sample auth.keycloak.url = %q, want empty string", cfg.Spec.Auth.Keycloak.URL)
	}
}

func TestSampleCRs_DefaultLeavesObjectStorageValuesBlank(t *testing.T) {
	t.Parallel()
	cfg := loadSampleCR(t, sampleDefault)
	if cfg.Spec.ObjectStorage.Endpoint != "" {
		t.Fatalf("default sample objectStorage.endpoint = %q, want empty string", cfg.Spec.ObjectStorage.Endpoint)
	}
	if cfg.Spec.ObjectStorage.SecretName != "" {
		t.Fatalf("default sample objectStorage.secretName = %q, want empty string", cfg.Spec.ObjectStorage.SecretName)
	}
	if cfg.Spec.ObjectStorage.Buckets.Koku != "" {
		t.Fatalf("default sample objectStorage.buckets.koku = %q, want empty string", cfg.Spec.ObjectStorage.Buckets.Koku)
	}
	if cfg.Spec.ObjectStorage.Buckets.Ingress != "" {
		t.Fatalf("default sample objectStorage.buckets.ingress = %q, want empty string", cfg.Spec.ObjectStorage.Buckets.Ingress)
	}
}

func TestSampleCRs_DefaultShowsObjectStorageBucketsShape(t *testing.T) {
	t.Parallel()

	data, err := os.ReadFile(samplePath(sampleDefault))
	if err != nil {
		t.Fatalf("read %s: %v", sampleDefault, err)
	}
	// Decode into a generic mapping so key *presence* is distinguishable from an
	// empty value: the default template must show koku as an explicit blank
	// field while omitting the optional ingress bucket. A typed decode
	// collapses "" and omitted into the same zero value, so this inspects the
	// parsed mapping keys rather than the raw text.
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		t.Fatalf("unmarshal %s: %v", sampleDefault, err)
	}

	buckets := nestedMap(t, doc, "spec", "objectStorage", "buckets")
	koku, ok := buckets["koku"]
	if !ok {
		t.Fatalf("%s must show objectStorage.buckets.koku as an explicit field", sampleDefault)
	}
	if koku != "" {
		t.Fatalf("%s objectStorage.buckets.koku = %v, want an explicit blank field", sampleDefault, koku)
	}
	// ingress is optional (it inherits koku). The default template omits it to
	// avoid suggesting fields
	// users would blindly fill in.
	if _, ok := buckets["ingress"]; ok {
		t.Fatalf("%s must omit objectStorage.buckets.ingress (optional, inherits koku)", sampleDefault)
	}
	// Legacy bucket fields are removed in favor of objectStorage.buckets.
	if ingress := optionalMap(doc, "spec", "ingress"); ingress != nil {
		if _, ok := ingress["stagingBucket"]; ok {
			t.Fatalf("%s must not use legacy ingress.stagingBucket", sampleDefault)
		}
	}
	if storage := optionalMap(doc, "spec", "costManagement", "storage"); storage != nil {
		if _, ok := storage["bucketName"]; ok {
			t.Fatalf("%s must not use legacy costManagement.storage.bucketName", sampleDefault)
		}
	}
}

// optionalMap walks a decoded YAML document to the mapping at the given key
// path, returning nil if any segment is absent or not a mapping (so callers can
// assert that a subtree is omitted).
func optionalMap(doc map[string]any, path ...string) map[string]any {
	cur := doc
	for _, key := range path {
		next, ok := cur[key].(map[string]any)
		if !ok {
			return nil
		}
		cur = next
	}
	return cur
}

// nestedMap is optionalMap with a fatal assertion that the mapping exists.
func nestedMap(t *testing.T, doc map[string]any, path ...string) map[string]any {
	t.Helper()
	m := optionalMap(doc, path...)
	if m == nil {
		t.Fatalf("path %q is missing or not a mapping", strings.Join(path, "."))
	}
	return m
}

func TestSampleCRs_MinimalAndProductionOmitDistinctIngressBucket(t *testing.T) {
	t.Parallel()
	// buckets.ingress inherits buckets.koku; the minimal and production samples
	// must not reintroduce a distinct upload bucket (only the _byoi sample
	// documents that override). They must still set buckets.koku so uploads and
	// reads resolve to a real bucket.
	for _, name := range []string{sampleMinimal, sampleProduction} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := loadSampleCR(t, name)
			if cfg.Spec.ObjectStorage.Buckets.Koku == "" {
				t.Errorf("%s objectStorage.buckets.koku is empty, want a koku bucket", name)
			}
			if cfg.Spec.ObjectStorage.Buckets.Ingress != "" {
				t.Errorf("%s objectStorage.buckets.ingress = %q, want empty (inherits koku)",
					name, cfg.Spec.ObjectStorage.Buckets.Ingress)
			}
		})
	}
}

func TestSampleCRs_DefaultLeavesKafkaBootstrapBlank(t *testing.T) {
	t.Parallel()
	cfg := loadSampleCR(t, sampleDefault)
	if cfg.Spec.Kafka.BootstrapServers != "" {
		t.Fatalf("default sample kafka.bootstrapServers = %q, want empty string", cfg.Spec.Kafka.BootstrapServers)
	}
}

func TestProductionSampleUsesLargeProfile(t *testing.T) {
	t.Parallel()
	cfg := loadSampleCR(t, sampleProduction)
	if cfg.Spec.Profile != ProfileLarge {
		t.Errorf("profile = %q, want %q", cfg.Spec.Profile, ProfileLarge)
	}
	// One explicit resources override remains as the precedence example.
	res := cfg.Spec.CostManagement.Listener.Resources
	if len(res.Requests) == 0 && len(res.Limits) == 0 {
		t.Error("listener resources override missing; sample should demonstrate precedence over the profile")
	}
	// The override replaces the profile whole, so it must not downgrade memory.
	if got, min := res.Requests.Memory(), resource.MustParse("2Gi"); got.Cmp(min) < 0 {
		t.Errorf("listener memory request = %s, want >= %s", got, &min)
	}
	if got, min := res.Limits.Memory(), resource.MustParse("4Gi"); got.Cmp(min) < 0 {
		t.Errorf("listener memory limit = %s, want >= %s", got, &min)
	}
	// Overrides that merely duplicate the profile were dropped.
	api := cfg.Spec.CostManagement.API
	if api.Replicas != nil || len(api.Resources.Requests) != 0 || len(api.Resources.Limits) != 0 {
		t.Error("koku api replicas/resources should come from the large profile, not the sample")
	}
	if cfg.Spec.Monitoring.Enabled == nil || !*cfg.Spec.Monitoring.Enabled {
		t.Error("monitoring.enabled should stay true in the production sample")
	}
}

// findReplicaPins returns the dotted paths of every replica-count key
// ("replicas", or spec.ui's "replicaCount") in a decoded YAML tree.
func findReplicaPins(node any, path string) []string {
	var out []string
	switch v := node.(type) {
	case map[string]any:
		for k, child := range v {
			p := path + "." + k
			if k == "replicas" || k == "replicaCount" {
				out = append(out, p)
			}
			out = append(out, findReplicaPins(child, p)...)
		}
	case []any:
		for _, child := range v {
			out = append(out, findReplicaPins(child, path)...)
		}
	}
	return out
}

// The default sample is alm-examples[0] in the OLM bundle, so it must let the
// profile drive sizing rather than pinning replicas.
func TestSampleCRs_ProfileDrivesReplicas(t *testing.T) {
	t.Parallel()
	for _, name := range []string{
		sampleDefault,
		sampleCommunity,
		"service.costmanagement_v1alpha1_costmanagementserviceconfig_byoi.yaml",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cfg := loadSampleCR(t, name)
			if cfg.Spec.Profile != ProfileSmall {
				t.Errorf("profile = %q, want %q", cfg.Spec.Profile, ProfileSmall)
			}
			data, err := os.ReadFile(samplePath(name))
			if err != nil {
				t.Fatal(err)
			}
			var tree map[string]any
			if err := yaml.Unmarshal(data, &tree); err != nil {
				t.Fatal(err)
			}
			if pins := findReplicaPins(tree, ""); len(pins) != 0 {
				t.Errorf("replica pins defeat spec.profile: %v", pins)
			}
		})
	}
}

// The hand-maintained CSV initialization-resource annotation is what OLM
// offers as the default CR in the console; it must stay equal to the default
// sample (profile-driven, no replica pins).
func TestCSVInitializationResourceMatchesDefaultSample(t *testing.T) {
	t.Parallel()
	csvData, err := os.ReadFile(filepath.Join("..", "..", "config", "manifests", "bases", "koku-service-operator.clusterserviceversion.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var csv struct {
		Metadata struct {
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	if err := yaml.Unmarshal(csvData, &csv); err != nil {
		t.Fatal(err)
	}
	raw, ok := csv.Metadata.Annotations["operatorframework.io/initialization-resource"]
	if !ok {
		t.Fatal("CSV base lacks operatorframework.io/initialization-resource")
	}
	var got, want map[string]any
	if err := yaml.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("parse annotation: %v", err)
	}
	sample, err := os.ReadFile(samplePath(sampleDefault))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(sample, &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("initialization-resource differs from default sample\n got: %v\nwant: %v", got, want)
	}
	if pins := findReplicaPins(got, ""); len(pins) != 0 {
		t.Errorf("annotation pins replicas: %v", pins)
	}
}

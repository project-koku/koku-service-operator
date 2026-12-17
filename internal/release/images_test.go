package release

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	cost "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/resources"
	"sigs.k8s.io/yaml"
)

func mustCurrentBundle(t *testing.T) Bundle {
	t.Helper()
	bundle, err := Current()
	if err != nil {
		t.Fatal(err)
	}
	return bundle
}

func TestBundleRelatedImagesMatchRelease(t *testing.T) {
	data, err := os.ReadFile("../../bundle/manifests/koku-service-operator.clusterserviceversion.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var csv struct {
		Spec struct {
			RelatedImages []struct{ Name, Image string } `json:"relatedImages"`
			Install       struct {
				Spec struct {
					Deployments []struct {
						Spec struct {
							Template struct {
								Spec struct {
									Containers []struct {
										Name string
										Env  []struct{ Name, Value string }
									}
								}
							}
						}
					}
				}
			}
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(data, &csv); err != nil {
		t.Fatal(err)
	}
	related := map[string]string{}
	var operator string
	for _, image := range csv.Spec.RelatedImages {
		if image.Name == "koku-service-operator" {
			operator = image.Image
			continue
		}
		if _, exists := related[image.Name]; exists {
			t.Fatalf("duplicate related image %q", image.Name)
		}
		related[image.Name] = image.Image
	}
	shippedRelease := mustCurrentBundle(t)
	if operator == "" || len(related) != len(shippedRelease) {
		t.Fatal("incomplete bundle image set")
	}
	// IMG can select a development operator by tag or digest. Accept either
	// the complete embedded map or a fully pinned release, never a mixture.
	// CI independently verifies each release digest against the public index.
	if !maps.Equal(related, shippedRelease) {
		if image, err := ParseImage(operator); err != nil || image.Digest == "" {
			t.Fatalf("pinned operands require a pinned operator, got %q", operator)
		}
		for key, ref := range shippedRelease {
			source, err := ParseImage(ref)
			if err != nil {
				t.Fatal(err)
			}
			pin, err := ParseImage(related[key])
			if err != nil || pin.Repository != source.Repository || pin.Digest == "" {
				t.Fatalf("expected index pin for %s, got %q", ref, related[key])
			}
		}
	}
	var environ []string
	for _, deployment := range csv.Spec.Install.Spec.Deployments {
		for _, container := range deployment.Spec.Template.Spec.Containers {
			if container.Name != "manager" {
				continue
			}
			for _, env := range container.Env {
				environ = append(environ, env.Name+"="+env.Value)
			}
		}
	}
	fromCSV, err := load(nil, environ)
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(map[string]string(fromCSV), related) {
		t.Fatalf("manager %s* variables differ from relatedImages; regenerate the bundle", EnvPrefix)
	}
}

// The OperatorHub example pins no operand images, so upstream and Red Hat
// bundles share it; every workload image must come from the release.
func TestDefaultSampleResolvesFromRelease(t *testing.T) {
	data, err := os.ReadFile("../../config/samples/service.costmanagement_v1alpha1_costmanagementserviceconfig.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var cfg cost.CostManagementServiceConfig
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Spec.Upgrade.ImagePolicy != cost.ImagePolicyFollowOperator {
		t.Fatalf("default sample imagePolicy = %q, want FollowOperator", cfg.Spec.Upgrade.ImagePolicy)
	}
	for path, image := range map[string]cost.ImageSpec{
		"spec.costManagement.api.image":  cfg.Spec.CostManagement.API.Image,
		"spec.costManagement.masu.image": cfg.Spec.CostManagement.Masu.Image,
		"spec.auth.envoy.image":          cfg.Spec.Auth.Envoy.Image,
		"spec.ui.app.image":              cfg.Spec.UI.App.Image,
	} {
		if hasReference(image) {
			t.Errorf("default sample pins %s; leave operand images to the release", path)
		}
	}
	if err := mustCurrentBundle(t).Resolve(&cfg); err != nil {
		t.Fatal(err)
	}
	if missing := resources.MissingWorkloadImages(&cfg); len(missing) > 0 {
		t.Fatalf("default sample is missing images after release resolution: %v", missing)
	}
}

func TestEnvironmentOverridesEmbeddedRelease(t *testing.T) {
	embedded := mustCurrentBundle(t)
	environ := make([]string, 0, len(embedded)+2)
	for key := range embedded {
		environ = append(environ, EnvName(key)+"=registry.example.com/"+strings.ToLower(key)+":v2")
	}
	environ = append(environ, "PATH=/usr/bin", "RELATED_IMAGE_=ignored")
	data, err := json.Marshal(embedded)
	if err != nil {
		t.Fatal(err)
	}
	fromEnv, err := load(data, environ)
	if err != nil {
		t.Fatal(err)
	}
	if fromEnv["gateway"] != "registry.example.com/gateway:v2" || len(fromEnv) != len(embedded) {
		t.Fatalf("environment release = %v", fromEnv)
	}
	if fromEnv.ID() == embedded.ID() {
		t.Fatal("environment release must have its own identity")
	}
	if fallback, err := load(data, []string{"PATH=/usr/bin"}); err != nil || fallback.ID() != embedded.ID() {
		t.Fatalf("without %s* variables the embedded release applies: %v", EnvPrefix, err)
	}
	// A partial set is not merged with the embedded release.
	keys := slices.Sorted(maps.Keys(embedded))
	_, err = load(data, []string{EnvName(keys[1]) + "=registry.example.com/" + keys[1] + ":v2"})
	if err == nil || !strings.Contains(err.Error(), "RELATED_IMAGE_* environment is missing required image "+strconv.Quote(keys[0])) {
		t.Fatalf("partial environment release error = %v", err)
	}
	_, err = load(data, append(environ[:len(embedded)-1:len(embedded)-1], EnvName(keys[0])+"=invalid", EnvName(keys[1])+"=x"))
	if err == nil || !strings.Contains(err.Error(), "RELATED_IMAGE_* environment") {
		t.Fatalf("invalid environment release error = %v", err)
	}
}

func TestEnvNameRoundTrip(t *testing.T) {
	cases := map[string]string{"single": "RELATED_IMAGE_SINGLE", "camelCaseKey": "RELATED_IMAGE_CAMEL_CASE_KEY"}
	for key := range mustCurrentBundle(t) {
		cases[key] = EnvName(key)
	}
	for key, env := range cases {
		if got := EnvName(key); got != env {
			t.Fatalf("EnvName(%q) = %q, want %q", key, got, env)
		}
		if got := keyFromEnv(strings.TrimPrefix(env, EnvPrefix)); got != key {
			t.Fatalf("keyFromEnv(%q) = %q, want %q", env, got, key)
		}
	}
}

func TestResolveImageOwnership(t *testing.T) {
	for _, policy := range []string{"", "Pinned", "FollowOperator"} {
		t.Run(policy, func(t *testing.T) {
			cfg := &cost.CostManagementServiceConfig{}
			cfg.Spec.Upgrade.ImagePolicy = policy
			if err := mustCurrentBundle(t).Resolve(cfg); err != nil {
				t.Fatal(err)
			}
			_, present := resources.KokuImage(cfg)
			if present != (policy == "FollowOperator") {
				t.Fatalf("policy %q unexpectedly resolved Koku: %v", policy, present)
			}
		})
	}
	cfg := &cost.CostManagementServiceConfig{}
	cfg.Spec.Upgrade.ImagePolicy = "FollowOperator"
	cfg.Spec.CostManagement.API.Image = cost.ImageSpec{Repository: "quay.io/custom/koku", Digest: "sha256:" + strings.Repeat("a", 64)}
	if err := mustCurrentBundle(t).Resolve(cfg); err != nil {
		t.Fatal(err)
	}
	image, _ := resources.KokuImage(cfg)
	if !strings.HasPrefix(image, "quay.io/custom/koku@") {
		t.Fatal("explicit pin overwritten")
	}
	if cfg.Spec.CostManagement.Masu.Image.Repository != "" {
		t.Fatal("omitted Masu must inherit the effective API image")
	}
	cfg.Spec.Upgrade.ImagePolicy = "invalid"
	if err := mustCurrentBundle(t).Resolve(cfg); err == nil {
		t.Fatal("invalid policy accepted")
	}
}
func TestReleaseBundleChanges(t *testing.T) {
	a, b := mustCurrentBundle(t), mustCurrentBundle(t)
	b["koku"] = "quay.io/custom/koku:v2"
	if a.ID() == b.ID() {
		t.Fatal("release change did not change identity")
	}
	cfg := &cost.CostManagementServiceConfig{}
	cfg.Spec.Upgrade.ImagePolicy = "FollowOperator"
	if err := (Bundle{}).Resolve(cfg); err == nil {
		t.Fatal("missing release metadata must fail closed")
	}
	for _, ref := range mustCurrentBundle(t) {
		image, err := ParseImage(ref)
		if err != nil {
			t.Fatal(err)
		}
		if got, _ := resources.ImageRef(image); got != ref {
			t.Fatalf("image reference changed: %s", got)
		}
	}
	for _, ref := range []string{"", "quay.io/image", "quay.io/image@sha256:bad"} {
		if _, err := ParseImage(ref); err == nil {
			t.Fatalf("invalid reference %q accepted", ref)
		}
	}
	if _, err := ParseImage("localhost:5000/image@sha256:" + strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
}

func TestParseBundleReturnsContextualErrors(t *testing.T) {
	if _, err := parseBundle([]byte("{")); err == nil || !strings.Contains(err.Error(), "decode embedded images.json") {
		t.Fatalf("malformed embedded JSON error = %v", err)
	}
	_, err := parseBundle([]byte(`{"koku":"quay.io/project-koku/koku-onprem:v1"}`))
	if err == nil || !strings.Contains(err.Error(), `missing required image "gateway"`) {
		t.Fatalf("incomplete embedded image map error = %v", err)
	}
	data := []byte(`{"gateway":"invalid","koku":"x","ui":"x"}`)
	_, err = parseBundle(data)
	if err == nil || !strings.Contains(err.Error(), `image "gateway"`) {
		t.Fatalf("invalid embedded image reference error = %v", err)
	}
}

func TestAutomaticReleaseEdges(t *testing.T) {
	original := &cost.CostManagementServiceConfig{}
	original.Spec.Upgrade.ImagePolicy = "FollowOperator"
	var sources []string
	if err := json.Unmarshal(compatibleSources, &sources); err != nil {
		t.Fatal(err)
	}
	if len(sources) == 0 {
		t.Fatal("expected a supported development upgrade source")
	}
	next := mustCurrentBundle(t)
	target := maps.Clone(map[string]string(next))
	target["masu"] = next["koku"]
	previous := maps.Clone(target)
	previous["koku"] = "quay.io/example/koku:previous"
	previous["masu"] = previous["koku"]
	source := &cost.ApplicationRevision{ReleaseID: sources[0], ReleaseManaged: true, Images: previous}
	if err := next.ValidateTransition(original, source, target); err != nil {
		t.Fatal(err)
	}
	missingImage := maps.Clone(next)
	delete(missingImage, "ui")
	err := missingImage.ValidateTransition(original, source, target)
	if err == nil || !strings.Contains(err.Error(), `missing required image "ui"`) {
		t.Fatalf("missing target image diagnostic = %v", err)
	}
	source.ReleaseManaged = false
	err = next.ValidateTransition(original, source, target)
	if err == nil || !strings.Contains(err.Error(), "do not match declared release") {
		t.Fatalf("custom source should explain that its images do not match the declared release: %v", err)
	}
	source.ReleaseManaged = true
	source.ReleaseID = "unknown"
	if err := next.ValidateTransition(original, source, target); err == nil {
		t.Fatal("unknown source release accepted")
	}
	source.ReleaseID = sources[0]
	target["ui"] = "custom/ui:v1"
	if err := next.ValidateTransition(original, source, target); err == nil {
		t.Fatal("mixed target accepted as a shipped combination")
	}
}

func TestCurrentReleaseDoesNotAuthorizeFutureUpgrades(t *testing.T) {
	requested := &cost.CostManagementServiceConfig{}
	requested.Spec.Upgrade.ImagePolicy = cost.ImagePolicyFollowOperator
	current := mustCurrentBundle(t)
	source := &cost.ApplicationRevision{ReleaseID: current.ID(), ReleaseManaged: true, Images: current}
	future := maps.Clone(current)
	future["koku"] = "quay.io/project-koku/koku-onprem:v2"
	target := maps.Clone(map[string]string(future))
	target["masu"] = future["koku"]
	err := future.ValidateTransition(requested, source, target)
	if err == nil || !strings.Contains(err.Error(), "no declared operator-managed upgrade edge") {
		t.Fatalf("expected an undeclared upgrade error, got %v", err)
	}
}

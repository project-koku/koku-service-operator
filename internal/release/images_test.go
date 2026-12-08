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
	for _, image := range csv.Spec.RelatedImages {
		if image.Name != "koku-service-operator" {
			related[image.Name] = image.Image
		}
	}
	shippedRelease := map[string]string(mustCurrentBundle(t))
	if !maps.Equal(related, shippedRelease) {
		t.Fatal("bundle operands differ from the operator's shipped release manifest; regenerate the bundle")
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
	if !maps.Equal(map[string]string(fromCSV), shippedRelease) {
		t.Fatalf("manager %s* variables differ from the shipped release; regenerate the bundle", EnvPrefix)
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
	// rbac, ros and kruize pins leave with those components (PR #259).
	for path, image := range map[string]cost.ImageSpec{
		"spec.costManagement.api.image":  cfg.Spec.CostManagement.API.Image,
		"spec.costManagement.masu.image": cfg.Spec.CostManagement.Masu.Image,
		"spec.ingress.image":             cfg.Spec.Ingress.Image,
		"spec.auth.envoy.image":          cfg.Spec.Auth.Envoy.Image,
		"spec.ui.app.image":              cfg.Spec.UI.App.Image,
		"spec.ui.oauthProxy.image":       cfg.Spec.UI.OAuthProxy.Image,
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
	if fromEnv["oauthProxy"] != "registry.example.com/oauthproxy:v2" || len(fromEnv) != len(embedded) {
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
	cfg.Spec.RBAC.Image = cost.ImageSpec{Repository: "partial"}
	if err := mustCurrentBundle(t).Resolve(cfg); err == nil {
		t.Fatal("partial override accepted")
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
	_, err := parseBundle([]byte(`{"koku":"quay.io/project-koku/koku:v1"}`))
	if err == nil || !strings.Contains(err.Error(), `missing required image "gateway"`) {
		t.Fatalf("incomplete embedded image map error = %v", err)
	}
	data := []byte(`{"gateway":"invalid","ingress":"x","koku":"x","kruize":"x","oauthProxy":"x","rbac":"x","ros":"x","ui":"x"}`)
	_, err = parseBundle(data)
	if err == nil || !strings.Contains(err.Error(), `image "gateway"`) {
		t.Fatalf("invalid embedded image reference error = %v", err)
	}
}

func TestAutomaticReleaseEdges(t *testing.T) {
	original := &cost.CostManagementServiceConfig{}
	original.Spec.Upgrade.ImagePolicy = "FollowOperator"
	effective := original.DeepCopy()
	old := mustCurrentBundle(t)
	if err := old.Resolve(effective); err != nil {
		t.Fatal(err)
	}
	source := &cost.ApplicationRevision{ReleaseID: old.ID(), ReleaseManaged: old.Matches(effective), Images: map[string]string{}}
	for key, image := range ImageFields(effective) {
		if key == "ros" || key == "kruize" {
			continue
		}
		source.Images[key], _ = resources.ImageRef(*image)
	}
	source.Images["masu"] = source.Images["koku"]
	target := map[string]string{}
	maps.Copy(target, source.Images)
	next := mustCurrentBundle(t)
	next["koku"] = "quay.io/project-koku/koku:v2"
	target["koku"], target["masu"] = next["koku"], next["koku"]
	if err := next.ValidateTransition(original, source, target); err != nil {
		t.Fatal(err)
	}
	missingImage := Bundle{}
	maps.Copy(missingImage, next)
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
	source.ReleaseID = old.ID()
	target["ui"] = "custom/ui:v1"
	if err := next.ValidateTransition(original, source, target); err == nil {
		t.Fatal("mixed target accepted as a shipped combination")
	}
}

func TestDisablingROSDoesNotSelectNewImages(t *testing.T) {
	requested := &cost.CostManagementServiceConfig{}
	requested.Spec.Upgrade.ImagePolicy = cost.ImagePolicyFollowOperator
	effective := requested.DeepCopy()
	if err := mustCurrentBundle(t).Resolve(effective); err != nil {
		t.Fatal(err)
	}
	target := map[string]string{}
	for key, image := range ImageFields(effective) {
		if key != "ros" && key != "kruize" {
			target[key], _ = resources.ImageRef(*image)
		}
	}
	target["masu"] = target["koku"]
	source := &cost.ApplicationRevision{ReleaseID: "custom-release", Images: map[string]string{}}
	maps.Copy(source.Images, target)
	source.Images["ros"], source.Images["kruize"] = "custom/ros:v1", "custom/kruize:v1"
	if err := mustCurrentBundle(t).ValidateTransition(requested, source, target); err != nil {
		t.Fatalf("removing ROS does not automatically select any new application version: %v", err)
	}
}

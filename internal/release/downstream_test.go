package release

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// downstreamRef matches the pullspecs the Konflux prepare-bundle task may ship.
var downstreamRef = regexp.MustCompile(`^registry\.redhat\.io/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$`)

// konfluxBuild matches the nudged operator build reference.
var konfluxBuild = regexp.MustCompile(`^quay\.io/redhat-user-workloads/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$`)

// releaseRepo matches a registry.redhat.io repository without tag or digest.
var releaseRepo = regexp.MustCompile(`^registry\.redhat\.io/[a-z0-9._/-]+$`)

var olmPackage = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// TestDownstreamRelease checks hack/bundle/downstream.yaml before Konflux uses
// it: a distinct OLM package, a digest-pinned Konflux operator build with a
// registry.redhat.io release repository, digest-pinned registry.redhat.io
// operands, and only operands the operator knows.
func TestDownstreamRelease(t *testing.T) {
	data, err := os.ReadFile("../../hack/bundle/downstream.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var release struct {
		Package            string            `json:"package"`
		Operator           string            `json:"operator"`
		OperatorRepository string            `json:"operatorRepository"`
		Operands           map[string]string `json:"operands"`
		Annotations        map[string]string `json:"annotations"`
	}
	if err := yaml.UnmarshalStrict(data, &release); err != nil {
		t.Fatal(err)
	}
	if !olmPackage.MatchString(release.Package) || release.Package == "koku-service-operator" {
		t.Errorf("package %q must be a distinct DNS-1123 OLM package name", release.Package)
	}
	if !konfluxBuild.MatchString(release.Operator) {
		t.Errorf("operator %q must be the Konflux build pinned by digest (nudges update it)", release.Operator)
	}
	if !releaseRepo.MatchString(release.OperatorRepository) {
		t.Errorf("operatorRepository %q must be a registry.redhat.io repository without tag or digest", release.OperatorRepository)
	}
	if len(release.Operands) == 0 {
		t.Fatal("operands must not be empty")
	}
	upstream := mustCurrentBundle(t)
	for key, ref := range release.Operands {
		if _, known := upstream[key]; !known {
			t.Errorf("operand %q is not in internal/release/images.json", key)
		}
		if !downstreamRef.MatchString(ref) {
			t.Errorf("operand %s %q must be a registry.redhat.io pullspec pinned by digest", key, ref)
		}
	}
}

// TestOperatorNameLabel keeps the Konflux operator image's name label equal to
// operatorRepository in downstream.yaml; the release check-labels task fails
// on any mismatch.
func TestOperatorNameLabel(t *testing.T) {
	data, err := os.ReadFile("../../hack/bundle/downstream.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var release struct {
		OperatorRepository string `json:"operatorRepository"`
	}
	if err := yaml.Unmarshal(data, &release); err != nil {
		t.Fatal(err)
	}
	repo := strings.TrimPrefix(release.OperatorRepository, "registry.redhat.io/")

	data, err = os.ReadFile("../../.tekton/operator-build-pipeline.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var pipeline struct {
		Spec struct {
			Tasks []struct {
				Name   string `json:"name"`
				Params []struct {
					Name  string `json:"name"`
					Value any    `json:"value"`
				} `json:"params"`
			} `json:"tasks"`
		} `json:"spec"`
	}
	if err := yaml.Unmarshal(data, &pipeline); err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, task := range pipeline.Spec.Tasks {
		for _, p := range task.Params {
			labels, ok := p.Value.([]any)
			if p.Name != "LABELS" || !ok {
				continue
			}
			for _, l := range labels {
				if s, ok := l.(string); ok && strings.HasPrefix(s, "name=") {
					names = append(names, strings.TrimPrefix(s, "name="))
				}
			}
		}
	}
	if len(names) != 1 || names[0] != repo {
		t.Fatalf("operator build name labels = %q, want exactly [%q]", names, repo)
	}
}

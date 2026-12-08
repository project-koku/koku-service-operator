package release

import (
	"os"
	"regexp"
	"testing"

	"sigs.k8s.io/yaml"
)

// downstreamRef matches the pullspecs the Konflux prepare-bundle task may ship.
var downstreamRef = regexp.MustCompile(`^registry\.redhat\.io/[a-z0-9._/-]+@sha256:[0-9a-f]{64}$`)

var olmPackage = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`)

// TestDownstreamRelease checks hack/bundle/downstream.yaml before Konflux uses
// it: a distinct OLM package, digest-pinned registry.redhat.io pullspecs, and
// only operands the operator knows.
func TestDownstreamRelease(t *testing.T) {
	data, err := os.ReadFile("../../hack/bundle/downstream.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var release struct {
		Package     string            `json:"package"`
		Operator    string            `json:"operator"`
		Operands    map[string]string `json:"operands"`
		Annotations map[string]string `json:"annotations"`
	}
	if err := yaml.UnmarshalStrict(data, &release); err != nil {
		t.Fatal(err)
	}
	if !olmPackage.MatchString(release.Package) || release.Package == "koku-service-operator" {
		t.Errorf("package %q must be a distinct DNS-1123 OLM package name", release.Package)
	}
	if !downstreamRef.MatchString(release.Operator) {
		t.Errorf("operator %q must be a registry.redhat.io pullspec pinned by digest", release.Operator)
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

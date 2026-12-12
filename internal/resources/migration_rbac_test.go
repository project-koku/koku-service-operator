package resources

import (
	"os/exec"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

func TestRBACMigrationScriptUsesMini(t *testing.T) {
	script := rbacMigrationScript()
	for _, want := range []string{
		"/usr/local/bin/rbac-mini migrate",
		"/usr/local/bin/rbac-mini seed",
	} {
		if !strings.Contains(script, want) {
			t.Errorf("rbacMigrationScript missing %q", want)
		}
	}
	for _, obsolete := range []string{"manage.py", "insights-rbac", "python"} {
		if strings.Contains(script, obsolete) {
			t.Errorf("rbacMigrationScript contains obsolete Django command %q", obsolete)
		}
	}
}

// TestMigrationScriptsSyntax runs bash -n on every migration script string to
// catch syntax errors (orphaned loop bodies, unclosed heredocs, etc.) that
// pattern-match tests would miss.
func TestMigrationScriptsSyntax(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	scripts := map[string]string{
		"kokuMigrationScript": kokuMigrationScript(),
		"rbacMigrationScript": rbacMigrationScript(),
	}
	for name, script := range scripts {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("bash", "-n", "-c", script)
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Errorf("%s has a bash syntax error:\n%s", name, string(out))
			}
		})
	}
}

func TestRBACMigrationJobUsesOperatorImage(t *testing.T) {
	old := OperatorImage
	OperatorImage = "quay.io/project-koku/koku-service-operator:test"
	t.Cleanup(func() { OperatorImage = old })

	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-onprem", Namespace: "cost-tests"},
	}
	job := RBACMigrationJob(cfg, "test")
	if job == nil {
		t.Fatal("RBACMigrationJob returned nil with OperatorImage set")
	}
	if got := job.Annotations[MigrationImageTagAnnotation]; got != "test-cmseed2" {
		t.Errorf("image-tag annotation = %q, want test-cmseed2", got)
	}
	pod := job.Spec.Template.Spec
	c := pod.Containers[0]
	if c.Image != OperatorImage {
		t.Errorf("Image = %q, want operator image %q", c.Image, OperatorImage)
	}
	if len(c.Command) < 2 || c.Command[0] != "bash" || c.Command[1] != "-c" {
		t.Errorf("Command = %v, want [bash -c script]", c.Command)
	}
	if !strings.Contains(c.Command[2], "/usr/local/bin/rbac-mini migrate") {
		t.Errorf("script missing rbac-mini migrate: %q", c.Command[2])
	}
}

func TestRBACMigrationJobRequiresOperatorImage(t *testing.T) {
	old := OperatorImage
	OperatorImage = ""
	t.Cleanup(func() { OperatorImage = old })
	if job := RBACMigrationJob(&costv1alpha1.CostManagementServiceConfig{}, "test"); job != nil {
		t.Fatal("empty OperatorImage must return nil")
	}
}

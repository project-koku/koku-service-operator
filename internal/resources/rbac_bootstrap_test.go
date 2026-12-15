package resources

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

func reportingCfg(clients ...costv1alpha1.ReportingClientSpec) *costv1alpha1.CostManagementServiceConfig {
	cfg := &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "cost-onprem", Namespace: "cost-tests"},
	}
	cfg.Spec.RBAC.ReportingClients = clients
	return cfg
}

func withOperatorImage(t *testing.T) {
	t.Helper()
	old := OperatorImage
	OperatorImage = "quay.io/project-koku/koku-service-operator:test"
	t.Cleanup(func() { OperatorImage = old })
}

func TestRBACBootstrapJobAbsentWithoutReportingClients(t *testing.T) {
	withOperatorImage(t)
	if job := RBACBootstrapJob(reportingCfg(), "test"); job != nil {
		t.Fatalf("expected no bootstrap Job without reporting clients, got %s", job.Name)
	}
	old := OperatorImage
	OperatorImage = ""
	t.Cleanup(func() { OperatorImage = old })
	cfg := reportingCfg(costv1alpha1.ReportingClientSpec{ClientID: "cmmo", OrgID: "1", AccountNumber: "2"})
	if job := RBACBootstrapJob(cfg, "test"); job != nil {
		t.Fatal("expected no bootstrap Job without an operator image")
	}
}

func TestRBACBootstrapJobPassesClientsThroughEnv(t *testing.T) {
	withOperatorImage(t)
	cfg := reportingCfg(
		costv1alpha1.ReportingClientSpec{ClientID: "cost-management-operator", OrgID: "100001", AccountNumber: "1111111"},
		costv1alpha1.ReportingClientSpec{ClientID: "cluster-b.cmmo", OrgID: "100002", AccountNumber: "2222222"},
	)
	job := RBACBootstrapJob(cfg, "test")
	if job == nil {
		t.Fatal("expected a bootstrap Job")
	}
	if job.Name != "cost-onprem-rbac-bootstrap" || job.Labels[labelComponent] != "rbac-bootstrap" {
		t.Fatalf("unexpected name/component: %s %q", job.Name, job.Labels[labelComponent])
	}
	pod := job.Spec.Template.Spec
	if pod.ServiceAccountName != NameRBACServiceAccount(cfg) {
		t.Fatalf("service account = %q, want the RBAC family account", pod.ServiceAccountName)
	}
	if len(pod.InitContainers) != 1 || pod.InitContainers[0].Name == "" {
		t.Fatalf("expected the wait-for-postgres init container, got %+v", pod.InitContainers)
	}
	c := pod.Containers[0]
	if c.Image != OperatorImage {
		t.Fatalf("image = %q, want the operator image", c.Image)
	}
	if sc := c.SecurityContext; sc == nil || sc.ReadOnlyRootFilesystem == nil || !*sc.ReadOnlyRootFilesystem ||
		sc.RunAsNonRoot == nil || !*sc.RunAsNonRoot || sc.AllowPrivilegeEscalation == nil || *sc.AllowPrivilegeEscalation {
		t.Fatalf("bootstrap container must run non-root with a read-only root filesystem: %+v", sc)
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	got, ok := env["RBAC_REPORTING_CLIENTS"]
	if !ok {
		t.Fatal("env RBAC_REPORTING_CLIENTS missing")
	}
	want := "100001 1111111 cost-management-operator\n100002 2222222 cluster-b.cmmo"
	if got != want {
		t.Fatalf("RBAC_REPORTING_CLIENTS = %q, want %q", got, want)
	}
	script := strings.Join(c.Command, " ")
	for _, value := range []string{"100001", "1111111", "cost-management-operator", "cluster-b.cmmo"} {
		if strings.Contains(script, value) {
			t.Fatalf("CR value %q is part of the script; it must come only from the environment", value)
		}
	}
}

func TestRBACBootstrapExecutionIDFollowsClients(t *testing.T) {
	withOperatorImage(t)
	one := costv1alpha1.ReportingClientSpec{ClientID: "cmmo-a", OrgID: "100001", AccountNumber: "1111111"}
	two := costv1alpha1.ReportingClientSpec{ClientID: "cmmo-b", OrgID: "100001", AccountNumber: "1111111"}
	base := MigrationExecutionID(RBACBootstrapJob(reportingCfg(one), "test"))
	if same := MigrationExecutionID(RBACBootstrapJob(reportingCfg(one), "test")); same != base {
		t.Fatal("execution ID is not stable for identical clients")
	}
	if changed := MigrationExecutionID(RBACBootstrapJob(reportingCfg(one, two), "test")); changed == base {
		t.Fatal("adding a reporting client must change the execution ID so the Job reruns")
	}
}

// TestRBACBootstrapScriptPassesEachFieldAsOneArgument runs the script with a
// stub rbac-mini and checks the exact argv, including a value the CRD would
// reject: it must reach rbac-mini literally, never be evaluated by the shell.
func TestRBACBootstrapScriptPassesEachFieldAsOneArgument(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	argsLog := filepath.Join(dir, "args")
	marker := filepath.Join(dir, "evaluated")
	stub := filepath.Join(dir, "rbac-mini")
	if err := os.WriteFile(stub, []byte("#!/usr/bin/env bash\nprintf '%s|' \"$@\" >> \""+argsLog+"\"\necho >> \""+argsLog+"\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(rbacBootstrapScript(), "/usr/local/bin/rbac-mini", stub)
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "RBAC_REPORTING_CLIENTS=100001 1111111 cmmo\n\n100002 2222222 $(touch${IFS}"+marker+")")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("script failed: %v\n%s", err, out)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("a CR value was evaluated by the shell")
	}
	raw, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	want := "bootstrap|--org|100001|--account|1111111|--users|service-account-cmmo|\n" +
		"bootstrap|--org|100002|--account|2222222|--users|service-account-$(touch${IFS}" + marker + ")|\n"
	if string(raw) != want {
		t.Fatalf("rbac-mini argv:\n%s\nwant:\n%s", raw, want)
	}
}

// TestRBACBootstrapScriptFailsWhenAClientFails checks that a failed rbac-mini
// call fails the Job, although the loop runs on the right side of a pipe.
func TestRBACBootstrapScriptFailsWhenAClientFails(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	dir := t.TempDir()
	stub := filepath.Join(dir, "rbac-mini")
	if err := os.WriteFile(stub, []byte("#!/usr/bin/env bash\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	script := strings.ReplaceAll(rbacBootstrapScript(), "/usr/local/bin/rbac-mini", stub)
	cmd := exec.Command("bash", "-c", script)
	cmd.Env = append(os.Environ(), "RBAC_REPORTING_CLIENTS=100001 1111111 cmmo")
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("script succeeded although rbac-mini failed:\n%s", out)
	}
	if strings.Contains(string(out), "completed") {
		t.Fatalf("script reported completion after a failed client:\n%s", out)
	}
}

func TestRBACBootstrapScriptSyntax(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	if out, err := exec.Command("bash", "-n", "-c", rbacBootstrapScript()).CombinedOutput(); err != nil {
		t.Fatalf("bash syntax error:\n%s", out)
	}
}

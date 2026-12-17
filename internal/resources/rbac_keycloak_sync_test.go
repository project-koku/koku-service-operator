package resources

import (
	"testing"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func keycloakSyncCfg() *costv1alpha1.CostManagementServiceConfig {
	return &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "default"},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			Database: costv1alpha1.DatabaseConfig{},
			RBAC: costv1alpha1.RBACConfig{
				KeycloakSync: costv1alpha1.KeycloakSyncSpec{
					Enabled:          true,
					Schedule:         "*/10 * * * *",
					ClientID:         "rbac-sync-client",
					ClientSecretRef:  costv1alpha1.SecretKeyRef{Name: "kc-secret", Key: "CLIENT_SECRET"},
					OrgGroupPrefix:   "org-",
					OrgAdminSubgroup: "org-admin",
					PruneOrphans:     new(true),
				},
			},
			Auth: costv1alpha1.AuthConfig{
				Keycloak: costv1alpha1.KeycloakSpec{
					URL:   "http://keycloak.keycloak.svc:8080",
					Realm: "kubernetes",
				},
			},
		},
	}
}

func TestKeycloakSyncCronJobMeta(t *testing.T) {
	cfg := keycloakSyncCfg()
	cj := KeycloakSyncCronJob(cfg)

	if cj.Name != "test-rbac-keycloak-sync" {
		t.Errorf("Name = %q, want test-rbac-keycloak-sync", cj.Name)
	}
	if cj.Spec.Schedule != "*/10 * * * *" {
		t.Errorf("Schedule = %q, want */10 * * * *", cj.Spec.Schedule)
	}
	if cj.Spec.ConcurrencyPolicy != CronJobConcurrencyForbid {
		t.Errorf("ConcurrencyPolicy = %q, want %q", cj.Spec.ConcurrencyPolicy, CronJobConcurrencyForbid)
	}
	if cj.Spec.StartingDeadlineSeconds == nil || *cj.Spec.StartingDeadlineSeconds != CronJobStartingDeadlineSeconds {
		t.Errorf("StartingDeadlineSeconds = %v, want %d", cj.Spec.StartingDeadlineSeconds, CronJobStartingDeadlineSeconds)
	}
	if cj.Spec.SuccessfulJobsHistoryLimit == nil || *cj.Spec.SuccessfulJobsHistoryLimit != CronJobSuccessHistoryLimit {
		t.Errorf("SuccessfulJobsHistoryLimit = %v, want %d", cj.Spec.SuccessfulJobsHistoryLimit, CronJobSuccessHistoryLimit)
	}
	if cj.Spec.FailedJobsHistoryLimit == nil || *cj.Spec.FailedJobsHistoryLimit != CronJobFailedHistoryLimit {
		t.Errorf("FailedJobsHistoryLimit = %v, want %d", cj.Spec.FailedJobsHistoryLimit, CronJobFailedHistoryLimit)
	}

	jobSpec := cj.Spec.JobTemplate.Spec
	if jobSpec.ActiveDeadlineSeconds == nil || *jobSpec.ActiveDeadlineSeconds != CronJobActiveDeadlineSeconds {
		t.Errorf("ActiveDeadlineSeconds = %v, want %d", jobSpec.ActiveDeadlineSeconds, CronJobActiveDeadlineSeconds)
	}
	if jobSpec.BackoffLimit == nil || *jobSpec.BackoffLimit != CronJobBackoffLimit {
		t.Errorf("BackoffLimit = %v, want %d", jobSpec.BackoffLimit, CronJobBackoffLimit)
	}

	podSpec := jobSpec.Template.Spec
	if podSpec.RestartPolicy != CronJobRestartOnFailure {
		t.Errorf("RestartPolicy = %q, want %q", podSpec.RestartPolicy, CronJobRestartOnFailure)
	}
	if podSpec.AutomountServiceAccountToken == nil || *podSpec.AutomountServiceAccountToken {
		t.Errorf("AutomountServiceAccountToken = %v, want false", podSpec.AutomountServiceAccountToken)
	}
	if podSpec.ServiceAccountName != NameRBACServiceAccount(cfg) {
		t.Errorf("ServiceAccountName = %q, want %q", podSpec.ServiceAccountName, NameRBACServiceAccount(cfg))
	}
}

func TestKeycloakSyncCronJobContainer(t *testing.T) {
	old := OperatorImage
	OperatorImage = "quay.io/project-koku/koku-service-operator:test"
	t.Cleanup(func() { OperatorImage = old })

	cfg := keycloakSyncCfg()
	cj := KeycloakSyncCronJob(cfg)
	pod := cj.Spec.JobTemplate.Spec.Template.Spec

	if len(pod.Containers) != 1 {
		t.Fatalf("expected 1 container, got %d", len(pod.Containers))
	}
	c := pod.Containers[0]
	if c.Image != OperatorImage {
		t.Errorf("Image = %q, want operator image %q", c.Image, OperatorImage)
	}
	if len(c.Command) != 2 || c.Command[0] != "/usr/local/bin/rbac-mini" || c.Command[1] != "sync" {
		t.Errorf("Command = %v, want [/usr/local/bin/rbac-mini sync]", c.Command)
	}
	if len(pod.InitContainers) < 1 || pod.InitContainers[0].Name != "wait-for-db" {
		t.Error("expected wait-for-db init container")
	}
}

func TestKeycloakSyncCronJobEnv(t *testing.T) {
	cfg := keycloakSyncCfg()
	cj := KeycloakSyncCronJob(cfg)
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]

	envMap := map[string]string{}
	for _, e := range c.Env {
		if e.Value != "" {
			envMap[e.Name] = e.Value
		}
	}
	for _, want := range []struct{ key, val string }{
		{"KEYCLOAK_URL", "http://keycloak.keycloak.svc:8080"},
		{"KEYCLOAK_REALM", "kubernetes"},
		{"KEYCLOAK_CLIENT_ID", "rbac-sync-client"},
		{"KEYCLOAK_TLS_VERIFY", "true"},
		{"SYNC_ORG_GROUP_PREFIX", "org-"},
		{"SYNC_ORG_ADMIN_SUBGROUP", "org-admin"},
		{"SYNC_PRUNE_ORPHANS", "true"},
	} {
		if got := envMap[want.key]; got != want.val {
			t.Errorf("env %s = %q, want %q", want.key, got, want.val)
		}
	}
}

func TestKeycloakSyncCronJobSecretRef(t *testing.T) {
	cfg := keycloakSyncCfg()
	cj := KeycloakSyncCronJob(cfg)
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]

	for _, e := range c.Env {
		if e.Name == "KEYCLOAK_CLIENT_SECRET" && e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
			if e.ValueFrom.SecretKeyRef.Name != "kc-secret" {
				t.Errorf("secret name = %q", e.ValueFrom.SecretKeyRef.Name)
			}
			if e.ValueFrom.SecretKeyRef.Key != "CLIENT_SECRET" {
				t.Errorf("secret key = %q", e.ValueFrom.SecretKeyRef.Key)
			}
			return
		}
	}
	t.Error("KEYCLOAK_CLIENT_SECRET should be a secretKeyRef")
}

func TestKeycloakSyncCronJobSecretRefDefaultsKey(t *testing.T) {
	cfg := keycloakSyncCfg()
	cfg.Spec.RBAC.KeycloakSync.ClientSecretRef.Key = ""
	cj := KeycloakSyncCronJob(cfg)
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]

	for _, e := range c.Env {
		if e.Name == "KEYCLOAK_CLIENT_SECRET" && e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
			if e.ValueFrom.SecretKeyRef.Key != "CLIENT_SECRET" {
				t.Errorf("empty key should default to CLIENT_SECRET, got %q", e.ValueFrom.SecretKeyRef.Key)
			}
			return
		}
	}
	t.Error("KEYCLOAK_CLIENT_SECRET should be a secretKeyRef")
}

func TestKeycloakSyncCronJobVolumes(t *testing.T) {
	cfg := keycloakSyncCfg()
	cj := KeycloakSyncCronJob(cfg)
	pod := cj.Spec.JobTemplate.Spec.Template.Spec
	for _, v := range pod.Volumes {
		if v.Name == "sync-script" {
			t.Fatal("rbac-mini sync must not mount the former Django script")
		}
	}
}

func TestKeycloakSyncCronJobPruneOrphansDefault(t *testing.T) {
	cfg := keycloakSyncCfg()
	cfg.Spec.RBAC.KeycloakSync.PruneOrphans = nil

	cj := KeycloakSyncCronJob(cfg)
	envMap := map[string]string{}
	for _, e := range cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env {
		if e.Value != "" {
			envMap[e.Name] = e.Value
		}
	}
	if got := envMap["SYNC_PRUNE_ORPHANS"]; got != "true" {
		t.Errorf("nil PruneOrphans should default to true, got %q", got)
	}
}

func TestKeycloakSyncCronJobPruneOrphansFalse(t *testing.T) {
	cfg := keycloakSyncCfg()
	cfg.Spec.RBAC.KeycloakSync.PruneOrphans = new(false)

	cj := KeycloakSyncCronJob(cfg)
	envMap := map[string]string{}
	for _, e := range cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env {
		envMap[e.Name] = e.Value
	}
	if got := envMap["SYNC_PRUNE_ORPHANS"]; got != "false" {
		t.Errorf("explicit false PruneOrphans = %q, want false", got)
	}
}

func TestKeycloakSyncCronJobDefaults(t *testing.T) {
	cfg := keycloakSyncCfg()
	cfg.Spec.RBAC.KeycloakSync.Schedule = ""
	cfg.Spec.RBAC.KeycloakSync.OrgGroupPrefix = ""
	cfg.Spec.RBAC.KeycloakSync.OrgAdminSubgroup = ""

	cj := KeycloakSyncCronJob(cfg)
	if cj.Spec.Schedule != "*/15 * * * *" {
		t.Errorf("default schedule = %q, want */15 * * * *", cj.Spec.Schedule)
	}

	envMap := map[string]string{}
	for _, e := range cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env {
		if e.Value != "" {
			envMap[e.Name] = e.Value
		}
	}
	if envMap["SYNC_ORG_GROUP_PREFIX"] != "org-" {
		t.Errorf("default org group prefix = %q", envMap["SYNC_ORG_GROUP_PREFIX"])
	}
	if envMap["SYNC_ORG_ADMIN_SUBGROUP"] != "org-admin" {
		t.Errorf("default org admin subgroup = %q", envMap["SYNC_ORG_ADMIN_SUBGROUP"])
	}
}

func TestKeycloakSyncTLSVerifyFalse(t *testing.T) {
	cfg := keycloakSyncCfg()
	cfg.Spec.Auth.Keycloak.TLS.InsecureSkipVerify = true

	cj := KeycloakSyncCronJob(cfg)
	envMap := map[string]string{}
	for _, e := range cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Env {
		if e.Value != "" {
			envMap[e.Name] = e.Value
		}
	}
	if envMap["KEYCLOAK_TLS_VERIFY"] != "false" {
		t.Errorf("TLS verify = %q, want false when insecureSkipVerify=true", envMap["KEYCLOAK_TLS_VERIFY"])
	}
}

// The sync image relies on its system trust store and does not mount a
// Django-specific CA file.
func TestKeycloakSyncCronJobNoCAWhenUnused(t *testing.T) {
	for _, tc := range []struct {
		name     string
		url      string
		insecure bool
	}{
		{name: "http URL", url: "http://keycloak.keycloak.svc:8080"},
		{name: "https with insecureSkipVerify", url: "https://keycloak.keycloak.svc:8443", insecure: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := keycloakSyncCfg()
			cfg.Spec.Auth.Keycloak.URL = tc.url
			cfg.Spec.Auth.Keycloak.TLS.InsecureSkipVerify = tc.insecure
			cfg.Spec.Auth.Keycloak.TLS.CACertSecretName = "keycloak-ingress-ca"
			pod := KeycloakSyncCronJob(cfg).Spec.JobTemplate.Spec.Template.Spec

			for _, v := range pod.Volumes {
				if v.Name == "keycloak-ca" {
					t.Fatalf("unexpected keycloak-ca volume: %+v", v.VolumeSource)
				}
			}
			for _, e := range pod.Containers[0].Env {
				if e.Name == "SSL_CERT_DIR" {
					t.Fatalf("unexpected SSL_CERT_DIR=%q", e.Value)
				}
			}
		})
	}
}

func TestKeycloakSyncCronJobUsesMini(t *testing.T) {
	old := OperatorImage
	OperatorImage = "quay.io/project-koku/koku-service-operator:test"
	t.Cleanup(func() { OperatorImage = old })

	cfg := keycloakSyncCfg()
	cj := KeycloakSyncCronJob(cfg)
	c := cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0]
	if len(c.Command) != 2 || c.Command[0] != "/usr/local/bin/rbac-mini" || c.Command[1] != "sync" {
		t.Errorf("Command = %v, want [/usr/local/bin/rbac-mini sync]", c.Command)
	}
	if len(c.Args) != 0 {
		t.Errorf("Args = %v, want empty (env-driven sync)", c.Args)
	}
	if c.Image != OperatorImage {
		t.Errorf("Image = %q, want OperatorImage %q", c.Image, OperatorImage)
	}
	for _, m := range c.VolumeMounts {
		if m.Name == "sync-script" {
			t.Error("rbac-mini must not mount the former Django sync script")
		}
	}
	env := map[string]string{}
	for _, e := range c.Env {
		env[e.Name] = e.Value
	}
	for _, k := range []string{"KEYCLOAK_URL", "KEYCLOAK_REALM", "KEYCLOAK_CLIENT_ID", "SYNC_ORG_GROUP_PREFIX", "SYNC_PRUNE_ORPHANS"} {
		if _, ok := env[k]; !ok {
			t.Errorf("go sync missing env %s (rbac-mini sync reads the same env)", k)
		}
	}
}

func TestKeycloakSyncCronJobTrustsPrivateCA(t *testing.T) {
	cfg := keycloakSyncCfg()
	cfg.Spec.Auth.Keycloak.URL = "https://sso.example.com"
	cfg.Spec.Auth.Keycloak.TLS.CACertSecretName = "keycloak-ingress-ca"
	pod := KeycloakSyncCronJob(cfg).Spec.JobTemplate.Spec.Template.Spec
	if len(pod.Volumes) != 1 || pod.Volumes[0].Name != "keycloak-ca" {
		t.Fatalf("expected Keycloak CA volume, got %+v", pod.Volumes)
	}
	secret := pod.Volumes[0].Secret
	if secret == nil || secret.SecretName != "keycloak-ingress-ca" || len(secret.Items) != 1 || secret.Items[0].Key != "ca.crt" || secret.Items[0].Path != "ca.crt" {
		t.Fatalf("unexpected Keycloak CA projection: %+v", secret)
	}
	container := pod.Containers[0]
	if len(container.VolumeMounts) != 1 || container.VolumeMounts[0].Name != pod.Volumes[0].Name || container.VolumeMounts[0].MountPath != "/etc/keycloak-ca" || !container.VolumeMounts[0].ReadOnly {
		t.Fatalf("unexpected Keycloak CA mount: %+v", container.VolumeMounts)
	}
	env := map[string]string{}
	for _, entry := range container.Env {
		env[entry.Name] = entry.Value
	}
	if env["KEYCLOAK_TLS_VERIFY"] != "true" || env["SSL_CERT_DIR"] != "/etc/ssl/certs:/etc/pki/tls/certs:/etc/keycloak-ca" {
		t.Fatalf("unexpected sync trust configuration: TLS=%q SSL_CERT_DIR=%q", env["KEYCLOAK_TLS_VERIFY"], env["SSL_CERT_DIR"])
	}

	cfg.Spec.Auth.Keycloak.TLS.CACertSecretName = ""
	pod = KeycloakSyncCronJob(cfg).Spec.JobTemplate.Spec.Template.Spec
	if len(pod.Volumes) != 0 || len(pod.Containers[0].VolumeMounts) != 0 {
		t.Fatal("expected no CA mount with default trust")
	}
	for _, entry := range pod.Containers[0].Env {
		if entry.Name == "SSL_CERT_DIR" {
			t.Fatal("expected default root search without a configured CA")
		}
	}
}

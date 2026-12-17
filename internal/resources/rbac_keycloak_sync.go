package resources

import (
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

// KeycloakSyncCronJob builds the CronJob that periodically syncs Keycloak
// group membership into RBAC Tenant/Principal/Group records.
func KeycloakSyncCronJob(cfg *costv1alpha1.CostManagementServiceConfig) *batchv1.CronJob {
	spec := cfg.Spec.RBAC.KeycloakSync

	schedule := spec.Schedule
	if schedule == "" {
		schedule = "*/15 * * * *"
	}
	orgGroupPrefix := spec.OrgGroupPrefix
	if orgGroupPrefix == "" {
		orgGroupPrefix = "org-"
	}
	orgAdminSubgroup := spec.OrgAdminSubgroup
	if orgAdminSubgroup == "" {
		orgAdminSubgroup = "org-admin"
	}

	falseVal := false

	env := rbacEnv(cfg)
	env = append(env,
		EnvVal("KEYCLOAK_URL", KeycloakURL(cfg)),
		EnvVal("KEYCLOAK_REALM", KeycloakRealm(cfg)),
		EnvVal("KEYCLOAK_CLIENT_ID", spec.ClientID),
		EnvFromSecret("KEYCLOAK_CLIENT_SECRET", spec.ClientSecretRef.Name, clientSecretKey(spec.ClientSecretRef.Key)),
		EnvVal("KEYCLOAK_TLS_VERIFY", keycloakTLSVerifyStr(cfg)),
		EnvVal("SYNC_ORG_GROUP_PREFIX", orgGroupPrefix),
		EnvVal("SYNC_ORG_ADMIN_SUBGROUP", orgAdminSubgroup),
		EnvVal("SYNC_PRUNE_ORPHANS", boolEnvStr(costv1alpha1.BoolVal(spec.PruneOrphans, true))),
	)

	var volumes []corev1.Volume
	var mounts []corev1.VolumeMount
	if secret := cfg.Spec.Auth.Keycloak.TLS.CACertSecretName; secret != "" &&
		strings.HasPrefix(KeycloakURL(cfg), "https://") && !cfg.Spec.Auth.Keycloak.TLS.InsecureSkipVerify {
		const volumeName = "keycloak-ca"
		const mountPath = "/etc/keycloak-ca"
		// Keep Go's standard Linux trust directories alongside the private CA.
		env = append(env, EnvVal("SSL_CERT_DIR", "/etc/ssl/certs:/etc/pki/tls/certs:"+mountPath))
		volumes = append(volumes, corev1.Volume{
			Name: volumeName,
			VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{
				SecretName: secret,
				Items:      []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}},
			}},
		})
		mounts = append(mounts, corev1.VolumeMount{Name: volumeName, MountPath: mountPath, ReadOnly: true})
	}

	return &batchv1.CronJob{
		TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "CronJob"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameRBACKeycloakSync(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "rbac-keycloak-sync"),
		},
		Spec: batchv1.CronJobSpec{
			// Explicit so SSA resumes schedules suspended during upgrade quiescence.
			Suspend:                    new(false),
			Schedule:                   schedule,
			StartingDeadlineSeconds:    &CronJobStartingDeadlineSeconds,
			ConcurrencyPolicy:          CronJobConcurrencyForbid,
			SuccessfulJobsHistoryLimit: &CronJobSuccessHistoryLimit,
			FailedJobsHistoryLimit:     &CronJobFailedHistoryLimit,
			JobTemplate: batchv1.JobTemplateSpec{
				Spec: batchv1.JobSpec{
					ActiveDeadlineSeconds: &CronJobActiveDeadlineSeconds,
					BackoffLimit:          &CronJobBackoffLimit,
					Template: corev1.PodTemplateSpec{
						ObjectMeta: metav1.ObjectMeta{Labels: Labels(cfg, "rbac-keycloak-sync")},
						Spec: corev1.PodSpec{
							ServiceAccountName:           NameRBACServiceAccount(cfg),
							RestartPolicy:                CronJobRestartOnFailure,
							AutomountServiceAccountToken: &falseVal,
							SecurityContext:              nonRootPodSC(),
							ImagePullSecrets:             imagePullSecrets(cfg),
							Volumes:                      volumes,
							InitContainers: []corev1.Container{
								waitForRBACDB(cfg),
							},
							Containers: []corev1.Container{{
								Name:            "keycloak-sync",
								Image:           OperatorImage,
								ImagePullPolicy: pullPolicy(cfg),
								Command:         []string{"/usr/local/bin/rbac-mini", "sync"},
								Env:             env,
								VolumeMounts:    mounts,
								Resources:       ProfileResources(cfg, WorkloadKeycloakSync, spec.Resources),
								SecurityContext: rbacAppContainerSC(),
							}},
						},
					},
				},
			},
		},
	}
}

func keycloakTLSVerifyStr(cfg *costv1alpha1.CostManagementServiceConfig) string {
	if cfg.Spec.Auth.Keycloak.TLS.InsecureSkipVerify {
		return "false"
	}
	return "true"
}

func boolEnvStr(b bool) string {
	if b {
		return "true"
	}
	return "false"
}

func clientSecretKey(key string) string {
	if key == "" {
		return "CLIENT_SECRET"
	}
	return key
}

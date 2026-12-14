package resources

import (
	"strings"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

const (
	rbacDBName = RbacDBName

	// MigrationBackoffLimit is the number of Kubernetes retries per Job,
	// matching the COST-7685 specification.
	MigrationBackoffLimit = int32(3)
	// MigrationDeadlineSeconds is the hard timeout per migration Job.
	MigrationDeadlineSeconds = int64(600)

	// MigrationImageTagAnnotation retains the tag/seed revision for lifecycle
	// tooling. Upgrade detection also compares the migration execution identity.
	MigrationImageTagAnnotation = "koku.costmanagement.io/image-tag"
)

// NameRBACMigration returns the RBAC migration Job name.
func NameRBACMigration(cfg *costv1alpha1.CostManagementServiceConfig) string {
	return cfg.Name + "-rbac-migrate"
}

// rbacSeedRevision bumps when the migrate/seed script changes so completed
// Jobs are recreated (the seed revision participates in the execution identity).
const rbacSeedRevision = "cmseed2"

// RBACSeedJobTag returns the annotation value used for RBAC migrate/bootstrap
// Jobs (image tag + seed revision).
func RBACSeedJobTag(imageTag string) string {
	return imageTag + "-" + rbacSeedRevision
}

// -----------------------------------------------------------------------------
// Koku migration
// -----------------------------------------------------------------------------

// MigrationJob builds the Koku Django migration Job using the same image as
// the API (spec.costManagement.api.image). Returns nil when that
// image is unset — callers must treat a missing image as an error rather than
// creating a Job with a hardcoded tag.
func MigrationJob(cfg *costv1alpha1.CostManagementServiceConfig, imageTag string) *batchv1.Job {
	image, ok := KokuImage(cfg)
	if !ok {
		return nil
	}

	env := KokuCommonEnv(cfg)
	env = append(env,
		EnvVal("MASU", "false"),
		EnvVal("PROMETHEUS_MULTIPROC_DIR", "/tmp"),
		EnvVal("KOKU_LOG_LEVEL", "INFO"),
	)

	host := DatabaseHost(cfg)
	dbPort := cfg.Spec.Database.Port
	if dbPort == 0 {
		dbPort = 5432
	}
	return migrationJob(cfg, NameKokuMigration(cfg), image, imageTag,
		"cost-management-migration", kokuMigrationScript(), env,
		KokuVolumeMounts(cfg), KokuVolumes(cfg),
		[]corev1.Container{
			CACombineInitContainer(cfg),
			// DB wait via init container — no /dev/tcp expansion in the script.
			waitForPostgres(host, int32String(dbPort)),
		},
	)
}

func kokuMigrationScript() string {
	// DB readiness is handled by the waitForPostgres init container above.
	return `set -e
mkdir -p /tmp/prometheus
cd /opt/koku/koku
python manage.py migrate --noinput
echo "=== Koku migrations completed ==="`
}

// -----------------------------------------------------------------------------
// RBAC migration + seeding
// -----------------------------------------------------------------------------

// RBACMigrationJob builds the rbac-mini schema migration + seeding Job.
// The binary is shipped in the operator image and seeds its embedded RBAC data.
// Returns nil when OperatorImage is empty.
func RBACMigrationJob(cfg *costv1alpha1.CostManagementServiceConfig, imageTag string) *batchv1.Job {
	if OperatorImage == "" {
		return nil
	}
	if imageTag == "" {
		imageTag = OperatorImage
	}
	host := DatabaseHost(cfg)
	dbPort := cfg.Spec.Database.Port
	if dbPort == 0 {
		dbPort = 5432
	}
	return migrationJob(cfg, NameRBACMigration(cfg), OperatorImage, RBACSeedJobTag(imageTag),
		"rbac-migration", rbacMigrationScript(), rbacEnv(cfg), nil, nil,
		[]corev1.Container{waitForPostgres(host, int32String(dbPort))},
	)
}

func rbacMigrationScript() string {
	return `set -e
echo "=== rbac-mini migration job ==="
/usr/local/bin/rbac-mini migrate
echo "✓ Migrations complete"

echo "Seeding roles..."
/usr/local/bin/rbac-mini seed
echo "✓ Seeding complete"
echo "=== rbac-mini migration job completed ==="`
}

// NameRBACBootstrap returns the reporting-client bootstrap Job name.
func NameRBACBootstrap(cfg *costv1alpha1.CostManagementServiceConfig) string {
	return cfg.Name + "-rbac-bootstrap"
}

// ReportingClientUsername is the principal name the gateway forwards for a
// reporting client's ServiceAccount identity.
func ReportingClientUsername(clientID string) string {
	return "service-account-" + clientID
}

// rbacReportingClientsEnv is RBAC_REPORTING_CLIENTS: one "org account client"
// line per spec.rbac.reportingClients entry. The CRD restricts every field to
// [a-zA-Z0-9._-], so a space separates them unambiguously.
func rbacReportingClientsEnv(cfg *costv1alpha1.CostManagementServiceConfig) string {
	lines := make([]string, 0, len(cfg.Spec.RBAC.ReportingClients))
	for _, c := range cfg.Spec.RBAC.ReportingClients {
		lines = append(lines, c.OrgID+" "+c.AccountNumber+" "+c.ClientID)
	}
	return strings.Join(lines, "\n")
}

// RBACBootstrapJob runs `rbac-mini bootstrap` for every reporting client.
// It is separate from the migration Job so that changing the client list
// re-runs only this Job, not the upgrade lifecycle. Returns nil when no
// reporting client is configured or OperatorImage is empty.
func RBACBootstrapJob(cfg *costv1alpha1.CostManagementServiceConfig, imageTag string) *batchv1.Job {
	if OperatorImage == "" || len(cfg.Spec.RBAC.ReportingClients) == 0 {
		return nil
	}
	if imageTag == "" {
		imageTag = OperatorImage
	}
	host := DatabaseHost(cfg)
	dbPort := cfg.Spec.Database.Port
	if dbPort == 0 {
		dbPort = 5432
	}
	env := append(rbacEnv(cfg), EnvVal("RBAC_REPORTING_CLIENTS", rbacReportingClientsEnv(cfg)))
	job := migrationJob(cfg, NameRBACBootstrap(cfg), OperatorImage, imageTag,
		"rbac-bootstrap", rbacBootstrapScript(), env, nil, nil,
		[]corev1.Container{waitForPostgres(host, int32String(dbPort))},
	)
	// The container runs rbac-mini, not Django, so the Koku writable-root
	// exception does not apply. The script pipes its input instead of using a
	// here-string, which bash may back with a temp file.
	job.Spec.Template.Spec.Containers[0].SecurityContext = rbacJobContainerSC()
	return job
}

// rbacBootstrapScript reads RBAC_REPORTING_CLIENTS and passes each field to
// rbac-mini as a separate quoted argument; CR values never become script text.
func rbacBootstrapScript() string {
	return `set -euo pipefail
echo "=== rbac-mini reporting client bootstrap ==="
printf '%s\n' "${RBAC_REPORTING_CLIENTS}" | while read -r org account client; do
  [ -n "${org}" ] || continue
  echo "Bootstrapping service-account-${client} in org ${org}"
  /usr/local/bin/rbac-mini bootstrap --org "${org}" --account "${account}" --users "service-account-${client}"
done
echo "=== rbac-mini reporting client bootstrap completed ==="`
}

// -----------------------------------------------------------------------------
// Shared job builder
// -----------------------------------------------------------------------------

func migrationJob(
	cfg *costv1alpha1.CostManagementServiceConfig,
	name, image, imageTag, component, script string,
	env []corev1.EnvVar,
	mounts []corev1.VolumeMount,
	vols []corev1.Volume,
	initContainers []corev1.Container,
) *batchv1.Job {
	backoff := MigrationBackoffLimit
	deadline := MigrationDeadlineSeconds
	job := &batchv1.Job{
		TypeMeta: metav1.TypeMeta{APIVersion: "batch/v1", Kind: "Job"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, component),
			Annotations: map[string]string{
				MigrationImageTagAnnotation: imageTag,
			},
		},
		Spec: batchv1.JobSpec{
			BackoffLimit:          &backoff,
			ActiveDeadlineSeconds: &deadline,
			// TTLSecondsAfterFinished intentionally absent: runMigrationStep uses
			// Job existence to determine whether a migration has already completed.
			// Setting a TTL causes GC to delete the Job, making the controller
			// re-run migrations on every subsequent reconcile (every 5 minutes).
			// Failed Jobs must also persist so the operator holds in Degraded state
			// rather than silently retrying.
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: Labels(cfg, component)},
				Spec: corev1.PodSpec{
					ServiceAccountName:           migrationServiceAccountName(cfg, component),
					AutomountServiceAccountToken: new(false),
					// Keep each failed Pod and its logs available for diagnosis. The
					// Job controller retries by creating another Pod up to BackoffLimit.
					RestartPolicy:    corev1.RestartPolicyNever,
					SecurityContext:  nonRootPodSC(),
					ImagePullSecrets: imagePullSecrets(cfg),
					InitContainers:   initContainers,
					Containers: []corev1.Container{{
						Name:            "migrate",
						Image:           image,
						ImagePullPolicy: pullPolicy(cfg),
						Command:         []string{"bash", "-c", script},
						Env:             env,
						Resources: corev1.ResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("250m"),
								corev1.ResourceMemory: resource.MustParse("512Mi"),
							},
							Limits: corev1.ResourceList{
								corev1.ResourceCPU:    resource.MustParse("500m"),
								corev1.ResourceMemory: resource.MustParse("1Gi"),
							},
						},
						VolumeMounts:    mounts,
						SecurityContext: migrationContainerSC(),
					}},
					Volumes: vols,
				},
			},
		},
	}
	if component == "rbac-migration" {
		job.Annotations[MigrationInputRevisionAnnotation] = rbacSeedRevision
	}
	job.Annotations[MigrationExecutionAnnotation] = MigrationExecutionID(job)
	return job
}

// migrationServiceAccountName selects the family SA for a migration/bootstrap Job.
// RBAC jobs share {cr}-rbac; Koku migrations use {cr}-koku.
func migrationServiceAccountName(cfg *costv1alpha1.CostManagementServiceConfig, component string) string {
	if strings.HasPrefix(component, "rbac-") {
		return NameRBACServiceAccount(cfg)
	}
	return NameKokuServiceAccount(cfg)
}

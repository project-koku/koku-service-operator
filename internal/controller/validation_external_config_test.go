package controller

import (
	"context"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

// reconcileValidationWithHealthyExternalDependencies keeps validation tests
// focused on their target when they do not exercise database or cache config.
// Tests for missing configuration call reconcileValidation directly.
func reconcileValidationWithHealthyExternalDependencies(
	t *testing.T,
	r *CostManagementServiceConfigReconciler,
	cfg *costv1alpha1.CostManagementServiceConfig,
) (Result, error) {
	t.Helper()
	if cfg.Spec.Database.Host == "" {
		cfg.Spec.Database.Host = "postgresql.example.test"
	}
	if cfg.Spec.Database.SecretName == "" {
		cfg.Spec.Database.SecretName = testDBSecret
	}
	if cfg.Spec.Cache.Host == "" {
		cfg.Spec.Cache.Host = "valkey.example.test"
	}

	if cfg.Spec.Database.SecretName == testDBSecret {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: testDBSecret, Namespace: cfg.Namespace},
			Data:       costOnlyDBSecretData(),
		}
		if err := r.Create(context.Background(), secret); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatalf("create default database Secret: %v", err)
		}
	}

	return r.reconcileValidation(context.Background(), cfg)
}

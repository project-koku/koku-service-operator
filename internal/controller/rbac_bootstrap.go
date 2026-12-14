package controller

import (
	"context"
	"fmt"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/resources"
)

const reasonReportingClientBootstrapFailed = "ReportingClientBootstrapFailed"

// rbacBootstrapState is the reporting-client bootstrap outcome for one pass.
type rbacBootstrapState struct {
	// Pending is true while a Job is being created, replaced or run.
	Pending bool
	// Failure describes a failed Job whose inputs are unchanged.
	Failure string
}

// reconcileRBACBootstrap keeps the reporting-client bootstrap Job in step with
// spec.rbac.reportingClients once the RBAC API is ready. It never blocks the
// pipeline: uploads need no RBAC grant, and only source creation depends on
// the bootstrap. A failed Job is kept for its logs until its inputs change;
// the caller reports it on RBACReady.
func (r *CostManagementServiceConfigReconciler) reconcileRBACBootstrap(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (rbacBootstrapState, error) {
	name := resources.NameRBACBootstrap(cfg)
	desired := resources.RBACBootstrapJob(cfg, resources.OperatorImage)

	existing := &batchv1.Job{}
	err := r.safetyReader().Get(ctx, types.NamespacedName{Namespace: cfg.Namespace, Name: name}, existing)
	if errors.IsNotFound(err) {
		if desired == nil {
			return rbacBootstrapState{}, nil
		}
		setOwnerRef(cfg, desired)
		if err := r.Create(ctx, desired); err != nil {
			return rbacBootstrapState{}, fmt.Errorf("create %s: %w", name, err)
		}
		r.Recorder.Eventf(cfg, corev1.EventTypeNormal, "ReportingClientBootstrapStarted",
			"Bootstrapping %d reporting client(s): %s", len(cfg.Spec.RBAC.ReportingClients), name)
		return rbacBootstrapState{Pending: true}, nil
	}
	if err != nil {
		return rbacBootstrapState{}, err
	}
	if !existing.DeletionTimestamp.IsZero() {
		return rbacBootstrapState{Pending: true}, nil
	}

	failed, complete := isJobFailed(existing), isJobComplete(existing)
	if desired == nil || resources.MigrationExecutionID(existing) != resources.MigrationExecutionID(desired) {
		// Let a running bootstrap finish before replacing or removing it.
		if !failed && !complete {
			return rbacBootstrapState{Pending: true}, nil
		}
		if err := r.Delete(ctx, existing,
			client.PropagationPolicy(metav1.DeletePropagationForeground),
			client.Preconditions{UID: &existing.UID}); err != nil && !errors.IsNotFound(err) {
			return rbacBootstrapState{}, fmt.Errorf("delete stale %s: %w", name, err)
		}
		return rbacBootstrapState{Pending: desired != nil}, nil
	}

	switch {
	case failed:
		return rbacBootstrapState{Failure: fmt.Sprintf(
			"Job %s failed; reporting clients may lack the Sources administrator grant. See the Job logs.", name)}, nil
	case complete:
		return rbacBootstrapState{}, nil
	default:
		return rbacBootstrapState{Pending: true}, nil
	}
}

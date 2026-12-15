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

const (
	reasonReportingClientBootstrapFailed = "ReportingClientBootstrapFailed"
	// reasonReportingClientBootstrapError means the Job itself could not be
	// created, replaced or annotated; the pass continues and retries.
	reasonReportingClientBootstrapError = "ReportingClientBootstrapError"
)

// rbacBootstrapState is the reporting-client bootstrap outcome for one pass.
type rbacBootstrapState struct {
	// Failure describes a failed Job whose inputs are unchanged.
	Failure string
	// NewFailure is true only on the pass that first records this Job's
	// failure, so the caller emits one Warning per failed Job.
	NewFailure bool
}

// bootstrapFailureReportedAnnotation marks a failed bootstrap Job whose
// Warning was emitted. It lives on the Job, so a replacement Job is reported
// again, while condition changes (such as an RBAC outage) and operator
// restarts are not.
const bootstrapFailureReportedAnnotation = "koku.costmanagement.io/failure-reported"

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
		return rbacBootstrapState{}, nil
	}
	if err != nil {
		return rbacBootstrapState{}, err
	}
	if !existing.DeletionTimestamp.IsZero() {
		return rbacBootstrapState{}, nil
	}

	failed, complete := isJobFailed(existing), isJobComplete(existing)
	if desired == nil || resources.MigrationExecutionID(existing) != resources.MigrationExecutionID(desired) {
		// Let a running bootstrap finish before replacing or removing it.
		if !failed && !complete {
			return rbacBootstrapState{}, nil
		}
		if err := r.Delete(ctx, existing,
			client.PropagationPolicy(metav1.DeletePropagationForeground),
			client.Preconditions{UID: &existing.UID}); err != nil && !errors.IsNotFound(err) {
			return rbacBootstrapState{}, fmt.Errorf("delete stale %s: %w", name, err)
		}
		return rbacBootstrapState{}, nil
	}

	switch {
	case failed:
		state := rbacBootstrapState{Failure: fmt.Sprintf(
			"Job %s failed; reporting clients may lack the Sources administrator grant. See the Job logs.", name)}
		if existing.Annotations[bootstrapFailureReportedAnnotation] == "" {
			patch := client.MergeFrom(existing.DeepCopy())
			metav1.SetMetaDataAnnotation(&existing.ObjectMeta, bootstrapFailureReportedAnnotation, "true")
			if err := r.Patch(ctx, existing, patch); err != nil {
				return rbacBootstrapState{}, fmt.Errorf("mark %s failure reported: %w", name, err)
			}
			state.NewFailure = true
		}
		return state, nil
	case complete:
		return rbacBootstrapState{}, nil
	default:
		return rbacBootstrapState{}, nil
	}
}

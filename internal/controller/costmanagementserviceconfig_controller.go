package controller

import (
	"context"
	"fmt"
	"maps"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/log"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	opmetrics "github.com/project-koku/koku-service-operator/internal/metrics"
	"github.com/project-koku/koku-service-operator/internal/resources"

	stderrors "errors"
)

const (
	fieldOwner    = "koku-service-operator"
	finalizerName = "costmanagementserviceconfigs.service.costmanagement.openshift.io/cleanup"
	// pauseAnnotation halts phased reconciliation when set to annotationTrue.
	// Deletion (finalizer cleanup) still runs while paused.
	pauseAnnotation = "costmanagementserviceconfigs.service.costmanagement.openshift.io/pause"
	// annotationTrue is the canonical truthy value for Kubernetes-style annotations
	// (pause, default StorageClass, etc.). Shared to satisfy goconst.
	annotationTrue   = "true"
	requeueFast      = 10 * time.Second
	requeueSlow      = 30 * time.Second
	requeueDrift     = 5 * time.Minute
	readinessTimeout = 5 * time.Minute
	// Worker Pods can use a one-hour graceful shutdown budget. Allow one full
	// readiness window beyond that before treating an old Pod as stuck.
	oldPodTerminationTimeout = time.Hour + readinessTimeout

	// Status condition reasons shared with tests so the strings cannot drift.
	reasonWaitingForRBAC         = "WaitingForRBAC"
	reasonRBACAvailable          = "RBACAvailable"
	reasonWaitingForRBACWorker   = "WaitingForRBACWorker"
	reasonRBACWorkerAvailable    = "RBACWorkerAvailable"
	reasonWaitingForAPI          = "WaitingForAPI"
	reasonWaitingForMasu         = "WaitingForMasu"
	reasonWaitingForListener     = "WaitingForListener"
	reasonWaitingForKruize       = "WaitingForKruize"
	reasonWaitingForOldPods      = "WaitingForOldPodsToTerminate"
	reasonWaitingForROSAPI       = "WaitingForROSAPI"
	reasonWaitingForROSProcessor = "WaitingForROSProcessor"
	reasonCoreServicesAvailable  = "CoreServicesAvailable"
	reasonWaitingForComponents   = "WaitingForComponents"
	reasonWaitingForUI           = "WaitingForUI"
	reasonUIAvailable            = "UIAvailable"
	reasonOAuthSecretMissing     = "OAuthClientSecretMissing"
	reasonOAuthSecretInvalid     = "OAuthClientSecretInvalid"
	reasonRouteNotAdmitted       = "RouteNotAdmitted"
	reasonDeploymentNotReady     = "DeploymentNotReady"
	reasonDeploymentReady        = "DeploymentReady"
	reasonReconcileError         = "ReconcileError"
	reasonImageNotSet            = "ImageNotSet"
	msgWaitingForRBACAPI         = "waiting for RBAC API"
	msgWaitingForRBACWorker      = "waiting for RBAC worker"
	msgWaitingForKokuAPI         = "waiting for Koku API"
	msgWaitingForMasu            = "waiting for Masu"
	msgWaitingForListener        = "waiting for Listener"
	msgWaitingForKruize          = "waiting for Kruize"
	msgWaitingForROSAPI          = "waiting for ROS API"
	msgWaitingForROSProcessor    = "waiting for ROS Processor"
	msgCoreServicesAvailable     = "core services are ready"
	msgWaitingForComponents      = "core services ready; waiting for workers and edge"
	msgWaitingForUI              = "waiting for UI Deployment"
	msgUIAvailable               = "UI Deployment is ready"
)

type CostManagementServiceConfigReconciler struct {
	client.Client
	// APIReader is an uncached client for cross-namespace reads (e.g. NooBaa
	// admin Secret, typically in openshift-storage) that may sit outside a
	// pinned WATCH_NAMESPACE cache.
	APIReader client.Reader
	// ReleaseImages overrides the embedded operand bundle (for release-pair tests).
	ReleaseImages map[string]string
	Scheme        *runtime.Scheme
	Recorder      record.EventRecorder

	// phasesOverride replaces the production phase pipeline. Tests only.
	phasesOverride func(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) []PhaseFn
}

// CostManagementServiceConfig (the owned CR): watched via For(); Update is used
// only to add/remove the finalizer. Users create/delete the CR, not the
// operator, so no create;delete;patch. Status/finalizers are separate rules.
// +kubebuilder:rbac:groups=service.costmanagement.openshift.io,resources=costmanagementserviceconfigs,verbs=get;list;watch;update
// +kubebuilder:rbac:groups=service.costmanagement.openshift.io,resources=costmanagementserviceconfigs/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=service.costmanagement.openshift.io,resources=costmanagementserviceconfigs/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments;statefulsets,verbs=get;list;watch;create;update;patch;delete
// ReplicaSets are inspected through APIReader to exclude old rollout Pods.
// +kubebuilder:rbac:groups=apps,resources=replicasets,verbs=get
// +kubebuilder:rbac:groups=batch,resources=jobs;cronjobs,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=services;configmaps;serviceaccounts;persistentvolumeclaims,verbs=get;list;watch;create;update;patch;delete
// Secrets: get-by-name + CRUD only, deliberately NO list;watch. The manager
// never enumerates or watches Secrets cluster-wide: Owns(&corev1.Secret{}) is
// not registered and the client cache DisableFor's Secret, so every Secret read
// is a direct Get by known name in a CMSC namespace. Under AllNamespaces this
// keeps a compromised operator from harvesting Secret contents in any namespace.
// +kubebuilder:rbac:groups=core,resources=secrets,verbs=get;create;update;patch;delete
// Pods: read-only for syncManagedPodRestarts (CostManagementPodRestarting gauge).
// +kubebuilder:rbac:groups=core,resources=pods,verbs=get;list;watch
// ServiceMonitors/PrometheusRules: applied via Server-Side Apply (patch, or
// create when absent) and deleted on monitoring-disable. Never Owns()'d and
// never List'd/Get'd through the cache, so no list;watch (no cluster-wide
// enumeration) and no update (SSA uses patch).
// +kubebuilder:rbac:groups=monitoring.coreos.com,resources=servicemonitors;prometheusrules,verbs=create;delete;get;patch
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=route.openshift.io,resources=routes/custom-host,verbs=create
// No roles/rolebindings grant: the operator constructs no namespaced Role or
// RoleBinding. Under a cluster-wide ClusterRoleBinding, roles;rolebindings
// create/update would be an escalation primitive (mint bindings in any
// namespace) with no code path behind it. Kruize's cluster-scoped RBAC lives in
// cluster_access_role.yaml. Re-add here only if a namespaced Role is introduced.
// +kubebuilder:rbac:groups=networking.k8s.io,resources=networkpolicies,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=events,verbs=create;patch
// ObjectBucketClaims: namespaced Get/List during reconcile (findBoundOBC), not a watcher.
// +kubebuilder:rbac:groups=objectbucket.io,resources=objectbucketclaims,verbs=get;list
// Cluster-scoped resources (ingresses, storageclasses, consolelinks, clusterroles,
// clusterrolebindings, noobaa-admin secret) live in cluster_access_role.yaml
// (hand-maintained, bound via ClusterRoleBinding) — not here.

func (r *CostManagementServiceConfigReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	logger := log.FromContext(ctx)

	// Read the CR uncached. Transition Events (Ready, MigrationsComplete,
	// Paused, ...) are guarded on the previous status, and the informer cache
	// can lag the status patch of the pass that just finished. A stale read
	// passes the guard again and emits a duplicate Event.
	reader := client.Reader(r.Client)
	if r.APIReader != nil {
		reader = r.APIReader
	}
	cfg := &costv1alpha1.CostManagementServiceConfig{}
	if err := reader.Get(ctx, req.NamespacedName, cfg); err != nil {
		if errors.IsNotFound(err) {
			return ctrl.Result{}, nil
		}
		return ctrl.Result{}, err
	}

	// Deletion path: clean up cluster-scoped resources then remove finalizer.
	if !cfg.DeletionTimestamp.IsZero() {
		return r.reconcileDelete(ctx, cfg)
	}

	// Ensure our finalizer is registered before touching any cluster-scoped resource.
	if !controllerutil.ContainsFinalizer(cfg, finalizerName) {
		controllerutil.AddFinalizer(cfg, finalizerName)
		if err := r.Update(ctx, cfg); err != nil {
			return ctrl.Result{}, fmt.Errorf("adding finalizer: %w", err)
		}
		return ctrl.Result{}, nil // requeue triggered by the Update
	}

	// Pause/resume (COST-7680): annotation short-circuits the phase pipeline.
	// Finalizer registration and deletion above still run while paused.
	if isPaused(cfg) {
		original := cfg.DeepCopy()
		r.markPaused(cfg)
		if patchErr := r.patchStatus(ctx, original, cfg); patchErr != nil {
			logger.Error(patchErr, "failed to patch status while paused")
			return ctrl.Result{}, patchErr
		}
		return ctrl.Result{}, nil
	}

	original := cfg.DeepCopy()
	// Clear stale Paused before phases so resume is recorded even when
	// reconcile returns an error (status is still patched below).
	r.clearPaused(cfg)

	result, reconcileErr := r.reconcile(ctx, cfg)
	if reconcileErr != nil {
		opmetrics.ReconcileErrors.WithLabelValues(cfg.Namespace, cfg.Name).Inc()
	}
	if err := r.syncManagedPodRestarts(ctx, cfg); err != nil {
		logger.Error(err, "failed to sync managed pod restart metrics")
	}
	r.syncConditionMetrics(cfg)

	if patchErr := r.patchStatus(ctx, original, cfg); patchErr != nil {
		logger.Error(patchErr, "failed to patch status")
		if reconcileErr == nil {
			return result, patchErr
		}
	}

	return result, reconcileErr
}

// markPaused sets Paused/Progressing conditions. The Paused event is emitted
// only on the transition into Paused, not on every paused reconcile.
func (r *CostManagementServiceConfigReconciler) markPaused(cfg *costv1alpha1.CostManagementServiceConfig) {
	wasPaused := apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionPaused)
	r.setCondition(cfg, costv1alpha1.ConditionPaused, metav1.ConditionTrue,
		"AnnotationSet", fmt.Sprintf("reconciliation paused (%s=%s)", pauseAnnotation, annotationTrue))
	r.setCondition(cfg, costv1alpha1.ConditionProgressing, metav1.ConditionFalse,
		"Paused", "reconciliation paused via annotation")
	cfg.Status.ObservedGeneration = cfg.Generation
	if r.Recorder != nil && !wasPaused {
		r.Recorder.Event(cfg, corev1.EventTypeNormal, "Paused",
			"Reconciliation paused; remove the pause annotation to resume")
	}
}

// clearPaused flips a stale Paused=True condition to False (Resumed).
// No-op when Paused is absent or already False.
func (r *CostManagementServiceConfigReconciler) clearPaused(cfg *costv1alpha1.CostManagementServiceConfig) {
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionPaused) {
		return
	}
	r.setCondition(cfg, costv1alpha1.ConditionPaused, metav1.ConditionFalse,
		"Resumed", "pause annotation cleared; reconciliation active")
}

// isPaused reports whether the CR pause annotation is set to annotationTrue
// (case-insensitive). Missing or any other value means not paused.
func isPaused(cfg *costv1alpha1.CostManagementServiceConfig) bool {
	if cfg.Annotations == nil {
		return false
	}
	v, ok := cfg.Annotations[pauseAnnotation]
	if !ok {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(v), annotationTrue)
}

// reconcileDelete removes cluster-scoped resources that cannot be cleaned up via
// ownerReferences, then strips the finalizer so the CR can be fully deleted.
func (r *CostManagementServiceConfigReconciler) reconcileDelete(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (ctrl.Result, error) {
	logger := log.FromContext(ctx)
	logger.Info("deleting cluster-scoped resources before CR removal")

	// All cluster-scoped resources the operator creates, keyed by type.
	// Add entries here whenever a new cluster-scoped resource type is introduced.
	clusterScoped := []client.Object{
		resources.ConsoleLink(cfg),
		resources.KruizeClusterRoleBinding(cfg),
		resources.KruizeClusterRole(cfg),
	}

	for _, obj := range clusterScoped {
		if err := r.Delete(ctx, obj); err != nil && !errors.IsNotFound(err) {
			return ctrl.Result{}, fmt.Errorf("deleting %s %s: %w", obj.GetObjectKind().GroupVersionKind().Kind, obj.GetName(), err)
		}
	}

	// Drop UWM series for this CMSC so deleted instances cannot keep alerts firing.
	opmetrics.ClearManagedPodRestarts(cfg.Namespace, cfg.Name)
	opmetrics.ClearConditionMetrics(cfg.Namespace, cfg.Name)
	opmetrics.ClearMigrationJobFailedAll(cfg.Namespace, cfg.Name)

	controllerutil.RemoveFinalizer(cfg, finalizerName)
	if err := r.Update(ctx, cfg); err != nil {
		return ctrl.Result{}, fmt.Errorf("removing finalizer: %w", err)
	}
	return ctrl.Result{}, nil
}

// phases returns the ordered stage pipeline run by reconcile().
// phases is the ordered production pipeline. migrations=false skips the
// migration step for upgrade rollout/rollback, which run migrations separately.
func (r *CostManagementServiceConfigReconciler) phases(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig, migrations bool) []PhaseFn {
	return r.phasesWithDiscovery(ctx, cfg, migrations, false)
}

func (r *CostManagementServiceConfigReconciler) phasesWithDiscovery(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig, migrations, discoveryAlreadyRun bool) []PhaseFn {
	if r.phasesOverride != nil {
		return r.phasesOverride(ctx, cfg)
	}
	pipeline := []PhaseFn{
		func() (Result, error) { return r.reconcileWorkloadImages(ctx, cfg) },
	}
	if !discoveryAlreadyRun {
		pipeline = append(pipeline, func() (Result, error) {
			// A saved operation uses its frozen discovery snapshot.
			if cfg.Status.Upgrade.Operation != nil {
				return Result{}, nil
			}
			return r.reconcileDiscovery(ctx, cfg)
		})
	}
	pipeline = append(pipeline,
		func() (Result, error) { return r.reconcileSharedConfig(ctx, cfg) },
	)
	pipeline = append(pipeline, r.infrastructurePhases(ctx, cfg)...)
	return append(pipeline,
		func() (Result, error) {
			if !migrations {
				return Result{}, nil
			}
			return r.reconcileMigration(ctx, cfg)
		},
		func() (Result, error) { return r.reconcileCoreServices(ctx, cfg) },
		func() (Result, error) { return r.reconcileWorkers(ctx, cfg) },
		func() (Result, error) { return r.reconcileEdge(ctx, cfg) },
		func() (Result, error) { return r.reconcileMonitoring(ctx, cfg) },
		func() (Result, error) { return r.waitForApplicationRollout(ctx, cfg) },
	)
}

// infrastructurePhases returns the infrastructure and validation stages.
// DatabaseReady/CacheReady are final only after validation has probed the
// external dependencies, so the InfrastructureReady Event compares the state
// after validation with a snapshot taken before the infrastructure stage and
// fires once per transition to ready, not on every pass.
func (r *CostManagementServiceConfigReconciler) infrastructurePhases(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) []PhaseFn {
	var wasReady bool
	return []PhaseFn{
		func() (Result, error) {
			wasReady = infrastructureReady(cfg)
			return r.reconcileInfrastructure(ctx, cfg)
		},
		func() (Result, error) {
			result, err := r.reconcileValidation(ctx, cfg)
			if err == nil && !wasReady && infrastructureReady(cfg) {
				r.Recorder.Event(cfg, corev1.EventTypeNormal, "InfrastructureReady", "Database and cache are available")
			}
			return result, err
		},
	}
}

// infrastructureReady reports whether both DatabaseReady and CacheReady are True.
func infrastructureReady(cfg *costv1alpha1.CostManagementServiceConfig) bool {
	return apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionDatabaseReady) &&
		apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionCacheReady)
}

// markProfileApplied records the tier whose sized workloads were applied for
// the current generation (design §3.4, D20). It is called once the last phase
// that unconditionally applies sized Deployments has run (reconcileEdge, right
// after the Envoy Deployment is applied), so earlier failures and readiness
// gates (migration, core/worker readiness) leave the previous value untouched.
// It deliberately does not wait on Envoy/Route readiness or on UI-specific
// gates (OAuth client Secret, UI Route admission): the UI is user-gated
// optional configuration and UIReady=False is a normal lab state.
func (r *CostManagementServiceConfigReconciler) markProfileApplied(cfg *costv1alpha1.CostManagementServiceConfig) {
	cfg.Status.Profile = resources.EffectiveProfile(cfg)
}

type stackOptions struct {
	discoveryAlreadyRun    bool
	preserveUpgradeFailure bool
}

// reconcileStack drives the ordered, staged rollout:
//  0. Workload images (spec.*.image required; no operator catalog default)
//  1. Discovery (cluster domain, StorageClass, S3)
//  2. Shared configuration (ConfigMaps, Secrets, ServiceAccount)
//  3. Infrastructure (PostgreSQL, Valkey)
//  4. Validation (TCP/HTTP probes for external deps, Secret key checks)
//  5. DB migration gate (Koku → ROS → RBAC)
//  6. Core services (Koku API, Masu, Listener)
//  7. Workers (Celery, ROS, Kruize)
//  8. Edge (Envoy gateway, UI, Route)
func (r *CostManagementServiceConfigReconciler) reconcileStack(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig, migrations bool, options ...stackOptions) (ctrl.Result, error) {
	var opts stackOptions
	if len(options) > 0 {
		opts = options[0]
	}
	// Capture the phase before overwriting it so we can detect the
	// first Ready transition at the end of this pass.
	priorPhase := cfg.Status.Phase
	// A rollback hold restores the source but the requested target stays failed:
	// rollbackUpgrade owns Degraded/Phase, so this pass must not announce Ready.
	op := cfg.Status.Upgrade.Operation
	rollbackHold := op != nil && (op.Stage == costv1alpha1.UpgradeStageRollingBack || op.Stage == costv1alpha1.UpgradeStageResumingPrevious || op.Stage == costv1alpha1.UpgradeStageRolledBack)
	priorProgressing := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionProgressing)
	if priorProgressing != nil {
		priorProgressing = priorProgressing.DeepCopy()
	}
	cfg.Status.ObservedGeneration = cfg.Generation
	cfg.Status.Phase = costv1alpha1.PhaseProgressing
	r.setCondition(cfg, costv1alpha1.ConditionProgressing, metav1.ConditionTrue, "Reconciling", "Reconciliation in progress")

	result, err := runPhases(r.phasesWithDiscovery(ctx, cfg, migrations, opts.discoveryAlreadyRun))

	if err != nil {
		// applyPhaseError handles structured PhaseError (condition + phase from err).
		applyPhaseError(cfg, err)
		// For any error (structured or plain), ensure Degraded is visible in status.
		// Without this, plain fmt.Errorf from phases left Degraded unset.
		reason := degradedReason(err)
		r.setCondition(cfg, costv1alpha1.ConditionDegraded, metav1.ConditionTrue,
			reason, err.Error())
		cfg.Status.Phase = costv1alpha1.PhaseDegraded
		r.emitPhaseChanged(cfg, priorPhase, costv1alpha1.PhaseDegraded)
		r.Recorder.Eventf(cfg, corev1.EventTypeWarning, reason, "%v", err)
		return ctrl.Result{RequeueAfter: requeueSlow}, err
	}
	if !result.IsZero() {
		// Blocking validation / failed migrate set PhaseDegraded with RequeueAfter or
		// Stop and never return an error — emit PhaseChanged here or Ready→Degraded
		// is silent (COST-7692).
		if cfg.Status.Phase == costv1alpha1.PhaseDegraded && cfg.Status.Phase != priorPhase {
			r.emitPhaseChanged(cfg, priorPhase, cfg.Status.Phase)
		}
		return ctrl.Result{RequeueAfter: result.RequeueAfter}, nil
	}

	r.markReady(cfg, priorPhase, rollbackHold || opts.preserveUpgradeFailure)
	r.completeProgressing(cfg, priorProgressing)
	// Periodic drift correction: re-apply all desired state every 5 minutes so
	// manual edits to managed resources are reverted without waiting for an event.
	return ctrl.Result{RequeueAfter: requeueDrift}, nil
}

// markReady publishes the success state at the end of a full pipeline pass.
// priorPhase is the phase read at the start of the pass (before reconcileStack
// reset it to Progressing); the Ready event fires only on a genuine
// non-Ready → Ready transition. When serving a source after rollback or target
// rejection, the caller owns the upgrade failure: preserve Degraded and suppress
// success Events while still recording the source's current availability.
func (r *CostManagementServiceConfigReconciler) markReady(cfg *costv1alpha1.CostManagementServiceConfig, priorPhase costv1alpha1.Phase, preserveUpgradeFailure bool) {
	if priorPhase != costv1alpha1.PhaseReady && !preserveUpgradeFailure {
		r.Recorder.Event(cfg, corev1.EventTypeNormal, "Ready", "All components are running")
	}
	r.setCondition(cfg, costv1alpha1.ConditionAvailable, metav1.ConditionTrue, "AllComponentsReady", "All components are running")
	if !preserveUpgradeFailure {
		r.setCondition(cfg, costv1alpha1.ConditionDegraded, metav1.ConditionFalse, "ReconcileComplete", "")
	}
	cfg.Status.Phase = costv1alpha1.PhaseReady
	if !preserveUpgradeFailure {
		r.emitPhaseChanged(cfg, priorPhase, costv1alpha1.PhaseReady)
	}
}

// -----------------------------------------------------------------------------
// Stage 0 — Workload images
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) reconcileWorkloadImages(_ context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	missing := resources.MissingWorkloadImages(cfg)
	if len(missing) == 0 {
		return Result{}, nil
	}
	return Result{}, &imageNotSetError{
		msg: fmt.Sprintf("set repository and a valid tag or digest on %s; the operator does not default workload images (see config/samples)", strings.Join(missing, ", ")),
	}
}

// imageNotSetError is a user-config error: required spec.*.image is empty.
// Degraded reason ImageNotSet (not ReconcileError) so alerts can match it.
type imageNotSetError struct{ msg string }

func (e *imageNotSetError) Error() string { return e.msg }

func degradedReason(err error) string {
	if _, ok := stderrors.AsType[*imageNotSetError](err); ok {
		return reasonImageNotSet
	}
	return reasonReconcileError
}

// completeProgressing sets Progressing=False at the end of a successful pass.
// Every pass flips Progressing to True while it runs; when the pass started
// from Progressing=False (steady state) that flip is not a transition, so the
// prior LastTransitionTime is kept. Otherwise every pass would write status,
// and the status update would re-enqueue the CR immediately (COST-8517).
func (r *CostManagementServiceConfigReconciler) completeProgressing(cfg *costv1alpha1.CostManagementServiceConfig, prior *metav1.Condition) {
	r.setCondition(cfg, costv1alpha1.ConditionProgressing, metav1.ConditionFalse, "ReconcileComplete", "")
	if prior == nil || prior.Status != metav1.ConditionFalse {
		return
	}
	if cur := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionProgressing); cur != nil {
		cur.LastTransitionTime = prior.LastTransitionTime
	}
}

// -----------------------------------------------------------------------------
// Stage 1 — Shared configuration objects
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) validateCostEventsAuthSecret(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) error {
	if !costv1alpha1.CostEventsEnabled(cfg) {
		return nil
	}
	ref := cfg.Spec.CostEvents.AuthSecretRef
	if ref == nil || ref.Name == "" {
		return nil
	}
	key := ref.Key
	if key == "" {
		key = "token"
	}
	if _, err := r.getSecret(ctx, cfg.Namespace, ref.Name, []string{key}); err != nil {
		return fmt.Errorf("cost-events auth secret: %w", err)
	}
	return nil
}

func (r *CostManagementServiceConfigReconciler) reconcileSharedConfig(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	// Secrets — create-if-absent only (never overwrite credentials).
	// Skip DB credentials when the user named their own external Secret:
	// creating one with random passwords would silently overwrite their creds.
	if cfg.Spec.Database.SecretName == "" {
		if err := r.ensureSecret(ctx, cfg, resources.DBCredentialsSecret(cfg)); err != nil {
			return Result{}, fmt.Errorf("db-credentials secret: %w", err)
		}
	}
	if err := r.ensureSecret(ctx, cfg, resources.DjangoSecret(cfg)); err != nil {
		return Result{}, fmt.Errorf("django secret: %w", err)
	}
	if err := r.ensureSecret(ctx, cfg, resources.MasuAdminSecret(cfg)); err != nil {
		return Result{}, fmt.Errorf("masu admin token secret: %w", err)
	}
	// create-only: a retained Secret must still expose non-empty data["token"]
	// or Masu's non-optional secretKeyRef will fail to start the container.
	if _, err := r.getSecret(ctx, cfg.Namespace, resources.NameMasuAdminSecret(cfg), []string{"token"}); err != nil {
		return Result{}, fmt.Errorf("masu admin token secret: %w", err)
	}
	if cfg.Spec.ObjectStorage.SecretName == "" {
		if err := r.ensureSecret(ctx, cfg, resources.StorageCredentialsSecret(cfg)); err != nil {
			return Result{}, fmt.Errorf("storage credentials secret: %w", err)
		}
	}
	if err := r.validateCostEventsAuthSecret(ctx, cfg); err != nil {
		return Result{}, err
	}

	// ConfigMaps
	for _, cm := range []*corev1.ConfigMap{
		resources.DBInitConfigMap(cfg),
		resources.AWSConfigMap(cfg),
		resources.CACombineConfigMap(cfg),
		resources.ServiceCAConfigMap(cfg),
	} {
		if err := r.apply(ctx, cfg, cm); err != nil {
			return Result{}, fmt.Errorf("configmap %s: %w", cm.Name, err)
		}
	}
	// Django-only seed JSON: rbac-mini compiles its seed set into the binary.
	if !resources.RBACBackendIsGo(cfg) {
		permSeedCM, err := resources.RBACSeedPermissionsConfigMap(cfg)
		if err != nil {
			return Result{}, fmt.Errorf("rbac seed permissions configmap: %w", err)
		}
		if err := r.apply(ctx, cfg, permSeedCM); err != nil {
			return Result{}, fmt.Errorf("configmap %s: %w", permSeedCM.Name, err)
		}
		defSeedCM, err := resources.RBACSeedDefinitionsConfigMap(cfg)
		if err != nil {
			return Result{}, fmt.Errorf("rbac seed definitions configmap: %w", err)
		}
		if err := r.apply(ctx, cfg, defSeedCM); err != nil {
			return Result{}, fmt.Errorf("configmap %s: %w", defSeedCM.Name, err)
		}
	}

	// ServiceAccount (skipped when costManagement.serviceAccount.create=false).
	if err := r.ensureServiceAccount(ctx, cfg, cfg.Spec.CostManagement.ServiceAccount, resources.KokuServiceAccount(cfg)); err != nil {
		return Result{}, fmt.Errorf("koku serviceaccount: %w", err)
	}
	// Family SAs with no CR create=false knob — Create defaults true.
	for _, item := range []struct {
		kind string
		sa   *corev1.ServiceAccount
	}{
		{"gateway", resources.GatewayServiceAccount(cfg)},
		{"ingress", resources.IngressServiceAccount(cfg)},
		{"rbac", resources.RBACServiceAccount(cfg)},
		{"ui", resources.UIServiceAccount(cfg)},
	} {
		if err := r.ensureServiceAccount(ctx, cfg, costv1alpha1.ServiceAccountSpec{}, item.sa); err != nil {
			return Result{}, fmt.Errorf("%s serviceaccount: %w", item.kind, err)
		}
	}

	return Result{}, nil
}

// -----------------------------------------------------------------------------
// Stage 2 — Infrastructure
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) reconcileInfrastructure(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	// DatabaseReady/CacheReady for external dependencies are owned by
	// reconcileValidation, which probes them. Writing them here as well made
	// the conditions flip True/False on every pass during an outage, and each
	// flip re-emitted InfrastructureReady and DependencyFailed.
	if costv1alpha1.BoolVal(cfg.Spec.Database.Deploy, false) {
		if err := r.apply(ctx, cfg, resources.DatabaseService(cfg)); err != nil {
			return Result{}, fmt.Errorf("database service: %w", err)
		}
		if err := r.applyStatefulSet(ctx, cfg, resources.DatabaseStatefulSet(cfg)); err != nil {
			if stderrors.Is(err, ErrStorageConfigChanged) {
				// VCT mismatch: condition already set, stop reconciliation to avoid overwriting it.
				return Result{RequeueAfter: requeueFast}, nil
			}
			return Result{}, fmt.Errorf("database statefulset: %w", err)
		}
		// Gate: wait for the DB pod to be ready.
		ready, err := r.isStatefulSetReady(ctx, cfg.Namespace, resources.NameDatabase(cfg))
		if err != nil {
			return Result{}, err
		}
		if !ready {
			r.setCondition(cfg, costv1alpha1.ConditionDatabaseReady, metav1.ConditionFalse, "WaitingForDatabase", "waiting for PostgreSQL pod")
			return Result{RequeueAfter: requeueFast}, nil
		}
		r.setCondition(cfg, costv1alpha1.ConditionDatabaseReady, metav1.ConditionTrue, "DatabaseAvailable", "")
	}

	if costv1alpha1.BoolVal(cfg.Spec.Cache.Deploy, false) {
		if err := r.apply(ctx, cfg, resources.CachePVC(cfg)); err != nil {
			return Result{}, fmt.Errorf("valkey pvc: %w", err)
		}
		if err := r.apply(ctx, cfg, resources.CacheDeployment(cfg)); err != nil {
			return Result{}, fmt.Errorf("valkey deployment: %w", err)
		}
		if err := r.apply(ctx, cfg, resources.CacheService(cfg)); err != nil {
			return Result{}, fmt.Errorf("valkey service: %w", err)
		}
		ready, err := r.isDeploymentReady(ctx, cfg.Namespace, resources.NameValkey(cfg))
		if err != nil {
			return Result{}, err
		}
		if !ready {
			r.setCondition(cfg, costv1alpha1.ConditionCacheReady, metav1.ConditionFalse, "WaitingForCache", "waiting for Valkey pod")
			return Result{RequeueAfter: requeueFast}, nil
		}
		r.setCondition(cfg, costv1alpha1.ConditionCacheReady, metav1.ConditionTrue, "CacheAvailable", "")
	}
	return Result{}, nil
}

// -----------------------------------------------------------------------------
// Stage 3 — DB migration gate
// -----------------------------------------------------------------------------

// reconcileMigration runs migration Jobs sequentially:
// Koku → ROS → RBAC migrate+seed.
// Each Job must complete before the next is created. Previously-succeeded
// Jobs are re-created only when their migration execution inputs changed.
func (r *CostManagementServiceConfigReconciler) reconcileMigration(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	if msg := migrationImageError(cfg); msg != "" {
		// Config error: Stop without requeue. Clear Available/Progressing so a
		// prior Ready pass cannot leave Available=True while Phase is Degraded.
		r.setCondition(cfg, costv1alpha1.ConditionSchemaUpToDate, metav1.ConditionFalse, "ImageNotSet", msg)
		r.setCondition(cfg, costv1alpha1.ConditionAvailable, metav1.ConditionFalse, "ImageNotSet", msg)
		r.setCondition(cfg, costv1alpha1.ConditionProgressing, metav1.ConditionFalse, "ImageNotSet", msg)
		r.setCondition(cfg, costv1alpha1.ConditionDegraded, metav1.ConditionTrue, "ImageNotSet", msg)
		cfg.Status.Phase = costv1alpha1.PhaseDegraded
		r.Recorder.Event(cfg, corev1.EventTypeWarning, "ImageNotSet", msg)
		return Result{Stop: true}, nil
	}

	// Inspect the whole pipeline before replacing an earlier step. A new Koku
	// target must not overlap an existing ROS/RBAC migration, including one
	// whose component was just disabled in the CR.
	if result, err := r.guardMigrationPipeline(ctx, cfg); err != nil || !result.IsZero() {
		return result, err
	}

	steps := migrationJobs(cfg)
	for i, step := range steps {
		result, err := r.runMigrationStep(ctx, cfg, step, i+1, len(steps))
		if err != nil || !result.IsZero() {
			return result, err
		}
	}

	// All steps completed.
	schemaWasReady := apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionSchemaUpToDate)
	r.setCondition(cfg, costv1alpha1.ConditionSchemaUpToDate, metav1.ConditionTrue, "MigrationComplete", "all schema migrations succeeded")
	r.setCondition(cfg, costv1alpha1.ConditionUpgradeFailed, metav1.ConditionFalse, "MigrationComplete", "all schema migrations succeeded")
	r.setCondition(cfg, costv1alpha1.ConditionRecoveryRequired, metav1.ConditionFalse, "MigrationComplete", "")
	// DeploymentNotReady belongs to a later readiness wait, which clears it
	// when its Deployment recovers. Clearing it here would have that wait set
	// it again in the same pass and reset Degraded's LastTransitionTime.
	if deg := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionDegraded); deg == nil || deg.Reason != reasonDeploymentNotReady {
		r.setCondition(cfg, costv1alpha1.ConditionDegraded, metav1.ConditionFalse, "MigrationSucceeded", "")
	}
	if !schemaWasReady && r.Recorder != nil {
		r.Recorder.Event(cfg, corev1.EventTypeNormal, "MigrationsComplete",
			"All schema migrations succeeded (Koku → ROS → RBAC)")
	}
	return Result{}, nil
}

// migrationImageError returns a human-readable error when a required workload
// image is missing. Koku migrations use spec.costManagement.api.image (the same
// image as API/Masu/listener). Empty images must fail closed rather than
// creating Jobs with ":" or a hardcoded :latest tag.
func migrationImageError(cfg *costv1alpha1.CostManagementServiceConfig) string {
	if _, ok := resources.KokuImage(cfg); !ok {
		return "spec.costManagement.api.image.repository and a valid tag or digest are required (Koku migration must use the same image as the API)"
	}
	if costv1alpha1.ROSEnabled(cfg) {
		if _, ok := resources.ImageRef(cfg.Spec.ROS.Image); !ok {
			return "spec.ros.image.repository and a valid tag or digest are required when ROS is enabled"
		}
	}
	if resources.RBACBackendIsGo(cfg) {
		if resources.OperatorImage == "" {
			return "operator image is required for RBAC go backend (set --operator-image)"
		}
	} else if _, ok := resources.ImageRef(cfg.Spec.RBAC.Image); !ok {
		return "spec.rbac.image.repository and a valid tag or digest are required"
	}
	return ""
}

// runMigrationStep manages a single migration Job: create if absent, detect
// upgrades, poll completion, surface failures. Returns a non-zero Result when
// the pipeline should pause (job still running or just failed).
func (r *CostManagementServiceConfigReconciler) runMigrationStep(
	ctx context.Context,
	cfg *costv1alpha1.CostManagementServiceConfig,
	desired *batchv1.Job,
	stepNum, totalSteps int,
) (Result, error) {
	jobName := desired.Name
	progress := func(msg string) {
		r.setCondition(cfg, costv1alpha1.ConditionSchemaUpToDate, metav1.ConditionFalse,
			"MigrationRunning",
			fmt.Sprintf("step %d/%d — %s: %s", stepNum, totalSteps, jobName, msg))
	}

	existing := &batchv1.Job{}
	err := r.safetyReader().Get(ctx, types.NamespacedName{Namespace: cfg.Namespace, Name: jobName}, existing)

	if errors.IsNotFound(err) {
		setOwnerRef(cfg, desired)
		if createErr := r.Create(ctx, desired); createErr != nil {
			return Result{}, fmt.Errorf("create %s: %w", jobName, createErr)
		}
		progress("job created")
		opmetrics.SetMigrationJobFailed(cfg.Namespace, cfg.Name, jobName, false)
		r.Recorder.Eventf(cfg, corev1.EventTypeNormal, "MigrationStarted",
			"Migration step %d/%d started: %s", stepNum, totalSteps, jobName)
		return Result{RequeueAfter: requeueFast}, nil
	}
	if err != nil {
		return Result{}, err
	}

	// A cached read or a concurrent actor can change the state after the
	// pipeline guard. Never replace a deleting, failed, or unfinished Job.
	if !existing.DeletionTimestamp.IsZero() {
		progress("waiting for previous Job deletion")
		return Result{RequeueAfter: requeueFast}, nil
	}
	if isJobFailed(existing) {
		return r.migrationFailed(cfg, existing), nil
	}
	if !isJobComplete(existing) {
		progress("waiting for existing Job to finish before accepting target changes")
		return Result{RequeueAfter: requeueFast}, nil
	}

	// Compare the actual execution inputs, including full image reference and
	// script, rather than trusting either annotation on an existing Job. This
	// also recognizes matching legacy Jobs without rerunning them on adoption.
	if resources.MigrationExecutionID(existing) != resources.MigrationExecutionID(desired) {
		if delErr := r.Delete(ctx, existing,
			client.PropagationPolicy(metav1.DeletePropagationForeground),
			client.Preconditions{UID: &existing.UID}); delErr != nil && !errors.IsNotFound(delErr) {
			return Result{}, fmt.Errorf("delete stale %s: %w", jobName, delErr)
		}
		progress("restarting for changed migration inputs")
		return Result{RequeueAfter: requeueFast}, nil
	}

	opmetrics.SetMigrationJobFailed(cfg.Namespace, cfg.Name, jobName, false)
	return Result{}, nil
}

// -----------------------------------------------------------------------------
// Stage 4 — Core services
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) reconcileCoreServices(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	// Bookkeeping first: when ROS is disabled, tear down leftover Kruize/ROS
	// objects so a prior enabled install cannot block later stages.
	if err := r.reconcileROSFeature(ctx, cfg); err != nil {
		return Result{}, err
	}

	if costv1alpha1.ROSEnabled(cfg) {
		// Kruize (needed by ROS Processor and Poller — deploy before ROS).
		kruizeObjs := []client.Object{
			resources.KruizeServiceAccount(cfg),
			resources.KruizeConfigMap(cfg),
			resources.KruizeDeployment(cfg),
			resources.KruizeService(cfg),
		}
		for _, obj := range kruizeObjs {
			if err := r.apply(ctx, cfg, obj); err != nil {
				return Result{}, fmt.Errorf("kruize %s: %w", obj.GetName(), err)
			}
		}
		// Kruize ClusterRole/ClusterRoleBinding are cluster-scoped — no ownerRef.
		// Cleaned up by the CR finalizer in reconcileDelete().
		for _, obj := range []client.Object{resources.KruizeClusterRole(cfg), resources.KruizeClusterRoleBinding(cfg)} {
			if err := r.applyClusterScoped(ctx, obj); err != nil {
				return Result{}, fmt.Errorf("kruize rbac %s: %w", obj.GetName(), err)
			}
		}
	}

	// RBAC API + worker (must be up before Koku API starts serving requests).
	rbacObjs, err := r.rbacObjects(ctx, cfg)
	if err != nil {
		return Result{}, err
	}
	for _, obj := range rbacObjs {
		if err := r.apply(ctx, cfg, obj); err != nil {
			return Result{}, fmt.Errorf("rbac %s: %w", obj.GetName(), err)
		}
	}

	// Koku core. ROS SA/config only when ROS is enabled.
	objs := []client.Object{
		resources.KokuAPIDeployment(cfg),
		resources.KokuAPIService(cfg),
		resources.MasuDeployment(cfg),
		resources.MasuService(cfg),
		resources.ListenerDeployment(cfg),
	}
	if costv1alpha1.ROSEnabled(cfg) {
		// ROS ServiceAccount (skipped when ros.serviceAccount.create=false).
		if err := r.ensureServiceAccount(ctx, cfg, cfg.Spec.ROS.ServiceAccount, resources.ROSServiceAccount(cfg)); err != nil {
			return Result{}, fmt.Errorf("ros serviceaccount: %w", err)
		}
		objs = append([]client.Object{resources.CdappConfigMap(cfg)}, objs...)
	}
	for _, obj := range objs {
		if err := r.apply(ctx, cfg, obj); err != nil {
			return Result{}, fmt.Errorf("core service %s: %w", obj.GetName(), err)
		}
	}

	// RBAC worker is independent of Available: surface it as its own
	// condition so a down worker is not hidden behind RBACReady=True.
	if err := r.reconcileRBACWorkerCondition(ctx, cfg); err != nil {
		return Result{}, err
	}

	// Gate on the RBAC API (not the worker). Koku and Envoy call this
	// service for authorization; do not report Available while it is down.
	rbacReady, err := r.isDeploymentReady(ctx, cfg.Namespace, resources.NameRBACAPI(cfg))
	if err != nil {
		return Result{}, err
	}
	if !rbacReady {
		r.setCondition(cfg, costv1alpha1.ConditionRBACReady, metav1.ConditionFalse, reasonWaitingForRBAC, msgWaitingForRBACAPI)
		r.setCondition(cfg, costv1alpha1.ConditionCoreServicesReady, metav1.ConditionFalse, reasonWaitingForRBAC, msgWaitingForRBACAPI)
		r.setCondition(cfg, costv1alpha1.ConditionAvailable, metav1.ConditionFalse, reasonWaitingForRBAC, msgWaitingForRBACAPI)
		return Result{RequeueAfter: requeueSlow}, nil
	}
	r.setCondition(cfg, costv1alpha1.ConditionRBACReady, metav1.ConditionTrue, reasonRBACAvailable, "")

	return r.waitForCoreServiceReadiness(ctx, cfg)
}

// rbacObjects returns the RBAC objects to apply. The rbac-mini backend is
// workerless: the Celery worker is deleted (garbage-collected) instead of
// applied when spec.rbac.backend is "go".
func (r *CostManagementServiceConfigReconciler) rbacObjects(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) ([]client.Object, error) {
	objs := []client.Object{
		resources.RBACAPIDeployment(cfg),
		resources.RBACAPIService(cfg),
	}
	if !resources.RBACBackendIsGo(cfg) {
		return append(objs, resources.RBACWorkerDeployment(cfg)), nil
	}
	if err := r.Delete(ctx, resources.RBACWorkerDeployment(cfg)); err != nil && !errors.IsNotFound(err) {
		return nil, fmt.Errorf("delete rbac worker deployment: %w", err)
	}
	return objs, nil
}

// reconcileRBACWorkerCondition publishes RBACWorkerReady as its own condition
// so a down worker is not hidden behind RBACReady=True. The rbac-mini backend has
// no worker, so it is always reported ready there.
func (r *CostManagementServiceConfigReconciler) reconcileRBACWorkerCondition(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) error {
	if resources.RBACBackendIsGo(cfg) {
		r.setCondition(cfg, costv1alpha1.ConditionRBACWorkerReady, metav1.ConditionTrue, reasonRBACWorkerAvailable, "")
		return nil
	}
	workerReady, err := r.isDeploymentReady(ctx, cfg.Namespace, resources.NameRBACWorker(cfg))
	if err != nil {
		return err
	}
	if !workerReady {
		r.setCondition(cfg, costv1alpha1.ConditionRBACWorkerReady, metav1.ConditionFalse, reasonWaitingForRBACWorker, msgWaitingForRBACWorker)
		return nil
	}
	r.setCondition(cfg, costv1alpha1.ConditionRBACWorkerReady, metav1.ConditionTrue, reasonRBACWorkerAvailable, "")
	return nil
}

func (r *CostManagementServiceConfigReconciler) waitForCoreServiceReadiness(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	waits := []deploymentWait{
		{resources.NameKokuAPI(cfg), reasonWaitingForAPI, msgWaitingForKokuAPI, "Koku API"},
		{resources.NameMasu(cfg), reasonWaitingForMasu, msgWaitingForMasu, "Masu"},
		{resources.NameListener(cfg), reasonWaitingForListener, msgWaitingForListener, "Listener"},
	}
	if costv1alpha1.ROSEnabled(cfg) {
		waits = append(waits, deploymentWait{resources.NameKruize(cfg), reasonWaitingForKruize, msgWaitingForKruize, "Kruize"})
	}
	result, err := r.waitForDeployments(ctx, cfg, waits)
	if err != nil {
		return result, err
	}
	if !result.IsZero() {
		// notReadyWait recorded the blocking Deployment on Available; mirror it.
		if avail := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable); avail != nil {
			r.setCondition(cfg, costv1alpha1.ConditionCoreServicesReady, metav1.ConditionFalse, avail.Reason, avail.Message)
		}
		return result, nil
	}
	r.setCondition(cfg, costv1alpha1.ConditionCoreServicesReady, metav1.ConditionTrue, reasonCoreServicesAvailable, msgCoreServicesAvailable)

	// Workers and Edge have not run yet in this pass. Only reconcile() publishes
	// Available=True (with the Ready event) once the whole pipeline succeeds.
	// Leave Available alone when a later phase (ROS API/Processor) owns the
	// readiness-wait clock, or on a drift pass where it is already True.
	if holdingWorkerReadinessWait(cfg) ||
		apimeta.IsStatusConditionTrue(cfg.Status.Conditions, costv1alpha1.ConditionAvailable) {
		return Result{}, nil
	}
	// Status stays False, so a stale core wait reason is replaced without
	// resetting LastTransitionTime.
	r.setCondition(cfg, costv1alpha1.ConditionAvailable, metav1.ConditionFalse, reasonWaitingForComponents, msgWaitingForComponents)
	return Result{}, nil
}

// -----------------------------------------------------------------------------
// Stage 5 — Workers and supporting services
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) reconcileWorkers(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	workers := resources.CeleryWorkerDeployments(cfg)
	objs := make([]client.Object, 0, 1+len(workers))

	// Celery beat + workers (+ aggregated metrics Service for WorkerProbeServer)
	objs = append(objs, resources.CeleryBeatDeployment(cfg))
	objs = append(objs, resources.CeleryWorkersService(cfg))
	for _, d := range workers {
		objs = append(objs, d)
	}

	if costv1alpha1.ROSEnabled(cfg) {
		objs = append(objs,
			resources.ROSAPIDeployment(cfg),
			resources.ROSAPIService(cfg),
			resources.ROSProcessorDeployment(cfg),
			resources.ROSPollerDeployment(cfg),
			resources.ROSHousekeeperDeployment(cfg),
		)

		// Kruize delete-partitions CronJob — apply when enabled, delete when disabled.
		if costv1alpha1.BoolVal(cfg.Spec.Kruize.Partitions.DeleteEnabled, true) {
			objs = append(objs, resources.KruizeDeletePartitionsCronJob(cfg))
		} else {
			cj := resources.KruizeDeletePartitionsCronJob(cfg)
			if err := r.Delete(ctx, cj); err != nil && !errors.IsNotFound(err) {
				return Result{}, fmt.Errorf("delete kruize delete-partitions cronjob: %w", err)
			}
		}

		// ROS partition-cleaner CronJob — apply when enabled, delete when disabled.
		if costv1alpha1.BoolVal(cfg.Spec.ROS.Housekeeper.PartitionCleaner.Enabled, true) {
			objs = append(objs, resources.ROSPartitionCleanerCronJob(cfg))
		} else {
			cj := resources.ROSPartitionCleanerCronJob(cfg)
			if err := r.Delete(ctx, cj); err != nil && !errors.IsNotFound(err) {
				return Result{}, fmt.Errorf("delete ros partition-cleaner cronjob: %w", err)
			}
		}
	}

	// RBAC Keycloak-to-RBAC principal sync CronJob.
	if cfg.Spec.RBAC.KeycloakSync.Enabled {
		if cfg.Spec.RBAC.KeycloakSync.ClientSecretRef.Name == "" {
			return Result{}, fmt.Errorf("rbac.keycloakSync.clientSecretRef.name is required when keycloakSync is enabled")
		}
		objs = append(objs,
			resources.KeycloakSyncConfigMap(cfg),
			resources.KeycloakSyncCronJob(cfg),
		)
	} else {
		for _, obj := range []client.Object{
			resources.KeycloakSyncCronJob(cfg),
			resources.KeycloakSyncConfigMap(cfg),
		} {
			if err := r.Delete(ctx, obj); err != nil && !errors.IsNotFound(err) {
				return Result{}, fmt.Errorf("delete keycloak-sync %s: %w", obj.GetName(), err)
			}
		}
	}

	// Ingress upload handler — must be deployed before reconcileEdge so the
	// Envoy gateway has a live backend for /api/ingress/ routes.
	objs = append(objs,
		resources.IngressDeployment(cfg),
		resources.IngressService(cfg),
	)

	for _, obj := range objs {
		if err := r.apply(ctx, cfg, obj); err != nil {
			return Result{}, fmt.Errorf("worker %s: %w", obj.GetName(), err)
		}
	}

	return r.waitForWorkerReadiness(ctx, cfg)
}

func (r *CostManagementServiceConfigReconciler) waitForWorkerReadiness(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	ready, err := r.isDeploymentReady(ctx, cfg.Namespace, resources.NameIngress(cfg))
	if err != nil {
		return Result{}, err
	}
	if !ready {
		r.setCondition(cfg, costv1alpha1.ConditionIngressReady, metav1.ConditionFalse,
			"WaitingForIngress", "waiting for Ingress upload Deployment")
		return Result{RequeueAfter: requeueSlow}, nil
	}
	r.setCondition(cfg, costv1alpha1.ConditionIngressReady, metav1.ConditionTrue,
		"IngressReady", "Ingress upload Deployment is ready")

	if costv1alpha1.ROSEnabled(cfg) {
		rosWaits := []deploymentWait{
			{resources.NameROSAPI(cfg), reasonWaitingForROSAPI, msgWaitingForROSAPI, "ROS API"},
			{resources.NameROSProcessor(cfg), reasonWaitingForROSProcessor, msgWaitingForROSProcessor, "ROS Processor"},
		}
		if result, err := r.waitForDeployments(ctx, cfg, rosWaits); err != nil || !result.IsZero() {
			return result, err
		}
	}
	return Result{}, nil
}

// -----------------------------------------------------------------------------
// Stage 6 — Edge: gateway, UI, routes
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) reconcileEdge(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	logger := log.FromContext(ctx)

	objs := []client.Object{
		resources.EnvoyConfigMap(cfg),
		resources.EnvoyService(cfg),
		resources.EnvoyDeployment(cfg),
	}
	for _, obj := range objs {
		if err := r.apply(ctx, cfg, obj); err != nil {
			return Result{}, fmt.Errorf("edge %s: %w", obj.GetName(), err)
		}
	}

	// Envoy is the last sized Deployment applied unconditionally (D20).
	r.markProfileApplied(cfg)

	route := resources.GatewayAPIRoute(cfg)
	if route != nil {
		if err := r.apply(ctx, cfg, route); err != nil {
			return Result{}, fmt.Errorf("edge route %s: %w", route.GetName(), err)
		}
	} else {
		logger.Info("skipping API Route: cluster domain not resolved; gateway still deployed for in-cluster access")
	}

	// Isolation and UI bootstrap do not wait on the API Route. OpenShift
	// defaults to allow-all until a NetworkPolicy exists, and cookie/nginx
	// ConfigMaps are safe without a host.
	if err := r.applyNetworkPolicies(ctx, cfg); err != nil {
		return Result{}, err
	}
	if err := r.applyUICookieAndNginx(ctx, cfg); err != nil {
		return Result{}, err
	}

	ready, err := r.isDeploymentReady(ctx, cfg.Namespace, resources.NameEnvoy(cfg))
	if err != nil {
		return Result{}, err
	}
	if !ready {
		r.setCondition(cfg, costv1alpha1.ConditionGatewayReady, metav1.ConditionFalse,
			"WaitingForGateway", "waiting for Envoy gateway Deployment")
		return Result{RequeueAfter: requeueSlow}, nil
	}

	if route == nil {
		r.setCondition(cfg, costv1alpha1.ConditionGatewayReady, metav1.ConditionFalse,
			"ClusterDomainPending", "Envoy gateway ready; API Route deferred until cluster domain is available")
		return Result{RequeueAfter: requeueSlow}, nil
	}

	live, err := r.getRoute(ctx, cfg.Namespace, route.GetName())
	if err != nil {
		return Result{}, fmt.Errorf("get gateway route %s: %w", route.GetName(), err)
	}
	if !routeAdmitted(live) {
		r.setCondition(cfg, costv1alpha1.ConditionGatewayReady, metav1.ConditionFalse,
			reasonRouteNotAdmitted, "waiting for API Route admission")
		return Result{RequeueAfter: requeueSlow}, nil
	}

	r.setCondition(cfg, costv1alpha1.ConditionGatewayReady, metav1.ConditionTrue,
		"GatewayReady", "Envoy JWT gateway and API Route are ready")

	if result, err := r.reconcileUI(ctx, cfg); err != nil || !result.IsZero() {
		return result, err
	}

	if apimeta.IsStatusConditionFalse(cfg.Status.Conditions, costv1alpha1.ConditionUIReady) {
		return Result{RequeueAfter: requeueSlow}, nil
	}
	return Result{}, nil
}

func (r *CostManagementServiceConfigReconciler) applyNetworkPolicies(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) error {
	netpols := []client.Object{
		resources.GatewayNetworkPolicy(cfg),
		resources.IngressNetworkPolicy(cfg),
		resources.RBACAPINetworkPolicy(cfg),
		resources.KokuAPINetworkPolicy(cfg),
		resources.UINetworkPolicy(cfg),
		resources.ListenerNetworkPolicy(cfg),
		resources.MasuNetworkPolicy(cfg),
		resources.CeleryWorkersNetworkPolicy(cfg),
	}
	if costv1alpha1.ROSEnabled(cfg) {
		netpols = append(netpols,
			resources.KruizeNetworkPolicy(cfg),
			resources.ROSAPINetworkPolicy(cfg),
		)
	}
	if costv1alpha1.BoolVal(cfg.Spec.Cache.Deploy, false) {
		netpols = append(netpols, resources.CacheNetworkPolicy(cfg))
	}
	if costv1alpha1.BoolVal(cfg.Spec.Database.Deploy, false) {
		netpols = append(netpols, resources.DatabaseNetworkPolicy(cfg))
	}
	for _, np := range netpols {
		if err := r.apply(ctx, cfg, np); err != nil {
			return fmt.Errorf("networkpolicy %s: %w", np.GetName(), err)
		}
	}
	return nil
}

func (r *CostManagementServiceConfigReconciler) applyUICookieAndNginx(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) error {
	if err := r.ensureSecret(ctx, cfg, resources.UICookieSecret(cfg)); err != nil {
		return fmt.Errorf("ui cookie secret: %w", err)
	}
	if err := r.apply(ctx, cfg, resources.UINginxConfigMap(cfg)); err != nil {
		return fmt.Errorf("ui %s: %w", resources.NameUINginxConfigMap(cfg), err)
	}
	return nil
}

// reconcileUI ensures cookie/nginx config, validates the user-provided OAuth
// client Secret, and applies UI Deploy/Service/Route/ConsoleLink when ready.
func (r *CostManagementServiceConfigReconciler) reconcileUI(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	if err := r.applyUICookieAndNginx(ctx, cfg); err != nil {
		return Result{}, err
	}

	// OAuth client Secret is user-provided (same-namespace SecretRef). Gate UI
	// Deploy/Service/Route/ConsoleLink until client-id and client-secret exist.
	oauthSecretName := resources.NameUIOAuthClientSecret(cfg)
	var oauthSecret corev1.Secret
	err := r.Get(ctx, types.NamespacedName{Name: oauthSecretName, Namespace: cfg.Namespace}, &oauthSecret)
	switch {
	case errors.IsNotFound(err):
		r.uiBlocked(cfg, reasonOAuthSecretMissing,
			fmt.Sprintf("Secret %q with keys client-id and client-secret is required for the UI", oauthSecretName))
		return Result{}, nil
	case err != nil:
		return Result{}, fmt.Errorf("get ui oauth client secret %s: %w", oauthSecretName, err)
	case resources.ValidateUIOAuthClientSecret(&oauthSecret) != nil:
		r.uiBlocked(cfg, reasonOAuthSecretInvalid,
			fmt.Sprintf("Secret %q must contain non-empty keys client-id and client-secret", oauthSecretName))
		return Result{}, nil
	}

	for _, obj := range []client.Object{
		resources.UIDeployment(cfg),
		resources.UIService(cfg),
	} {
		if err := r.apply(ctx, cfg, obj); err != nil {
			return Result{}, fmt.Errorf("ui %s: %w", obj.GetName(), err)
		}
	}

	if uiRoute := resources.UIRoute(cfg); uiRoute != nil {
		if err := r.apply(ctx, cfg, uiRoute); err != nil {
			return Result{}, fmt.Errorf("ui route: %w", err)
		}
		live, err := r.getRoute(ctx, cfg.Namespace, uiRoute.GetName())
		if err != nil {
			return Result{}, fmt.Errorf("get ui route %s: %w", uiRoute.GetName(), err)
		}
		if !routeAdmitted(live) {
			r.uiBlocked(cfg, reasonRouteNotAdmitted, "waiting for UI Route admission")
			return Result{}, nil
		}
	}

	if err := r.applyClusterScoped(ctx, resources.ConsoleLink(cfg)); err != nil {
		return Result{}, fmt.Errorf("consolelink: %w", err)
	}

	// The OAuth Secret and Route do not prove the UI is serving: oauth2-proxy
	// can crash-loop (e.g. it cannot verify the Keycloak TLS chain). Gate
	// UIReady on the Deployment, using the same Available=False wait clock
	// and DeploymentNotReady timeout as the other workloads.
	waits := []deploymentWait{{resources.NameUI(cfg), reasonWaitingForUI, msgWaitingForUI, "UI"}}
	result, err := r.waitForDeployments(ctx, cfg, waits)
	if err != nil {
		return Result{}, err
	}
	if !result.IsZero() {
		r.setCondition(cfg, costv1alpha1.ConditionUIReady, metav1.ConditionFalse, reasonWaitingForUI, msgWaitingForUI)
		return result, nil
	}
	r.setCondition(cfg, costv1alpha1.ConditionUIReady, metav1.ConditionTrue, reasonUIAvailable, msgUIAvailable)
	return Result{}, nil
}

// uiBlocked records a UI configuration gate (OAuth client Secret, UI Route
// admission) on both UIReady and Available. reconcileEdge stops the pass while
// UIReady is False, so a previous Available=True from a Ready pass must not
// survive it.
func (r *CostManagementServiceConfigReconciler) uiBlocked(cfg *costv1alpha1.CostManagementServiceConfig, reason, message string) {
	r.setCondition(cfg, costv1alpha1.ConditionUIReady, metav1.ConditionFalse, reason, message)
	r.setCondition(cfg, costv1alpha1.ConditionAvailable, metav1.ConditionFalse, reason, message)
}

// -----------------------------------------------------------------------------
// Stage 8 — Monitoring (per-CMSC application metrics)
// -----------------------------------------------------------------------------

// reconcileMonitoring applies per-CMSC application ServiceMonitors and the
// application-metric PrometheusRule when spec.monitoring.enabled is true (the
// default). Operator metrics and operator alerts are singleton bundle
// resources in the operator namespace; they are not created from a CMSC.
// This method removes the per-CMSC operator ServiceMonitor left by older
// versions. Kruize ServiceMonitor is not applied in beta yet (COST-8054) but
// is still deleted on disable so a future or manually present object does not
// linger. CRDs absent → skip one resource and continue.
func (r *CostManagementServiceConfigReconciler) reconcileMonitoring(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) (Result, error) {
	logger := log.FromContext(ctx)
	objs := []client.Object{
		resources.AppServiceMonitor(cfg),
		resources.GatewayServiceMonitor(cfg),
		resources.CeleryServiceMonitor(cfg),
		resources.RBACServiceMonitor(cfg),
		resources.PrometheusRules(cfg),
	}
	// COST-8519 moved the operator ServiceMonitor to the operator namespace.
	// Delete the old per-CMSC object regardless of the current monitoring flag.
	legacyOperatorMonitor := resources.LegacyOperatorServiceMonitor(cfg)
	if err := r.Delete(ctx, legacyOperatorMonitor); err != nil && !errors.IsNotFound(err) && !apimeta.IsNoMatchError(err) {
		return Result{}, fmt.Errorf("delete legacy operator ServiceMonitor %s: %w", legacyOperatorMonitor.GetName(), err)
	}

	if !costv1alpha1.BoolVal(cfg.Spec.Monitoring.Enabled, true) {
		// Kruize SM is not in the apply set yet (COST-8054); still delete by
		// name so disable cleans it up once ROS scrape lands (or if present).
		toDelete := append(objs, resources.KruizeServiceMonitor(cfg))
		for _, obj := range toDelete {
			obj.SetNamespace(cfg.Namespace)
			if err := r.Delete(ctx, obj); err != nil && !errors.IsNotFound(err) && !apimeta.IsNoMatchError(err) {
				gvk := obj.GetObjectKind().GroupVersionKind()
				return Result{}, fmt.Errorf("delete monitoring %s %s: %w", gvk.Kind, obj.GetName(), err)
			}
		}
		return Result{}, nil
	}

	for _, obj := range objs {
		if err := r.apply(ctx, cfg, obj); err != nil {
			gvk := obj.GetObjectKind().GroupVersionKind()
			if apimeta.IsNoMatchError(err) {
				logger.Info("monitoring resource skipped (CRD absent)",
					"kind", gvk.Kind, "name", obj.GetName())
				continue
			}
			return Result{}, fmt.Errorf("monitoring %s %s: %w", gvk.Kind, obj.GetName(), err)
		}
	}
	return Result{}, nil
}

// -----------------------------------------------------------------------------
// Apply / create helpers
// -----------------------------------------------------------------------------

// applyClusterScoped applies a cluster-scoped resource (no namespace, no ownerRef).
// These resources require finalizer-based cleanup — see COST-7681.
func (r *CostManagementServiceConfigReconciler) applyClusterScoped(ctx context.Context, obj client.Object) error {
	return r.Patch(ctx, obj, client.Apply, client.ForceOwnership, client.FieldOwner(fieldOwner))
}

// apply creates or updates obj using Server-Side Apply.
func (r *CostManagementServiceConfigReconciler) apply(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig, obj client.Object) error {
	obj.SetNamespace(cfg.Namespace)
	setOwnerRef(cfg, obj)
	if d, ok := obj.(*appsv1.Deployment); ok && d.Labels["app.kubernetes.io/component"] == "cost-scheduler" {
		return r.applyBeat(ctx, d)
	}
	return r.Patch(ctx, obj, client.Apply, client.ForceOwnership, client.FieldOwner(fieldOwner))
}

func routeGVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: "route.openshift.io", Version: "v1", Kind: routeKind}
}

func (r *CostManagementServiceConfigReconciler) getRoute(ctx context.Context, namespace, name string) (*unstructured.Unstructured, error) {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(routeGVK())
	if err := r.Get(ctx, types.NamespacedName{Name: name, Namespace: namespace}, u); err != nil {
		return nil, err
	}
	return u, nil
}

// ensureServiceAccount applies sa when spec.Create is true (the default).
// When create=false, it only verifies the named ServiceAccount already exists —
// it never applies, sets ownerRefs, or otherwise mutates the object (so deleting
// the CR cannot garbage-collect a user-managed SA).
func (r *CostManagementServiceConfigReconciler) ensureServiceAccount(
	ctx context.Context,
	cfg *costv1alpha1.CostManagementServiceConfig,
	spec costv1alpha1.ServiceAccountSpec,
	sa *corev1.ServiceAccount,
) error {
	if !costv1alpha1.BoolVal(spec.Create, true) {
		existing := &corev1.ServiceAccount{}
		key := types.NamespacedName{Namespace: cfg.Namespace, Name: sa.Name}
		if err := r.Get(ctx, key, existing); err != nil {
			if errors.IsNotFound(err) {
				return fmt.Errorf("serviceaccount %s/%s not found (create=false); create it manually or set create=true", key.Namespace, key.Name)
			}
			return fmt.Errorf("get serviceaccount %s/%s: %w", key.Namespace, key.Name, err)
		}
		return nil
	}
	return r.apply(ctx, cfg, sa)
}

// applyStatefulSet applies a StatefulSet using Server-Side Apply (SSA).
// VolumeClaimTemplates are immutable; if they differ from the existing
// StatefulSet, we set DatabaseReady/Available=False and Degraded=True with
// StorageConfigChanged and skip the SSA apply, returning ErrStorageConfigChanged
// so the caller stops before later phases overwrite those conditions.
// When VCT matches, the live templates are copied onto desired so SSA never
// proposes a VCT update (API defaulting / managedFields must not 403).
func (r *CostManagementServiceConfigReconciler) applyStatefulSet(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig, desired *appsv1.StatefulSet) error {
	existing := &appsv1.StatefulSet{}
	err := r.Get(ctx, types.NamespacedName{Namespace: desired.Namespace, Name: desired.Name}, existing)
	if errors.IsNotFound(err) {
		return r.apply(ctx, cfg, desired)
	}
	if err != nil {
		return err
	}

	// Check if VolumeClaimTemplates differ (immutable field).
	if !volumeClaimTemplatesEqual(existing.Spec.VolumeClaimTemplates, desired.Spec.VolumeClaimTemplates) {
		diff := volumeClaimTemplateDiff(existing.Spec.VolumeClaimTemplates, desired.Spec.VolumeClaimTemplates)
		msg := fmt.Sprintf("immutable VolumeClaimTemplates change (%s); revert spec.database.storage.size or spec.global.storageClass to match the live volume, or delete the StatefulSet and PVC to recreate", diff)
		r.setCondition(cfg, costv1alpha1.ConditionDatabaseReady, metav1.ConditionFalse, "StorageConfigChanged", msg)
		r.setCondition(cfg, costv1alpha1.ConditionAvailable, metav1.ConditionFalse, "StorageConfigChanged", msg)
		r.setCondition(cfg, costv1alpha1.ConditionDegraded, metav1.ConditionTrue, "StorageConfigChanged", msg)
		r.setCondition(cfg, costv1alpha1.ConditionProgressing, metav1.ConditionFalse, "StorageConfigChanged", msg)
		cfg.Status.Phase = costv1alpha1.PhaseDegraded
		r.Recorder.Eventf(cfg, corev1.EventTypeWarning, "StorageConfigChanged", "%s", msg)
		return ErrStorageConfigChanged
	}

	// Stamp live VCT onto desired so SSA only updates mutable fields.
	desired.Spec.VolumeClaimTemplates = append([]corev1.PersistentVolumeClaim(nil), existing.Spec.VolumeClaimTemplates...)
	return r.apply(ctx, cfg, desired)
}

// ErrStorageConfigChanged signals that VolumeClaimTemplates differ and
// reconciliation should stop to avoid overwriting the StorageConfigChanged condition.
var ErrStorageConfigChanged = fmt.Errorf("storage config changed: VolumeClaimTemplates are immutable")

// volumeClaimTemplateDiff summarizes live vs desired VolumeClaimTemplate
// changes for status messages. Size and storageClass are the CR-driven fields.
func volumeClaimTemplateDiff(live, desired []corev1.PersistentVolumeClaim) string {
	if len(live) != len(desired) {
		return fmt.Sprintf("count %d -> %d", len(live), len(desired))
	}
	var parts []string
	for i := range live {
		name := live[i].Name
		if live[i].Name != desired[i].Name {
			parts = append(parts, fmt.Sprintf("name %q -> %q", live[i].Name, desired[i].Name))
			name = desired[i].Name
		}
		liveSize := live[i].Spec.Resources.Requests[corev1.ResourceStorage]
		desiredSize := desired[i].Spec.Resources.Requests[corev1.ResourceStorage]
		if !liveSize.Equal(desiredSize) {
			parts = append(parts, fmt.Sprintf("%s size %s -> %s", name, liveSize.String(), desiredSize.String()))
		}
		if !ptrEqual(live[i].Spec.StorageClassName, desired[i].Spec.StorageClassName) {
			parts = append(parts, fmt.Sprintf("%s storageClass %s -> %s", name, pvcStorageClass(live[i]), pvcStorageClass(desired[i])))
		}
	}
	if len(parts) == 0 {
		return "other immutable fields differ"
	}
	return strings.Join(parts, "; ")
}

func pvcStorageClass(pvc corev1.PersistentVolumeClaim) string {
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName == "" {
		return "<unset>"
	}
	return *pvc.Spec.StorageClassName
}

// volumeClaimTemplatesEqual compares two VolumeClaimTemplate slices for equality
// of the immutable fields. It normalizes defaulted values per Kubernetes API
// conventions before comparison to avoid false mismatches.
// Compared fields: Name, Labels, Annotations, StorageClassName, Resources
// (Requests & Limits), AccessModes, VolumeMode, Selector, VolumeName,
// DataSource, DataSourceRef (including Namespace), VolumeAttributesClassName.
func volumeClaimTemplatesEqual(a, b []corev1.PersistentVolumeClaim) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			return false
		}
		if !maps.Equal(a[i].Labels, b[i].Labels) {
			return false
		}
		if !maps.Equal(a[i].Annotations, b[i].Annotations) {
			return false
		}
		if !ptrEqual(a[i].Spec.StorageClassName, b[i].Spec.StorageClassName) {
			return false
		}
		if !resourceRequirementsEqual(a[i].Spec.Resources, b[i].Spec.Resources) {
			return false
		}
		if !accessModesEqual(a[i].Spec.AccessModes, b[i].Spec.AccessModes) {
			return false
		}
		if !volumeModeEqual(a[i].Spec.VolumeMode, b[i].Spec.VolumeMode) {
			return false
		}
		if !labelSelectorEqual(a[i].Spec.Selector, b[i].Spec.Selector) {
			return false
		}
		if !volumeNameEqual(a[i].Spec.VolumeName, b[i].Spec.VolumeName) {
			return false
		}
		if !dataSourceEqual(a[i].Spec.DataSource, b[i].Spec.DataSource) {
			return false
		}
		if !dataSourceRefEqual(a[i].Spec.DataSourceRef, b[i].Spec.DataSourceRef) {
			return false
		}
		if !volumeAttributesClassNameEqual(a[i].Spec.VolumeAttributesClassName, b[i].Spec.VolumeAttributesClassName) {
			return false
		}
	}
	return true
}

func resourceRequirementsEqual(a, b corev1.VolumeResourceRequirements) bool {
	// Compare both Requests and Limits, treating nil and empty as equivalent
	// to handle Kubernetes API defaulting.
	if !resourceListEqual(a.Requests, b.Requests) {
		return false
	}
	if !resourceListEqual(a.Limits, b.Limits) {
		return false
	}
	return true
}

func resourceListEqual(a, b corev1.ResourceList) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if v2, ok := b[k]; !ok || !v.Equal(v2) {
			return false
		}
	}
	return true
}

func accessModesEqual(a, b []corev1.PersistentVolumeAccessMode) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func volumeModeEqual(a, b *corev1.PersistentVolumeMode) bool {
	// PersistentVolumeClaimSpec.VolumeMode defaults to Filesystem when unset
	// (Kubernetes API defaulting). Treat nil and Filesystem as equal so live
	// vs desired comparisons do not false-mismatch after defaulting.
	if a == nil && b == nil {
		return true
	}
	if a == nil && b != nil && *b == corev1.PersistentVolumeFilesystem {
		return true
	}
	if b == nil && a != nil && *a == corev1.PersistentVolumeFilesystem {
		return true
	}
	if a != nil && b != nil {
		return *a == *b
	}
	return false
}

func labelSelectorEqual(a, b *metav1.LabelSelector) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	if len(a.MatchLabels) != len(b.MatchLabels) {
		return false
	}
	for k, v := range a.MatchLabels {
		if v2, ok := b.MatchLabels[k]; !ok || v != v2 {
			return false
		}
	}
	if len(a.MatchExpressions) != len(b.MatchExpressions) {
		return false
	}
	for i := range a.MatchExpressions {
		if a.MatchExpressions[i].Key != b.MatchExpressions[i].Key ||
			a.MatchExpressions[i].Operator != b.MatchExpressions[i].Operator {
			return false
		}
		if len(a.MatchExpressions[i].Values) != len(b.MatchExpressions[i].Values) {
			return false
		}
		for j := range a.MatchExpressions[i].Values {
			if a.MatchExpressions[i].Values[j] != b.MatchExpressions[i].Values[j] {
				return false
			}
		}
	}
	return true
}

func volumeNameEqual(a, b string) bool {
	// Empty string and nil are equivalent (Kubernetes treats unset as empty)
	return a == b
}

func dataSourceEqual(a, b *corev1.TypedLocalObjectReference) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return ptrEqual(a.APIGroup, b.APIGroup) && a.Kind == b.Kind && a.Name == b.Name
}

func dataSourceRefEqual(a, b *corev1.TypedObjectReference) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return ptrEqual(a.APIGroup, b.APIGroup) && a.Kind == b.Kind && a.Name == b.Name && ptrEqual(a.Namespace, b.Namespace)
}

func volumeAttributesClassNameEqual(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func ptrEqual(a, b *string) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// ensureSecret creates the secret only if it does not already exist.
// Existing secrets are never overwritten to preserve generated credentials.
func (r *CostManagementServiceConfigReconciler) ensureSecret(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig, secret *corev1.Secret) error {
	existing := &corev1.Secret{}
	err := r.Get(ctx, types.NamespacedName{Namespace: secret.Namespace, Name: secret.Name}, existing)
	if errors.IsNotFound(err) {
		setOwnerRef(cfg, secret)
		return r.Create(ctx, secret)
	}
	return err
}

func setOwnerRef(owner *costv1alpha1.CostManagementServiceConfig, obj client.Object) {
	if obj.GetNamespace() == "" {
		return // cluster-scoped: owner refs don't apply, use finalizer instead
	}
	isController := true
	blockDeletion := true
	ref := metav1.OwnerReference{
		APIVersion:         costv1alpha1.GroupVersion.String(),
		Kind:               "CostManagementServiceConfig",
		Name:               owner.Name,
		UID:                owner.UID,
		Controller:         &isController,
		BlockOwnerDeletion: &blockDeletion,
	}
	refs := obj.GetOwnerReferences()
	for i, r := range refs {
		if r.Kind == ref.Kind && r.Name == ref.Name {
			refs[i] = ref
			obj.SetOwnerReferences(refs)
			return
		}
	}
	obj.SetOwnerReferences(append(refs, ref))
}

// -----------------------------------------------------------------------------
// Readiness helpers
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) isDeploymentReady(ctx context.Context, ns, name string) (bool, error) {
	d := &appsv1.Deployment{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, d); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if d.Spec.Replicas == nil || *d.Spec.Replicas == 0 {
		return true, nil // 0 replicas = intentionally off
	}
	want := *d.Spec.Replicas
	// AvailableReplicas can still describe the old ReplicaSet while a new
	// generation is rolling out. Require the Deployment controller to have
	// observed the current spec and all desired replicas to be updated before
	// treating the Deployment as ready.
	if d.Status.ObservedGeneration < d.Generation {
		return false, nil
	}
	if d.Status.UpdatedReplicas < want {
		return false, nil
	}
	// Old pods still running means the rollout is not finished, and
	// AvailableReplicas may be counting them: a crash-looping new pod plus a
	// serving old pod meets both counts above (kubectl rollout status waits
	// for status.replicas == updatedReplicas for the same reason).
	if d.Status.Replicas > d.Status.UpdatedReplicas {
		return false, nil
	}
	return d.Status.AvailableReplicas >= want, nil
}

type deploymentWait struct {
	name, reason, message, component string
}

// holdingWorkerReadinessWait is true when a later phase (ROS workers, UI)
// already set Available=False for one of its Deployments or for a UI
// configuration gate. Core must not overwrite that reason or wait clock. Keep
// this reason list in sync with waitForWorkerReadiness and reconcileUI
// (docs/review-follow-ups.md #12 if Ingress/Envoy are routed through
// notReadyWait).
func holdingWorkerReadinessWait(cfg *costv1alpha1.CostManagementServiceConfig) bool {
	existing := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if existing == nil || existing.Status != metav1.ConditionFalse {
		return false
	}
	switch existing.Reason {
	case reasonWaitingForROSAPI, reasonWaitingForROSProcessor, reasonWaitingForApplicationRollout, reasonWaitingForUI,
		reasonOAuthSecretMissing, reasonOAuthSecretInvalid, reasonRouteNotAdmitted, reasonWaitingForOldPods:
		return true
	default:
		return false
	}
}

func (r *CostManagementServiceConfigReconciler) waitForDeployments(
	ctx context.Context,
	cfg *costv1alpha1.CostManagementServiceConfig,
	waits []deploymentWait,
) (Result, error) {
	for _, w := range waits {
		ready, err := r.isDeploymentReady(ctx, cfg.Namespace, w.name)
		if err != nil {
			return Result{}, err
		}
		if !ready {
			if w.reason == reasonWaitingForListener {
				draining, err := r.listenerDrainInProgress(ctx, cfg)
				if err != nil {
					return Result{}, err
				}
				if draining {
					return r.notReadyWait(cfg, reasonWaitingForOldPods, "waiting for old listener Pods to terminate", w.component), nil
				}
			}
			return r.notReadyWait(cfg, w.reason, w.message, w.component), nil
		}
	}
	// A later phase's wait (ROS workers, UI) owns Available and the
	// DeploymentNotReady it raised. Clearing it here would only have that
	// phase set it again in the same pass, resetting Degraded's
	// LastTransitionTime (and patching status) on every reconcile.
	if !heldByOtherWait(cfg, waits) {
		r.clearDeploymentNotReady(cfg)
	}
	return Result{}, nil
}

// heldByOtherWait reports whether Available is held by a later-phase wait
// that is not one of waits.
func heldByOtherWait(cfg *costv1alpha1.CostManagementServiceConfig, waits []deploymentWait) bool {
	if !holdingWorkerReadinessWait(cfg) {
		return false
	}
	reason := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable).Reason
	for _, w := range waits {
		if w.reason == reason {
			return false
		}
	}
	return true
}

// notReadyWait records Available=False for a named Deployment. After
// readinessTimeout it sets Degraded=True reason DeploymentNotReady and
// switches to stepped backoff (30s → 1m → 2m → 5m).
func (r *CostManagementServiceConfigReconciler) notReadyWait(
	cfg *costv1alpha1.CostManagementServiceConfig,
	reason, message, component string,
) Result {
	existing := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	if existing != nil && (existing.Status != metav1.ConditionFalse || existing.Reason != reason) {
		apimeta.RemoveStatusCondition(&cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	}
	r.setCondition(cfg, costv1alpha1.ConditionAvailable, metav1.ConditionFalse, reason, message)
	existing = apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionAvailable)
	// A journaled upgrade has its own deadline, including warm worker drain.
	// The ordinary readiness timer must not abort it before that budget expires.
	deadline := readinessTimeout
	if reason == reasonWaitingForOldPods {
		deadline = oldPodTerminationTimeout
	}
	if existing != nil && cfg.Status.Upgrade.Operation == nil && time.Since(existing.LastTransitionTime.Time) >= deadline {
		r.setCondition(cfg, costv1alpha1.ConditionDegraded, metav1.ConditionTrue, reasonDeploymentNotReady,
			fmt.Sprintf("%s is not ready", component))
		cfg.Status.Phase = costv1alpha1.PhaseDegraded
		return Result{RequeueAfter: readinessBackoff(existing.LastTransitionTime.Time)}
	}
	r.clearDeploymentNotReady(cfg)
	return Result{RequeueAfter: requeueSlow}
}

// clearDeploymentNotReady flips Degraded=False only when the reason is
// DeploymentNotReady. ReconcileError and migration Degraded stay put.
func (r *CostManagementServiceConfigReconciler) clearDeploymentNotReady(cfg *costv1alpha1.CostManagementServiceConfig) {
	existing := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionDegraded)
	if existing == nil || existing.Status != metav1.ConditionTrue || existing.Reason != reasonDeploymentNotReady {
		return
	}
	r.setCondition(cfg, costv1alpha1.ConditionDegraded, metav1.ConditionFalse, reasonDeploymentReady, "")
	if cfg.Status.Phase == costv1alpha1.PhaseDegraded {
		cfg.Status.Phase = costv1alpha1.PhaseProgressing
	}
}

func readinessBackoff(since time.Time) time.Duration {
	waited := time.Since(since) - readinessTimeout
	switch {
	case waited < 30*time.Second:
		return 30 * time.Second
	case waited < time.Minute:
		return time.Minute
	case waited < 3*time.Minute:
		return 2 * time.Minute
	default:
		return 5 * time.Minute
	}
}

func (r *CostManagementServiceConfigReconciler) isStatefulSetReady(ctx context.Context, ns, name string) (bool, error) {
	ss := &appsv1.StatefulSet{}
	if err := r.Get(ctx, types.NamespacedName{Namespace: ns, Name: name}, ss); err != nil {
		if errors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	if ss.Spec.Replicas == nil || *ss.Spec.Replicas == 0 {
		return true, nil
	}
	want := *ss.Spec.Replicas
	// ObservedGeneration lags metadata.generation until the controller has
	// seen the SSA-applied spec. ReadyReplicas alone can still be the old
	// revision's pods.
	if ss.Status.ObservedGeneration < ss.Generation {
		return false, nil
	}
	if ss.Status.ReadyReplicas < want {
		return false, nil
	}
	if ss.Status.UpdateRevision != "" && ss.Status.CurrentRevision != ss.Status.UpdateRevision {
		return false, nil
	}
	// UpdatedReplicas is 0 on first create until an update revision exists;
	// once the controller reports any updated pods, all replicas must match.
	if ss.Status.UpdatedReplicas > 0 && ss.Status.UpdatedReplicas < want {
		return false, nil
	}
	return true, nil
}

func isJobComplete(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobComplete && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

func isJobFailed(j *batchv1.Job) bool {
	for _, c := range j.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// -----------------------------------------------------------------------------
// Status helpers
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) patchStatus(ctx context.Context, original, updated *costv1alpha1.CostManagementServiceConfig) error {
	return r.Status().Patch(ctx, updated, client.MergeFrom(original))
}

func (r *CostManagementServiceConfigReconciler) setCondition(cfg *costv1alpha1.CostManagementServiceConfig, condType string, status metav1.ConditionStatus, reason, message string) {
	apimeta.SetStatusCondition(&cfg.Status.Conditions, metav1.Condition{
		Type:               condType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: cfg.Generation,
	})
	opmetrics.SetCondition(cfg.Namespace, cfg.Name, condType, status)
}

// syncConditionMetrics mirrors all CMSC conditions into Prometheus gauges
// (COST-8108). Safe to call after phases so applyPhaseError paths are included.
func (r *CostManagementServiceConfigReconciler) syncConditionMetrics(cfg *costv1alpha1.CostManagementServiceConfig) {
	for _, c := range cfg.Status.Conditions {
		opmetrics.SetCondition(cfg.Namespace, cfg.Name, c.Type, c.Status)
	}
}

// syncManagedPodRestarts publishes restart counts for instance-labeled pods so
// CostManagementPodRestarting can evaluate under UWM without kube-state metrics.
// After a successful list, existing series for this CMSC are cleared so deleted
// or replaced pods cannot leave stale gauges that keep the alert firing.
func (r *CostManagementServiceConfigReconciler) syncManagedPodRestarts(ctx context.Context, cfg *costv1alpha1.CostManagementServiceConfig) error {
	var pods corev1.PodList
	if err := r.List(ctx, &pods, client.InNamespace(cfg.Namespace), client.MatchingLabels{
		"app.kubernetes.io/instance":   cfg.Name,
		"app.kubernetes.io/managed-by": "koku-service-operator",
	}); err != nil {
		return err
	}
	opmetrics.ClearManagedPodRestarts(cfg.Namespace, cfg.Name)
	for i := range pods.Items {
		p := &pods.Items[i]
		for _, cs := range p.Status.ContainerStatuses {
			opmetrics.ManagedPodRestarts.WithLabelValues(cfg.Namespace, cfg.Name, p.Name, cs.Name).Set(float64(cs.RestartCount))
		}
	}
	return nil
}

// emitPhaseChanged emits PhaseChanged when the reconcile settles on a phase
// different from the phase observed at the start of the pass.
func (r *CostManagementServiceConfigReconciler) emitPhaseChanged(cfg *costv1alpha1.CostManagementServiceConfig, from, to costv1alpha1.Phase) {
	if r.Recorder == nil || from == to || to == "" {
		return
	}
	fromLabel := string(from)
	if fromLabel == "" {
		fromLabel = "None"
	}
	r.Recorder.Eventf(cfg, corev1.EventTypeNormal, "PhaseChanged",
		"Phase changed from %s to %s", fromLabel, to)
}

// emitDependencyFailed emits DependencyFailed when a blocking dependency
// condition transitions to False (operator validation signal, not BYOI scrape).
func (r *CostManagementServiceConfigReconciler) emitDependencyFailed(cfg *costv1alpha1.CostManagementServiceConfig, condType, message string) {
	if r.Recorder == nil {
		return
	}
	if apimeta.IsStatusConditionFalse(cfg.Status.Conditions, condType) {
		return // already False — avoid spam on requeue
	}
	r.Recorder.Eventf(cfg, corev1.EventTypeWarning, "DependencyFailed",
		"%s: %s", condType, message)
}

// -----------------------------------------------------------------------------
// Controller registration
// -----------------------------------------------------------------------------

func (r *CostManagementServiceConfigReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&costv1alpha1.CostManagementServiceConfig{}).
		Owns(&appsv1.Deployment{}).
		Owns(&appsv1.StatefulSet{}).
		Owns(&batchv1.Job{}).
		Owns(&batchv1.CronJob{}).
		Owns(&corev1.Service{}).
		Owns(&corev1.ConfigMap{}).
		// Secret is intentionally NOT Owns()'d: a cluster-wide Secret informer
		// would require list;watch on Secrets in every namespace. ensureSecret
		// already never overwrites existing Secrets, so the only capability lost
		// is immediate recreation of a *deleted* operator Secret — recovered on
		// the next CMSC reconcile or the manager SyncPeriod (see cmd/main.go).
		// Secret reads go direct via the API server (cache DisableFor Secret).
		Owns(&corev1.PersistentVolumeClaim{}).
		Owns(&corev1.ServiceAccount{}).
		Owns(&networkingv1.NetworkPolicy{}).
		Complete(r)
}

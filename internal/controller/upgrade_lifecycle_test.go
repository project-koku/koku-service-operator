package controller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	cost "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/release"
	"github.com/project-koku/koku-service-operator/internal/resources"
)

func upgradeFixture(t *testing.T) (*CostManagementServiceConfigReconciler, *cost.CostManagementServiceConfig, client.Client) {
	t.Helper()
	r, cfg, _ := newMigrationTestReconciler(t)
	// Upgrade-state tests model reachable external infrastructure. Dependency
	// probe failure behavior is covered independently in validation tests.
	r.dependencyProbe = func(string, time.Duration) error { return nil }
	cfg.Spec.Database.Host = "postgresql.example.test"
	cfg.Spec.Database.SecretName = testDBSecret
	cfg.Spec.Cache.Host = "valkey.example.test"
	cfg.Spec.Upgrade.ImagePolicy = "FollowOperator"
	bundle := mustCurrentReleaseBundle()
	if err := bundle.Resolve(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Status.Upgrade.Installed = applicationRevision(cfg, bundle)
	databaseSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: testDBSecret, Namespace: cfg.Namespace},
		Data:       costOnlyDBSecretData(),
	}
	c := fake.NewClientBuilder().WithScheme(r.Scheme).WithObjects(databaseSecret).WithStatusSubresource(cfg, &batchv1.Job{}, &appsv1.Deployment{}).WithInterceptorFuncs(ssaCreateOrUpdate()).Build()
	r.Client = c
	r.APIReader = c
	r.Recorder = record.NewFakeRecorder(100)
	return r, cfg, c
}

func mustCurrentReleaseBundle() release.Bundle {
	bundle, err := release.Current()
	if err != nil {
		panic(err)
	}
	return bundle
}

func attachUpgrade(cfg *cost.CostManagementServiceConfig, stage string, mutating bool) {
	target := cfg.DeepCopy()
	target.Spec.CostManagement.API.Image.Tag = "v2"
	cfg.Status.Upgrade.Operation = &cost.UpgradeOperation{ID: "operation-1", TargetGeneration: 2, Source: cfg.Status.Upgrade.Installed.DeepCopy(), Target: *applicationRevision(target, mustCurrentReleaseBundle()), Stage: stage, SchemaMutationPossible: mutating, StartedAt: metav1.Now(), StageStartedAt: metav1.Now()}
}

func TestPreserveProgressingTransitionKeepsRealChanges(t *testing.T) {
	for _, tc := range []struct {
		name, reason string
		status       metav1.ConditionStatus
	}{
		{name: "reason changed", reason: "RecoveryRequired", status: metav1.ConditionFalse},
		{name: "status changed", reason: "UpgradeMaintenance", status: metav1.ConditionTrue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			prior := metav1.NewTime(time.Now().Add(-time.Hour))
			current := metav1.Now()
			cfg := &cost.CostManagementServiceConfig{Status: cost.CostManagementServiceConfigStatus{Conditions: []metav1.Condition{{Type: cost.ConditionProgressing, Status: metav1.ConditionFalse, Reason: "UpgradeMaintenance", LastTransitionTime: prior}}}}
			restore := preserveProgressingTransition(cfg)
			condition := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionProgressing)
			condition.Status, condition.Reason, condition.LastTransitionTime = tc.status, tc.reason, current
			restore()
			if !condition.LastTransitionTime.Equal(&current) {
				t.Fatal("a real Progressing transition lost its timestamp")
			}
		})
	}
}

func TestUpgradePlanPersistsBeforeMutation(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	cfg.Spec.CostManagement.API.Image.Tag = "v2"
	// Discovery is resolved by the standard fake-client fixture.
	cfg.Spec.Global.ClusterDomain = "apps.example.com"
	result, err := r.reconcile(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if result.RequeueAfter == 0 || cfg.Status.Upgrade.Operation == nil {
		t.Fatal("upgrade did not checkpoint its plan")
	}
	if countJobs(c, cfg.Namespace) != 0 {
		t.Fatal("migration created before plan status persisted")
	}
	if cfg.Spec.CostManagement.API.Image.Tag != "v2" {
		t.Fatal("requested image pin changed")
	}
	// The persisted raw plan must survive a JSON round-trip and ignore target edits.
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	restored := &cost.CostManagementServiceConfig{}
	if err := json.Unmarshal(data, restored); err != nil {
		t.Fatal(err)
	}
	restored.Spec.CostManagement.API.Image.Tag = "v3"
	if _, err := r.reconcile(context.Background(), restored); err != nil {
		t.Fatal(err)
	}
	var frozen cost.CostManagementServiceConfigSpec
	if err := json.Unmarshal(restored.Status.Upgrade.Operation.Target.Spec.Raw, &frozen); err != nil {
		t.Fatal(err)
	}
	if frozen.CostManagement.API.Image.Tag != "v2" {
		t.Fatal("mid-flight edit replaced frozen target")
	}
	if restored.Status.Upgrade.Operation.Stage != "Migrating" {
		t.Fatalf("unexpected stage %s", restored.Status.Upgrade.Operation.Stage)
	}
}
func TestMigrationFailureRetainsTargetImagesWithWritersStopped(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	cfg.Spec.CostManagement.API.Image.Tag = "v2"
	attachUpgrade(cfg, "RollingBack", true)
	for _, d := range resources.ApplicationDeployments(cfg) {
		setOwnerRef(cfg, d)
		if err := c.Create(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	// Use the existing SSA fake for actual source-image restoration.
	r.Client = fakeClientWithApplySupport(r.Scheme)
	r.APIReader = r.Client
	var target cost.CostManagementServiceConfigSpec
	if err := json.Unmarshal(cfg.Status.Upgrade.Operation.Target.Spec.Raw, &target); err != nil {
		t.Fatal(err)
	}
	requested := cfg.Spec
	cfg.Spec = target
	for _, d := range resources.ApplicationDeployments(cfg) {
		setOwnerRef(cfg, d)
		if err := r.Create(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	cfg.Spec = requested
	for range 3 {
		if _, err := r.rollbackUpgrade(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Status.Upgrade.Operation.Stage == cost.UpgradeStageRecoveryRequired {
			break
		}
	}
	if cfg.Status.Upgrade.Operation.Stage != "RecoveryRequired" {
		t.Fatal("unknown schema incorrectly resumed previous release")
	}
	cfg.Spec = target
	for _, want := range resources.ApplicationDeployments(cfg) {
		live := &appsv1.Deployment{}
		if err := r.Get(context.Background(), client.ObjectKeyFromObject(want), live); err != nil {
			t.Fatal(err)
		}
		if *live.Spec.Replicas != 0 || live.Spec.Template.Spec.Containers[0].Image != want.Spec.Template.Spec.Containers[0].Image {
			t.Errorf("%s did not retain the failed target image at zero replicas", want.Name)
		}
	}
	cfg.Spec = requested
	if cfg.Spec.CostManagement.API.Image.Tag != "v2" {
		t.Fatal("recovery hold changed the user's requested target image pin")
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionRecoveryRequired) {
		t.Fatal("recovery condition missing")
	}
}
func TestUpgradeQuiescenceWaitsForPods(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	d := resources.KokuAPIDeployment(cfg)
	setOwnerRef(cfg, d)
	for _, obj := range []client.Object{
		d,
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: "old-writer", Namespace: cfg.Namespace,
			Labels: resources.Labels(cfg, "cost-management-api"),
		}, Status: corev1.PodStatus{Phase: corev1.PodRunning}},
	} {
		if err := c.Create(context.Background(), obj); err != nil {
			t.Fatal(err)
		}
	}
	quiet, err := r.quiesceApplications(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if quiet {
		t.Fatal("running source writer was ignored")
	}
	live := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(d), live); err != nil {
		t.Fatal(err)
	}
	if *live.Spec.Replicas != 0 {
		t.Fatal("application was not drained")
	}
}

func TestUpgradeRecoveryRequiresBoundRequest(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	attachUpgrade(cfg, "RecoveryRequired", true)
	cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: "operation-1", RequestID: "repair-1", Action: "Retry"}
	cfg.Spec.CostManagement.API.Image.Tag = "forward-fix"
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	op := cfg.Status.Upgrade.Operation
	if op.Stage != "Recovering" || op.RecoveryRequestID != "repair-1" || op.RecoveryAction != cost.RecoveryRetry || !op.SchemaMutationPossible {
		t.Fatal("explicit retry did not preserve recovery checkpoint")
	}
	if op.Target.Images["koku"] != "quay.io/test/koku:forward-fix" {
		t.Fatal("forward recovery target was not frozen")
	}
}

func TestImageOnlyRecoveryRetrySkipsQuiesceAndMigration(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	attachUpgrade(cfg, cost.UpgradeStageRecoveryRequired, false)
	op := cfg.Status.Upgrade.Operation
	cfg.Spec.UI.App.Image.Tag = "ui-retry"
	for _, job := range migrationJobs(cfg) {
		if err := c.Create(t.Context(), job); err != nil {
			t.Fatal(err)
		}
		markJobComplete(t, c, cfg.Namespace, job.Name)
	}
	cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: op.ID, RequestID: "ui-retry", Action: cost.RecoveryRetry}
	handled, err := r.acceptUpgradeRecovery(t.Context(), cfg, cfg, mustCurrentReleaseBundle(), nil)
	if err != nil || !handled {
		t.Fatalf("recovery request: handled=%v err=%v", handled, err)
	}
	if op.Stage != cost.UpgradeStageRollingOut || !op.RecoveryImageOnly || op.SchemaMutationPossible {
		t.Fatalf("image-only recovery should proceed directly to rollout: stage=%s schema-risk=%v", op.Stage, op.SchemaMutationPossible)
	}
	if countJobs(c, cfg.Namespace) != len(migrationJobs(cfg)) {
		t.Fatal("image-only recovery changed migration receipts")
	}
}

func TestRecoveryToSourceChecksFailedReceipt(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	attachUpgrade(cfg, cost.UpgradeStageRolledBack, false)
	op := cfg.Status.Upgrade.Operation
	cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: op.ID, RequestID: "accept-source", Action: cost.RecoveryRetry}
	job := resources.MigrationJob(cfg, cfg.Spec.CostManagement.API.Image.Tag)
	if err := c.Create(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	markJobFailed(t, c, cfg.Namespace, job.Name)
	if _, err := r.acceptUpgradeRecovery(t.Context(), cfg, cfg, mustCurrentReleaseBundle(), nil); err != nil {
		t.Fatal(err)
	}
	if op.Stage != cost.UpgradeStageRecovering {
		t.Fatal("retry must clear the retained failed receipt before claiming the source target complete")
	}
}

func TestRecoveryClassificationIsReplacedOnAcceptance(t *testing.T) {
	for _, next := range []string{"backend Retry", "receipt refresh", cost.RecoveryResumePrevious} {
		t.Run(next, func(t *testing.T) {
			r, cfg, c := upgradeFixture(t)
			attachUpgrade(cfg, cost.UpgradeStageRolledBack, false)
			op := cfg.Status.Upgrade.Operation
			for _, job := range migrationJobs(cfg) {
				if err := c.Create(t.Context(), job); err != nil {
					t.Fatal(err)
				}
				markJobComplete(t, c, cfg.Namespace, job.Name)
			}
			cfg.Spec.UI.App.Image.Tag = "ui-retry"
			cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: op.ID, RequestID: "image-only", Action: cost.RecoveryRetry}
			if _, err := r.acceptUpgradeRecovery(t.Context(), cfg, cfg, mustCurrentReleaseBundle(), nil); err != nil {
				t.Fatal(err)
			}
			if !op.RecoveryImageOnly {
				t.Fatal("initial image-only classification missing")
			}
			// A subsequent failed rollout accepts a different recovery request.
			op.Stage = cost.UpgradeStageRolledBack
			cfg.Spec.Upgrade.Recovery.RequestID = "next-request"
			switch next {
			case "backend Retry":
				cfg.Spec.CostManagement.API.Image.Tag = "backend-retry"
			case "receipt refresh":
				markJobFailed(t, c, cfg.Namespace, resources.NameKokuMigration(cfg))
			case cost.RecoveryResumePrevious:
				cfg.Spec.Upgrade.Recovery.Action = cost.RecoveryResumePrevious
			}
			handled, err := r.acceptUpgradeRecovery(t.Context(), cfg, cfg, mustCurrentReleaseBundle(), nil)
			if err != nil || !handled || op.RecoveryImageOnly {
				t.Fatalf("accepted recovery retained stale image-only exemption: handled=%v err=%v operation=%+v", handled, err, op)
			}
		})
	}
}

func TestRollbackDeadlineRequiresExplicitRecovery(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	cfg.Spec.CostManagement.API.Image.Tag = "v2"
	attachUpgrade(cfg, cost.UpgradeStageRollingBack, true)
	cfg.Status.Upgrade.Operation.StageStartedAt = metav1.NewTime(time.Now().Add(-3 * time.Hour))
	for _, d := range resources.ApplicationDeployments(cfg) {
		setOwnerRef(cfg, d)
		d.Spec.Replicas = new(int32(1))
		if err := c.Create(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageRecoveryRequired ||
		!apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionRecoveryRequired) {
		t.Fatal("an expired rollback must stop retrying automatically and expose RecoveryRequired")
	}
	for _, desired := range resources.ApplicationDeployments(cfg) {
		live := &appsv1.Deployment{}
		if err := c.Get(context.Background(), client.ObjectKeyFromObject(desired), live); err != nil {
			t.Fatal(err)
		}
		if live.Spec.Replicas == nil || *live.Spec.Replicas != 0 {
			t.Errorf("expired rollback did not hold %s at zero replicas", desired.Name)
		}
	}
}

func TestRecoveryRequiredWithoutSchemaRiskWaitsForNewRequest(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	attachUpgrade(cfg, cost.UpgradeStageRecoveryRequired, false)
	var sourceReconciled bool
	r.phasesOverride = func(_ context.Context, _ *cost.CostManagementServiceConfig) []PhaseFn {
		sourceReconciled = true
		return []PhaseFn{func() (Result, error) { return Result{}, nil }}
	}
	if _, err := r.rollbackUpgrade(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if sourceReconciled || cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageRecoveryRequired {
		t.Fatal("RecoveryRequired resumed the source without a new explicit request")
	}
}

func TestRollbackDeadlineIncludesSourceReconcileErrors(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	attachUpgrade(cfg, cost.UpgradeStageResumingPrevious, false)
	cfg.Status.Upgrade.Operation.StageStartedAt = metav1.NewTime(time.Now().Add(-3 * time.Hour))
	r.phasesOverride = func(context.Context, *cost.CostManagementServiceConfig) []PhaseFn {
		return []PhaseFn{func() (Result, error) { return Result{}, errors.New("source apply rejected") }}
	}
	if _, err := r.rollbackUpgrade(t.Context(), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageRecoveryRequired {
		t.Fatal("persistent source reconcile errors bypassed the rollback deadline")
	}
}

func TestInstalledBaselineUsesAvailabilityCondition(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	cfg.Status.Upgrade.Installed = nil
	cfg.Status.Phase = ""
	r.setCondition(cfg, cost.ConditionAvailable, metav1.ConditionTrue, "AllComponentsReady", "")
	if _, err := r.reconcileInitial(context.Background(), cfg, mustCurrentReleaseBundle()); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Installed == nil {
		t.Fatal("a previously available installation should establish its upgrade baseline independent of Phase")
	}
}

func TestUpgradeConfigErrorPreservesServingAvailability(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	r.setCondition(cfg, cost.ConditionAvailable, metav1.ConditionTrue, "AllComponentsReady", "")
	if _, err := r.upgradeConfigError(cfg, errors.New("rejected target")); err == nil {
		t.Fatal("expected configuration error")
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionAvailable) ||
		!apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionDegraded) {
		t.Fatal("rejected target should preserve installed availability while reporting Degraded")
	}
}

func TestRejectedTargetStillReconcilesInstalledRevision(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	installed := cfg.Status.Upgrade.Installed
	var reconciledImage string
	r.phasesOverride = func(_ context.Context, effective *cost.CostManagementServiceConfig) []PhaseFn {
		reconciledImage, _ = resources.ImageRef(effective.Spec.CostManagement.API.Image)
		return []PhaseFn{func() (Result, error) { return Result{}, nil }}
	}
	cfg.Spec.CostManagement.API.Image.Tag = "invalid-target"
	if _, err := r.rejectUpgradeTarget(context.Background(), cfg, errors.New("rejected target")); err == nil {
		t.Fatal("expected rejected target error")
	}
	if reconciledImage != installed.Images["koku"] {
		t.Fatalf("reconciled image %q, want installed image %q", reconciledImage, installed.Images["koku"])
	}
	if cfg.Spec.CostManagement.API.Image.Tag != "invalid-target" {
		t.Fatal("rejected target was not preserved in the CMSC")
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionAvailable) ||
		!apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionDegraded) {
		t.Fatal("the installed revision should stay Available while the requested target is reported Degraded")
	}
}

func TestUpgradeFailureEventIsDeduplicatedByCondition(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	attachUpgrade(cfg, cost.UpgradeStageMigrating, true)
	message := "migration failed"
	r.failUpgrade(cfg, message)
	r.failUpgrade(cfg, message)
	events := drainEvents(r)
	if got := countEvents(events, "UpgradeFailed"); got != 1 {
		t.Fatalf("duplicate reconciliation emitted %d UpgradeFailed events, want one", got)
	}
}

func TestUpgradeRecoveryRejectsUnboundOrConsumedRequests(t *testing.T) {
	for name, request := range map[string]*cost.UpgradeRecoveryRequest{
		"absent":           nil,
		"wrong operation":  {OperationID: "other-operation", RequestID: "new", Action: cost.RecoveryRetry},
		"empty request ID": {OperationID: "operation-1", Action: cost.RecoveryRetry},
		"consumed request": {OperationID: "operation-1", RequestID: "used", Action: cost.RecoveryRetry},
	} {
		t.Run(name, func(t *testing.T) {
			r, cfg, _ := upgradeFixture(t)
			attachUpgrade(cfg, cost.UpgradeStageRecoveryRequired, true)
			op := cfg.Status.Upgrade.Operation
			op.RecoveryRequestID = "used"
			targetID := op.Target.ID
			cfg.Spec.Upgrade.Recovery = request
			cfg.Spec.CostManagement.API.Image.Tag = "unaccepted-target"
			handled, err := r.acceptUpgradeRecovery(t.Context(), cfg, cfg, mustCurrentReleaseBundle(), nil)
			if err != nil || handled || op.Stage != cost.UpgradeStageRecoveryRequired || op.Target.ID != targetID {
				t.Fatal("unbound/consumed recovery request changed the operation")
			}
		})
	}
}

func TestUpgradeTimeoutRollsBackWithoutKillingMigration(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	attachUpgrade(cfg, "Migrating", true)
	cfg.Status.Upgrade.Operation.StartedAt = metav1.NewTime(time.Now().Add(-24 * time.Hour))
	job := resources.MigrationJob(cfg, "v1")
	if err := c.Create(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Operation.Stage != "RollingBack" || !jobExists(c, cfg.Namespace, job.Name) {
		t.Fatal("timeout must hold and retain active migration")
	}
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Operation.Stage != "RollingBack" {
		t.Fatal("rollback overlapped an active migration")
	}
}

func TestUpgradeReadinessAllowsWarmShutdownBudget(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	attachUpgrade(cfg, cost.UpgradeStageRollingOut, false)
	cfg.Status.Conditions = []metav1.Condition{{
		Type: cost.ConditionAvailable, Status: metav1.ConditionFalse,
		Reason:             reasonWaitingForApplicationRollout,
		LastTransitionTime: metav1.NewTime(time.Now().Add(-2 * readinessTimeout)),
	}}
	result := r.notReadyWait(cfg, reasonWaitingForApplicationRollout, "worker is draining", "worker")
	if result.IsZero() || cfg.Status.Phase == cost.PhaseDegraded {
		t.Fatal("ordinary readiness timeout interrupted the upgrade shutdown budget")
	}
}
func TestBeatReplacementWaitsForTermination(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	c := fakeClientWithApplySupport(r.Scheme)
	r.Client = c
	r.APIReader = c
	desired := resources.CeleryBeatDeployment(cfg)
	setOwnerRef(cfg, desired)
	if err := r.applyBeat(context.Background(), desired); err != nil {
		t.Fatal(err)
	}
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "old-beat", Namespace: cfg.Namespace, Labels: desired.Spec.Selector.MatchLabels}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	if err := c.Create(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	changed := desired.DeepCopy()
	changed.Spec.Template.Spec.Containers[0].Image = "quay.io/koku:v2"
	for range 2 {
		if err := r.applyBeat(context.Background(), changed); err != nil {
			t.Fatal(err)
		}
	}
	live := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(desired), live); err != nil {
		t.Fatal(err)
	}
	if *live.Spec.Replicas != 0 || live.Spec.Template.Spec.Containers[0].Image == changed.Spec.Template.Spec.Containers[0].Image {
		t.Fatal("replacement Beat overlapped its predecessor")
	}
	if err := c.Delete(context.Background(), pod); err != nil {
		t.Fatal(err)
	}
	if err := r.applyBeat(context.Background(), changed); err != nil {
		t.Fatal(err)
	}
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(desired), live); err != nil {
		t.Fatal(err)
	}
	if *live.Spec.Replicas != 1 || live.Spec.Template.Spec.Containers[0].Image != changed.Spec.Template.Spec.Containers[0].Image {
		t.Fatal("Beat replacement did not start after termination")
	}
}

func TestUpgradeFollowsOperatorWithoutChangingGeneration(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	for _, image := range release.ImageFields(cfg) {
		*image = cost.ImageSpec{}
	}
	cfg.Spec.CostManagement.Masu.Image = cost.ImageSpec{}
	bundle := mustCurrentReleaseBundle()
	bundle["koku"] = "quay.io/example/koku:previous"
	if err := bundle.Resolve(cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Status.Upgrade.Installed = applicationRevision(cfg, bundle)
	// Simulate the persisted release ID independently of the synthetic images.
	cfg.Status.Upgrade.Installed.ReleaseID = "55060af490e0be3ecac5778029746883d17314c665dc86e5127d2a4144eb4602"
	for _, job := range migrationJobs(cfg) {
		if err := c.Create(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		markJobComplete(t, c, cfg.Namespace, job.Name)
	}
	cfg.Spec.Global.ClusterDomain = "apps.example.com"
	for _, image := range release.ImageFields(cfg) {
		*image = cost.ImageSpec{}
	}
	next := mustCurrentReleaseBundle()
	r.ReleaseImages = next
	generation := cfg.Generation
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	op := cfg.Status.Upgrade.Operation
	if op == nil || op.Target.Images["koku"] != next["koku"] || op.Source.Images["koku"] == next["koku"] {
		t.Fatal("operator replacement did not plan an operand image change")
	}
	if cfg.Generation != generation || cfg.Spec.CostManagement.API.Image.Repository != "" {
		t.Fatal("operator replacement mutated the requested spec/generation")
	}
}

// lifecyclePlatform simulates the platform controllers, not the operator's
// upgrade decisions: it acknowledges current replica specs and Job results.
func lifecyclePlatform(t *testing.T) (*CostManagementServiceConfigReconciler, *cost.CostManagementServiceConfig, client.Client) {
	t.Helper()
	return lifecyclePlatformWithClient(t, fakeClientPreservingStatus)
}

// lifecyclePlatformWithClient is lifecyclePlatform with a caller-chosen fake
// client, for tests that drive the real Reconcile (the CMSC stored in the client).
func lifecyclePlatformWithClient(t *testing.T, newClient func(*runtime.Scheme, ...client.Object) client.Client) (*CostManagementServiceConfigReconciler, *cost.CostManagementServiceConfig, client.Client) {
	t.Helper()
	r, cfg, _ := upgradeFixture(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"keys":[{"kty":"RSA","kid":"test"}]}`))
	}))
	t.Cleanup(server.Close)
	cfg.Spec.Auth.Keycloak.URL = server.URL
	cfg.Spec.Global.ClusterDomain = "apps.example.com"
	cfg.Spec.Monitoring.Enabled = new(false)
	// Keep repeated reconciles independent of DNS failures and SDK retry backoff.
	storage := httptest.NewServer(fakeS3Buckets(http.StatusForbidden, map[string]int{"/test-bucket": http.StatusOK}))
	t.Cleanup(storage.Close)
	cfg.Spec.ObjectStorage = objectStorageForServer(t, storage, "test-s3")
	cfg.Spec.ObjectStorage.Buckets.Koku = "test-bucket"
	cfg.Status.Upgrade = cost.UpgradeStatus{}
	c := newClient(r.Scheme)
	r.Client = c
	r.APIReader = c
	for _, secret := range []*corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Name: resources.NameUIOAuthClientSecret(cfg), Namespace: cfg.Namespace}, Data: map[string][]byte{"client-id": []byte("id"), "client-secret": []byte("secret")}},
		{ObjectMeta: metav1.ObjectMeta{Name: testDBSecret, Namespace: cfg.Namespace}, Data: costOnlyDBSecretData()},
		{ObjectMeta: metav1.ObjectMeta{Name: "test-s3", Namespace: cfg.Namespace}, Data: map[string][]byte{"access-key": []byte("key"), "secret-key": []byte("secret")}},
	} {
		if err := c.Create(context.Background(), secret); err != nil {
			t.Fatal(err)
		}
	}
	return r, cfg, c
}
func TestLifecyclePlatformStorageReady(t *testing.T) {
	r, cfg, _ := lifecyclePlatform(t)
	r.validateObjectStorage(t.Context(), cfg)
	condition := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionStorageReady)
	if condition == nil || condition.Status != metav1.ConditionTrue || condition.Reason != storageReasonBucketsAccessible {
		t.Fatalf("lifecycle fixture must provide accessible storage without transport retries: %+v", condition)
	}
}

func driveLifecycle(t *testing.T, r *CostManagementServiceConfigReconciler, cfg *cost.CostManagementServiceConfig, c client.Client, failImage string, done func() bool) {
	t.Helper()
	for pass := range 60 {
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		deps := &appsv1.DeploymentList{}
		if err := c.List(context.Background(), deps, client.InNamespace(cfg.Namespace)); err != nil {
			t.Fatal(err)
		}
		for _, d := range deps.Items {
			markDeploymentReady(t, c, cfg.Namespace, d.Name)
		}
		jobs := &batchv1.JobList{}
		if err := c.List(context.Background(), jobs, client.InNamespace(cfg.Namespace)); err != nil {
			t.Fatal(err)
		}
		for _, j := range jobs.Items {
			if isJobComplete(&j) || isJobFailed(&j) {
				continue
			}
			if failImage != "" && strings.Contains(j.Spec.Template.Spec.Containers[0].Image, failImage) {
				markJobFailed(t, c, cfg.Namespace, j.Name)
			} else {
				markJobComplete(t, c, cfg.Namespace, j.Name)
			}
		}
		for _, name := range []string{resources.NameAPIRoute(cfg), resources.NameUI(cfg)} {
			route, err := r.getRoute(context.Background(), cfg.Namespace, name)
			if err == nil {
				markRouteAdmitted(t, c, cfg.Namespace, route.GetName())
			}
		}
		// Simulate controller restart by round-tripping the whole CMSC and
		// rebuilding the reconciler; no operation state can rely on process memory.
		data, err := json.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, cfg); err != nil {
			t.Fatal(err)
		}
		*r = CostManagementServiceConfigReconciler{Client: r.Client, APIReader: r.APIReader, Scheme: r.Scheme, Recorder: r.Recorder, ReleaseImages: r.ReleaseImages, dependencyProbe: r.dependencyProbe}
		if done() {
			return
		}
	}
	t.Fatalf("lifecycle did not reach expected state: phase=%s upgrade=%+v conditions=%+v", cfg.Status.Phase, cfg.Status.Upgrade.Operation, cfg.Status.Conditions)
}
func TestUpgradeLifecycleSuccessAndForwardRecovery(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil })
	initial := cfg.Status.Upgrade.Installed.ID
	cfg.Spec.CostManagement.API.Image.Tag = "v2"
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil && cfg.Status.Upgrade.Installed.ID != initial
	})
	if cfg.Status.Upgrade.Installed.Images["koku"] != "quay.io/test/koku:v2" {
		t.Fatal("target was not recorded as installed")
	}
	drainEvents(r)
	cfg.Spec.CostManagement.API.Image.Tag = "v3"
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, ":v3", func() bool {
		return cfg.Status.Upgrade.Operation != nil && cfg.Status.Upgrade.Operation.Stage == "RecoveryRequired"
	})
	op := cfg.Status.Upgrade.Operation
	if !op.SchemaMutationPossible || !jobExists(c, cfg.Namespace, resources.NameKokuMigration(cfg)) {
		t.Fatal("failure evidence was lost")
	}
	failed := getMigrationJob(t, c, cfg.Namespace, resources.NameKokuMigration(cfg))
	identity := fmt.Sprintf("%s (UID %s)", failed.Name, failed.UID)
	condition := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionUpgradeFailed)
	if condition == nil || condition.Status != metav1.ConditionTrue || !strings.Contains(condition.Message, identity) {
		t.Fatalf("UpgradeFailed must name the failed migration %s: %+v", identity, condition)
	}
	if got := countEvents(drainEvents(r), "UpgradeFailed"); got != 1 {
		t.Fatalf("want one UpgradeFailed Event for the failed migration, got %d", got)
	}
	cfg.Spec.CostManagement.API.Image.Tag = "v4"
	cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: op.ID, RequestID: "forward-repair", Action: "Retry"}
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil })
	if cfg.Status.Upgrade.Installed.Images["koku"] != "quay.io/test/koku:v4" || !apimeta.IsStatusConditionFalse(cfg.Status.Conditions, cost.ConditionRecoveryRequired) {
		t.Fatal("forward repair did not restore target readiness")
	}
}
func TestUpgradeAutomaticallyResumesSourceBeforeSchemaMutation(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Upgrade.Installed != nil })
	oldUI := cfg.Status.Upgrade.Installed.Images["ui"]
	cfg.Spec.UI.App.Image.Tag = "bad-ui"
	cfg.Generation++
	r.Client = interceptor.NewClient(c.(client.WithWatch), interceptor.Funcs{Patch: func(ctx context.Context, inner client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
		if d, ok := obj.(*appsv1.Deployment); ok && d.Name == resources.NameUI(cfg) {
			for _, container := range d.Spec.Template.Spec.Containers {
				if strings.Contains(container.Image, ":bad-ui") {
					return errors.New("target UI rollout rejected")
				}
			}
		}
		return inner.Patch(ctx, obj, p, opts...)
	}})
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Upgrade.Operation != nil && cfg.Status.Upgrade.Operation.Stage == "RolledBack"
	})
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionAvailable) || !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionUpgradeFailed) {
		t.Fatal("current availability and failed target were not distinguished")
	}
	d := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameUI(cfg)}, d); err != nil {
		t.Fatal(err)
	}
	restored := false
	for _, container := range d.Spec.Template.Spec.Containers {
		if container.Image == oldUI {
			restored = true
		}
	}
	if !restored {
		t.Fatal("previous UI image was not restored")
	}

	// The rollback hold must stay quiet across drift passes: no Ready/PhaseChanged
	// Events and no Degraded transition reset while the target remains failed.
	degraded := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionDegraded)
	if degraded == nil || degraded.Status != metav1.ConditionTrue {
		t.Fatalf("rollback hold must report Degraded=True: %+v", degraded)
	}
	since := degraded.LastTransitionTime
	drainEvents(r)
	for range 3 {
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	events := drainEvents(r)
	if n := countEvents(events, "Ready") + countEvents(events, "PhaseChanged"); n != 0 {
		t.Fatalf("rollback hold emitted %d Ready/PhaseChanged events: %v", n, events)
	}
	degraded = apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionDegraded)
	if degraded == nil || degraded.Status != metav1.ConditionTrue || !degraded.LastTransitionTime.Equal(&since) {
		t.Fatalf("rollback hold reset Degraded: %+v (was %v)", degraded, since)
	}
}

func TestQuiescenceIgnoresExternalDatabaseAndCachePods(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	for _, component := range []string{"database", "cache"} {
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "bundled-" + component, Namespace: cfg.Namespace, Labels: resources.Labels(cfg, component)}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
		if err := c.Create(context.Background(), pod); err != nil {
			t.Fatal(err)
		}
	}
	stopped, err := r.applicationPodsStopped(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !stopped {
		t.Fatal("external database/cache pods must not block application quiescence")
	}
}
func TestUpgradeExplicitResumePrevious(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Upgrade.Installed != nil })
	old := cfg.Status.Upgrade.Installed.Images["koku"]
	cfg.Spec.CostManagement.API.Image.Tag = "failed"
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, ":failed", func() bool {
		return cfg.Status.Upgrade.Operation != nil && cfg.Status.Upgrade.Operation.Stage == "RecoveryRequired"
	})
	cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: cfg.Status.Upgrade.Operation.ID, RequestID: "restore-verified", Action: "ResumePrevious"}
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Upgrade.Operation.Stage == "RolledBack" })
	d := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameKokuAPI(cfg)}, d); err != nil {
		t.Fatal(err)
	}
	if d.Spec.Template.Spec.Containers[0].Image != old || *d.Spec.Replicas == 0 {
		t.Fatal("confirmed source recovery did not resume the previous image")
	}
	// A pending/new image edit must not undo the administrator's source
	// recovery or replay a consumed request. A new bound Retry is required.
	cfg.Spec.CostManagement.API.Image.Tag = "not-yet-accepted"
	cfg.Generation++
	for range 3 {
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Status.Upgrade.Operation == nil || cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageRolledBack {
			t.Fatal("image edit or consumed recovery request bypassed the rollback hold")
		}
	}
}

func TestLegacyUpgradeBaseline(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	for _, d := range resources.ApplicationDeployments(cfg) {
		setOwnerRef(cfg, d)
		if err := c.Create(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	for _, j := range migrationJobs(cfg) {
		if err := c.Create(context.Background(), j); err != nil {
			t.Fatal(err)
		}
		markJobComplete(t, c, cfg.Namespace, j.Name)
	}
	baseline, err := r.legacyBaselineMatches(context.Background(), cfg)
	if err != nil || !baseline.Matches || len(baseline.MissingMigrationJobs) != 0 {
		t.Fatalf("matching legacy baseline not adopted: %v", err)
	}
	cfg.Spec.CostManagement.API.Image.Tag = "uninstalled"
	baseline, err = r.legacyBaselineMatches(context.Background(), cfg)
	if err != nil || baseline.Matches {
		t.Fatal("requested image was mistaken for installed baseline")
	}
	cfg.Status.Upgrade = cost.UpgradeStatus{}
	cfg.Status.Phase = cost.PhaseReady
	r.setCondition(cfg, cost.ConditionAvailable, metav1.ConditionTrue, "AllComponentsReady", "")
	if _, err := r.reconcile(context.Background(), cfg); err == nil {
		t.Fatal("unknown baseline must block before replacing children")
	}
	if _, err := r.reconcile(context.Background(), cfg); err == nil {
		t.Fatal("baseline block was lost on another reconcile")
	}
}

// A UI Deployment from an operator that still ran the oauth2-proxy sidecar
// must not block legacy adoption: the auth sidecar holds no application data.
func TestLegacyBaselineIgnoresUIAuthSidecar(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	for _, d := range resources.ApplicationDeployments(cfg) {
		if d.Name == resources.NameUI(cfg) {
			for i := range d.Spec.Template.Spec.Containers {
				if d.Spec.Template.Spec.Containers[i].Name == "auth-proxy" {
					d.Spec.Template.Spec.Containers[i].Name = "oauth-proxy"
					d.Spec.Template.Spec.Containers[i].Image = "registry.redhat.io/rhceph/oauth2-proxy-rhel9:v7.6.0"
				}
			}
		}
		setOwnerRef(cfg, d)
		if err := c.Create(context.Background(), d); err != nil {
			t.Fatal(err)
		}
	}
	for _, j := range migrationJobs(cfg) {
		if err := c.Create(context.Background(), j); err != nil {
			t.Fatal(err)
		}
		markJobComplete(t, c, cfg.Namespace, j.Name)
	}
	baseline, err := r.legacyBaselineMatches(context.Background(), cfg)
	if err != nil || !baseline.Matches {
		t.Fatalf("oauth2-proxy UI sidecar blocked the legacy baseline: check=%+v err=%v", baseline, err)
	}
}

func TestLegacyBaselineMissingMigrationJobPlansQuiescedRecovery(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	cfg.Status.Upgrade.Installed = nil
	cfg.Status.Phase = cost.PhaseReady
	r.setCondition(cfg, cost.ConditionAvailable, metav1.ConditionTrue, "AllComponentsReady", "")
	cfg.Spec.Global.ClusterDomain = "apps.example.com"
	for _, deployment := range resources.ApplicationDeployments(cfg) {
		setOwnerRef(cfg, deployment)
		if err := c.Create(context.Background(), deployment); err != nil {
			t.Fatal(err)
		}
	}
	jobs := migrationJobs(cfg)
	for _, job := range jobs {
		if err := c.Create(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		markJobComplete(t, c, cfg.Namespace, job.Name)
	}
	missing := jobs[0]
	if err := c.Delete(context.Background(), missing); err != nil {
		t.Fatal(err)
	}

	baseline, err := r.legacyBaselineMatches(context.Background(), cfg)
	if err != nil || !baseline.Matches || len(baseline.MissingMigrationJobs) != 1 || baseline.MissingMigrationJobs[0] != missing.Name {
		t.Fatalf("missing receipt did not preserve the verified baseline: check=%+v err=%v", baseline, err)
	}
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Installed == nil || cfg.Status.Upgrade.Operation != nil || jobExists(c, cfg.Namespace, missing.Name) {
		t.Fatal("legacy adoption must checkpoint the baseline without starting a migration")
	}
	if cfg.Status.Phase != cost.PhaseProgressing {
		t.Fatalf("legacy recovery phase = %q, want Progressing", cfg.Status.Phase)
	}

	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Operation == nil || cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageQuiescing {
		t.Fatalf("missing receipt did not create a quiesced migration operation: %+v", cfg.Status.Upgrade.Operation)
	}
	if jobExists(c, cfg.Namespace, missing.Name) {
		t.Fatal("missing migration Job was recreated before application quiescence")
	}
}

func TestTransientMigrationAPIErrorRetriesWithoutFailingUpgrade(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	listeners := make([]net.Listener, 0, 2)
	defer func() {
		for _, listener := range listeners {
			_ = listener.Close()
		}
	}()
	for _, item := range []struct {
		setHost func(string)
		setPort func(int32)
	}{
		{func(host string) { cfg.Spec.Database.Host = host }, func(port int32) { cfg.Spec.Database.Port = port }},
		{func(host string) { cfg.Spec.Cache.Host = host }, func(port int32) { cfg.Spec.Cache.Port = port }},
	} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, listener)
		item.setHost("127.0.0.1")
		item.setPort(int32(listener.Addr().(*net.TCPAddr).Port))
	}
	attachUpgrade(cfg, cost.UpgradeStageMigrating, true)

	base := r.Client.(client.WithWatch)
	failedCreate := false
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Create: func(ctx context.Context, inner client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if job, ok := obj.(*batchv1.Job); ok && job.Name == resources.NameKokuMigration(cfg) && !failedCreate {
				failedCreate = true
				return apierrors.NewServiceUnavailable("temporary API outage")
			}
			return inner.Create(ctx, obj, opts...)
		},
	})
	r.APIReader = r.Client
	result, err := r.migrateUpgrade(context.Background(), cfg)
	if err != nil || result.RequeueAfter == 0 {
		t.Fatalf("transient migration API error should requeue: result=%+v err=%v", result, err)
	}
	if !failedCreate || cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageMigrating || !cfg.Status.Upgrade.Operation.SchemaMutationPossible {
		t.Fatalf("transient migration API error changed or discarded the migration checkpoint: failedCreate=%t operation=%+v", failedCreate, cfg.Status.Upgrade.Operation)
	}
	if cfg.Status.Upgrade.Operation.Failure != "" || apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionUpgradeFailed) {
		t.Fatal("transient migration API error was recorded as a failed upgrade")
	}
	if jobExists(base, cfg.Namespace, resources.NameKokuMigration(cfg)) {
		t.Fatal("failed create unexpectedly left a migration Job")
	}

	r.Client = base
	r.APIReader = base
	result, err = r.migrateUpgrade(context.Background(), cfg)
	if err != nil || result.RequeueAfter == 0 {
		t.Fatalf("migration did not resume on retry: result=%+v err=%v", result, err)
	}
	if !jobExists(base, cfg.Namespace, resources.NameKokuMigration(cfg)) || cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageMigrating {
		t.Fatal("migration retry did not resume the same journaled operation")
	}
}

func TestUnreachableDatabaseDuringRolloutRequeuesWithoutRollback(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	for _, set := range []func(int32){func(port int32) { cfg.Spec.Database.Port = port }, func(port int32) { cfg.Spec.Cache.Port = port }} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := int32(listener.Addr().(*net.TCPAddr).Port)
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		set(port)
	}
	cfg.Spec.Database.Host = "127.0.0.1"
	cfg.Spec.Cache.Host = "127.0.0.1"
	attachUpgrade(cfg, cost.UpgradeStageRollingOut, true)

	result := r.rolloutUpgrade(context.Background(), cfg)
	if result.RequeueAfter == 0 {
		t.Fatal("unreachable database should requeue the rollout")
	}
	if cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageRollingOut || !cfg.Status.Upgrade.Operation.SchemaMutationPossible {
		t.Fatal("transient dependency failure changed or discarded the upgrade checkpoint")
	}
	if cfg.Status.Upgrade.Operation.Failure != "" || apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionUpgradeFailed) {
		t.Fatal("transient dependency failure was recorded as a failed upgrade")
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionProgressing) ||
		!apimeta.IsStatusConditionFalse(cfg.Status.Conditions, cost.ConditionAvailable) {
		t.Fatal("retrying dependency failure did not report Progressing and unavailable")
	}
}

// A DB outage that ends while the operation is Migrating is announced once by
// the migration preflight, like the regular pipeline does.
func TestMigrationPreflightEmitsInfrastructureReadyOnRecovery(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	r.Recorder = record.NewFakeRecorder(100)
	for _, item := range []struct {
		setHost func(string)
		setPort func(int32)
	}{
		{func(host string) { cfg.Spec.Database.Host = host }, func(port int32) { cfg.Spec.Database.Port = port }},
		{func(host string) { cfg.Spec.Cache.Host = host }, func(port int32) { cfg.Spec.Cache.Port = port }},
	} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		item.setHost("127.0.0.1")
		item.setPort(int32(listener.Addr().(*net.TCPAddr).Port))
	}
	attachUpgrade(cfg, cost.UpgradeStageMigrating, true)
	// The previous pass saw the database down.
	r.setCondition(cfg, cost.ConditionDatabaseReady, metav1.ConditionFalse, reasonDatabaseUnreachable, "TCP probe failed")
	r.setCondition(cfg, cost.ConditionCacheReady, metav1.ConditionTrue, "CacheReachable", "")

	for pass := 1; pass <= 2; pass++ {
		if _, err := r.migrateUpgrade(context.Background(), cfg); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionDatabaseReady) {
		t.Fatal("preflight did not record the recovered database")
	}
	events := drainEvents(r)
	if got := countEvents(events, "InfrastructureReady"); got != 1 {
		t.Fatalf("InfrastructureReady events = %d, want 1 (on recovery only): %v", got, events)
	}
}

func TestUnreachableDatabaseDuringMigrationRequeuesWithoutRollback(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	for _, item := range []struct {
		setHost func(string)
		setPort func(int32)
	}{
		{func(host string) { cfg.Spec.Database.Host = host }, func(port int32) { cfg.Spec.Database.Port = port }},
		{func(host string) { cfg.Spec.Cache.Host = host }, func(port int32) { cfg.Spec.Cache.Port = port }},
	} {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		port := int32(listener.Addr().(*net.TCPAddr).Port)
		if err := listener.Close(); err != nil {
			t.Fatal(err)
		}
		item.setHost("127.0.0.1")
		item.setPort(port)
	}
	// This case intentionally uses closed local ports; restore the real TCP
	// probe instead of the reachable-dependency stub from upgradeFixture.
	r.dependencyProbe = nil
	attachUpgrade(cfg, cost.UpgradeStageMigrating, true)

	result, err := r.migrateUpgrade(context.Background(), cfg)
	if err != nil || result.RequeueAfter == 0 {
		t.Fatalf("unreachable database should requeue migration preflight: result=%+v err=%v", result, err)
	}
	if cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageMigrating || !cfg.Status.Upgrade.Operation.SchemaMutationPossible {
		t.Fatal("transient dependency failure changed or discarded the migration checkpoint")
	}
	if cfg.Status.Upgrade.Operation.Failure != "" || apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionUpgradeFailed) {
		t.Fatal("transient dependency failure was recorded as a failed upgrade")
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionProgressing) ||
		!apimeta.IsStatusConditionFalse(cfg.Status.Conditions, cost.ConditionAvailable) ||
		!apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionDegraded) {
		t.Fatal("retrying dependency failure did not preserve Degraded while reporting Progressing and unavailable")
	}
}

func TestApplicationCompletionIncludesAllTargetsAndOldPods(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	for _, d := range resources.ApplicationDeployments(cfg) {
		setOwnerRef(cfg, d)
		if err := c.Create(context.Background(), d); err != nil {
			t.Fatal(err)
		}
		markDeploymentReady(t, c, cfg.Namespace, d.Name)
	}
	result, err := r.waitForApplicationRollout(context.Background(), cfg)
	if err != nil || !result.IsZero() {
		t.Fatalf("complete targets not ready: %+v %v", result, err)
	}
	name := resources.NameKokuAPI(cfg)
	d := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: name}, d); err != nil {
		t.Fatal(err)
	}
	d.Status.ReadyReplicas = 0
	if err := c.Status().Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	result, err = r.waitForApplicationRollout(context.Background(), cfg)
	if err != nil || result.IsZero() {
		t.Fatal("unready target incorrectly completed")
	}
	markDeploymentReady(t, c, cfg.Namespace, name)
	if err := c.Get(context.Background(), client.ObjectKeyFromObject(d), d); err != nil {
		t.Fatal(err)
	}
	d.Annotations = map[string]string{"deployment.kubernetes.io/revision": "2"}
	if err := c.Update(context.Background(), d); err != nil {
		t.Fatal(err)
	}
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "old-rs", Namespace: cfg.Namespace, Annotations: map[string]string{"deployment.kubernetes.io/revision": "1"}}}
	if err := c.Create(context.Background(), rs); err != nil {
		t.Fatal(err)
	}
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "old-target", Namespace: cfg.Namespace, Labels: d.Spec.Selector.MatchLabels, OwnerReferences: []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: rs.Name, UID: "old-rs", Controller: new(true)}}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	if err := c.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	result, err = r.waitForApplicationRollout(context.Background(), cfg)
	if err != nil || result.IsZero() {
		t.Fatal("old ReplicaSet Pod incorrectly ignored")
	}
	// A pruned old ReplicaSet whose Pod still terminates is a wait, not a failure.
	if err := c.Delete(context.Background(), rs); err != nil {
		t.Fatal(err)
	}
	result, err = r.waitForApplicationRollout(context.Background(), cfg)
	if err != nil || result.IsZero() {
		t.Fatalf("pruned ReplicaSet must keep the rollout waiting without error: %+v %v", result, err)
	}
	if err := c.Delete(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	result, err = r.waitForApplicationRollout(context.Background(), cfg)
	if err != nil || !result.IsZero() {
		t.Fatalf("rollout did not complete after old Pod stopped: %v", err)
	}
	// The stable-state watch cache is sufficient; uncached API reads are
	// reserved for a persisted upgrade operation.
	r.APIReader = rejectingReader{Reader: c}
	result, err = r.waitForApplicationRollout(context.Background(), cfg)
	if err != nil || !result.IsZero() {
		t.Fatalf("steady-state readiness unexpectedly used APIReader: %+v %v", result, err)
	}
}

type rejectingReader struct{ client.Reader }

func (rejectingReader) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return errors.New("uncached read was not expected")
}
func (rejectingReader) List(context.Context, client.ObjectList, ...client.ListOption) error {
	return errors.New("uncached list was not expected")
}

func TestSteadyStatePhasesDoNotRepeatDiscovery(t *testing.T) {
	r, cfg, _ := upgradeFixture(t)
	withDiscovery := r.phases(context.Background(), cfg, true)
	withoutDiscovery := r.phasesWithDiscovery(context.Background(), cfg, true, true)
	if len(withDiscovery) != len(withoutDiscovery)+1 {
		t.Fatalf("skipping completed discovery removed %d phases, want one", len(withDiscovery)-len(withoutDiscovery))
	}
}
func TestUpgradeQuiescenceCoversScheduledAndMigrationWriters(t *testing.T) {
	r, cfg, c := upgradeFixture(t)
	cron := resources.KeycloakSyncCronJob(cfg)
	setOwnerRef(cfg, cron)
	cron.UID = "cron"
	if err := c.Create(context.Background(), cron); err != nil {
		t.Fatal(err)
	}
	// CronJob-created Jobs do not reliably inherit the operator's selector
	// labels. Quiescence must use the CronJob owner relationship instead.
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "scheduled-work", Namespace: cfg.Namespace, OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: cronJobKind, Name: cron.Name, UID: "cron", Controller: new(true)}}}}
	if err := c.Create(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	quiet, err := r.quiesceApplications(context.Background(), cfg)
	if err != nil || quiet {
		t.Fatal("CronJob suspension did not require a follow-up drain check")
	}
	quiet, err = r.quiesceApplications(context.Background(), cfg)
	if err != nil || quiet {
		t.Fatal("active CronJob child Job without operator labels was ignored after its CronJob was suspended")
	}
	markJobComplete(t, c, cfg.Namespace, job.Name)
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "migration-survivor", Namespace: cfg.Namespace, Labels: resources.Labels(cfg, "cost-management-migration"), OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: "Job", Name: resources.NameKokuMigration(cfg), UID: "deleted", Controller: new(true)}}}, Status: corev1.PodStatus{Phase: corev1.PodRunning}}
	if err := c.Create(context.Background(), p); err != nil {
		t.Fatal(err)
	}
	stopped, err := r.migrationWritersStopped(context.Background(), cfg)
	if err != nil || stopped {
		t.Fatal("surviving migration writer was ignored")
	}
	quiet, err = r.quiesceApplications(context.Background(), cfg)
	if err != nil || !quiet {
		t.Fatal("application drain incorrectly treats migration writer as an application")
	}
}

func TestExplicitRecoveryDoesNotResumeSourceBeforeScheduledWritersDrain(t *testing.T) {
	for _, action := range []string{cost.RecoveryResumePrevious, cost.RecoveryRetry, ""} {
		t.Run("accepted_action_"+action, func(t *testing.T) {
			r, cfg, c := upgradeFixture(t)
			attachUpgrade(cfg, cost.UpgradeStageRollingBack, true)
			op := cfg.Status.Upgrade.Operation
			op.SchemaMutationPossible = false
			op.RecoveryRequestID = "resume-previous"
			op.RecoveryAction = action
			op.StageStartedAt = metav1.NewTime(time.Now().Add(-3 * time.Hour))
			cron := resources.KeycloakSyncCronJob(cfg)
			setOwnerRef(cfg, cron)
			cron.UID = "cron"
			if err := c.Create(context.Background(), cron); err != nil {
				t.Fatal(err)
			}
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{Name: "scheduled-work", Namespace: cfg.Namespace, OwnerReferences: []metav1.OwnerReference{{APIVersion: "batch/v1", Kind: cronJobKind, Name: cron.Name, UID: cron.UID, Controller: new(true)}}}}
			if err := c.Create(context.Background(), job); err != nil {
				t.Fatal(err)
			}
			var sourceResumed bool
			r.phasesOverride = func(_ context.Context, effective *cost.CostManagementServiceConfig) []PhaseFn {
				image, _ := resources.ImageRef(effective.Spec.CostManagement.API.Image)
				if image == op.Source.Images["koku"] {
					sourceResumed = true
				}
				return []PhaseFn{func() (Result, error) { return Result{}, nil }}
			}
			if _, err := r.rollbackUpgrade(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			if sourceResumed || op.Stage != cost.UpgradeStageRollingBack {
				t.Fatal("source revision resumed while an active CronJob child Job remained")
			}
			markJobComplete(t, c, cfg.Namespace, job.Name)
			if _, err := r.rollbackUpgrade(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			if op.Stage != cost.UpgradeStageResumingPrevious || sourceResumed {
				t.Fatal("source resume must begin only after the completed drain barrier is checkpointed")
			}
			if _, err := r.rollbackUpgrade(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			if !sourceResumed {
				t.Fatal("source revision did not resume after the scheduled Job completed")
			}
		})
	}
}

func TestUpgradeCheckpointsSchemaRiskBeforeReplacingReceipt(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Upgrade.Installed != nil })
	cfg.Spec.CostManagement.API.Image.Tag = "v2"
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Upgrade.Operation != nil && cfg.Status.Upgrade.Operation.Stage == "Migrating"
	})
	if cfg.Status.Upgrade.Operation.SchemaMutationPossible {
		t.Fatal("mutation marker must be a separate checkpoint")
	}
	before := cfg.Status.DeepCopy()
	job := getMigrationJob(t, c, cfg.Namespace, resources.NameKokuMigration(cfg))
	oldImage := job.Spec.Template.Spec.Containers[0].Image
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Status.Upgrade.Operation.SchemaMutationPossible {
		t.Fatal("schema risk not checkpointed")
	}
	job = getMigrationJob(t, c, cfg.Namespace, job.Name)
	if job.Spec.Template.Spec.Containers[0].Image != oldImage || !isJobComplete(job) {
		t.Fatal("receipt replaced before mutation marker could be persisted")
	}
	// Model loss of the outer status write. Reconciliation must checkpoint
	// again without advancing a Job based solely on transient process state.
	cfg.Status = *before
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	job = getMigrationJob(t, c, cfg.Namespace, job.Name)
	if job.Spec.Template.Spec.Containers[0].Image != oldImage || !isJobComplete(job) {
		t.Fatal("lost status write allowed unjournaled schema execution")
	}
}

func TestOperatorHandoffRejectsChangedMigrationInputs(t *testing.T) {
	for _, stage := range []string{cost.UpgradeStageQuiescing, cost.UpgradeStageMigrating} {
		t.Run(stage, func(t *testing.T) {
			r, cfg, c := upgradeFixture(t)
			attachUpgrade(cfg, stage, stage == cost.UpgradeStageMigrating)
			// The replacement operator computes different execution identities
			// than the operator that saved this operation's target.
			cfg.Status.Upgrade.Operation.Target.Migrations[resources.NameKokuMigration(cfg)] = "old-operator-inputs"
			if _, err := r.reconcile(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			if cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageRollingBack {
				t.Fatal("operator handoff silently replaced frozen migration inputs")
			}
			cms := &corev1.ConfigMapList{}
			if err := c.List(context.Background(), cms); err != nil {
				t.Fatal(err)
			}
			if len(cms.Items) != 0 || countJobs(c, cfg.Namespace) != 0 {
				t.Fatal("target execution inputs changed before handoff rejection")
			}
		})
	}
}

func TestMalformedFrozenRevisionsFailClosed(t *testing.T) {
	for _, stage := range []string{cost.UpgradeStageMigrating, cost.UpgradeStageRollingBack} {
		t.Run(stage, func(t *testing.T) {
			r, cfg, c := upgradeFixture(t)
			attachUpgrade(cfg, stage, true)
			cfg.Status.Upgrade.Operation.Target.Spec.Raw = []byte(`{`)
			if _, err := r.reconcile(context.Background(), cfg); err == nil && stage != cost.UpgradeStageRollingBack {
				t.Fatal("incomplete saved revision must block mutation")
			}
			if stage == cost.UpgradeStageRollingBack && cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageRecoveryRequired {
				t.Fatal("an incomplete failed target must leave the operation in RecoveryRequired")
			}
			if countJobs(c, cfg.Namespace) != 0 {
				t.Fatal("incomplete saved revision launched a migration")
			}
		})
	}
}

func drainEvents(r *CostManagementServiceConfigReconciler) []string {
	recorder := r.Recorder.(*record.FakeRecorder)
	var events []string
	for {
		select {
		case event := <-recorder.Events:
			events = append(events, event)
		default:
			return events
		}
	}
}

func countEvents(events []string, reason string) int {
	count := 0
	for _, event := range events {
		if strings.Contains(event, " "+reason+" ") {
			count++
		}
	}
	return count
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestRetryableUpgradeError(t *testing.T) {
	resource := schema.GroupResource{Group: "batch", Resource: "jobs"}
	for name, tc := range map[string]struct {
		err  error
		want bool
	}{
		"nil":                {nil, false},
		"deadline":           {fmt.Errorf("wrapped: %w", context.DeadlineExceeded), true},
		"network timeout":    {&net.OpError{Op: "dial", Err: timeoutError{}}, true},
		"conflict":           {apierrors.NewConflict(resource, "job", errors.New("stale")), true},
		"too many requests":  {apierrors.NewTooManyRequests("slow down", 1), true},
		"service down":       {apierrors.NewServiceUnavailable("unavailable"), true},
		"connection refused": {&url.Error{Op: "Patch", URL: "https://api:6443", Err: &net.OpError{Op: "dial", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}}, true},
		"connection reset":   {&url.Error{Op: "Get", URL: "https://api:6443", Err: &net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)}}, true},
		"unexpected EOF":     {&url.Error{Op: "Get", URL: "https://api:6443", Err: io.ErrUnexpectedEOF}, true},
		"forbidden":          {apierrors.NewForbidden(resource, "job", errors.New("denied")), false},
		"invalid":            {errors.New("invalid migration image"), false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := retryableUpgradeError(tc.err); got != tc.want {
				t.Fatalf("retryableUpgradeError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestRuntimeConfigEditRollsWithoutMaintenance(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil })
	receipt := getMigrationJob(t, c, cfg.Namespace, resources.NameKokuMigration(cfg)).UID
	cfg.Spec.CostManagement.DataRetentionMonths = 9
	cfg.Spec.CostManagement.ReportDownloadSchedule = "*/30 * * * *"
	cfg.Generation++
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Operation != nil {
		t.Fatalf("runtime-only edit planned a %s operation", cfg.Status.Upgrade.Operation.Stage)
	}
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Phase == cost.PhaseReady })
	if getMigrationJob(t, c, cfg.Namespace, resources.NameKokuMigration(cfg)).UID != receipt {
		t.Fatal("runtime-only edit reran the Koku migration")
	}
	api := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameKokuAPI(cfg)}, api); err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range api.Spec.Template.Spec.Containers[0].Env {
		found = found || (e.Name == "RETAIN_NUM_MONTHS" && e.Value == "9")
	}
	if !found {
		t.Fatal("runtime-only edit was not rolled out to application workloads")
	}
}

// closedLoopbackPort returns a loopback TCP port nothing listens on, so the
// operator's external-database TCP probe fails fast and deterministically.
func closedLoopbackPort(t *testing.T) int32 {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := int32(listener.Addr().(*net.TCPAddr).Port)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

// COST-8548 (OP-E2E-007): the database host/port are migration inputs, but the
// planner checks reachability before planning. Pointing the CR at an unreachable
// external database must be reported as a dependency failure on the serving
// revision: no upgrade operation (which would quiesce Koku at zero replicas and
// keep retrying), no workload write, and restoring the endpoint must return
// straight to Ready. This proves the reachability gate in reconcile(), not the
// identity: the identity DOES change with the host.
func TestDatabaseEndpointChangeDoesNotPlanUpgrade(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil && cfg.Status.Upgrade.Operation == nil
	})
	installed := cfg.Status.Upgrade.Installed.ID
	originalHost, originalPort := cfg.Spec.Database.Host, cfg.Spec.Database.Port

	cfg.Spec.Database.Host = "127.0.0.1"
	cfg.Spec.Database.Port = closedLoopbackPort(t)
	// upgradeFixture stubs every dependency as reachable. Make only the injected
	// endpoint unreachable so the original (restored) host still probes healthy.
	unreachable := net.JoinHostPort(cfg.Spec.Database.Host, strconv.Itoa(int(cfg.Spec.Database.Port)))
	r.dependencyProbe = func(addr string, _ time.Duration) error {
		if addr == unreachable {
			return errors.New("connection refused")
		}
		return nil
	}
	cfg.Generation++
	workloads := workloadSnapshot(t, c, cfg.Namespace)
	for pass := range 5 {
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if cfg.Status.Upgrade.Operation != nil {
			t.Fatalf("pass %d: a database endpoint change planned an upgrade operation in stage %s", pass, cfg.Status.Upgrade.Operation.Stage)
		}
	}
	if !reflect.DeepEqual(workloads, workloadSnapshot(t, c, cfg.Namespace)) {
		t.Fatal("an unreachable database endpoint wrote a Deployment, StatefulSet, Job or CronJob")
	}
	if cfg.Status.Upgrade.Installed.ID != installed {
		t.Fatal("database endpoint change replaced the installed application revision")
	}
	database := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionDatabaseReady)
	if database == nil || database.Status != metav1.ConditionFalse || database.Reason != reasonDatabaseUnreachable {
		t.Fatalf("unreachable external database must set DatabaseReady=False/DatabaseUnreachable: %+v", database)
	}
	for _, want := range []struct {
		conditionType string
		status        metav1.ConditionStatus
		reason        string
	}{
		{cost.ConditionAvailable, metav1.ConditionFalse, "DependencyNotReady"},
		{cost.ConditionDegraded, metav1.ConditionTrue, "DependencyUnreachable"},
	} {
		got := apimeta.FindStatusCondition(cfg.Status.Conditions, want.conditionType)
		if got == nil || got.Status != want.status || got.Reason != want.reason {
			t.Fatalf("%s = %+v, want %s/%s", want.conditionType, got, want.status, want.reason)
		}
	}
	if cfg.Status.Phase == cost.PhaseReady {
		t.Fatal("an unreachable database must not report Ready")
	}
	if schemaCond := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionSchemaUpToDate); schemaCond != nil && schemaCond.Reason == "MigrationPending" {
		t.Fatalf("database endpoint change marked the schema as pending migration: %+v", schemaCond)
	}
	deployment := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameKokuAPI(cfg)}, deployment); err != nil {
		t.Fatal(err)
	}
	if deployment.Spec.Replicas != nil && *deployment.Spec.Replicas == 0 {
		t.Fatal("database endpoint change quiesced koku-api for a migration that should not run")
	}

	// Restoring the original endpoint (what OP-E2E-007's restore() does) must
	// return to Ready without any recovery request.
	cfg.Spec.Database.Host, cfg.Spec.Database.Port = originalHost, originalPort
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Phase == cost.PhaseReady })
	if cfg.Status.Upgrade.Operation != nil || cfg.Status.Upgrade.Installed.ID != installed {
		t.Fatal("restoring the database endpoint left an upgrade operation behind")
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionAvailable) {
		t.Fatal("Available must be True after restoring the database endpoint")
	}
	if cfg.Status.ObservedGeneration != cfg.Generation {
		t.Fatalf("restored database endpoint: observedGeneration = %d, want generation %d", cfg.Status.ObservedGeneration, cfg.Generation)
	}
}

// workloadSnapshot records resourceVersion for every workload kind, so a pass
// that writes a Deployment, StatefulSet, Job or CronJob (even a no-op update) is
// detected. ConfigMaps/Secrets are excluded: the shared-config phase runs before
// the dependency gate and re-applies them idempotently.
func workloadSnapshot(t *testing.T, c client.Client, namespace string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, list := range []client.ObjectList{&appsv1.DeploymentList{}, &appsv1.StatefulSetList{}, &batchv1.JobList{}, &batchv1.CronJobList{}} {
		if err := c.List(context.Background(), list, client.InNamespace(namespace)); err != nil {
			t.Fatal(err)
		}
		items, err := apimeta.ExtractList(list)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			obj := item.(client.Object)
			out[fmt.Sprintf("%T/%s", obj, obj.GetName())] = obj.GetResourceVersion()
		}
	}
	return out
}

func jobEnvValue(job *batchv1.Job, names ...string) string {
	for _, container := range job.Spec.Template.Spec.Containers {
		for _, env := range container.Env {
			if slices.Contains(names, env.Name) {
				return env.Value
			}
		}
	}
	return ""
}

func unreachableDatabase(r *CostManagementServiceConfigReconciler, hosts ...string) {
	r.dependencyProbe = func(addr string, _ time.Duration) error {
		for _, host := range hosts {
			if strings.HasPrefix(addr, host+":") {
				return errors.New("connection refused")
			}
		}
		return nil
	}
}

func readyStack(t *testing.T) (*CostManagementServiceConfigReconciler, *cost.CostManagementServiceConfig, client.Client) {
	t.Helper()
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil && cfg.Status.Upgrade.Operation == nil
	})
	return r, cfg, c
}

// COST-8548: a database endpoint that moves to a REACHABLE database (a new empty
// one, a restored snapshot, a failover) is a migration input: the planner plans
// the quiesced migration. The applications drain, the Jobs are recreated against
// the NEW host, and the CR returns to Ready with the identity refreshed.
func TestReachableDatabaseEndpointChangePlansQuiescedMigration(t *testing.T) {
	r, cfg, c := readyStack(t)
	installed := cfg.Status.Upgrade.Installed.DeepCopy()
	receipts := stampJobReceipts(t, c, cfg.Namespace)
	const newHost = "replacement-db.example.test"

	cfg.Spec.Database.Host = newHost
	cfg.Generation++
	before := childSnapshot(t, c, cfg.Namespace)
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	op := cfg.Status.Upgrade.Operation
	if op == nil || op.Stage != cost.UpgradeStageQuiescing {
		t.Fatalf("a reachable database endpoint change must plan a Quiescing operation, got %+v", op)
	}
	if op.Target.ID == installed.ID || reflect.DeepEqual(op.Target.Migrations, installed.Migrations) {
		t.Fatal("the database host must be part of the migration identity")
	}
	pending := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionSchemaUpToDate)
	if pending == nil || pending.Status != metav1.ConditionFalse || pending.Reason != "MigrationPending" {
		t.Fatalf("SchemaUpToDate = %+v, want False/MigrationPending", pending)
	}
	if !reflect.DeepEqual(before, childSnapshot(t, c, cfg.Namespace)) {
		t.Fatal("the planning pass wrote a child resource before the operation was journaled")
	}

	// The migration Jobs come back only with the applications stopped, and point
	// at the new host.
	driveLifecycle(t, r, cfg, c, "", func() bool {
		name := resources.NameKokuMigration(cfg)
		return jobExists(c, cfg.Namespace, name) && !isOriginalReceipt(t, c, cfg.Namespace, name)
	})
	api := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameKokuAPI(cfg)}, api); err != nil {
		t.Fatal(err)
	}
	if api.Spec.Replicas == nil || *api.Spec.Replicas != 0 {
		t.Fatalf("koku-api must be drained when the replay Job is recreated: %v", api.Spec.Replicas)
	}
	if got := jobEnvValue(getMigrationJob(t, c, cfg.Namespace, resources.NameKokuMigration(cfg)), "DATABASE_SERVICE_HOST"); got != newHost {
		t.Fatalf("recreated Koku migration Job targets %q, want %q", got, newHost)
	}

	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil })
	if cfg.Status.Upgrade.Installed.ID == installed.ID || !reflect.DeepEqual(cfg.Status.Upgrade.Installed.Migrations, op.Target.Migrations) {
		t.Fatal("the installed revision must be refreshed to the new endpoint's identity")
	}
	for _, name := range receipts {
		if isOriginalReceipt(t, c, cfg.Namespace, name) {
			t.Fatalf("migration Job %s was not recreated against the new database", name)
		}
	}
	if got := jobEnvValue(getMigrationJob(t, c, cfg.Namespace, resources.NameRBACMigration(cfg)), "DATABASE_HOST", "DATABASE_SERVICE_HOST"); got != newHost {
		t.Fatalf("recreated RBAC migration Job targets %q, want %q", got, newHost)
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionSchemaUpToDate) || !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionAvailable) {
		t.Fatal("SchemaUpToDate and Available must be True after the replay")
	}
	if cfg.Status.ObservedGeneration != cfg.Generation {
		t.Fatalf("observedGeneration = %d, want %d", cfg.Status.ObservedGeneration, cfg.Generation)
	}
	// The identity is current: no second operation.
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Status.Upgrade.Operation != nil {
		t.Fatal("the new identity planned a second operation")
	}
}

// COST-8548: whitespace around spec.database.host is not an endpoint change. The
// reachability gate and the migration identity must agree on that: the gate
// already ignored it, but a raw host in the identity planned a quiesced migration
// (koku-api drained) against "host " and left the stack down.
func TestDatabaseHostWhitespaceDoesNotPlanOperation(t *testing.T) {
	r, cfg, c := readyStack(t)
	stampJobReceipts(t, c, cfg.Namespace)
	cfg.Spec.Database.Host += " \t"
	cfg.Generation++
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if op := cfg.Status.Upgrade.Operation; op != nil {
		t.Fatalf("whitespace around the database host planned an operation: %+v", op)
	}
	api := &appsv1.Deployment{}
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameKokuAPI(cfg)}, api); err != nil {
		t.Fatal(err)
	}
	if api.Spec.Replicas != nil && *api.Spec.Replicas == 0 {
		t.Fatal("koku-api was drained by a whitespace-only host change")
	}
	if got := jobEnvValue(getMigrationJob(t, c, cfg.Namespace, resources.NameKokuMigration(cfg)), "DATABASE_SERVICE_HOST"); got != strings.TrimSpace(cfg.Spec.Database.Host) {
		t.Fatalf("Koku migration Job host = %q, want the trimmed host", got)
	}
}

// COST-8548: a mistyped endpoint is held by the gate; once the host is corrected to
// the real (reachable) replacement database, the migration is planned, and only then.
func TestMistypedDatabaseEndpointThenReachablePlansMigrationOnlyOnceReachable(t *testing.T) {
	r, cfg, c := readyStack(t)
	receipts := stampJobReceipts(t, c, cfg.Namespace)
	const typo, replacement = "replacment-db.example.test", "replacement-db.example.test"
	unreachableDatabase(r, typo)

	cfg.Spec.Database.Host = typo
	cfg.Generation++
	workloads := workloadSnapshot(t, c, cfg.Namespace)
	for pass := range 3 {
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatalf("pass %d: %v", pass, err)
		}
		if cfg.Status.Upgrade.Operation != nil {
			t.Fatalf("pass %d: an unreachable endpoint planned %s", pass, cfg.Status.Upgrade.Operation.Stage)
		}
	}
	if !reflect.DeepEqual(workloads, workloadSnapshot(t, c, cfg.Namespace)) {
		t.Fatal("the held endpoint change wrote a workload")
	}

	cfg.Spec.Database.Host = replacement
	cfg.Generation++
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if op := cfg.Status.Upgrade.Operation; op == nil || op.Stage != cost.UpgradeStageQuiescing {
		t.Fatalf("the corrected, reachable endpoint must plan the migration, got %+v", op)
	}
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil })
	for _, name := range receipts {
		if isOriginalReceipt(t, c, cfg.Namespace, name) {
			t.Fatalf("migration Job %s was not recreated", name)
		}
	}
}

// COST-8548: an image change combined with an unreachable endpoint holds
// EVERYTHING: the serving revision keeps its images and replicas, no operation is
// planned, and the whole change is planned once the endpoint is reachable.
func TestImageChangeWithUnreachableDatabaseEndpointHoldsUntilReachable(t *testing.T) {
	r, cfg, c := readyStack(t)
	const unreachableHost = "unreachable-db.example.test"
	unreachableDatabase(r, unreachableHost)
	api := func() *appsv1.Deployment {
		d := &appsv1.Deployment{}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameKokuAPI(cfg)}, d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	servingImage := api().Spec.Template.Spec.Containers[0].Image

	cfg.Spec.CostManagement.API.Image.Tag = "v2"
	cfg.Spec.Database.Host = unreachableHost
	cfg.Generation++
	workloads := workloadSnapshot(t, c, cfg.Namespace)
	for range 3 {
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	if cfg.Status.Upgrade.Operation != nil {
		t.Fatalf("an unreachable endpoint must hold the whole change, planned %s", cfg.Status.Upgrade.Operation.Stage)
	}
	if !reflect.DeepEqual(workloads, workloadSnapshot(t, c, cfg.Namespace)) || api().Spec.Template.Spec.Containers[0].Image != servingImage {
		t.Fatal("the held change touched the serving revision")
	}
	database := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionDatabaseReady)
	if database == nil || database.Status != metav1.ConditionFalse || database.Reason != reasonDatabaseUnreachable {
		t.Fatalf("DatabaseReady = %+v, want False/DatabaseUnreachable", database)
	}

	cfg.Spec.Database.Host = "reachable-db.example.test"
	cfg.Generation++
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	op := cfg.Status.Upgrade.Operation
	if op == nil || op.Stage != cost.UpgradeStageQuiescing || op.Target.Images["koku"] == cfg.Status.Upgrade.Installed.Images["koku"] {
		t.Fatalf("once reachable, the held image change must be planned together with the migration: %+v", op)
	}
}

// The gate probes only when the endpoint differs from the installed one: an
// image-only change must not touch the database probe at all.
func TestDatabaseProbeRunsOnlyWhenEndpointDiffersFromInstalled(t *testing.T) {
	r, cfg, c := readyStack(t)
	probed := 0
	r.dependencyProbe = func(addr string, _ time.Duration) error {
		if strings.HasPrefix(addr, cfg.Spec.Database.Host+":") {
			probed++
		}
		return nil
	}
	before := probed
	// Steady state with the installed endpoint: the gate is not involved, only the
	// ordinary validation probe runs once per pass.
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	steady := probed - before
	cfg.Spec.CostManagement.API.Image.Tag = "v2"
	cfg.Generation++
	before = probed
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if probed != before {
		t.Fatalf("an image-only change probed the unchanged database %d times (steady pass probes %d)", probed-before, steady)
	}
	if cfg.Status.Upgrade.Operation == nil {
		t.Fatal("the image change must still plan an operation")
	}
	_ = c
}

// A flapping endpoint: the gate's probe fails and the validation stage's own
// probe would succeed. The gate replays its verdict to validation, so the stack
// pass cannot apply the unplanned change in between.
func TestHeldDatabaseEndpointVerdictIsReplayedToValidation(t *testing.T) {
	r, cfg, c := readyStack(t)
	const flapping = "flapping-db.example.test"
	calls := 0
	r.dependencyProbe = func(addr string, _ time.Duration) error {
		if strings.HasPrefix(addr, flapping+":") {
			calls++
			if calls == 1 {
				return errors.New("connection refused")
			}
		}
		return nil
	}
	cfg.Spec.Database.Host = flapping
	cfg.Generation++
	workloads := workloadSnapshot(t, c, cfg.Namespace)
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if calls != 1 {
		t.Fatalf("the held pass probed the endpoint %d times, want the gate's single probe", calls)
	}
	if cfg.Status.Upgrade.Operation != nil || !reflect.DeepEqual(workloads, workloadSnapshot(t, c, cfg.Namespace)) {
		t.Fatal("a flapping endpoint let the held pass plan or apply the change")
	}
	database := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionDatabaseReady)
	if database == nil || database.Reason != reasonDatabaseUnreachable {
		t.Fatalf("DatabaseReady = %+v, want DatabaseUnreachable", database)
	}
	if r.dependencyProbe == nil {
		t.Fatal("the reconciler's probe must be restored after the held pass")
	}
	// The next pass sees the endpoint reachable and plans the migration.
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	if op := cfg.Status.Upgrade.Operation; op == nil || op.Stage != cost.UpgradeStageQuiescing {
		t.Fatalf("a reachable endpoint must plan the migration, got %+v", op)
	}
}

// Contrast for the test above: an application image change still plans a
// quiesced migration upgrade.
func TestImageChangeStillPlansMigrationUpgrade(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil && cfg.Status.Upgrade.Operation == nil
	})
	cfg.Spec.CostManagement.API.Image.Tag = "v-next"
	cfg.Generation++
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	op := cfg.Status.Upgrade.Operation
	if op == nil || op.Stage != cost.UpgradeStageQuiescing {
		t.Fatalf("an image change must plan a Quiescing upgrade, got %v", op != nil)
	}
	if schemaCond := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionSchemaUpToDate); schemaCond == nil || schemaCond.Status != metav1.ConditionFalse || schemaCond.Reason != "MigrationPending" {
		t.Fatalf("an image change must mark SchemaUpToDate=False/MigrationPending: %+v", schemaCond)
	}
}

// COST-8548 (OP-E2E-005b): a downgrade whose migration fails follows the
// COST-7693 contract. The failure is surfaced as UpgradeFailed/RecoveryRequired
// with Koku held at zero replicas, ResumePrevious serves the source again, and a
// bound Retry of the (restored) source spec clears the hold back to a clean Ready.
func TestFailedDowngradeFollowsRecoveryContractBackToReady(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil && cfg.Status.Upgrade.Operation == nil
	})
	sourceTag := cfg.Spec.CostManagement.API.Image.Tag
	sourceImage := cfg.Status.Upgrade.Installed.Images["koku"]
	getAPI := func() *appsv1.Deployment {
		d := &appsv1.Deployment{}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameKokuAPI(cfg)}, d); err != nil {
			t.Fatal(err)
		}
		return d
	}

	cfg.Spec.CostManagement.API.Image.Tag = "downgrade"
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, ":downgrade", func() bool {
		return cfg.Status.Upgrade.Operation != nil && cfg.Status.Upgrade.Operation.Stage == cost.UpgradeStageRecoveryRequired
	})
	op := cfg.Status.Upgrade.Operation
	for _, want := range []struct {
		conditionType string
		status        metav1.ConditionStatus
		reason        string
	}{
		{cost.ConditionUpgradeFailed, metav1.ConditionTrue, "UpgradeFailed"},
		{cost.ConditionRecoveryRequired, metav1.ConditionTrue, "RecoveryRequired"},
		{cost.ConditionAvailable, metav1.ConditionFalse, cost.UpgradeStageRecoveryRequired},
		{cost.ConditionDegraded, metav1.ConditionTrue, "UpgradeFailed"},
	} {
		got := apimeta.FindStatusCondition(cfg.Status.Conditions, want.conditionType)
		if got == nil || got.Status != want.status || got.Reason != want.reason {
			t.Fatalf("%s = %+v, want %s/%s", want.conditionType, got, want.status, want.reason)
		}
	}
	if cfg.Status.Phase != cost.PhaseDegraded || !op.SchemaMutationPossible {
		t.Fatalf("failed migration must be Degraded with schema risk recorded: phase=%s op=%+v", cfg.Status.Phase, op)
	}
	if api := getAPI(); api.Spec.Replicas == nil || *api.Spec.Replicas != 0 {
		t.Fatalf("koku-api must be held at zero replicas while recovery is required: %v", api.Spec.Replicas)
	} else if got := api.Spec.Template.Spec.Containers[0].Image; got != op.Target.Images["koku"] {
		// Documented hold: failed target images are retained on stopped Deployments;
		// the source revision lives in the operation journal for ResumePrevious.
		t.Fatalf("held koku-api image = %q, want the retained target image %q", got, op.Target.Images["koku"])
	}
	if op.Source == nil || op.Source.Images["koku"] != sourceImage {
		t.Fatal("the operation journal must retain the source revision for ResumePrevious")
	}

	cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: op.ID, RequestID: "resume-source", Action: cost.RecoveryResumePrevious}
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Upgrade.Operation != nil && cfg.Status.Upgrade.Operation.Stage == cost.UpgradeStageRolledBack
	})
	if api := getAPI(); api.Spec.Template.Spec.Containers[0].Image != sourceImage || api.Spec.Replicas == nil || *api.Spec.Replicas == 0 {
		t.Fatal("ResumePrevious must serve the source image again")
	}
	if !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionAvailable) || !apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionUpgradeFailed) {
		t.Fatal("RolledBack must serve (Available=True) while still reporting the failed target")
	}

	// RolledBack is a hold, not Ready: reverting the image alone never clears it.
	cfg.Spec.CostManagement.API.Image.Tag = sourceTag
	cfg.Generation++
	for range 3 {
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
	}
	if cfg.Status.Upgrade.Operation == nil || cfg.Status.Upgrade.Operation.Stage != cost.UpgradeStageRolledBack {
		t.Fatal("restoring the source image alone must not clear the rollback hold")
	}

	// A bound Retry of the restored source spec closes the operation.
	cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: cfg.Status.Upgrade.Operation.ID, RequestID: "clear-hold", Action: cost.RecoveryRetry}
	cfg.Generation++
	driveLifecycle(t, r, cfg, c, "", func() bool { return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil })
	if cfg.Status.Upgrade.Installed.Images["koku"] != sourceImage {
		t.Fatalf("installed koku image = %q, want source %q", cfg.Status.Upgrade.Installed.Images["koku"], sourceImage)
	}
	for _, want := range []struct {
		conditionType string
		status        metav1.ConditionStatus
	}{
		{cost.ConditionAvailable, metav1.ConditionTrue},
		{cost.ConditionSchemaUpToDate, metav1.ConditionTrue},
		{cost.ConditionUpgradeFailed, metav1.ConditionFalse},
		{cost.ConditionRecoveryRequired, metav1.ConditionFalse},
	} {
		got := apimeta.FindStatusCondition(cfg.Status.Conditions, want.conditionType)
		if got == nil || got.Status != want.status {
			t.Fatalf("after recovery %s = %+v, want %s", want.conditionType, got, want.status)
		}
	}
	if api := getAPI(); api.Spec.Template.Spec.Containers[0].Image != sourceImage || api.Spec.Replicas == nil || *api.Spec.Replicas == 0 {
		t.Fatal("koku-api must serve the source image after recovery")
	}
	if cfg.Status.ObservedGeneration != cfg.Generation {
		t.Fatalf("recovered CMSC: observedGeneration = %d, want generation %d", cfg.Status.ObservedGeneration, cfg.Generation)
	}
}

// The fake client never assigns metadata.uid, so UID comparisons cannot tell a
// recreated Job from the original. Stamp a marker on the existing Jobs instead:
// a recreated Job is built from the desired template and never carries it.
const receiptMarker = "test.koku/original-receipt"

func stampJobReceipts(t *testing.T, c client.Client, namespace string) []string {
	t.Helper()
	jobs := &batchv1.JobList{}
	if err := c.List(context.Background(), jobs, client.InNamespace(namespace)); err != nil {
		t.Fatal(err)
	}
	names := make([]string, 0, len(jobs.Items))
	for i := range jobs.Items {
		job := &jobs.Items[i]
		if job.Annotations == nil {
			job.Annotations = map[string]string{}
		}
		job.Annotations[receiptMarker] = "true"
		if err := c.Update(context.Background(), job); err != nil {
			t.Fatal(err)
		}
		names = append(names, job.Name)
	}
	return names
}

func isOriginalReceipt(t *testing.T, c client.Client, namespace, name string) bool {
	t.Helper()
	return getMigrationJob(t, c, namespace, name).Annotations[receiptMarker] == "true"
}

// COST-8548: deleting a completed migration Job (the receipt) from a Ready CR
// that has no operation is the controller-driven way to force a replay of the
// idempotent migrations, for example after restoring the database from an older
// snapshot. The replay is a quiesced operation: it is planned before any child
// write, the applications are stopped before the Job is recreated, and the CR is
// only Ready again after the Job has been recreated and the rollout completes.
// docs/design/application-upgrades.md documents exactly this behavior.
func TestDeletedMigrationReceiptPlansQuiescedReplay(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil && cfg.Status.Upgrade.Operation == nil
	})
	installed := cfg.Status.Upgrade.Installed.ID
	name := resources.NameKokuMigration(cfg)
	stampJobReceipts(t, c, cfg.Namespace)
	receipt := getMigrationJob(t, c, cfg.Namespace, name)
	api := func() *appsv1.Deployment {
		d := &appsv1.Deployment{}
		if err := c.Get(context.Background(), client.ObjectKey{Namespace: cfg.Namespace, Name: resources.NameKokuAPI(cfg)}, d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	if d := api(); d.Spec.Replicas == nil || *d.Spec.Replicas == 0 {
		t.Fatal("precondition: koku-api must be serving before the receipt is deleted")
	}

	if err := c.Delete(context.Background(), receipt); err != nil {
		t.Fatal(err)
	}
	if _, err := r.reconcile(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	op := cfg.Status.Upgrade.Operation
	if op == nil || op.Stage != cost.UpgradeStageQuiescing {
		t.Fatalf("a deleted migration receipt must plan a Quiescing operation, got %+v", op)
	}
	if op.Source == nil || op.Source.ID != installed || op.Target.ID != installed {
		t.Fatalf("the replay must keep the installed revision as source and target: %+v", op)
	}
	pending := apimeta.FindStatusCondition(cfg.Status.Conditions, cost.ConditionSchemaUpToDate)
	if pending == nil || pending.Status != metav1.ConditionFalse || pending.Reason != "MigrationPending" {
		t.Fatalf("SchemaUpToDate = %+v, want False/MigrationPending", pending)
	}
	if cfg.Status.Phase != cost.PhaseProgressing {
		t.Fatalf("phase = %q, want Progressing while the replay is pending", cfg.Status.Phase)
	}
	if jobExists(c, cfg.Namespace, name) {
		t.Fatal("the migration Job was recreated in the planning pass, before any quiescence")
	}
	if d := api(); d.Spec.Replicas == nil || *d.Spec.Replicas == 0 {
		t.Fatal("planning must not change any child resource")
	}

	// Let the platform acknowledge each pass; stop on the first pass where the
	// Job exists. It must not be created before the applications are stopped.
	driveLifecycle(t, r, cfg, c, "", func() bool { return jobExists(c, cfg.Namespace, name) })
	if d := api(); d.Spec.Replicas == nil || *d.Spec.Replicas != 0 {
		t.Fatalf("koku-api must be at zero replicas when the replay Job is recreated: %v", d.Spec.Replicas)
	}
	if cfg.Status.Phase == cost.PhaseReady || apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionAvailable) {
		t.Fatal("a stopped stack must not report Ready/Available during the replay")
	}
	if isOriginalReceipt(t, c, cfg.Namespace, name) {
		t.Fatal("the replay Job must be a new object, not the deleted receipt")
	}

	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil
	})
	if d := api(); d.Spec.Replicas == nil || *d.Spec.Replicas == 0 {
		t.Fatal("koku-api must serve again once the replay completes")
	}
	if cfg.Status.Upgrade.Installed.ID != installed {
		t.Fatal("a receipt replay must not change the installed application revision")
	}
}

// COST-8548 (e2e cmscSettledReason): a settled CMSC — Ready, Available=True, no
// operation — must always end up with status.observedGeneration equal to the live
// metadata.generation, otherwise "settled" could never be observed after a spec
// edit. The upgrade path rewrites the working copy's generation to the operation's
// TargetGeneration, so these cases pin that the ordinary pass always converges it.
func TestSettledStatusObservesLiveGeneration(t *testing.T) {
	settled := func(cfg *cost.CostManagementServiceConfig) bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil &&
			apimeta.IsStatusConditionTrue(cfg.Status.Conditions, cost.ConditionAvailable)
	}
	assertObserved := func(t *testing.T, cfg *cost.CostManagementServiceConfig, when string) {
		t.Helper()
		if !settled(cfg) {
			t.Fatalf("%s: precondition: CMSC is not settled: phase=%s op=%v", when, cfg.Status.Phase, cfg.Status.Upgrade.Operation)
		}
		if cfg.Status.ObservedGeneration != cfg.Generation {
			t.Fatalf("%s: settled CMSC has observedGeneration %d, want generation %d", when, cfg.Status.ObservedGeneration, cfg.Generation)
		}
	}
	start := func(t *testing.T) (*CostManagementServiceConfigReconciler, *cost.CostManagementServiceConfig, client.Client) {
		t.Helper()
		r, cfg, c := lifecyclePlatform(t)
		cfg.Generation = 1
		driveLifecycle(t, r, cfg, c, "", func() bool { return settled(cfg) && cfg.Status.Upgrade.Installed != nil })
		assertObserved(t, cfg, "initial install")
		return r, cfg, c
	}

	t.Run("spec edit that is not an application revision change", func(t *testing.T) {
		r, cfg, c := start(t)
		cfg.Spec.Auth.Keycloak.IssuerURL = cfg.Spec.Auth.Keycloak.URL + "/realms/other"
		cfg.Spec.CostManagement.DataRetentionMonths = 7
		cfg.Generation++
		if cfg.Status.ObservedGeneration == cfg.Generation {
			t.Fatal("precondition: the edit must leave observedGeneration behind")
		}
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Status.Upgrade.Operation != nil {
			t.Fatalf("a non-revision edit planned an operation: %+v", cfg.Status.Upgrade.Operation.Stage)
		}
		driveLifecycle(t, r, cfg, c, "", func() bool { return settled(cfg) })
		assertObserved(t, cfg, "after a non-revision edit")
	})

	t.Run("completed upgrade", func(t *testing.T) {
		r, cfg, c := start(t)
		cfg.Spec.CostManagement.API.Image.Tag = "v2"
		cfg.Generation++
		driveLifecycle(t, r, cfg, c, "", func() bool {
			return settled(cfg) && cfg.Status.Upgrade.Installed.Images["koku"] == "quay.io/test/koku:v2"
		})
		assertObserved(t, cfg, "after a completed upgrade")
	})

	t.Run("spec edited while an operation runs converges on the next ordinary pass", func(t *testing.T) {
		r, cfg, c := start(t)
		cfg.Spec.CostManagement.API.Image.Tag = "v2"
		cfg.Generation++
		driveLifecycle(t, r, cfg, c, "", func() bool {
			return cfg.Status.Upgrade.Operation != nil && cfg.Status.Upgrade.Operation.Stage == cost.UpgradeStageMigrating
		})
		// A non-revision edit made while the frozen operation executes.
		cfg.Spec.CostManagement.DataRetentionMonths = 8
		cfg.Generation++
		driveLifecycle(t, r, cfg, c, "", func() bool { return settled(cfg) })
		observed := cfg.Status.ObservedGeneration
		if observed > cfg.Generation {
			t.Fatalf("observedGeneration %d is ahead of generation %d", observed, cfg.Generation)
		}
		t.Logf("operation closed with observedGeneration %d, generation %d", observed, cfg.Generation)
		// Whether or not the completing pass observed the live generation, the very
		// next ordinary pass records it (reconcileStack stamps it before any phase
		// runs), and the CMSC then settles on it.
		if _, err := r.reconcile(context.Background(), cfg); err != nil {
			t.Fatal(err)
		}
		if cfg.Status.Upgrade.Operation != nil || cfg.Status.ObservedGeneration != cfg.Generation {
			t.Fatalf("next ordinary pass: op=%v observedGeneration=%d, want none and %d", cfg.Status.Upgrade.Operation, cfg.Status.ObservedGeneration, cfg.Generation)
		}
		driveLifecycle(t, r, cfg, c, "", func() bool { return settled(cfg) })
		assertObserved(t, cfg, "after the ordinary pass settled")
	})

	t.Run("failed downgrade recovered by a bound retry", func(t *testing.T) {
		r, cfg, c := start(t)
		cfg.Spec.CostManagement.API.Image.Tag = "downgrade"
		cfg.Generation++
		driveLifecycle(t, r, cfg, c, ":downgrade", func() bool {
			return cfg.Status.Upgrade.Operation != nil && cfg.Status.Upgrade.Operation.Stage == cost.UpgradeStageRecoveryRequired
		})
		cfg.Spec.CostManagement.API.Image.Tag = "v1"
		cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: cfg.Status.Upgrade.Operation.ID, RequestID: "clear-hold", Action: cost.RecoveryRetry}
		cfg.Generation++
		driveLifecycle(t, r, cfg, c, "", func() bool { return settled(cfg) })
		assertObserved(t, cfg, "after a bound retry")
	})
}

// childSnapshot records resourceVersion per object so a pass that writes any
// operator-managed child (even a no-op Update) is detected.
func childSnapshot(t *testing.T, c client.Client, namespace string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, list := range []client.ObjectList{
		&appsv1.DeploymentList{}, &appsv1.StatefulSetList{}, &batchv1.JobList{}, &batchv1.CronJobList{},
		&corev1.ConfigMapList{}, &corev1.ServiceList{}, &corev1.SecretList{}, &corev1.ServiceAccountList{},
	} {
		if err := c.List(context.Background(), list, client.InNamespace(namespace)); err != nil {
			t.Fatal(err)
		}
		items, err := apimeta.ExtractList(list)
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range items {
			obj := item.(client.Object)
			out[fmt.Sprintf("%T/%s", obj, obj.GetName())] = obj.GetResourceVersion()
		}
	}
	return out
}

// COST-8548: the operator-assisted snapshot-restore order documented in
// docs/design/application-upgrades.md: pause -> stop writers by hand -> restore
// the database (outside the operator) -> delete the migration receipts -> resume.
// While paused the operator writes nothing and does not revert the manual stop;
// the first pass after resume only PLANS the quiesced replay (no child write), so
// nothing scales the applications back up or touches the restored schema before
// the replay, and the migration Job is recreated only while the applications are
// still at zero.
func TestPausedRestoreResumePlansQuiescedReplayBeforeAnyChildWrite(t *testing.T) {
	r, cfg, c := lifecyclePlatformWithClient(t, func(scheme *runtime.Scheme, _ ...client.Object) client.Client {
		return fake.NewClientBuilder().
			WithScheme(scheme).
			WithStatusSubresource(&cost.CostManagementServiceConfig{}, &appsv1.Deployment{}, &appsv1.StatefulSet{}).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, _ client.Patch, _ ...client.PatchOption) error {
					return applyAsCreateOrUpdate(ctx, c, obj)
				},
			}).Build()
	})
	// A scheduled writer: the Keycloak sync CronJob.
	cfg.Spec.RBAC.KeycloakSync = cost.KeycloakSyncSpec{Enabled: true, ClientSecretRef: cost.SecretKeyRef{Name: "kc-sync", Key: "client-secret"}}
	if err := c.Create(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kc-sync", Namespace: cfg.Namespace}, Data: map[string][]byte{"client-secret": []byte("secret")}}); err != nil {
		t.Fatal(err)
	}
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil && cfg.Status.Upgrade.Operation == nil
	})
	installed := cfg.Status.Upgrade.Installed.ID
	name := resources.NameKokuMigration(cfg)
	stampJobReceipts(t, c, cfg.Namespace)
	key := client.ObjectKey{Namespace: cfg.Namespace, Name: cfg.Name}

	// The CR as the API server holds it, then paused (step 1).
	stored := cfg.DeepCopy()
	stored.ResourceVersion = ""
	stored.Finalizers = []string{finalizerName}
	stored.Annotations = map[string]string{pauseAnnotation: annotationTrue}
	if err := c.Create(context.Background(), stored); err != nil {
		t.Fatal(err)
	}
	reconcileStored := func() {
		t.Helper()
		if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: key}); err != nil {
			t.Fatal(err)
		}
	}
	setPaused := func(paused bool) {
		t.Helper()
		live := &cost.CostManagementServiceConfig{}
		if err := c.Get(context.Background(), key, live); err != nil {
			t.Fatal(err)
		}
		if paused {
			live.Annotations = map[string]string{pauseAnnotation: annotationTrue}
		} else {
			live.Annotations = nil
		}
		if err := c.Update(context.Background(), live); err != nil {
			t.Fatal(err)
		}
	}
	reconcileStored()

	// Step 2: stop the writers by hand — every operator-managed application
	// Deployment, and every operator-managed CronJob.
	deployments := &appsv1.DeploymentList{}
	if err := c.List(context.Background(), deployments, client.InNamespace(cfg.Namespace)); err != nil {
		t.Fatal(err)
	}
	stopped := 0
	serving := map[string]int32{}
	for i := range deployments.Items {
		d := &deployments.Items[i]
		if d.Labels["app.kubernetes.io/component"] == componentCache {
			continue
		}
		if d.Spec.Replicas != nil {
			serving[d.Name] = *d.Spec.Replicas
		}
		d.Spec.Replicas = new(int32(0))
		if err := c.Update(context.Background(), d); err != nil {
			t.Fatal(err)
		}
		markDeploymentReady(t, c, cfg.Namespace, d.Name)
		stopped++
	}
	cronjobs := &batchv1.CronJobList{}
	if err := c.List(context.Background(), cronjobs, client.InNamespace(cfg.Namespace)); err != nil {
		t.Fatal(err)
	}
	for i := range cronjobs.Items {
		cronjobs.Items[i].Spec.Suspend = new(true)
		if err := c.Update(context.Background(), &cronjobs.Items[i]); err != nil {
			t.Fatal(err)
		}
	}
	if stopped == 0 {
		t.Fatal("precondition: no application Deployments were stopped")
	}
	// Step 3 happens outside the operator. Step 4: delete the receipts.
	jobs := &batchv1.JobList{}
	if err := c.List(context.Background(), jobs, client.InNamespace(cfg.Namespace)); err != nil {
		t.Fatal(err)
	}
	for i := range jobs.Items {
		if err := c.Delete(context.Background(), &jobs.Items[i]); err != nil {
			t.Fatal(err)
		}
	}

	// Paused: repeated passes write no child, do not revert the stop, plan nothing.
	before := childSnapshot(t, c, cfg.Namespace)
	for range 3 {
		reconcileStored()
	}
	if !reflect.DeepEqual(before, childSnapshot(t, c, cfg.Namespace)) {
		t.Fatal("a paused CMSC wrote or recreated a child resource")
	}
	paused := &cost.CostManagementServiceConfig{}
	if err := c.Get(context.Background(), key, paused); err != nil {
		t.Fatal(err)
	}
	if !apimeta.IsStatusConditionTrue(paused.Status.Conditions, cost.ConditionPaused) || paused.Status.Upgrade.Operation != nil {
		t.Fatalf("paused CMSC must report Paused and plan nothing: op=%v", paused.Status.Upgrade.Operation)
	}

	// Step 5: resume. The first pass plans the replay and writes no child.
	setPaused(false)
	before = childSnapshot(t, c, cfg.Namespace)
	reconcileStored()
	resumed := &cost.CostManagementServiceConfig{}
	if err := c.Get(context.Background(), key, resumed); err != nil {
		t.Fatal(err)
	}
	op := resumed.Status.Upgrade.Operation
	if op == nil || op.Stage != cost.UpgradeStageQuiescing {
		t.Fatalf("the first pass after resume must plan a Quiescing operation, got %+v", op)
	}
	pending := apimeta.FindStatusCondition(resumed.Status.Conditions, cost.ConditionSchemaUpToDate)
	if pending == nil || pending.Status != metav1.ConditionFalse || pending.Reason != "MigrationPending" {
		t.Fatalf("SchemaUpToDate = %+v, want False/MigrationPending", pending)
	}
	if !reflect.DeepEqual(before, childSnapshot(t, c, cfg.Namespace)) {
		t.Fatal("the planning pass wrote or recreated a child resource before the replay was journaled")
	}
	if apimeta.IsStatusConditionTrue(resumed.Status.Conditions, cost.ConditionPaused) {
		t.Fatal("Paused must be cleared on resume")
	}

	// Continue from the persisted status: the Job comes back only with the
	// applications still at zero and the schedules still suspended.
	resumed.DeepCopyInto(cfg)
	driveLifecycle(t, r, cfg, c, "", func() bool { return jobExists(c, cfg.Namespace, name) })
	assertWritersStopped := func(when string) {
		t.Helper()
		if err := c.List(context.Background(), deployments, client.InNamespace(cfg.Namespace)); err != nil {
			t.Fatal(err)
		}
		for _, d := range deployments.Items {
			if d.Labels["app.kubernetes.io/component"] == componentCache {
				continue
			}
			if d.Spec.Replicas == nil || *d.Spec.Replicas != 0 {
				t.Fatalf("%s: %s is not at zero replicas", when, d.Name)
			}
		}
		if err := c.List(context.Background(), cronjobs, client.InNamespace(cfg.Namespace)); err != nil {
			t.Fatal(err)
		}
		for _, j := range cronjobs.Items {
			if j.Spec.Suspend == nil || !*j.Spec.Suspend {
				t.Fatalf("%s: CronJob %s is not suspended", when, j.Name)
			}
		}
	}
	assertWritersStopped("when the replay Job was recreated")
	if isOriginalReceipt(t, c, cfg.Namespace, name) {
		t.Fatal("the replay Job must be a new object")
	}

	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil
	})
	if cfg.Status.Upgrade.Installed.ID != installed {
		t.Fatal("the replay must not change the installed application revision")
	}
	if err := c.List(context.Background(), deployments, client.InNamespace(cfg.Namespace)); err != nil {
		t.Fatal(err)
	}
	for _, d := range deployments.Items {
		if want, ok := serving[d.Name]; ok && (d.Spec.Replicas == nil || *d.Spec.Replicas != want) {
			t.Fatalf("%s replicas = %v, want its pre-maintenance %d after the replay", d.Name, d.Spec.Replicas, want)
		}
	}
	if err := c.List(context.Background(), cronjobs, client.InNamespace(cfg.Namespace)); err != nil {
		t.Fatal(err)
	}
	if len(cronjobs.Items) == 0 {
		t.Fatal("precondition: the stack must have operator-managed CronJobs")
	}
	for _, j := range cronjobs.Items {
		if j.Spec.Suspend != nil && *j.Spec.Suspend {
			t.Fatalf("CronJob %s is still suspended after the replay", j.Name)
		}
	}
	serves := 0
	for _, want := range serving {
		if want > 0 {
			serves++
		}
	}
	if serves == 0 {
		t.Fatal("precondition: some application Deployment must have been serving before maintenance")
	}
}

// COST-8548: a Retry that is not image-only (schema mutation was possible)
// drains the applications first (Recovering -> Quiescing -> Migrating), but the
// migration step only recreates Jobs that are failed, missing or whose execution
// identity changed. Completed, matching receipts are kept: Retry is not a
// guaranteed migration replay. docs/design/application-upgrades.md relies on this.
func TestRetryAfterSchemaRiskDrainsButKeepsCompletedMatchingReceipts(t *testing.T) {
	r, cfg, c := lifecyclePlatform(t)
	driveLifecycle(t, r, cfg, c, "", func() bool {
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil && cfg.Status.Upgrade.Operation == nil
	})
	receipts := stampJobReceipts(t, c, cfg.Namespace)
	installed := cfg.Status.Upgrade.Installed
	cfg.Status.Upgrade.Operation = &cost.UpgradeOperation{
		ID: "held-after-schema-risk", TargetGeneration: cfg.Generation, Source: installed.DeepCopy(), Target: *installed.DeepCopy(),
		Stage: cost.UpgradeStageRecoveryRequired, SchemaMutationPossible: true, StartedAt: metav1.Now(), StageStartedAt: metav1.Now(),
	}
	cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: "held-after-schema-risk", RequestID: "retry-1", Action: cost.RecoveryRetry}
	cfg.Generation++

	seen := map[string]bool{}
	driveLifecycle(t, r, cfg, c, "", func() bool {
		if op := cfg.Status.Upgrade.Operation; op != nil {
			seen[op.Stage] = true
			if op.RecoveryImageOnly {
				t.Fatal("a Retry after recorded schema risk must not be image-only")
			}
		}
		return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil
	})
	for _, stage := range []string{cost.UpgradeStageRecovering, cost.UpgradeStageQuiescing, cost.UpgradeStageMigrating} {
		if !seen[stage] {
			t.Fatalf("Retry did not pass through %s (saw %v)", stage, seen)
		}
	}
	for _, name := range receipts {
		if !isOriginalReceipt(t, c, cfg.Namespace, name) {
			t.Fatalf("Retry recreated completed, matching migration Job %s", name)
		}
	}
}

// COST-8548: for a HELD operation the receipt-deletion shortcut alone does
// nothing (reconcile routes to advanceUpgrade, not to the receipt check); the
// replay needs an operation-bound Retry submitted after the completed Jobs are
// deleted. With the Jobs deleted the Retry is not image-only (a missing receipt
// forces a refresh), so it drains, passes Quiescing/Migrating and recreates the
// Jobs. The contrast: the same held operation with the receipts still in place
// is image-only and replays nothing. docs/design/application-upgrades.md.
func TestHeldOperationBoundRetryAfterReceiptDeletionReplaysMigration(t *testing.T) {
	for _, stage := range []string{cost.UpgradeStageRecoveryRequired, cost.UpgradeStageRolledBack} {
		hold := func(t *testing.T) (*CostManagementServiceConfigReconciler, *cost.CostManagementServiceConfig, client.Client, []string) {
			t.Helper()
			r, cfg, c := lifecyclePlatform(t)
			driveLifecycle(t, r, cfg, c, "", func() bool {
				return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Installed != nil && cfg.Status.Upgrade.Operation == nil
			})
			receipts := stampJobReceipts(t, c, cfg.Namespace)
			if len(receipts) == 0 {
				t.Fatal("precondition: migration receipts must exist")
			}
			installed := cfg.Status.Upgrade.Installed
			// No schema mutation recorded and identical source/target migration
			// identities: exactly the case where an image-only Retry skips the replay.
			cfg.Status.Upgrade.Operation = &cost.UpgradeOperation{
				ID: "held", TargetGeneration: cfg.Generation, Source: installed.DeepCopy(), Target: *installed.DeepCopy(),
				Stage: stage, StartedAt: metav1.Now(), StageStartedAt: metav1.Now(),
			}
			return r, cfg, c, receipts
		}
		retry := func(cfg *cost.CostManagementServiceConfig) {
			cfg.Spec.Upgrade.Recovery = &cost.UpgradeRecoveryRequest{OperationID: "held", RequestID: "retry-1", Action: cost.RecoveryRetry}
			cfg.Generation++
		}

		t.Run(stage+"/receipts kept: image-only, nothing replays", func(t *testing.T) {
			r, cfg, c, receipts := hold(t)
			retry(cfg)
			if _, err := r.reconcile(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			if op := cfg.Status.Upgrade.Operation; op == nil || op.Stage != cost.UpgradeStageRollingOut || !op.RecoveryImageOnly {
				t.Fatalf("Retry with matching receipts must be image-only, going straight to RollingOut: %+v", op)
			}
			driveLifecycle(t, r, cfg, c, "", func() bool {
				return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil
			})
			for _, name := range receipts {
				if !isOriginalReceipt(t, c, cfg.Namespace, name) {
					t.Fatalf("image-only Retry recreated migration Job %s", name)
				}
			}
		})

		t.Run(stage+"/receipts deleted: bound Retry replays", func(t *testing.T) {
			r, cfg, c, receipts := hold(t)
			// Deleting the receipts alone leaves the operation held and replays nothing.
			for _, name := range receipts {
				if err := c.Delete(context.Background(), getMigrationJob(t, c, cfg.Namespace, name)); err != nil {
					t.Fatal(err)
				}
			}
			for range 3 {
				if _, err := r.reconcile(context.Background(), cfg); err != nil {
					t.Fatal(err)
				}
			}
			if op := cfg.Status.Upgrade.Operation; op == nil || op.Stage != stage {
				t.Fatalf("receipt deletion alone must leave the held operation in %s: %+v", stage, op)
			}
			for _, name := range receipts {
				if jobExists(c, cfg.Namespace, name) {
					t.Fatalf("migration Job %s was recreated without a bound Retry", name)
				}
			}

			retry(cfg)
			seen := map[string]bool{}
			driveLifecycle(t, r, cfg, c, "", func() bool {
				if op := cfg.Status.Upgrade.Operation; op != nil {
					seen[op.Stage] = true
					if op.RecoveryImageOnly {
						t.Fatal("a Retry after the receipts were deleted must not be image-only")
					}
				}
				return cfg.Status.Phase == cost.PhaseReady && cfg.Status.Upgrade.Operation == nil
			})
			for _, want := range []string{cost.UpgradeStageRecovering, cost.UpgradeStageQuiescing, cost.UpgradeStageMigrating} {
				if !seen[want] {
					t.Fatalf("Retry did not pass through %s (saw %v)", want, seen)
				}
			}
			for _, name := range receipts {
				if isOriginalReceipt(t, c, cfg.Namespace, name) {
					t.Fatalf("migration Job %s was not recreated", name)
				}
			}
		})
	}
}

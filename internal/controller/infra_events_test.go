package controller

import (
	"context"
	"net"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apimeta "k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

// listenLocal returns a reachable TCP port on localHost for TCP probes.
func listenLocal(t *testing.T) int32 {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort(localHost, "0"))
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	return int32(ln.Addr().(*net.TCPAddr).Port)
}

// byoiCfg builds a fully external (BYOI) CR with the given DB / cache ports on
// localHost. Port 1 is reserved, so probes to it fail.
func byoiCfg(dbPort, cachePort int32) *costv1alpha1.CostManagementServiceConfig {
	return &costv1alpha1.CostManagementServiceConfig{
		ObjectMeta: metav1.ObjectMeta{Name: testCRName, Namespace: testNamespace},
		Spec: costv1alpha1.CostManagementServiceConfigSpec{
			Database: costv1alpha1.DatabaseConfig{Host: localHost, Port: dbPort, SecretName: testDBSecret},
			Cache:    costv1alpha1.CacheConfig{Host: localHost, Port: cachePort},
		},
	}
}

func newInfraEventsReconciler(t *testing.T) *CostManagementServiceConfigReconciler {
	t.Helper()
	scheme := testScheme(t)
	databaseSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: testDBSecret, Namespace: testNamespace},
		Data:       costOnlyDBSecretData(),
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(databaseSecret).Build()
	return &CostManagementServiceConfigReconciler{
		Client:   c,
		Scheme:   scheme,
		Recorder: record.NewFakeRecorder(100),
	}
}

// infraPass runs the infrastructure and validation stages exactly as phases()
// wires them for one reconcile pass.
func infraPass(t *testing.T, r *CostManagementServiceConfigReconciler, cfg *costv1alpha1.CostManagementServiceConfig) {
	t.Helper()
	for i, phase := range r.dependencyValidationPhases(context.Background(), cfg) {
		if _, err := phase(); err != nil {
			t.Fatalf("infrastructure stage %d: %v", i, err)
		}
	}
}

func assertConditionStable(t *testing.T, cfg *costv1alpha1.CostManagementServiceConfig, condType string, status metav1.ConditionStatus, reason string, since metav1.Time) {
	t.Helper()
	c := apimeta.FindStatusCondition(cfg.Status.Conditions, condType)
	if c == nil || c.Status != status || c.Reason != reason || !c.LastTransitionTime.Equal(&since) {
		t.Errorf("expected stable %s=%s %s since %s, got %+v", condType, status, reason, since, c)
	}
}

// An unreachable external database or cache must not produce an Event storm:
// the infrastructure stage used to claim DatabaseReady/CacheReady=True
// (ExternalDatabase/ExternalCache) on every pass and validation flipped it back
// to False, defeating both the InfrastructureReady and DependencyFailed
// transition guards.
func TestExternalDependencyOutage_NoEventStorm(t *testing.T) {
	cases := []struct {
		name      string
		condType  string
		reason    string
		dbPort    func(*testing.T) int32
		cachePort func(*testing.T) int32
	}{
		{"database", costv1alpha1.ConditionDatabaseReady, reasonDatabaseUnreachable,
			func(*testing.T) int32 { return 1 }, listenLocal},
		{"cache", costv1alpha1.ConditionCacheReady, reasonCacheUnreachable,
			listenLocal, func(*testing.T) int32 { return 1 }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newInfraEventsReconciler(t)
			cfg := byoiCfg(tc.dbPort(t), tc.cachePort(t))

			infraPass(t, r, cfg)
			since := apimeta.FindStatusCondition(cfg.Status.Conditions, tc.condType).LastTransitionTime
			infraPass(t, r, cfg)
			infraPass(t, r, cfg)

			events := drainEvents(r)
			if got := countEvents(events, "DependencyFailed"); got != 1 {
				t.Errorf("DependencyFailed events = %d, want 1 (outage start only): %v", got, events)
			}
			if got := countEvents(events, "InfrastructureReady"); got != 0 {
				t.Errorf("InfrastructureReady events = %d, want 0 during the outage: %v", got, events)
			}
			assertConditionStable(t, cfg, tc.condType, metav1.ConditionFalse, tc.reason, since)
		})
	}
}

// Recovering external dependencies emit InfrastructureReady exactly once, and
// a healthy steady state emits nothing further.
func TestExternalDependencyRecovery_InfrastructureReadyOnce(t *testing.T) {
	r := newInfraEventsReconciler(t)
	cachePort := listenLocal(t)
	cfg := byoiCfg(1, cachePort)

	infraPass(t, r, cfg)
	drainEvents(r)

	cfg.Spec.Database.Port = listenLocal(t)
	infraPass(t, r, cfg)
	infraPass(t, r, cfg)

	events := drainEvents(r)
	if got := countEvents(events, "InfrastructureReady"); got != 1 {
		t.Errorf("InfrastructureReady events = %d, want 1 on recovery: %v", got, events)
	}
	if got := countEvents(events, "DependencyFailed"); got != 0 {
		t.Errorf("DependencyFailed events = %d, want 0 after recovery: %v", got, events)
	}
	db := apimeta.FindStatusCondition(cfg.Status.Conditions, costv1alpha1.ConditionDatabaseReady)
	if db == nil || db.Status != metav1.ConditionTrue || db.Reason != "DatabaseReachable" {
		t.Errorf("expected DatabaseReady=True DatabaseReachable, got %+v", db)
	}
}

// A validation-blocked pass keeps the pipeline stopped and emits no
// InfrastructureReady even when the stage before it succeeded.
func TestDependencyValidationPhases_BlockedValidationStopsPipeline(t *testing.T) {
	r := newInfraEventsReconciler(t)
	cfg := byoiCfg(1, listenLocal(t))

	phases := r.dependencyValidationPhases(context.Background(), cfg)
	if len(phases) != 1 {
		t.Fatalf("expected one external dependency validation stage, got %d", len(phases))
	}
	result, err := runPhases(phases)
	if err != nil {
		t.Fatalf("runPhases: %v", err)
	}
	if result.RequeueAfter != requeueSlow {
		t.Errorf("expected validation to block with requeueSlow, got %+v", result)
	}
	if got := countEvents(drainEvents(r), "InfrastructureReady"); got != 0 {
		t.Errorf("InfrastructureReady events = %d, want 0 while blocked", got)
	}
}

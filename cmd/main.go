package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
	"sigs.k8s.io/controller-runtime/pkg/log/zap"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
	"github.com/project-koku/koku-service-operator/internal/controller"
	"github.com/project-koku/koku-service-operator/internal/fips"
	"github.com/project-koku/koku-service-operator/internal/release"
	"github.com/project-koku/koku-service-operator/internal/resources"
)

var (
	scheme   = runtime.NewScheme()
	setupLog = ctrl.Log.WithName("setup")
)

func init() {
	utilruntime.Must(clientgoscheme.AddToScheme(scheme))
	utilruntime.Must(costv1alpha1.AddToScheme(scheme))
	_ = appsv1.AddToScheme(scheme)
	_ = batchv1.AddToScheme(scheme)
	_ = corev1.AddToScheme(scheme)
}

// serviceAccountNamespacePath is the in-cluster namespace file. Tests override
// it so inCluster() can be exercised without a real kubelet mount.
var serviceAccountNamespacePath = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

// inCluster reports whether the process is running inside a pod. Presence of
// the SA namespace file is the signal — not its contents. AllNamespaces must
// not treat that file as the watch namespace (that would pin OLM AllNamespaces
// installs to the operator pod NS).
func inCluster() bool {
	_, err := os.Stat(serviceAccountNamespacePath)
	return err == nil
}

// watchNamespace returns a namespace to pin the informer cache, or "" to
// watch all namespaces (AllNamespaces — the product install mode).
//
//   - WATCH_NAMESPACE set: pin to that namespace (OLMv0 Own/Single escape
//     hatch; not advertised in the CSV).
//   - In-cluster, WATCH_NAMESPACE empty: watch all (OLMv0 AllNamespaces
//     OperatorGroup and OLMv1 ClusterExtension with no watchNamespace).
//   - Out-of-cluster: NAMESPACE pins the cache for laptop `make run`.
//
// BYOI infrastructure may live in other namespaces; the operator connects to
// it via CR fields and does not own those namespaces.
func watchNamespace() string {
	if ns := strings.TrimSpace(os.Getenv("WATCH_NAMESPACE")); ns != "" {
		return ns
	}
	if inCluster() {
		return ""
	}
	return strings.TrimSpace(os.Getenv("NAMESPACE"))
}

// resolveWatchNamespace is the process-start decision on cache scope, and it
// fails closed on the one dangerous case: out-of-cluster with no namespace pin.
// watchNamespace() returns "" for two situations it cannot distinguish — the
// legitimate in-cluster AllNamespaces mode (scoped by the ClusterRoleBinding),
// and an unpinned laptop run. The latter would list and watch *every* namespace
// through the developer kubeconfig (typically cluster-admin), the opposite of
// least privilege, so the process must refuse to start there. Empty is allowed
// only in-cluster.
func resolveWatchNamespace() (string, error) {
	ns := watchNamespace()
	if ns == "" && !inCluster() {
		return "", fmt.Errorf("refusing to start out-of-cluster with no namespace pin: an empty watch namespace would list and watch every namespace via the local kubeconfig. Set NAMESPACE=<ns> (e.g. NAMESPACE=cost-onprem make run) or WATCH_NAMESPACE=<ns>; empty means AllNamespaces only when running in-cluster")
	}
	return ns, nil
}

// managerSyncPeriod bounds how long a *deleted* operator-managed Secret can
// stay missing. The manager does not watch Secrets (see SetupWithManager), so
// deletion recovery relies on the periodic resync rather than an informer event.
const managerSyncPeriod = time.Hour

// cacheOptionsForNamespace pins DefaultNamespaces when ns is set. Empty ns
// is cluster-wide cache (AllNamespaces).
func cacheOptionsForNamespace(ns string) cache.Options {
	syncPeriod := managerSyncPeriod
	opts := cache.Options{SyncPeriod: &syncPeriod}
	if ns != "" {
		opts.DefaultNamespaces = map[string]cache.Config{ns: {}}
	}
	return opts
}

func main() {
	var (
		metricsAddr      string
		probeAddr        string
		leaderElect      bool
		leaderElectionID string
		developmentMode  bool
		operatorImage    string
		fipsStatus       bool
	)

	flag.StringVar(&metricsAddr, "metrics-bind-address", ":8080", "Address for the metrics endpoint.")
	flag.BoolVar(&fipsStatus, "fips-status", false, "Print runtime FIPS mode and module version as JSON, then exit.")
	flag.StringVar(&probeAddr, "health-probe-bind-address", ":8081", "Address for health probes.")
	flag.BoolVar(&leaderElect, "leader-elect", false, "Enable leader election for controller manager.")
	flag.StringVar(&leaderElectionID, "leader-election-id", "costmanagementserviceconfigs.service.costmanagement.openshift.io", "Leader election resource ID.")
	flag.BoolVar(&developmentMode, "dev", false, "Development mode: skip registering admission webhooks (no TLS certs required) and enable zap development logging. Do not pass on in-cluster Deployments.")
	// --operator-image is the fully-qualified image reference for this operator pod.
	// It is used as the image for wait-for init containers so no separate image is needed.
	// Set it to match the registry and tag in your environment:
	//   --operator-image=quay.io/my-org/koku-service-operator:v1.2.3
	// In OLM deployments the CSV injects this via the Deployment args.
	// Local: IMG=... make run  (Makefile passes --operator-image=$(IMG) and --dev).
	flag.StringVar(&operatorImage, "operator-image", "", "operator image used for init containers (registry/name:tag)")
	opts := zap.Options{}
	opts.BindFlags(flag.CommandLine)
	flag.Parse()
	if fipsStatus {
		if err := fips.WriteStatus(os.Stdout); err != nil {
			_, _ = fmt.Fprintln(os.Stderr, "error writing FIPS status:", err)
			os.Exit(1)
		}
		return
	}
	// DevelopmentMode must be set after Parse — flag defaults are false until then.
	opts.Development = developmentMode

	if operatorImage == "" {
		_, _ = fmt.Fprintln(os.Stderr, "error: --operator-image is required")
		_, _ = fmt.Fprintln(os.Stderr, "  Used as the image for wait-for init containers on Jobs.")
		_, _ = fmt.Fprintln(os.Stderr, "  Examples:")
		_, _ = fmt.Fprintln(os.Stderr, "    IMG=quay.io/project-koku/koku-service-operator:v0.0.1 make run")
		_, _ = fmt.Fprintln(os.Stderr, "    go run ./cmd/main.go --dev --operator-image=quay.io/.../koku-service-operator:tag")
		_, _ = fmt.Fprintln(os.Stderr, "  In-cluster lab: IMG=... ./scripts/deploy-incluster.sh <ns> (passes the flag for you).")
		os.Exit(1)
	}
	resources.OperatorImage = operatorImage

	ctrl.SetLogger(zap.New(zap.UseFlagOptions(&opts)))
	releaseImages, err := release.Current()
	if err != nil {
		setupLog.Error(err, "invalid embedded application release bundle")
		os.Exit(1)
	}

	ns, err := resolveWatchNamespace()
	if err != nil {
		_, _ = fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
	if ns == "" {
		setupLog.Info("AllNamespaces: watching CostManagementServiceConfig in every namespace")
	} else {
		setupLog.Info("restricting informer cache to namespace", "namespace", ns)
	}

	mgr, err := ctrl.NewManager(ctrl.GetConfigOrDie(), ctrl.Options{
		Scheme: scheme,
		Cache:  cacheOptionsForNamespace(ns),
		// DisableFor Secret: the cached client would otherwise start a Secret
		// informer (list;watch cluster-wide) on first Get. Routing Secret reads
		// straight to the API server keeps the manager to get;create;update;
		// patch;delete on Secrets — no cluster-wide Secret list/watch.
		Client: client.Options{
			Cache: &client.CacheOptions{
				DisableFor: []client.Object{&corev1.Secret{}},
			},
		},
		Metrics:                metricsserver.Options{BindAddress: metricsAddr},
		HealthProbeBindAddress: probeAddr,
		LeaderElection:         leaderElect,
		LeaderElectionID:       leaderElectionID,
	})
	if err != nil {
		setupLog.Error(err, "unable to start manager")
		os.Exit(1)
	}

	if err = (&controller.CostManagementServiceConfigReconciler{
		Client:    mgr.GetClient(),
		APIReader: mgr.GetAPIReader(),
		Scheme:    mgr.GetScheme(),
		// GetEventRecorder (events.k8s.io API) has a different Eventf
		// signature; moving the reconciler to it is a follow-up.
		Recorder:      mgr.GetEventRecorderFor("koku-service-operator"), //nolint:staticcheck // SA1019, see above
		ReleaseImages: map[string]string(releaseImages),
	}).SetupWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create controller", "controller", "CostManagementServiceConfig")
		os.Exit(1)
	}

	if developmentMode {
		setupLog.Info("dev mode: skipping admission webhook registration (no TLS serving certs required)")
	} else if err = (&costv1alpha1.CostManagementServiceConfig{}).SetupWebhookWithManager(mgr); err != nil {
		setupLog.Error(err, "unable to create webhook", "webhook", "CostManagementServiceConfig")
		os.Exit(1)
	}

	if err := mgr.AddHealthzCheck("healthz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up health check")
		os.Exit(1)
	}
	if err := mgr.AddReadyzCheck("readyz", healthz.Ping); err != nil {
		setupLog.Error(err, "unable to set up ready check")
		os.Exit(1)
	}

	setupLog.Info("starting manager")
	if err := mgr.Start(ctrl.SetupSignalHandler()); err != nil {
		setupLog.Error(err, "problem running manager")
		os.Exit(1)
	}
}

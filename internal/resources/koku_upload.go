package resources

import (
	"math"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	cost "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

const (
	kokuUploadComponent   = "koku-upload"
	kokuUploadPath        = "/api/ingress/v1/upload"
	kokuUploadPort        = int32(8000)
	kokuUploadProbePort   = int32(9000)
	kokuUploadHealthPath  = "/readyz"
	kokuUploadWorkers     = int64(2)
	kokuUploadScratch     = "upload-scratch"
	kokuUploadScratchPath = "/tmp/koku-upload"
	kokuMultipartOverhead = int64(1 << 20)
)

// KokuUploadEnabled selects the experimental backend. Omitted values use Ingress.
func KokuUploadEnabled(cfg *cost.CostManagementServiceConfig) bool {
	return cfg.Spec.Ingress.Backend == cost.IngressBackendKoku
}

func NameKokuUpload(cfg *cost.CostManagementServiceConfig) string {
	return cfg.Name + "-" + kokuUploadComponent
}

// Use a startup probe for this loopback check. A periodic request to a sync
// Gunicorn worker could make busy but healthy upload pods flap out of service.
func kokuUploadStartupProbe() *corev1.Probe {
	const probe = `import http.client
import sys
connection = http.client.HTTPConnection("127.0.0.1", int(sys.argv[1]), timeout=2)
try:
    connection.request("HEAD", sys.argv[2])
    response = connection.getresponse()
    if response.status != 405 or response.getheader("Allow") != "POST":
        sys.exit("Koku image does not serve the direct upload endpoint")
finally:
    connection.close()
`
	return &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{Exec: &corev1.ExecAction{
			Command: []string{"python", "-c", probe, strconv.Itoa(int(kokuUploadPort)), kokuUploadPath},
		}},
		PeriodSeconds:    10,
		TimeoutSeconds:   4,
		FailureThreshold: 30,
	}
}

// KokuUploadDeployment runs the upload endpoint in its own serving processes.
func KokuUploadDeployment(cfg *cost.CostManagementServiceConfig) *appsv1.Deployment {
	image, _ := KokuImage(cfg)
	maxUpload := ingressUploadMaxBytes(cfg)
	knobs := ProfileKnobsFor(cfg)
	timeout, _ := time.ParseDuration(envoyDuration(cfg.Spec.Auth.Envoy.IngressTimeout, knobs.EnvoyIngressTimeout))
	seconds := int64(math.Ceil(timeout.Seconds()))

	env := append(KokuCommonEnv(cfg),
		EnvVal("API_PATH_PREFIX", "/api/cost-management"),
		EnvVal("MASU", "false"),
		EnvVal("ONPREM_DIRECT_UPLOAD", "true"),
		EnvVal("ONPREM_UPLOAD_MAX_BYTES", strconv.FormatInt(maxUpload, 10)),
		EnvVal("TMPDIR", kokuUploadScratchPath),
		EnvVal("PROMETHEUS_MULTIPROC_DIR", "/tmp"),
		EnvVal("GUNICORN_WORKERS", strconv.FormatInt(kokuUploadWorkers, 10)),
		EnvVal("GUNICORN_THREADS", "false"),
		EnvVal("REQUEST_SOFT_TIMEOUT", strconv.FormatInt(seconds+5, 10)),
		EnvVal("REQUEST_FAULTHANDLER_TIMEOUT", strconv.FormatInt(seconds+10, 10)),
		EnvVal("TIMEOUT", strconv.FormatInt(seconds+15, 10)),
		EnvVal("GRACEFUL_TIMEOUT", strconv.FormatInt(seconds+15, 10)),
	)
	d := deployment(cfg, NameKokuUpload(cfg), kokuUploadComponent, image, 1,
		ProfileResources(cfg, WorkloadIngress, cfg.Spec.Ingress.Resources), kokuAPIProbe("/livez"),
		kokuAPIProbe(kokuUploadHealthPath), env,
		[]string{"/bin/bash", "-c", "cd \"$APP_HOME\" && exec gunicorn -c gunicorn_conf.py --max-requests=1000 koku.wsgi"},
	)
	pod := &d.Spec.Template.Spec
	pod.TerminationGracePeriodSeconds = new(seconds + 20)
	container := &pod.Containers[0]
	container.StartupProbe = kokuUploadStartupProbe()
	container.Ports = []corev1.ContainerPort{
		{Name: "http", ContainerPort: kokuUploadPort},
		{Name: "health", ContainerPort: kokuUploadProbePort},
	}
	// Reserve enough temporary disk for both workers, including multipart
	// framing, without overflowing on a large explicit upload-size override.
	scratchBytes := int64(math.MaxInt64)
	if maxUpload <= scratchBytes/kokuUploadWorkers-kokuMultipartOverhead {
		scratchBytes = (maxUpload + kokuMultipartOverhead) * kokuUploadWorkers
	}
	pod.Volumes = append(pod.Volumes, corev1.Volume{Name: kokuUploadScratch, VolumeSource: corev1.VolumeSource{
		EmptyDir: &corev1.EmptyDirVolumeSource{SizeLimit: resource.NewQuantity(scratchBytes, resource.BinarySI)},
	}})
	container.VolumeMounts = append(container.VolumeMounts, corev1.VolumeMount{
		Name: kokuUploadScratch, MountPath: kokuUploadScratchPath,
	})
	return d
}

func KokuUploadService(cfg *cost.CostManagementServiceConfig) *corev1.Service {
	return &corev1.Service{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Service"},
		ObjectMeta: metav1.ObjectMeta{
			Name: NameKokuUpload(cfg), Namespace: cfg.Namespace, Labels: Labels(cfg, kokuUploadComponent),
		},
		Spec: corev1.ServiceSpec{
			Type:     corev1.ServiceTypeClusterIP,
			Selector: SelectorLabels(cfg, kokuUploadComponent),
			Ports: []corev1.ServicePort{
				{Name: "http", Port: kokuUploadPort, TargetPort: intstr.FromString("http")},
				{Name: "health", Port: kokuUploadProbePort, TargetPort: intstr.FromString("health")},
			},
		},
	}
}

func KokuUploadNetworkPolicy(cfg *cost.CostManagementServiceConfig) *networkingv1.NetworkPolicy {
	return netpol(cfg, NameKokuUpload(cfg), kokuUploadComponent, []networkingv1.NetworkPolicyIngressRule{
		podFrom(cfg, "gateway", kokuUploadPort),
		podFrom(cfg, "gateway", kokuUploadProbePort),
	})
}

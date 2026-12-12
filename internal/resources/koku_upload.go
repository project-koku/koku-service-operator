package resources

import (
	"math"
	"strconv"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	cost "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

const (
	kokuUploadPath       = "/api/ingress/v1/upload"
	kokuAPIPort          = int32(8000)
	kokuAPIHealthPort    = int32(9000)
	kokuUploadHealthPath = "/readyz"
	// kokuUploadGraceMargin leaves time for Gunicorn to finish an upload that
	// started just before shutdown, and for the pod to exit after it.
	kokuUploadGraceMargin = int64(20)
)

// ingressUploadMaxBytes is the compressed upload cap: the CR override, or the
// sizing profile value.
func ingressUploadMaxBytes(cfg *cost.CostManagementServiceConfig) int64 {
	if cfg.Spec.Ingress.MaxUploadSize != nil {
		return *cfg.Spec.Ingress.MaxUploadSize
	}
	return ProfileKnobsFor(cfg).MaxUploadSize
}

// kokuUploadTimeoutSeconds is the gateway's upload timeout, rounded up.
func kokuUploadTimeoutSeconds(cfg *cost.CostManagementServiceConfig) int64 {
	knobs := ProfileKnobsFor(cfg)
	timeout, _ := time.ParseDuration(envoyDuration(cfg.Spec.Auth.Envoy.IngressTimeout, knobs.EnvoyIngressTimeout))
	return int64(math.Ceil(timeout.Seconds()))
}

// kokuUploadEnv enables the endpoint and sets the compressed upload cap from the
// sizing profile or CR override. Gunicorn's graceful timeout covers an upload
// that is in flight when the pod stops.
func kokuUploadEnv(cfg *cost.CostManagementServiceConfig) []corev1.EnvVar {
	return []corev1.EnvVar{
		EnvVal("ONPREM_DIRECT_UPLOAD", "true"),
		EnvVal("ONPREM_UPLOAD_MAX_BYTES", strconv.FormatInt(ingressUploadMaxBytes(cfg), 10)),
		EnvVal("GRACEFUL_TIMEOUT", strconv.FormatInt(kokuUploadTimeoutSeconds(cfg)+kokuUploadGraceMargin/2, 10)),
	}
}

// Use a startup probe for this loopback check. A periodic request could make
// busy but healthy API pods flap out of service. The check makes a rollout to
// an image without the endpoint stall before the gateway switches to it.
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
			Command: []string{"python", "-c", probe, strconv.Itoa(int(kokuAPIPort)), kokuUploadPath},
		}},
		PeriodSeconds:    10,
		TimeoutSeconds:   4,
		FailureThreshold: 30,
	}
}

// withKokuUpload adds the upload capability check and extends the API pod's
// shutdown grace to the gateway's upload timeout. Call it after ApplicationRollout,
// which sets the default grace.
func withKokuUpload(cfg *cost.CostManagementServiceConfig, d *appsv1.Deployment) *appsv1.Deployment {
	pod := &d.Spec.Template.Spec
	if grace := kokuUploadTimeoutSeconds(cfg) + kokuUploadGraceMargin; pod.TerminationGracePeriodSeconds == nil ||
		*pod.TerminationGracePeriodSeconds < grace {
		pod.TerminationGracePeriodSeconds = &grace
	}
	pod.Containers[0].StartupProbe = kokuUploadStartupProbe()
	return d
}

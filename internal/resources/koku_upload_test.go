package resources

import (
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	cost "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

func TestKokuUploadDeployment(t *testing.T) {
	for _, tc := range []struct {
		name    string
		profile cost.Profile
		limit   *int64
		bytes   int64
		scratch int64
	}{
		{"small", cost.ProfileSmall, nil, 100 << 20, 202 << 20},
		{"large", cost.ProfileLarge, nil, 500 << 20, 1002 << 20},
		{"explicit", cost.ProfileLarge, new(int64(512 << 20)), 512 << 20, 1026 << 20},
		{"maximum", cost.ProfileLarge, new(int64(math.MaxInt64)), math.MaxInt64, math.MaxInt64},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ingressCfg()
			cfg.Spec.Profile = tc.profile
			cfg.Spec.Ingress.MaxUploadSize = tc.limit
			cfg.Spec.Auth.Envoy.IngressTimeout = "10m30.25s"
			dep := KokuUploadDeployment(cfg)
			pod := dep.Spec.Template.Spec
			c := pod.Containers[0]
			image, _ := KokuImage(cfg)
			if c.Image != image || dep.Name != NameKokuUpload(cfg) || *dep.Spec.Replicas != 1 {
				t.Fatalf("wrong upload workload: %s, %s, replicas %d", dep.Name, c.Image, *dep.Spec.Replicas)
			}
			gotEnv := map[string]string{}
			for _, v := range c.Env {
				gotEnv[v.Name] = v.Value
			}
			for name, want := range map[string]string{
				"ONPREM": "True", "ONPREM_DIRECT_UPLOAD": "true",
				"ONPREM_UPLOAD_MAX_BYTES": strconv.FormatInt(tc.bytes, 10), "TMPDIR": kokuUploadScratchPath,
				"GUNICORN_WORKERS": "2", "GUNICORN_THREADS": "false",
				"REQUEST_SOFT_TIMEOUT": "636", "TIMEOUT": "646",
			} {
				if got := gotEnv[name]; got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
			}
			if *pod.TerminationGracePeriodSeconds != 651 {
				t.Errorf("pod shutdown grace = %d, want 651", *pod.TerminationGracePeriodSeconds)
			}
			if c.StartupProbe == nil || c.StartupProbe.Exec == nil {
				t.Fatal("missing startup capability check")
			}
			probe := c.StartupProbe.Exec.Command
			if len(probe) != 5 || probe[3] != "8000" || probe[4] != "/api/ingress/v1/upload" ||
				!strings.Contains(probe[2], "response.status != 405") || !strings.Contains(probe[2], `getheader("Allow") != "POST"`) {
				t.Errorf("incorrect upload startup probe: %q", probe)
			}
			if c.ReadinessProbe.HTTPGet.Path != "/readyz" || c.ReadinessProbe.HTTPGet.Port.IntVal != 9000 {
				t.Fatal("readiness should use the probe server")
			}
			for _, v := range pod.Volumes {
				if v.Name == kokuUploadScratch && v.EmptyDir != nil && v.EmptyDir.SizeLimit.Value() == tc.scratch {
					return
				}
			}
			t.Errorf("pod has no bounded %d-byte upload scratch volume", tc.scratch)
		})
	}
}

func TestKokuUploadIsolationAndRollout(t *testing.T) {
	cfg := ingressCfg()
	deployments := func() []*appsv1.Deployment { return ApplicationDeployments(cfg) }
	has := func(name string) bool {
		return slices.ContainsFunc(deployments(), func(d *appsv1.Deployment) bool { return d.Name == name })
	}
	if has(NameKokuUpload(cfg)) {
		t.Fatal("default rollout should use Ingress")
	}
	cfg.Spec.Ingress.Backend = cost.IngressBackendKoku
	for _, name := range []string{NameKokuUpload(cfg), NameIngress(cfg), NameListener(cfg)} {
		if !has(name) {
			t.Errorf("opt-in rollout omitted %s", name)
		}
	}

	svc, policy := KokuUploadService(cfg), KokuUploadNetworkPolicy(cfg)
	want := KokuUploadDeployment(cfg).Spec.Selector.MatchLabels
	if !reflect.DeepEqual(svc.Spec.Selector, want) || !reflect.DeepEqual(policy.Spec.PodSelector.MatchLabels, want) {
		t.Fatal("Service and policy should select only the upload pods")
	}
	if svc.Spec.Type != corev1.ServiceTypeClusterIP {
		t.Fatalf("upload Service is externally exposed as %s", svc.Spec.Type)
	}
	if len(svc.Spec.Ports) != 2 || svc.Spec.Ports[0].Port != 8000 || svc.Spec.Ports[1].Port != 9000 {
		t.Fatalf("upload Service ports = %+v", svc.Spec.Ports)
	}
	if len(policy.Spec.Ingress) != 2 {
		t.Fatalf("upload policy ingress rules = %+v", policy.Spec.Ingress)
	}
	for i, port := range []int32{8000, 9000} {
		rule := policy.Spec.Ingress[i]
		if len(rule.Ports) != 1 || rule.Ports[0].Port.IntVal != port ||
			len(rule.From) != 1 || rule.From[0].NamespaceSelector != nil || rule.From[0].IPBlock != nil ||
			rule.From[0].PodSelector == nil ||
			!reflect.DeepEqual(rule.From[0].PodSelector.MatchLabels, SelectorLabels(cfg, "gateway")) {
			t.Errorf("upload port %d should allow only the gateway, got %+v", port, rule)
		}
	}
}

package resources

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"

	cost "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

func envMap(c corev1.Container) map[string]string {
	env := map[string]string{}
	for _, v := range c.Env {
		env[v.Name] = v.Value
	}
	return env
}

func TestKokuAPIDeployment_DefaultBackendIsUnchanged(t *testing.T) {
	cfg := ingressCfg()
	dep := KokuAPIDeployment(cfg)
	c := dep.Spec.Template.Spec.Containers[0]
	if _, ok := envMap(c)["ONPREM_DIRECT_UPLOAD"]; ok {
		t.Error("the Ingress backend must not enable the direct upload endpoint")
	}
	if c.StartupProbe != nil {
		t.Error("the Ingress backend must not add the upload startup probe")
	}
	if *dep.Spec.Replicas != ProfileReplicas(cfg, WorkloadKokuAPI, nil) {
		t.Errorf("replicas = %d, want the profile default", *dep.Spec.Replicas)
	}
	if *dep.Spec.Template.Spec.TerminationGracePeriodSeconds != 60 {
		t.Errorf("shutdown grace = %d, want the application default 60", *dep.Spec.Template.Spec.TerminationGracePeriodSeconds)
	}
}

func TestKokuAPIDeployment_ServesDirectUploads(t *testing.T) {
	for _, tc := range []struct {
		name     string
		profile  cost.Profile
		limit    *int64
		replicas *int32
		bytes    int64
		want     int32
	}{
		// want 0 means one replica more than the profile default.
		{"small", cost.ProfileSmall, nil, nil, 100 << 20, 0},
		{"large", cost.ProfileLarge, nil, nil, 500 << 20, 0},
		{"explicit size and replicas", cost.ProfileLarge, new(int64(512 << 20)), new(int32(3)), 512 << 20, 3},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := ingressCfg()
			cfg.Spec.Profile = tc.profile
			cfg.Spec.Ingress.Backend = cost.IngressBackendKoku
			cfg.Spec.Ingress.MaxUploadSize = tc.limit
			cfg.Spec.CostManagement.API.Replicas = tc.replicas
			cfg.Spec.Auth.Envoy.IngressTimeout = "10m30.25s"
			if tc.want == 0 {
				tc.want = ProfileReplicas(cfg, WorkloadKokuAPI, nil) + 1
			}
			dep := KokuAPIDeployment(cfg)
			pod := dep.Spec.Template.Spec
			c := pod.Containers[0]
			if *dep.Spec.Replicas != tc.want {
				t.Errorf("replicas = %d, want %d", *dep.Spec.Replicas, tc.want)
			}
			env := envMap(c)
			for name, want := range map[string]string{
				"ONPREM_DIRECT_UPLOAD":    "true",
				"ONPREM_UPLOAD_MAX_BYTES": strconv.FormatInt(tc.bytes, 10),
				"GRACEFUL_TIMEOUT":        "641",
				"GUNICORN_THREADS":        "4",
				"MASU":                    "false",
			} {
				if got := env[name]; got != want {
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
		})
	}
}

func TestKokuAPIDeployment_CREnvOverridesUploadEnv(t *testing.T) {
	cfg := ingressCfg()
	cfg.Spec.Ingress.Backend = cost.IngressBackendKoku
	cfg.Spec.CostManagement.API.Env = map[string]string{"GRACEFUL_TIMEOUT": "900"}
	if got := envMap(KokuAPIDeployment(cfg).Spec.Template.Spec.Containers[0])["GRACEFUL_TIMEOUT"]; got != "900" {
		t.Errorf("GRACEFUL_TIMEOUT = %q, want the CR override", got)
	}
}

func TestKokuAPINetworkPolicy_UploadBackend(t *testing.T) {
	cfg := ingressCfg()
	rules := func() []networkingv1.NetworkPolicyIngressRule { return KokuAPINetworkPolicy(cfg).Spec.Ingress }
	legacy := rules()
	cfg.Spec.Ingress.Backend = cost.IngressBackendKoku
	direct := rules()
	if len(direct) != len(legacy)+1 || !reflect.DeepEqual(direct[:len(legacy)], legacy) {
		t.Fatalf("the upload backend should only add the gateway probe rule, got %+v", direct)
	}
	added := direct[len(legacy)]
	if len(added.Ports) != 1 || added.Ports[0].Port.IntVal != kokuAPIHealthPort ||
		len(added.From) != 1 || added.From[0].NamespaceSelector != nil || added.From[0].IPBlock != nil ||
		added.From[0].PodSelector == nil ||
		!reflect.DeepEqual(added.From[0].PodSelector.MatchLabels, SelectorLabels(cfg, "gateway")) {
		t.Errorf("probe port should allow only the gateway, got %+v", added)
	}
	for _, rule := range direct {
		if rule.Ports[0].Port.IntVal != kokuAPIPort {
			continue
		}
		for _, peer := range rule.From {
			if peer.PodSelector == nil || peer.NamespaceSelector != nil || peer.IPBlock != nil {
				t.Errorf("API port admits a peer outside the instance's pods: %+v", peer)
			}
		}
	}
	want := KokuAPIDeployment(cfg).Spec.Selector.MatchLabels
	if !reflect.DeepEqual(KokuAPINetworkPolicy(cfg).Spec.PodSelector.MatchLabels, want) {
		t.Fatal("policy should select the API pods")
	}
}

func TestKokuUploadUsesExistingDeployments(t *testing.T) {
	cfg := ingressCfg()
	names := func() []string {
		deployments := ApplicationDeployments(cfg)
		out := make([]string, 0, len(deployments))
		for _, d := range deployments {
			out = append(out, d.Name)
		}
		return out
	}
	legacy := names()
	cfg.Spec.Ingress.Backend = cost.IngressBackendKoku
	if direct := names(); !slices.Equal(direct, legacy) {
		t.Fatalf("the upload backend changed the Deployment set: %v -> %v", legacy, direct)
	}
	for _, name := range []string{NameKokuAPI(cfg), NameIngress(cfg), NameListener(cfg)} {
		if !slices.ContainsFunc(ApplicationDeployments(cfg), func(d *appsv1.Deployment) bool { return d.Name == name }) {
			t.Errorf("opt-in rollout omitted %s", name)
		}
	}
}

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
			cfg := testCfg()
			cfg.Spec.Profile = tc.profile
			cfg.Spec.Ingress.MaxUploadSize = tc.limit
			cfg.Spec.CostManagement.API.Replicas = tc.replicas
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
				"GUNICORN_THREADS":        "4",
				"MASU":                    "false",
			} {
				if got := env[name]; got != want {
					t.Errorf("%s = %q, want %q", name, got, want)
				}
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

func TestKokuAPIDeployment_UploadTimeout(t *testing.T) {
	for _, tc := range []struct {
		name            string
		profile         cost.Profile
		timeout, perTry string
		wantGraceful    string
		wantGrace       int64
	}{
		{"small", cost.ProfileSmall, "", "", "190", 200},
		{"large", cost.ProfileLarge, "", "", "610", 620},
		{"per try only", cost.ProfileSmall, "", "30s", "190", 200},
		{"override rounded up", cost.ProfileSmall, "10m30.25s", "1m", "641", 651},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testCfg()
			cfg.Spec.Profile = tc.profile
			cfg.Spec.Auth.Envoy.UploadTimeout = tc.timeout
			cfg.Spec.Auth.Envoy.UploadPerTryTimeout = tc.perTry
			pod := KokuAPIDeployment(cfg).Spec.Template.Spec
			if got := envMap(pod.Containers[0])["GRACEFUL_TIMEOUT"]; got != tc.wantGraceful {
				t.Errorf("GRACEFUL_TIMEOUT = %q, want %q", got, tc.wantGraceful)
			}
			if pod.TerminationGracePeriodSeconds == nil {
				t.Fatal("missing pod termination grace period")
			}
			if got := *pod.TerminationGracePeriodSeconds; got != tc.wantGrace {
				t.Errorf("pod shutdown grace = %d, want %d", got, tc.wantGrace)
			}
		})
	}
}

func TestKokuAPIDeployment_CREnvOverridesUploadEnv(t *testing.T) {
	cfg := testCfg()
	cfg.Spec.CostManagement.API.Env = map[string]string{"GRACEFUL_TIMEOUT": "900"}
	if got := envMap(KokuAPIDeployment(cfg).Spec.Template.Spec.Containers[0])["GRACEFUL_TIMEOUT"]; got != "900" {
		t.Errorf("GRACEFUL_TIMEOUT = %q, want the CR override", got)
	}
}

func TestKokuAPINetworkPolicy_UploadReadiness(t *testing.T) {
	cfg := testCfg()
	direct := KokuAPINetworkPolicy(cfg).Spec.Ingress
	var gatewayProbe *networkingv1.NetworkPolicyIngressRule
	for i := range direct {
		rule := &direct[i]
		if len(rule.Ports) != 1 || rule.Ports[0].Port.IntVal != kokuAPIHealthPort {
			continue
		}
		if len(rule.From) == 1 && rule.From[0].PodSelector != nil &&
			reflect.DeepEqual(rule.From[0].PodSelector.MatchLabels, SelectorLabels(cfg, "gateway")) {
			gatewayProbe = rule
		}
	}
	if gatewayProbe == nil || gatewayProbe.From[0].NamespaceSelector != nil || gatewayProbe.From[0].IPBlock != nil {
		t.Fatalf("the probe port should admit the gateway pods for upload readiness, got %+v", direct)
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

func TestApplicationDeploymentsHaveNoKafkaOrIngressWorkloads(t *testing.T) {
	cfg := testCfg()
	deployments := ApplicationDeployments(cfg)
	has := func(name string) bool {
		return slices.ContainsFunc(deployments, func(d *appsv1.Deployment) bool { return d.Name == name })
	}
	if !has(NameKokuAPI(cfg)) {
		t.Errorf("the upload-serving Koku API is missing from %d Deployments", len(deployments))
	}
	for _, name := range []string{cfg.Name + "-ingress", cfg.Name + "-koku-listener"} {
		if has(name) {
			t.Errorf("retired Deployment %s is still managed", name)
		}
	}
}

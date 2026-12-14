package v1alpha1

import (
	"context"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// SetupWebhookWithManager registers the mutating and validating webhooks.
func (c *CostManagementServiceConfig) SetupWebhookWithManager(mgr ctrl.Manager) error {
	return ctrl.NewWebhookManagedBy(mgr, c).
		WithDefaulter(c).
		WithValidator(c).
		Complete()
}

// +kubebuilder:webhook:path=/mutate-service-costmanagement-openshift-io-v1alpha1-costmanagementserviceconfig,mutating=true,failurePolicy=fail,sideEffects=None,groups=service.costmanagement.openshift.io,resources=costmanagementserviceconfigs,verbs=create;update,versions=v1alpha1,name=mcostmanagementserviceconfig.kb.io,admissionReviewVersions=v1

var _ admission.Defaulter[*CostManagementServiceConfig] = &CostManagementServiceConfig{}

// Default implements admission.Defaulter.
// spec.profile and spec.monitoring.enabled are already defaulted via CRD OpenAPI markers.
// dataRetentionMonths defaulting will be added when COST-7678 G3 (#16) merges.
func (c *CostManagementServiceConfig) Default(context.Context, *CostManagementServiceConfig) error {
	return nil
}

// +kubebuilder:webhook:path=/validate-service-costmanagement-openshift-io-v1alpha1-costmanagementserviceconfig,mutating=false,failurePolicy=fail,sideEffects=None,groups=service.costmanagement.openshift.io,resources=costmanagementserviceconfigs,verbs=create;update,versions=v1alpha1,name=vcostmanagementserviceconfig.kb.io,admissionReviewVersions=v1

var _ admission.Validator[*CostManagementServiceConfig] = &CostManagementServiceConfig{}

// ValidateCreate implements admission.Validator.
func (c *CostManagementServiceConfig) ValidateCreate(_ context.Context, obj *CostManagementServiceConfig) (admission.Warnings, error) {
	return obj.admissionWarnings(), obj.validateCostManagementServiceConfig()
}

// ValidateUpdate implements admission.Validator.
func (c *CostManagementServiceConfig) ValidateUpdate(_ context.Context, _, newObj *CostManagementServiceConfig) (admission.Warnings, error) {
	return newObj.admissionWarnings(), newObj.validateCostManagementServiceConfig()
}

func (c *CostManagementServiceConfig) admissionWarnings() admission.Warnings {
	return append(c.deprecationWarnings(), c.uiEnvoyWarnings()...)
}

// envoyMinorTag matches the Envoy minor version in upstream image tags such as
// v1.32.13 or distroless-v1.38.2.
var envoyMinorTag = regexp.MustCompile(`v1\.(\d+)`)

// uiEnvoyWarnings flags gateway images known to predate Envoy 1.39, which the
// UI auth sidecar needs (oauth2 end_session, refresh token, deny redirect). An
// explicit image overrides the release image under every image policy.
func (c *CostManagementServiceConfig) uiEnvoyWarnings() admission.Warnings {
	img := c.Spec.Auth.Envoy.Image
	tooOld := strings.HasSuffix(img.Repository, "/proxyv2-rhel9")
	if strings.HasSuffix(img.Repository, "envoyproxy/envoy") {
		if m := envoyMinorTag.FindStringSubmatch(img.Tag); m != nil {
			if minor, err := strconv.Atoi(m[1]); err == nil && minor < 39 {
				tooOld = true
			}
		}
	}
	if !tooOld {
		return nil
	}
	return admission.Warnings{"spec.auth.envoy.image predates Envoy 1.39, which the UI auth sidecar needs; " +
		"the UI will not start. Remove the override or use OSSM 3 istio-proxyv2-rhel9 (1.31.4 or later)"}
}

// deprecationWarnings flags settings that no longer take effect. The CRD
// defaults cookieExpire/cookieRefresh, so every CR carries them; only the
// image, which users set deliberately, is reported.
func (c *CostManagementServiceConfig) deprecationWarnings() admission.Warnings {
	img := c.Spec.UI.OAuthProxy.Image
	if img.Repository == "" && img.Tag == "" && img.Digest == "" {
		return nil
	}
	return admission.Warnings{"spec.ui.oauthProxy.image is deprecated and ignored: " +
		"the UI login runs in an Envoy sidecar that uses spec.auth.envoy.image"}
}

// ValidateDelete implements admission.Validator.
func (c *CostManagementServiceConfig) ValidateDelete(context.Context, *CostManagementServiceConfig) (admission.Warnings, error) {
	return nil, nil
}

func (c *CostManagementServiceConfig) validateCostManagementServiceConfig() error {
	allErrs := make(field.ErrorList, 0, 32)

	specPath := field.NewPath("spec")
	spec := &c.Spec

	allErrs = append(allErrs, validateKeycloakURL(specPath.Child("auth", "keycloak", "url"), spec.Auth.Keycloak.URL)...)
	allErrs = append(allErrs, validateResourceRequirements(specPath.Child("auth", "envoy", "resources"), spec.Auth.Envoy.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(specPath.Child("rbac", "api", "resources"), spec.RBAC.API.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(specPath.Child("rbac", "keycloakSync", "resources"), spec.RBAC.KeycloakSync.Resources)...)

	cm := specPath.Child("costManagement")
	allErrs = append(allErrs, validateResourceRequirements(cm.Child("api", "resources"), spec.CostManagement.API.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(cm.Child("masu", "resources"), spec.CostManagement.Masu.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(cm.Child("listener", "resources"), spec.CostManagement.Listener.Resources)...)

	workers := cm.Child("celery", "workers")
	w := spec.CostManagement.Celery.Workers
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("default", "resources"), w.Default.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("priority", "resources"), w.Priority.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("summary", "resources"), w.Summary.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("ocp", "resources"), w.OCP.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("costModel", "resources"), w.CostModel.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("refresh", "resources"), w.Refresh.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("hcs", "resources"), w.HCS.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("download", "resources"), w.Download.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("subsExtraction", "resources"), w.SubsExtraction.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(workers.Child("subsTransmission", "resources"), w.SubsTransmission.Resources)...)

	allErrs = append(allErrs, validateResourceRequirements(specPath.Child("ingress", "resources"), spec.Ingress.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(specPath.Child("ui", "oauthProxy", "resources"), spec.UI.OAuthProxy.Resources)...)
	allErrs = append(allErrs, validateResourceRequirements(specPath.Child("ui", "app", "resources"), spec.UI.App.Resources)...)

	// spec.auth.keycloak.url is validated by validateKeycloakURL above (scheme,
	// host, and required checks); no additional inline check is needed here.

	if spec.RBAC.KeycloakSync.Enabled && spec.RBAC.KeycloakSync.ClientSecretRef.Name == "" {
		allErrs = append(allErrs, field.Required(
			specPath.Child("rbac", "keycloakSync", "clientSecretRef", "name"),
			"is required when rbac.keycloakSync.enabled is true",
		))
	}

	if strings.TrimSpace(spec.ObjectStorage.SecretName) != "" {
		if strings.TrimSpace(spec.ObjectStorage.Endpoint) == "" {
			allErrs = append(allErrs, field.Required(specPath.Child("objectStorage", "endpoint"),
				"endpoint is required when objectStorage.secretName is set"))
		}
		if strings.TrimSpace(spec.ObjectStorage.Buckets.Koku) == "" {
			allErrs = append(allErrs, field.Required(specPath.Child("objectStorage", "buckets", "koku"),
				"koku is required when objectStorage.secretName is set"))
		}
		// buckets.ingress is optional: uploads inherit the koku bucket unless
		// a distinct upload bucket is set.
	}
	if len(allErrs) == 0 {
		return nil
	}

	return apierrors.NewInvalid(
		schema.GroupKind{Group: "service.costmanagement.openshift.io", Kind: "CostManagementServiceConfig"},
		c.Name,
		allErrs,
	)
}

const (
	keycloakURLRequiredMsg = "JWKS fetch URL required; operator does not auto-detect Keycloak"
	keycloakURLSchemeMsg   = "must start with http:// or https://"
	keycloakURLHostMsg     = "must include a host (http:// and https:// with no host are not valid)"
)

func validateKeycloakURL(fldPath *field.Path, raw string) field.ErrorList {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return field.ErrorList{field.Required(fldPath, keycloakURLRequiredMsg)}
	}
	if !strings.HasPrefix(trimmed, "http://") && !strings.HasPrefix(trimmed, "https://") {
		return field.ErrorList{field.Invalid(fldPath, raw, keycloakURLSchemeMsg)}
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" || parsed.Hostname() == "" {
		return field.ErrorList{field.Invalid(fldPath, raw, keycloakURLHostMsg)}
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return field.ErrorList{field.Invalid(fldPath, raw, keycloakURLSchemeMsg)}
	}
	return nil
}

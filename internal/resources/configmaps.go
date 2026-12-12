package resources

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

// AWSConfigMap builds the ConfigMap used by boto3 to configure S3 addressing.
func AWSConfigMap(cfg *costv1alpha1.CostManagementServiceConfig) *corev1.ConfigMap {
	style := cfg.Spec.ObjectStorage.S3.AddressingStyle
	if style == "" {
		style = "path"
	}
	region := S3Region(cfg)
	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameAWSConfigMap(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "cost-management"),
		},
		Data: map[string]string{
			"config": "[default]\nregion = " + region + "\ns3 =\n  signature_version = s3v4\n  addressing_style = " + style + "\n",
		},
	}
}

// CACombineConfigMap builds the ConfigMap with the combine-ca.sh helper script.
func CACombineConfigMap(cfg *costv1alpha1.CostManagementServiceConfig) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameCACombineConfigMap(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "cost-management"),
		},
		Data: map[string]string{
			"combine-ca.sh": `#!/bin/bash
set -e

if [ -f /etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem ]; then
  cat /etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem > /ca-output/ca-bundle.crt
elif [ -f /etc/ssl/certs/ca-bundle.crt ]; then
  cat /etc/ssl/certs/ca-bundle.crt > /ca-output/ca-bundle.crt
elif [ -f /etc/ssl/certs/ca-certificates.crt ]; then
  cat /etc/ssl/certs/ca-certificates.crt > /ca-output/ca-bundle.crt
else
  touch /ca-output/ca-bundle.crt
fi

if [ -f /var/run/secrets/kubernetes.io/serviceaccount/ca.crt ]; then
  echo "" >> /ca-output/ca-bundle.crt
  cat /var/run/secrets/kubernetes.io/serviceaccount/ca.crt >> /ca-output/ca-bundle.crt
fi

if [ -f /ca-source/service-ca.crt ] && [ -s /ca-source/service-ca.crt ]; then
  echo "" >> /ca-output/ca-bundle.crt
  cat /ca-source/service-ca.crt >> /ca-output/ca-bundle.crt
fi

for cert in /ca-extra/*.crt; do
  [ -f "$cert" ] && [ -s "$cert" ] || continue
  echo "" >> /ca-output/ca-bundle.crt
  cat "$cert" >> /ca-output/ca-bundle.crt
done

echo "CA bundle combined: $(grep -c 'BEGIN CERTIFICATE' /ca-output/ca-bundle.crt 2>/dev/null || echo 0) certificates"
`,
		},
	}
}

// ServiceCAConfigMap creates a placeholder ConfigMap for the cluster service CA.
// On OpenShift, this is populated by the service-ca-operator via an annotation.
func ServiceCAConfigMap(cfg *costv1alpha1.CostManagementServiceConfig) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"},
		ObjectMeta: metav1.ObjectMeta{
			Name:      NameServiceCAConfigMap(cfg),
			Namespace: cfg.Namespace,
			Labels:    Labels(cfg, "cost-management"),
			Annotations: map[string]string{
				// OpenShift service-ca-operator injects the cluster CA into this key.
				"service.beta.openshift.io/inject-cabundle": "true",
			},
		},
		Data: map[string]string{},
	}
}

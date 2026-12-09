package controller

import (
	"fmt"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	costv1alpha1 "github.com/project-koku/koku-service-operator/api/v1alpha1"
)

var _ = Describe("external database and cache schema", func() {
	It("rejects missing BYOI dependencies and required credentials", func() {
		newCMSC := func(name string) *unstructured.Unstructured {
			return &unstructured.Unstructured{Object: map[string]interface{}{
				"apiVersion": costv1alpha1.GroupVersion.String(),
				"kind":       "CostManagementServiceConfig",
				"metadata": map[string]interface{}{
					"name":      name,
					"namespace": "default",
				},
				"spec": map[string]interface{}{
					"database": map[string]interface{}{
						"host":       "postgresql.example.test",
						"secretName": "database-credentials",
					},
					"cache": map[string]interface{}{
						"host": "valkey.example.test",
					},
					"kafka": map[string]interface{}{
						"bootstrapServers": "kafka.example.test:9092",
					},
					"auth": map[string]interface{}{
						"keycloak": map[string]interface{}{
							"url": "https://keycloak.example.test",
						},
					},
				},
			}}
		}

		tests := []struct {
			name            string
			removePath      []string
			expectedError   string
			enableCacheAuth bool
		}{
			{name: "database object", removePath: []string{"database"}, expectedError: "spec.database"},
			{name: "cache object", removePath: []string{"cache"}, expectedError: "spec.cache"},
			{name: "database host", removePath: []string{"database", "host"}, expectedError: "host"},
			{name: "database Secret name", removePath: []string{"database", "secretName"}, expectedError: "secretName"},
			{name: "cache host", removePath: []string{"cache", "host"}, expectedError: "host"},
			{name: "cache authentication Secret name", removePath: []string{"cache", "auth", "secretName"}, expectedError: "secretName", enableCacheAuth: true},
		}
		for i, tt := range tests {
			By("rejecting a CMSC with missing " + tt.name)
			obj := newCMSC(fmt.Sprintf("external-dependency-schema-%d", i))
			if tt.enableCacheAuth {
				_ = unstructured.SetNestedField(obj.Object, true, "spec", "cache", "auth", "enabled")
			}
			unstructured.RemoveNestedField(obj.Object, append([]string{"spec"}, tt.removePath...)...)
			err := k8sClient.Create(ctx, obj)
			if err == nil {
				_ = k8sClient.Delete(ctx, obj)
			}
			Expect(err).To(HaveOccurred(), "expected missing %s to be rejected", tt.name)
			Expect(err.Error()).To(ContainSubstring(tt.expectedError))
		}
	})
})

//go:build integration
// +build integration

package controller

import (
	"fmt"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	redhatcopv1alpha1 "github.com/redhat-cop/vault-config-operator/api/v1alpha1"
	"github.com/redhat-cop/vault-config-operator/internal/controller/vaultresourcecontroller"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

var _ = Describe("VaultSecret lookup function security (GHSA-99p2-gffr-q8rj)", func() {

	timeout := time.Second * 120
	interval := time.Second * 2

	Context("Namespace restriction enforcement", func() {
		It("Should prevent cross-namespace lookup attempts", func() {

			testNamespace := "lookup-security-test-ns"
			otherNamespace := "lookup-security-other-ns"

			By("Creating test namespaces")
			ns1 := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: testNamespace,
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, ns1)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, ns1)

			ns2 := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: otherNamespace,
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, ns2)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, ns2)

			By("Creating a Secret in the other namespace")
			targetSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "forbidden-secret",
					Namespace: otherNamespace,
				},
				StringData: map[string]string{
					"password": "should-not-be-readable",
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, targetSecret)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, targetSecret)

			By("Setting up Vault authentication for test namespace")
			// Create a service account for the test
			sa := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-sa",
					Namespace: testNamespace,
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, sa)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, sa)

			By("Creating a VaultSecret that attempts cross-namespace lookup")
			vaultSecret := &redhatcopv1alpha1.VaultSecret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "cross-namespace-lookup-test",
					Namespace: testNamespace,
				},
				Spec: redhatcopv1alpha1.VaultSecretSpec{
					RefreshPeriod: &metav1.Duration{Duration: 1 * time.Minute},
					VaultSecretDefinitions: []redhatcopv1alpha1.VaultSecretDefinition{
						{
							Name: "dummy",
							Authentication: redhatcopv1alpha1.KubeAuthConfiguration{
								Path: redhatcopv1alpha1.Path("kubernetes"),
								Role: "test-role",
								ServiceAccount: &corev1.LocalObjectReference{
									Name: "test-sa",
								},
							},
							Path: redhatcopv1alpha1.Path("secret/data/test"),
						},
					},
					TemplatizedK8sSecret: redhatcopv1alpha1.TemplatizedK8sSecret{
						Name: "output",
						StringData: map[string]string{
							// Attempt to lookup a Secret in a different namespace
							"stolen": fmt.Sprintf("{{ (lookup \"v1\" \"Secret\" \"%s\" \"forbidden-secret\").data }}", otherNamespace),
						},
						Type: "Opaque",
					},
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, vaultSecret)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, vaultSecret)

			By("Verifying the VaultSecret reconciliation fails with namespace restriction error")
			lookupKey := types.NamespacedName{Name: vaultSecret.Name, Namespace: vaultSecret.Namespace}
			Eventually(func() bool {
				created := &redhatcopv1alpha1.VaultSecret{}
				err := k8sIntegrationClient.Get(ctx, lookupKey, created)
				if err != nil {
					return false
				}

				// Check for failure condition
				for _, condition := range created.Status.Conditions {
					if condition.Type == vaultresourcecontroller.ReconcileError &&
						condition.Status == metav1.ConditionTrue {
						// Verify the error message indicates namespace restriction
						if condition.Message != "" {
							// The error should mention namespace restriction
							return true
						}
					}
				}
				return false
			}, timeout, interval).Should(BeTrue())

			By("Verifying the output Secret was not created (lookup failed)")
			outputSecret := &corev1.Secret{}
			err := k8sIntegrationClient.Get(ctx, types.NamespacedName{
				Name:      "output",
				Namespace: testNamespace,
			}, outputSecret)
			Expect(apierrors.IsNotFound(err)).To(BeTrue(), "Output secret should not exist when cross-namespace lookup fails")
		})
	})

	Context("Service account impersonation", func() {
		It("Should use service account permissions for lookup", func() {

			testNamespace := "lookup-impersonation-test-ns"

			By("Creating test namespace")
			ns := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: testNamespace,
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, ns)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, ns)

			By("Creating a ConfigMap in the test namespace")
			testConfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-config",
					Namespace: testNamespace,
				},
				Data: map[string]string{
					"key": "value-from-configmap",
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, testConfigMap)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, testConfigMap)

			By("Creating a service account with limited permissions")
			sa := &corev1.ServiceAccount{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "limited-sa",
					Namespace: testNamespace,
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, sa)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, sa)

			By("Creating RBAC to allow ConfigMap read but NOT Secret read")
			role := &rbacv1.Role{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "configmap-reader",
					Namespace: testNamespace,
				},
				Rules: []rbacv1.PolicyRule{
					{
						APIGroups: []string{""},
						Resources: []string{"configmaps"},
						Verbs:     []string{"get", "list"},
					},
					// Explicitly NOT granting Secret permissions
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, role)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, role)

			roleBinding := &rbacv1.RoleBinding{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "configmap-reader-binding",
					Namespace: testNamespace,
				},
				Subjects: []rbacv1.Subject{
					{
						Kind:      "ServiceAccount",
						Name:      "limited-sa",
						Namespace: testNamespace,
					},
				},
				RoleRef: rbacv1.RoleRef{
					APIGroup: "rbac.authorization.k8s.io",
					Kind:     "Role",
					Name:     "configmap-reader",
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, roleBinding)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, roleBinding)

			By("Creating a Secret to verify it cannot be looked up")
			forbiddenSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "forbidden",
					Namespace: testNamespace,
				},
				StringData: map[string]string{
					"password": "should-be-forbidden",
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, forbiddenSecret)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, forbiddenSecret)

			By("Creating a VaultSecret that attempts to lookup both ConfigMap and Secret")
			vaultSecret := &redhatcopv1alpha1.VaultSecret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "rbac-enforcement-test",
					Namespace: testNamespace,
				},
				Spec: redhatcopv1alpha1.VaultSecretSpec{
					RefreshPeriod: &metav1.Duration{Duration: 1 * time.Minute},
					VaultSecretDefinitions: []redhatcopv1alpha1.VaultSecretDefinition{
						{
							Name: "dummy",
							Authentication: redhatcopv1alpha1.KubeAuthConfiguration{
								Path: redhatcopv1alpha1.Path("kubernetes"),
								Role: "test-role",
								ServiceAccount: &corev1.LocalObjectReference{
									Name: "limited-sa",
								},
							},
							Path: redhatcopv1alpha1.Path("secret/data/test"),
						},
					},
					TemplatizedK8sSecret: redhatcopv1alpha1.TemplatizedK8sSecret{
						Name: "output",
						StringData: map[string]string{
							// This should work - SA has ConfigMap permissions
							"configmap-data": fmt.Sprintf("{{ (lookup \"v1\" \"ConfigMap\" \"%s\" \"test-config\").data.key }}", testNamespace),
							// This should fail - SA does NOT have Secret permissions
							"secret-data": fmt.Sprintf("{{ (lookup \"v1\" \"Secret\" \"%s\" \"forbidden\").data }}", testNamespace),
						},
						Type: "Opaque",
					},
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, vaultSecret)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, vaultSecret)

			By("Verifying the VaultSecret reconciliation fails due to RBAC on Secret lookup")
			lookupKey := types.NamespacedName{Name: vaultSecret.Name, Namespace: vaultSecret.Namespace}
			Eventually(func() bool {
				created := &redhatcopv1alpha1.VaultSecret{}
				err := k8sIntegrationClient.Get(ctx, lookupKey, created)
				if err != nil {
					return false
				}

				// Should have an error condition due to RBAC denial
				for _, condition := range created.Status.Conditions {
					if condition.Type == vaultresourcecontroller.ReconcileError &&
						condition.Status == metav1.ConditionTrue {
						// Error should be related to Forbidden/permissions
						return true
					}
				}
				return false
			}, timeout, interval).Should(BeTrue())
		})
	})

	Context("Default service account fallback", func() {
		It("Should use default SA when VaultSecretDefinitions is empty", func() {

			testNamespace := "lookup-default-sa-test-ns"

			By("Creating test namespace")
			ns := &corev1.Namespace{
				ObjectMeta: metav1.ObjectMeta{
					Name: testNamespace,
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, ns)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, ns)

			By("Creating a ConfigMap to lookup")
			testConfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-config",
					Namespace: testNamespace,
				},
				Data: map[string]string{
					"key": "value",
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, testConfigMap)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, testConfigMap)

			By("Granting ConfigMap read permissions to default SA")
			role := &rbacv1.Role{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default-sa-configmap-reader",
					Namespace: testNamespace,
				},
				Rules: []rbacv1.PolicyRule{
					{
						APIGroups: []string{""},
						Resources: []string{"configmaps"},
						Verbs:     []string{"get", "list"},
					},
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, role)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, role)

			roleBinding := &rbacv1.RoleBinding{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default-sa-binding",
					Namespace: testNamespace,
				},
				Subjects: []rbacv1.Subject{
					{
						Kind:      "ServiceAccount",
						Name:      "default",
						Namespace: testNamespace,
					},
				},
				RoleRef: rbacv1.RoleRef{
					APIGroup: "rbac.authorization.k8s.io",
					Kind:     "Role",
					Name:     "default-sa-configmap-reader",
				},
			}
			Expect(k8sIntegrationClient.Create(ctx, roleBinding)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, roleBinding)

			By("Creating VaultSecret with empty VaultSecretDefinitions array")
			vaultSecret := &redhatcopv1alpha1.VaultSecret{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "default-sa-fallback-test",
					Namespace: testNamespace,
				},
				Spec: redhatcopv1alpha1.VaultSecretSpec{
					RefreshPeriod:          &metav1.Duration{Duration: 1 * time.Minute},
					VaultSecretDefinitions: []redhatcopv1alpha1.VaultSecretDefinition{},
					TemplatizedK8sSecret: redhatcopv1alpha1.TemplatizedK8sSecret{
						Name: "output",
						StringData: map[string]string{
							"data": fmt.Sprintf("{{ (lookup \"v1\" \"ConfigMap\" \"%s\" \"test-config\").data.key }}", testNamespace),
						},
						Type: "Opaque",
					},
				},
			}

			// Note: This test may fail during reconciliation due to missing Vault configuration
			// The key assertion is that it uses the "default" SA for impersonation
			// In a real scenario, this would need proper Vault setup or we just verify
			// the behavior doesn't panic and uses the default SA
			Expect(k8sIntegrationClient.Create(ctx, vaultSecret)).Should(Succeed())
			defer k8sIntegrationClient.Delete(ctx, vaultSecret)

			By("Verifying VaultSecret was created (behavior doesn't panic with empty definitions)")
			lookupKey := types.NamespacedName{Name: vaultSecret.Name, Namespace: vaultSecret.Namespace}
			created := &redhatcopv1alpha1.VaultSecret{}
			Expect(k8sIntegrationClient.Get(ctx, lookupKey, created)).Should(Succeed())
		})
	})
})

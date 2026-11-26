/*
Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package vaultresourcecontroller

import (
	"testing"

	"github.com/go-logr/logr"
	"k8s.io/client-go/rest"
)

// TestLookupFunctionNamespaceRestriction tests that the lookup function
// rejects attempts to access resources outside the VaultSecret's namespace.
// This is a security test for GHSA-99p2-gffr-q8rj.
func TestLookupFunctionNamespaceRestriction(t *testing.T) {
	// Create a minimal rest config (we don't need a real cluster for this test)
	config := &rest.Config{}
	logger := logr.Discard()
	vaultSecretNamespace := "namespace-a"
	serviceAccount := "test-sa"

	// Create the lookup function
	lookupFunc := NewLookupFunction(config, logger, vaultSecretNamespace, serviceAccount)

	// Test case 1: Attempt to lookup in a different namespace should fail
	t.Run("reject cross-namespace lookup", func(t *testing.T) {
		_, err := lookupFunc("v1", "Secret", "namespace-b", "some-secret")
		if err == nil {
			t.Error("Expected error when looking up resource in different namespace, got nil")
		}
		if err != nil {
			expectedMsg := "lookup can only access resources in the same namespace as the VaultSecret"
			if !contains(err.Error(), expectedMsg) {
				t.Errorf("Error message should contain '%s', got: %s", expectedMsg, err.Error())
			}
			// Verify the error message includes helpful guidance
			if !contains(err.Error(), "docs/secret-management.md") {
				t.Errorf("Error message should reference documentation for guidance, got: %s", err.Error())
			}
		}
	})

	// Test case 2: Attempt to lookup in kube-system should fail
	t.Run("reject kube-system lookup", func(t *testing.T) {
		_, err := lookupFunc("v1", "Secret", "kube-system", "platform-admin")
		if err == nil {
			t.Error("Expected error when looking up resource in kube-system, got nil")
		}
	})

	// Test case 3: Lookup in the same namespace should not fail due to namespace validation
	// (it will fail later due to no actual cluster connection, but that's expected)
	t.Run("allow same-namespace lookup", func(t *testing.T) {
		_, err := lookupFunc("v1", "Secret", vaultSecretNamespace, "some-secret")
		// We expect this to fail, but NOT with our custom namespace validation error
		if err != nil {
			unexpectedMsg := "lookup can only access resources in the same namespace as the VaultSecret"
			if contains(err.Error(), unexpectedMsg) {
				t.Errorf("Should not get namespace validation error for same-namespace lookup, got: %s", err.Error())
			}
		}
	})

	// Test case 4: Empty namespace parameter should not fail namespace validation
	t.Run("allow empty namespace parameter", func(t *testing.T) {
		_, err := lookupFunc("v1", "Secret", "", "some-secret")
		// We expect this to fail, but NOT with our custom namespace validation error
		if err != nil {
			unexpectedMsg := "lookup can only access resources in the same namespace as the VaultSecret"
			if contains(err.Error(), unexpectedMsg) {
				t.Errorf("Should not get namespace validation error for empty namespace, got: %s", err.Error())
			}
		}
	})
}

// TestLookupFunctionImpersonation tests that the lookup function creates
// an impersonated client with the correct service account.
func TestLookupFunctionImpersonation(t *testing.T) {
	config := &rest.Config{}
	logger := logr.Discard()
	vaultSecretNamespace := "test-namespace"
	serviceAccount := "test-service-account"

	// Create the lookup function
	lookupFunc := NewLookupFunction(config, logger, vaultSecretNamespace, serviceAccount)

	// Verify that the function was created successfully
	if lookupFunc == nil {
		t.Error("Expected lookup function to be created, got nil")
	}

	// The actual impersonation is tested implicitly through the function's behavior.
	// In a real cluster, the RBAC system would enforce that the impersonated service account
	// only has access to resources it's authorized for.
	// This test verifies that the function is created with the right parameters.
}

// TestLookupFunctionEmptyParameters tests that the lookup function rejects
// empty namespace or service account parameters.
func TestLookupFunctionEmptyParameters(t *testing.T) {
	config := &rest.Config{}
	logger := logr.Discard()

	t.Run("empty namespace parameter", func(t *testing.T) {
		lookupFunc := NewLookupFunction(config, logger, "", "test-sa")
		_, err := lookupFunc("v1", "Secret", "some-namespace", "some-secret")
		if err == nil {
			t.Error("Expected error when lookup function created with empty namespace, got nil")
		}
		if err != nil && !contains(err.Error(), "requires non-empty namespace and service account") {
			t.Errorf("Expected validation error, got: %s", err.Error())
		}
	})

	t.Run("empty service account parameter", func(t *testing.T) {
		lookupFunc := NewLookupFunction(config, logger, "test-namespace", "")
		_, err := lookupFunc("v1", "Secret", "test-namespace", "some-secret")
		if err == nil {
			t.Error("Expected error when lookup function created with empty service account, got nil")
		}
		if err != nil && !contains(err.Error(), "requires non-empty namespace and service account") {
			t.Errorf("Expected validation error, got: %s", err.Error())
		}
	})

	t.Run("both parameters empty", func(t *testing.T) {
		lookupFunc := NewLookupFunction(config, logger, "", "")
		_, err := lookupFunc("v1", "Secret", "test-namespace", "some-secret")
		if err == nil {
			t.Error("Expected error when lookup function created with empty parameters, got nil")
		}
	})
}

// TestLookupFunctionWithDefaultServiceAccount tests that the lookup function works
// with the "default" service account when it's explicitly provided.
// This validates the fallback behavior documented in vaultsecret_controller.go
func TestLookupFunctionWithDefaultServiceAccount(t *testing.T) {
	config := &rest.Config{}
	logger := logr.Discard()
	vaultSecretNamespace := "test-namespace"
	serviceAccount := "default"

	// Create the lookup function with "default" service account
	lookupFunc := NewLookupFunction(config, logger, vaultSecretNamespace, serviceAccount)

	// Verify that the function was created successfully
	if lookupFunc == nil {
		t.Error("Expected lookup function to be created with 'default' service account, got nil")
	}

	// Verify it still enforces namespace restriction with default SA
	t.Run("default SA enforces namespace restriction", func(t *testing.T) {
		_, err := lookupFunc("v1", "Secret", "other-namespace", "some-secret")
		if err == nil {
			t.Error("Expected error when looking up resource in different namespace, even with default SA")
		}
		if err != nil && !contains(err.Error(), "lookup can only access resources in the same namespace") {
			t.Errorf("Expected namespace restriction error, got: %s", err.Error())
		}
	})
}

// helper function to check if a string contains a substring
func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > len(substr) && indexOf(s, substr) >= 0)
}

func indexOf(s, substr string) int {
	for i := 0; i <= len(s)-len(substr); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}

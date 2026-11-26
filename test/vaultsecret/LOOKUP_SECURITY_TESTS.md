# VaultSecret Lookup Function Security Tests

These test cases validate the security fix for [GHSA-99p2-gffr-q8rj](https://github.com/redhat-cop/vault-config-operator/security/advisories/GHSA-99p2-gffr-q8rj).

## Security Vulnerability Background

Prior to this fix, the `lookup` function in VaultSecret templates used the operator's Kubernetes client which had cluster-wide permissions to read Secrets. This allowed any user who could create a VaultSecret in their namespace to read any Secret in any namespace by using the `lookup` function in the template.

## Security Fix

The fix implements two security controls:

1. **Service Account Impersonation**: The lookup function now creates a Kubernetes client that impersonates the service account specified in the `authentication.serviceAccount` field of the first VaultSecretDefinition. This ensures the lookup function only has the permissions of that service account.

2. **Namespace Restriction**: The lookup function validates that it can only access resources in the same namespace as the VaultSecret itself. Any attempt to access resources in a different namespace is rejected with an error.

## Test Cases

### lookup-security-test.yaml

This test demonstrates that the security fix prevents cross-namespace access:

- **Expected Result**: The VaultSecret should fail to reconcile because it attempts to look up a Secret in `kube-system` namespace from a VaultSecret in `test-namespace`.
- **Error Expected**: "lookup can only access resources in the same namespace as the VaultSecret"

### lookup-valid-test.yaml

This test demonstrates valid usage of the lookup function:

- **Expected Result**: The VaultSecret should successfully reconcile.
- **Behavior**: The lookup function can access ConfigMaps and Secrets in the same namespace (subject to RBAC permissions of the service account).

## Running the Tests

These are integration tests that require:
1. A running Kubernetes cluster
2. Vault configured with the appropriate roles
3. The vault-config-operator deployed

To test manually:

```bash
# Create a test namespace
kubectl create namespace test-namespace

# Create some test resources
kubectl create configmap app-config -n test-namespace --from-literal=key=value
kubectl create secret generic app-secret -n test-namespace --from-literal=password=secret

# Apply the valid test (should succeed)
kubectl apply -f lookup-valid-test.yaml

# Check the status
kubectl get vaultsecret lookup-valid-test -n test-namespace -o yaml

# Apply the security test (should fail)
kubectl apply -f lookup-security-test.yaml

# Check that it fails with the expected error
kubectl get vaultsecret lookup-security-test -n test-namespace -o yaml
# Look for the error in status.conditions
```

## Security Recommendations

When using the `lookup` function in VaultSecret templates:

1. Ensure the service account referenced in the first VaultSecretDefinition has minimal RBAC permissions.
2. Only grant the service account access to the specific resources it needs within its namespace.
3. Never grant cluster-wide permissions unless absolutely necessary.
4. Document which resources the VaultSecret's lookup function needs to access.

## Example RBAC for Lookup Function

```yaml
# ServiceAccount used in VaultSecret authentication
apiVersion: v1
kind: ServiceAccount
metadata:
  name: vaultsecret-sa
  namespace: my-namespace
---
# Role granting minimal permissions for lookup
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: vaultsecret-lookup-role
  namespace: my-namespace
rules:
  # Allow reading specific ConfigMaps
  - apiGroups: [""]
    resources: ["configmaps"]
    resourceNames: ["app-config"]
    verbs: ["get"]
  # Allow reading specific Secrets (use with caution)
  - apiGroups: [""]
    resources: ["secrets"]
    resourceNames: ["app-secret"]
    verbs: ["get"]
---
# RoleBinding
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: vaultsecret-lookup-binding
  namespace: my-namespace
subjects:
  - kind: ServiceAccount
    name: vaultsecret-sa
    namespace: my-namespace
roleRef:
  kind: Role
  name: vaultsecret-lookup-role
  apiGroup: rbac.authorization.k8s.io
```

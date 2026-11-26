# Security Fix for GHSA-99p2-gffr-q8rj

## Summary

Fixed a high-severity security vulnerability where VaultSecret template lookup allowed namespace users to read any Secret in the cluster with the operator's permissions.

## Vulnerability Description

The `lookup` function in VaultSecret templates used the operator's Kubernetes client which had cluster-wide permissions (`secrets: get, list` cluster-wide via ClusterRole `vault-config-operator-manager-role`). This allowed any user who could create a VaultSecret in their namespace to read any Secret in any namespace by using the `lookup` function in the output template.

### Impact

- **Severity**: High (CVSS:3.1/AV:N/AC:L/PR:L/UI:N/S:C/C:H/I:N/A:N - Score 7.7)
- **Affected Versions**: All versions up to and including v1.0.7
- **CWE**: CWE-863 (Incorrect Authorization)

### Attack Scenario

A user with permission to create VaultSecrets in namespace `tenant-a` could read Secrets from any namespace (e.g., `kube-system`, `cert-manager`, other tenant namespaces) by creating a VaultSecret with a template like:

```yaml
output:
  stringData:
    stolen: '{{ (lookup "v1" "Secret" "kube-system" "admin-token").data }}'
```

## Security Fix

The fix implements two layers of security:

### 1. Service Account Impersonation

The lookup function now creates a Kubernetes client that impersonates the service account specified in the `authentication.serviceAccount` field of the **first** VaultSecretDefinition in the `vaultSecretDefinitions` array.

**Code changes**:
- `AdvancedTemplateFuncMap()` now accepts `namespace` and `serviceAccount` parameters
- `NewLookupFunction()` creates an impersonated REST config:

```go
impersonatedConfig := rest.CopyConfig(config)
impersonatedConfig.Impersonate = rest.ImpersonationConfig{
    UserName: fmt.Sprintf("system:serviceaccount:%s:%s", namespace, serviceAccount),
}
```

### 2. Namespace Validation

The lookup function validates that it can only access resources in the same namespace as the VaultSecret itself:

```go
if namespace != "" && namespace != vaultSecretNamespace {
    return map[string]any{}, fmt.Errorf(
        "lookup can only access resources in the same namespace as the VaultSecret (%s), attempted to access namespace: %s",
        vaultSecretNamespace, namespace)
}
```

## Changes Made

### Code Changes

1. **internal/controller/vaultresourcecontroller/advanced-funcmap.go**:
   - Modified `AdvancedTemplateFuncMap()` to accept namespace and service account parameters
   - Modified `NewLookupFunction()` to implement impersonation and namespace validation

2. **internal/controller/vaultsecret_controller.go**:
   - Updated `formatK8sSecret()` to extract service account from first VaultSecretDefinition
   - Passes namespace and service account to `AdvancedTemplateFuncMap()`

### Tests

3. **internal/controller/vaultresourcecontroller/advanced-funcmap_security_test.go** (NEW):
   - Unit tests for namespace restriction
   - Tests for impersonation setup
   - Tests for cross-namespace access rejection

4. **test/vaultsecret/lookup-security-test.yaml** (NEW):
   - Integration test demonstrating blocked cross-namespace access

5. **test/vaultsecret/lookup-valid-test.yaml** (NEW):
   - Integration test demonstrating valid same-namespace access

6. **test/vaultsecret/LOOKUP_SECURITY_TESTS.md** (NEW):
   - Documentation for security tests
   - RBAC examples for secure lookup usage

### Documentation

7. **docs/secret-management.md**:
   - Added "Security Considerations for the lookup Function" section
   - Documented impersonation behavior
   - Documented namespace restriction
   - Provided secure usage examples

## Migration Guide

### For Cluster Administrators

No breaking changes for valid use cases. The lookup function continues to work for same-namespace lookups when the service account has appropriate RBAC permissions.

**Action Required**: Review existing VaultSecrets that use the `lookup` function:

1. **Identify VaultSecrets using lookup**: Find all VaultSecrets that use the lookup function before upgrading:
   ```bash
   kubectl get vaultsecrets --all-namespaces -o json | \
     jq -r '.items[] | select(.spec.output.stringData | tostring | contains("lookup")) | "\(.metadata.namespace)/\(.metadata.name)"'
   ```

2. **Review permissions**: Ensure the service account in the first VaultSecretDefinition has the necessary RBAC permissions for the resources being looked up.

3. **Remove cross-namespace lookups**: Any VaultSecret attempting to lookup resources in other namespaces must be modified, as these were security violations that will now be blocked.

### For VaultSecret Users

**Before (Insecure)**:
```yaml
spec:
  vaultSecretDefinitions:
    - authentication:
        serviceAccount:
          name: default
      name: vaultsecret
      path: test/kv/data
  output:
    stringData:
      # This would work but is now blocked
      stolen: '{{ (lookup "v1" "Secret" "kube-system" "admin").data }}'
```

**After (Secure)**:
```yaml
spec:
  vaultSecretDefinitions:
    - authentication:
        serviceAccount:
          name: my-service-account  # Must have RBAC for lookup
      name: vaultsecret
      path: test/kv/data
  output:
    stringData:
      # Only same-namespace lookup allowed
      config: '{{ (lookup "v1" "ConfigMap" "my-namespace" "config").data }}'
```

### Required RBAC

Create a ServiceAccount with minimal permissions for lookup:

```yaml
apiVersion: v1
kind: ServiceAccount
metadata:
  name: vaultsecret-lookup-sa
  namespace: my-namespace
---
apiVersion: rbac.authorization.k8s.io/v1
kind: Role
metadata:
  name: vaultsecret-lookup-role
  namespace: my-namespace
rules:
  - apiGroups: [""]
    resources: ["configmaps", "secrets"]
    resourceNames: ["specific-resource-name"]
    verbs: ["get"]
---
apiVersion: rbac.authorization.k8s.io/v1
kind: RoleBinding
metadata:
  name: vaultsecret-lookup-binding
  namespace: my-namespace
subjects:
  - kind: ServiceAccount
    name: vaultsecret-lookup-sa
roleRef:
  kind: Role
  name: vaultsecret-lookup-role
  apiGroup: rbac.authorization.k8s.io
```

## Security Best Practices

1. **Minimal RBAC**: Grant the service account only the minimum permissions needed
2. **Named Resources**: Use `resourceNames` in RBAC rules to restrict access to specific resources
3. **Namespace-scoped Roles**: Never use ClusterRoles for lookup service accounts unless cluster-scoped resource access is required
4. **Audit**: Review VaultSecrets regularly to ensure they follow security best practices
5. **Default Service Account**: If your VaultSecret has no `vaultSecretDefinitions` but uses `lookup` in templates, ensure the `default` service account in the namespace has appropriate RBAC permissions

## Implementation Notes

### Service Account Selection

The lookup function uses the service account from the **first** VaultSecretDefinition's `authentication.serviceAccount` field. If no VaultSecretDefinitions are configured, it falls back to the `default` service account in the VaultSecret's namespace.

This design:
- Maintains backward compatibility with VaultSecrets that use only static templates
- Provides predictable behavior when multiple VaultSecretDefinitions exist
- Requires explicit RBAC configuration for the lookup function's permissions

### Error Handling

The implementation includes:
- **Parameter validation**: Empty namespace or service account parameters are rejected early
- **Timeout protection**: 30-second timeout prevents hanging on unavailable API servers
- **Enhanced error messages**: Cross-namespace access attempts include clear guidance and documentation references
- **Audit logging**: Security-relevant events (impersonation usage, denied access) are logged at Info level

### Design Decisions

**Service Account Existence Validation**: The implementation does not validate that the service account exists before creating the impersonated client. This decision was made because:
- Kubernetes RBAC will return clear error messages if the service account doesn't exist
- Pre-validation would add an extra API call on every reconciliation
- Race conditions could occur (SA deleted between validation and use)
- The error message from RBAC is sufficient for troubleshooting

## Testing

Run the security tests:

```bash
# Unit tests
go test ./internal/controller/vaultresourcecontroller -v -run TestLookupFunction

# All tests
go test ./...
```

## Credits

- **Reporter**: [@oz9un](https://github.com/oz9un)
- **Advisory**: GHSA-99p2-gffr-q8rj
- **Fix**: Implemented service account impersonation and namespace restriction

## References

- [GHSA-99p2-gffr-q8rj](https://github.com/redhat-cop/vault-config-operator/security/advisories/GHSA-99p2-gffr-q8rj)
- [CWE-863: Incorrect Authorization](https://cwe.mitre.org/data/definitions/863.html)
- [Kubernetes RBAC Documentation](https://kubernetes.io/docs/reference/access-authn-authz/rbac/)
- [Kubernetes Impersonation](https://kubernetes.io/docs/reference/access-authn-authz/authentication/#user-impersonation)

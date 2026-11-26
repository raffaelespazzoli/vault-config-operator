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

/*
Concept pulled from Helm to match a known templating pattern
https://github.com/helm/helm/blob/master/pkg/engine/funcs.go
*/

package vaultresourcecontroller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"text/template"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/Masterminds/sprig/v3"
	"github.com/go-logr/logr"
	vaultutils "github.com/redhat-cop/vault-config-operator/api/v1alpha1/utils"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/yaml"
)

// AdvancedTemplateFuncMap to add Sprig and additional templating functions
// namespace and serviceAccount are used to create an impersonated client for the lookup function
// to prevent privilege escalation. The lookup function will only be able to access resources
// in the specified namespace using the permissions of the specified service account.
func AdvancedTemplateFuncMap(config *rest.Config, logger logr.Logger, namespace string, serviceAccount string) template.FuncMap {
	f := sprig.HermeticTxtFuncMap()
	// Removed these functions from the core Sprig package for security concerns
	delete(f, "env")
	delete(f, "expandenv")

	extra := template.FuncMap{
		"toToml":        toTOML,
		"toYaml":        toYAML,
		"fromYaml":      fromYAML,
		"fromYamlArray": fromYAMLArray,
		"toJson":        toJSON,
		"fromJson":      fromJSON,
		"fromJsonArray": fromJSONArray,

		// A variety of known templating functions that have not been implemented yet
		"include":  func(string, any) string { return "not implemented" },
		"tpl":      func(string, any) any { return "not implemented" },
		"required": func(string, any) (any, error) { return "not implemented", nil },
	}

	for k, v := range extra {
		f[k] = v
	}

	// Adding additional functionality found in Helm
	// The lookup function uses an impersonated client to prevent privilege escalation
	f["lookup"] = NewLookupFunction(config, logger, namespace, serviceAccount)

	// Add the `required` function here so we can use lintMode
	f["required"] = func(warn string, val any) (any, error) {
		if val == nil {
			return val, fmt.Errorf("%s", warn)
		} else if _, ok := val.(string); ok {
			if val == "" {
				return val, fmt.Errorf("%s", warn)
			}
		}
		return val, nil
	}

	return f
}

// toYAML takes an interface, marshals it to yaml, and returns a string. It will
// always return a string, even on marshal error (empty string).
//
// This is designed to be called from a template.
func toYAML(v any) string {
	data, err := yaml.Marshal(v)
	if err != nil {
		// Swallow errors inside of a template.
		return ""
	}
	return strings.TrimSuffix(string(data), "\n")
}

// fromYAML converts a YAML document into a map[string]any.
//
// This is not a general-purpose YAML parser, and will not parse all valid
// YAML documents. Additionally, because its intended use is within templates
// it tolerates errors. It will insert the returned error message string into
// m["Error"] in the returned map.
func fromYAML(str string) map[string]any {
	m := map[string]any{}

	if err := yaml.Unmarshal([]byte(str), &m); err != nil {
		m["Error"] = err.Error()
	}
	return m
}

// fromYAMLArray converts a YAML array into a []any.
//
// This is not a general-purpose YAML parser, and will not parse all valid
// YAML documents. Additionally, because its intended use is within templates
// it tolerates errors. It will insert the returned error message string as
// the first and only item in the returned array.
func fromYAMLArray(str string) []any {
	a := []any{}

	if err := yaml.Unmarshal([]byte(str), &a); err != nil {
		a = []any{err.Error()}
	}
	return a
}

// toTOML takes an interface, marshals it to toml, and returns a string. It will
// always return a string, even on marshal error (empty string).
//
// This is designed to be called from a template.
func toTOML(v any) string {
	b := bytes.NewBuffer(nil)
	e := toml.NewEncoder(b)
	err := e.Encode(v)
	if err != nil {
		return err.Error()
	}
	return b.String()
}

// toJSON takes an interface, marshals it to json, and returns a string. It will
// always return a string, even on marshal error (empty string).
//
// This is designed to be called from a template.
func toJSON(v any) string {
	data, err := json.Marshal(v)
	if err != nil {
		// Swallow errors inside of a template.
		return ""
	}
	return string(data)
}

// fromJSON converts a JSON document into a map[string]any.
//
// This is not a general-purpose JSON parser, and will not parse all valid
// JSON documents. Additionally, because its intended use is within templates
// it tolerates errors. It will insert the returned error message string into
// m["Error"] in the returned map.
func fromJSON(str string) map[string]any {
	m := make(map[string]any)

	if err := json.Unmarshal([]byte(str), &m); err != nil {
		m["Error"] = err.Error()
	}
	return m
}

// fromJSONArray converts a JSON array into a []any.
//
// This is not a general-purpose JSON parser, and will not parse all valid
// JSON documents. Additionally, because its intended use is within templates
// it tolerates errors. It will insert the returned error message string as
// the first and only item in the returned array.
func fromJSONArray(str string) []any {
	a := []any{}

	if err := json.Unmarshal([]byte(str), &a); err != nil {
		a = []any{err.Error()}
	}
	return a
}

type lookupFunc = func(apiversion string, resource string, namespace string, name string) (map[string]any, error)

// NewLookupFunction get information at runtime from cluster using an impersonated client
// The impersonation restricts the lookup to only access resources that the specified service account
// in the specified namespace can access, preventing privilege escalation.
func NewLookupFunction(config *rest.Config, logger logr.Logger, vaultSecretNamespace string, serviceAccountName string) lookupFunc {
	return func(apiversion string, resource string, namespace string, name string) (map[string]any, error) {
		var client dynamic.ResourceInterface

		// Validate required parameters
		if vaultSecretNamespace == "" || serviceAccountName == "" {
			err := fmt.Errorf("lookup function requires non-empty namespace and service account parameters")
			logger.Error(err, "invalid lookup function configuration", "namespace", vaultSecretNamespace, "serviceAccount", serviceAccountName)
			return map[string]any{}, err
		}

		// Create context with timeout to prevent hanging on slow or unavailable API server
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()

		// Security: Reject attempts to lookup resources outside the VaultSecret's namespace
		// This prevents a VaultSecret in namespace A from accessing Secrets in namespace B
		if namespace != "" && namespace != vaultSecretNamespace {
			err := fmt.Errorf("lookup can only access resources in the same namespace as the VaultSecret (%s), attempted to access namespace: %s. The lookup function uses the service account '%s' and cannot access other namespaces. See docs/secret-management.md for security considerations", vaultSecretNamespace, namespace, serviceAccountName)
			logger.Error(err, "denied cross-namespace lookup attempt", "fromNamespace", vaultSecretNamespace, "toNamespace", namespace, "serviceAccount", serviceAccountName)
			return map[string]any{}, err
		}

		// Create an impersonated config that runs with the permissions of the service account
		// specified in the VaultSecret's authentication section
		impersonatedConfig := rest.CopyConfig(config)
		if impersonatedConfig == nil {
			err := fmt.Errorf("failed to copy REST config for impersonation")
			logger.Error(err, "rest config copy failed")
			return map[string]any{}, err
		}

		impersonatedConfig.Impersonate = rest.ImpersonationConfig{
			UserName: fmt.Sprintf("system:serviceaccount:%s:%s", vaultSecretNamespace, serviceAccountName),
		}

		// Audit log for security monitoring
		logger.Info("using impersonated client for lookup", "serviceAccount", serviceAccountName, "namespace", vaultSecretNamespace, "targetResource", resource)

		ctx = vaultutils.ContextWithRestConfig(ctx, impersonatedConfig)
		ctx = log.IntoContext(ctx, logger.WithName("lookup function"))
		c, namespaced, err := GetDynamicClientForGVK(ctx, schema.FromAPIVersionAndKind(apiversion, resource))
		if err != nil {
			return map[string]any{}, err
		}
		if namespaced && namespace != "" {
			client = c.Namespace(namespace)
		} else {
			client = c
		}
		if name != "" {
			// this will return a single object
			obj, err := client.Get(ctx, name, metav1.GetOptions{})
			if err != nil {
				if apierrors.IsNotFound(err) {
					// Just return an empty interface when the object was not found.
					// That way, users can use `if not (lookup ...)` in their templates.
					return map[string]any{}, nil
				}
				return map[string]any{}, err
			}
			return obj.UnstructuredContent(), nil
		}
		//this will return a list
		obj, err := client.List(ctx, metav1.ListOptions{})
		if err != nil {
			if apierrors.IsNotFound(err) {
				// Just return an empty interface when the object was not found.
				// That way, users can use `if not (lookup ...)` in their templates.
				return map[string]any{}, nil
			}
			return map[string]any{}, err
		}
		return obj.UnstructuredContent(), nil
	}
}

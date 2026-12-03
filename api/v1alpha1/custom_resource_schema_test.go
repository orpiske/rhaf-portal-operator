// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"bytes"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	apiextensions "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions"
	crdv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	structuralschema "k8s.io/apiextensions-apiserver/pkg/apiserver/schema"
	"k8s.io/apiextensions-apiserver/pkg/apiserver/schema/pruning"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/yaml"
)

func generatedResourceSchema(t *testing.T, resource string) *structuralschema.Structural {
	t.Helper()
	filename := GroupVersion.Group + "_" + resource + ".yaml"
	canonical, err := os.ReadFile("../../config/crd/bases/" + filename)
	if err != nil {
		t.Fatal(err)
	}
	chart, err := os.ReadFile("../../charts/rhaf-portal-operator/crds/" + filename)
	if err != nil {
		t.Fatal(err)
	}
	var crd crdv1.CustomResourceDefinition
	if err := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(canonical), 4096).Decode(&crd); err != nil {
		t.Fatalf("decode %s: %v", filename, err)
	}
	var chartCRD crdv1.CustomResourceDefinition
	if err := yaml.NewYAMLOrJSONDecoder(bytes.NewReader(chart), 4096).Decode(&chartCRD); err != nil {
		t.Fatalf("decode chart %s: %v", filename, err)
	}
	if chartCRD.Labels["app.kubernetes.io/managed-by"] != "Helm" || chartCRD.Labels["app.kubernetes.io/part-of"] != "rhaf-portal" {
		t.Fatalf("unexpected Helm labels on %s: %v", filename, chartCRD.Labels)
	}
	delete(chartCRD.Labels, "app.kubernetes.io/managed-by")
	if !reflect.DeepEqual(crd, chartCRD) {
		t.Fatalf("Helm and base copies of %s differ beyond the Helm ownership label", filename)
	}
	for _, version := range crd.Spec.Versions {
		if version.Name != GroupVersion.Version || !version.Served {
			continue
		}
		var properties apiextensions.JSONSchemaProps
		if err := crdv1.Convert_v1_JSONSchemaProps_To_apiextensions_JSONSchemaProps(version.Schema.OpenAPIV3Schema, &properties, nil); err != nil {
			t.Fatalf("convert %s schema: %v", filename, err)
		}
		schema, err := structuralschema.NewStructural(&properties)
		if err != nil {
			t.Fatalf("build %s schema: %v", filename, err)
		}
		return schema
	}
	t.Fatalf("%s does not serve %s", filename, GroupVersion.Version)
	return nil
}

// Decode through the generated schema so the tests detect fields lost to
// Kubernetes pruning as well as incorrect Go JSON field names.
func decodeResourceWithSchema(t *testing.T, manifest string, schema *structuralschema.Structural, resource any) {
	t.Helper()
	var object map[string]any
	if err := yaml.NewYAMLOrJSONDecoder(strings.NewReader(manifest), 4096).Decode(&object); err != nil {
		t.Fatalf("decode resource YAML: %v", err)
	}
	pruning.Prune(object, schema, true)
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object, resource); err != nil {
		t.Fatalf("decode resource after applying its schema: %v", err)
	}
}

const coreManifest = `apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFPortalCore
metadata:
  name: core
spec:
  image: example.test/rhaf-core:dev
`

func TestGeneratedCoreCRDIngressDefaults(t *testing.T) {
	schema := generatedResourceSchema(t, "rhafportalcores")
	spec := schema.Properties["spec"].Properties
	if _, present := spec["ingress"]; present {
		t.Fatal("the generated schema still accepts top-level spec.ingress")
	}
	for _, name := range []string{"management", "mcp"} {
		ingress := spec[name].Properties["ingress"]
		if !slices.Contains(schema.Properties["spec"].ValueValidation.Required, name) ||
			!slices.Contains(spec[name].ValueValidation.Required, "ingress") {
			t.Errorf("%s.ingress must be required", name)
		}
		if !slices.ContainsFunc(ingress.XValidations, func(rule crdv1.ValidationRule) bool {
			return rule.Rule == "(has(self.enabled) && !self.enabled) || (has(self.hosts) && size(self.hosts) > 0)"
		}) {
			t.Errorf("%s.ingress must require hosts when enabled", name)
		}
		if ingress.Properties["enabled"].Default.Object != true {
			t.Errorf("%s.ingress.enabled should default to true", name)
		}
		for _, property := range []string{"className", "hosts", "tls"} {
			if value := ingress.Properties[property].Default.Object; value != nil {
				t.Errorf("%s.ingress.%s default = %#v, want no default", name, property, value)
			}
		}
	}
	var core RHAFPortalCore
	decodeResourceWithSchema(t, coreManifest+"  management:\n    ingress:\n      hosts: [management.example.test]\n  mcp:\n    ingress:\n      enabled: false\n", schema, &core)
	if core.Spec.MCP.Ingress == nil || core.Spec.MCP.Ingress.Enabled == nil || *core.Spec.MCP.Ingress.Enabled {
		t.Fatal("explicit MCP ingress disable did not survive schema pruning")
	}
}

func TestGeneratedCoreCRDPreservesPodAndIngressSettings(t *testing.T) {
	const settings = `  env:
    - name: MODE
      value: debug
    - name: TOKEN
      valueFrom:
        secretKeyRef:
          name: core-credentials
          key: mcp-token
    - name: ENDPOINT
      valueFrom:
        configMapKeyRef:
          name: core-settings
          key: endpoint
  podLabels:
    example.test/owner: platform
  podAnnotations:
    example.test/runbook: https://example.test/core
  management:
    ingress:
      enabled: true
      hosts:
        - management.example.test
      tls:
        secretName: management-tls
  mcp:
    ingress:
      enabled: true
      className: nginx
      hosts:
        - mcp.example.test
      tls:
        secretName: core-tls
`
	schema := generatedResourceSchema(t, "rhafportalcores")
	var core RHAFPortalCore
	decodeResourceWithSchema(t, coreManifest+settings, schema, &core)
	env := core.Spec.Env
	if len(env) != 3 || env[0].Name != "MODE" || env[0].Value != "debug" || env[1].Name != "TOKEN" || env[2].Name != "ENDPOINT" {
		t.Fatalf("unexpected environment: %+v", env)
	}
	if env[1].ValueFrom == nil || env[1].ValueFrom.SecretKeyRef == nil ||
		env[1].ValueFrom.SecretKeyRef.Name != "core-credentials" || env[1].ValueFrom.SecretKeyRef.Key != "mcp-token" {
		t.Fatalf("unexpected Secret reference: %+v", env[1])
	}
	if env[2].ValueFrom == nil || env[2].ValueFrom.ConfigMapKeyRef == nil ||
		env[2].ValueFrom.ConfigMapKeyRef.Name != "core-settings" || env[2].ValueFrom.ConfigMapKeyRef.Key != "endpoint" {
		t.Fatalf("unexpected ConfigMap reference: %+v", env[2])
	}
	if core.Spec.PodLabels["example.test/owner"] != "platform" ||
		core.Spec.PodAnnotations["example.test/runbook"] != "https://example.test/core" {
		t.Fatalf("unexpected pod metadata: %v %v", core.Spec.PodLabels, core.Spec.PodAnnotations)
	}
	ingress := core.Spec.MCP.Ingress
	if ingress == nil || ingress.Enabled == nil || !*ingress.Enabled || ingress.ClassName == nil || *ingress.ClassName != "nginx" ||
		!reflect.DeepEqual(ingress.Hosts, []string{"mcp.example.test"}) ||
		ingress.TLS == nil || ingress.TLS.SecretName == nil || *ingress.TLS.SecretName != "core-tls" {
		t.Fatalf("unexpected ingress settings: %+v", ingress)
	}

	management := core.Spec.Management.Ingress
	if management == nil || management.Enabled == nil || !*management.Enabled ||
		!reflect.DeepEqual(management.Hosts, []string{"management.example.test"}) ||
		management.TLS == nil || management.TLS.SecretName == nil || *management.TLS.SecretName != "management-tls" {
		t.Fatalf("unexpected management ingress settings: %+v", management)
	}

	copy := core.DeepCopy()
	copy.Spec.Env[1].ValueFrom.SecretKeyRef.Key = "changed"
	copy.Spec.PodLabels["example.test/owner"] = "changed"
	copy.Spec.PodAnnotations["example.test/runbook"] = "changed"
	*copy.Spec.MCP.Ingress.Enabled = false
	*copy.Spec.MCP.Ingress.ClassName = "changed"
	copy.Spec.MCP.Ingress.Hosts[0] = "changed"
	*copy.Spec.MCP.Ingress.TLS.SecretName = "changed"
	*copy.Spec.Management.Ingress.TLS.SecretName = "changed"
	copy.Spec.Management.Ingress.Hosts[0] = "changed"
	var original RHAFPortalCore
	decodeResourceWithSchema(t, coreManifest+settings, schema, &original)
	if !reflect.DeepEqual(core.Spec, original.Spec) {
		t.Fatal("changing the deep copy modified the original Core spec")
	}
}

func TestGeneratedMCPServerCRDPreservesBindingReferences(t *testing.T) {
	const manifest = `apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFMCPServer
metadata:
  name: mcp
  namespace: kafka
spec:
  address: http://kafka-mcp.kafka.svc:8080/mcp
  namespaceBase: kafka
  discoveryCredentialBindingID: kafka-discovery
  credentialBindings:
    invocation: kafka-invocation
`
	var server RHAFMCPServer
	decodeResourceWithSchema(t, manifest, generatedResourceSchema(t, "rhafmcpservers"), &server)
	if server.Spec.DiscoveryCredentialBindingID != "kafka-discovery" || server.Spec.InvocationCredentialBindingID != "" ||
		server.Spec.CredentialBindings == nil || *server.Spec.CredentialBindings != (CredentialBindings{Invocation: "kafka-invocation"}) {
		t.Fatalf("unexpected binding references after applying the schema: %+v", server.Spec)
	}
}

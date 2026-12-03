// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	"os"
	"regexp"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/serializer"
)

func TestDecodeMCPServerWithCredentialBindings(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := AddToScheme(scheme); err != nil {
		t.Fatalf("register RHAF types: %v", err)
	}

	const manifest = `apiVersion: rhaf.ai.redhat.com/v1alpha1
kind: RHAFMCPServer
metadata:
  name: kafka-dev-mcp
  namespace: kafka-dev-environment
spec:
  address: http://kafka-mcp.kafka-dev.svc:8080/mcp
  namespaceBase: kafka-dev
  labels:
    rhaf.portal/product-id: kafka
  credentialBindings:
    discovery: kafka-discovery
    invocation: kafka-invocation
`

	decoder := serializer.NewCodecFactory(scheme, serializer.EnableStrict).UniversalDeserializer()
	server := &RHAFMCPServer{}
	if _, _, err := decoder.Decode([]byte(manifest), nil, server); err != nil {
		t.Fatalf("decode RHAFMCPServer manifest: %v", err)
	}

	want := CredentialBindings{Discovery: "kafka-discovery", Invocation: "kafka-invocation"}
	if server.Spec.CredentialBindings == nil || *server.Spec.CredentialBindings != want {
		t.Fatalf("decoded binding references = %+v, want %+v", server.Spec.CredentialBindings, want)
	}

	copy := server.DeepCopy()
	copy.Spec.CredentialBindings.Discovery = "another-binding"
	if *server.Spec.CredentialBindings != want {
		t.Fatal("changing the binding references in a deep copy modified the original")
	}
}

func TestNamespaceBasePattern(t *testing.T) {
	pattern := regexp.MustCompile(NamespaceBasePattern)

	for _, value := range []string{"a", "a1", "valid-name", strings.Repeat("a", 51)} {
		if !pattern.MatchString(value) {
			t.Errorf("pattern does not accept %q", value)
		}
	}

	for _, value := range []string{"", "-starts", "ends-", "Uppercase", "has_underscore", strings.Repeat("a", 52)} {
		if pattern.MatchString(value) {
			t.Errorf("pattern accepts invalid value %q", value)
		}
	}
}

func TestGeneratedCRDUsesNamespaceBasePattern(t *testing.T) {
	contents, err := os.ReadFile("../../config/crd/bases/rhaf.ai.redhat.com_rhafmcpservers.yaml")
	if err != nil {
		t.Fatalf("read generated CRD: %v", err)
	}

	if !strings.Contains(string(contents), "pattern: "+NamespaceBasePattern) {
		t.Fatalf("generated CRD does not contain namespaceBase pattern %q", NamespaceBasePattern)
	}
	if !strings.Contains(string(contents), "scope: Namespaced") {
		t.Fatal("generated RHAFMCPServer CRD is not namespaced")
	}
}

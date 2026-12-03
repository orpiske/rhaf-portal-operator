// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TestCoreLifecycleIntegration creates a forward in a disposable Core instance.
// CI can run it once Core serves the lifecycle routes and can discover the MCP fixture.
func TestCoreLifecycleIntegration(t *testing.T) {
	baseURL := os.Getenv("RHAF_CORE_INTEGRATION_URL")
	address := os.Getenv("RHAF_MCP_INTEGRATION_ADDRESS")
	if baseURL == "" && address == "" {
		t.Skip("set RHAF_CORE_INTEGRATION_URL and RHAF_MCP_INTEGRATION_ADDRESS to test a disposable Core")
	}
	if baseURL == "" || address == "" {
		t.Fatal("set both integration URLs")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()

	name := "operator-it-" + strings.ToLower(rand.Text())
	server := &rhafv1alpha1.RHAFMCPServer{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "operator-integration", UID: "integration-source"},
		Spec: rhafv1alpha1.RHAFMCPServerSpec{
			Address: address, NamespaceBase: name, Labels: map[string]string{"integration": "created"},
		},
	}
	core := &rhafv1alpha1.RHAFPortalCore{ObjectMeta: metav1.ObjectMeta{UID: "integration-core"}}
	coreClient := rhaf.New(baseURL, nil)
	desired, err := desiredForward(server, core)
	if err != nil {
		t.Fatal(err)
	}

	apply := func(config rhaf.ForwardRequest) *rhaf.Forward {
		t.Helper()
		if reason, message, err := reconcileForward(ctx, coreClient, config); err != nil || reason != reasonRegistered {
			t.Fatalf("reconcile real Core: %s %s, error = %v", reason, message, err)
		}
		actual, err := coreClient.Get(ctx, name)
		if err != nil || actual == nil || actual.State != rhaf.StateActive || !config.Matches(actual) {
			t.Fatalf("Core read did not confirm active desired configuration, error = %v", err)
		}

		return actual
	}
	created := apply(desired)
	server.Spec.Labels["integration"] = "replaced"
	replacement, err := desiredForward(server, core)
	if err != nil {
		t.Fatal(err)
	}
	replaced := apply(replacement)
	if replaced.RegistrationID != created.RegistrationID {
		t.Fatal("replacement changed the registration identity")
	}
}

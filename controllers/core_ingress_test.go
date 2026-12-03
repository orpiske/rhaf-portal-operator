// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"reflect"
	"testing"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestCoreIngressLifecycle(t *testing.T) {
	core := testCore()
	defaultClass := &networkingv1.IngressClass{ObjectMeta: metav1.ObjectMeta{
		Name: "nginx", Annotations: map[string]string{networkingv1.AnnotationIsDefaultIngressClass: "true"},
	}}
	reconciler, kube := newCoreReconciler(t, core, defaultClass)
	key := client.ObjectKey{Namespace: reconciler.WorkloadNamespace, Name: coreMCPServiceName}
	getIngress := func() *networkingv1.Ingress {
		t.Helper()
		ingress := &networkingv1.Ingress{}
		if err := kube.Get(t.Context(), key, ingress); err != nil {
			t.Fatal(err)
		}
		return ingress
	}

	reconcileCore(t, reconciler, core)
	ingress := getIngress()
	if !metav1.IsControlledBy(ingress, core) || ingress.Spec.IngressClassName == nil || *ingress.Spec.IngressClassName != "nginx" {
		t.Fatalf("Ingress owner/class = %v/%v", ingress.OwnerReferences, ingress.Spec.IngressClassName)
	}
	if len(ingress.Spec.Rules) != 1 || ingress.Spec.Rules[0].Host != "mcp.example.test" ||
		!reflect.DeepEqual(ingress.Spec.TLS, []networkingv1.IngressTLS{{}}) {
		t.Fatalf("default Ingress spec = %+v, want mcp.example.test with the default certificate", ingress.Spec)
	}
	path := ingress.Spec.Rules[0].HTTP.Paths[0]
	if path.Path != "/" || *path.PathType != networkingv1.PathTypePrefix || path.Backend.Service.Name != "rhaf-core-mcp" ||
		path.Backend.Service.Port.Name != "mcp" || ingress.Spec.DefaultBackend != nil {
		t.Fatalf("unexpected route to Core: %+v", path)
	}
	assertCondition(t, getCore(t, kube, core.Name), rhafv1alpha1.ConditionIngressConfigured, metav1.ConditionTrue, "Configured")
	reconcileCore(t, reconciler, core)
	if current := getIngress(); current.ResourceVersion != ingress.ResourceVersion {
		t.Fatal("reconciling the default Ingress rewrote it")
	}

	ingress.Labels = map[string]string{"custom": "keep", "app.kubernetes.io/managed-by": "old-value"}
	if err := kube.Update(t.Context(), ingress); err != nil {
		t.Fatal(err)
	}
	reconcileCore(t, reconciler, core)
	ingress = getIngress()
	assertOperatorLabels(t, "existing Ingress", ingress.Labels)
	if ingress.Labels["custom"] != "keep" {
		t.Fatalf("lost unrelated Ingress label: %v", ingress.Labels)
	}

	updateSpec := func(spec *rhafv1alpha1.RHAFPortalCoreIngressSpec) {
		t.Helper()
		current := getCore(t, kube, core.Name)
		current.Spec.MCP.Ingress = spec
		if err := kube.Update(t.Context(), current); err != nil {
			t.Fatal(err)
		}
		reconcileCore(t, reconciler, core)
	}
	updateSpec(&rhafv1alpha1.RHAFPortalCoreIngressSpec{
		ClassName: new("chosen"), Hosts: []string{"two.example.test", "one.example.test"},
		TLS: &rhafv1alpha1.RHAFPortalCoreIngressTLSSpec{SecretName: new("core-custom-tls")},
	})
	ingress = getIngress()
	if *ingress.Spec.IngressClassName != "chosen" || ingress.Spec.Rules[0].Host != "one.example.test" ||
		ingress.Spec.Rules[1].Host != "two.example.test" || ingress.Spec.TLS[0].SecretName != "core-custom-tls" ||
		!reflect.DeepEqual(ingress.Spec.TLS[0].Hosts, []string{"one.example.test", "two.example.test"}) {
		t.Fatalf("custom Ingress spec = %+v", ingress.Spec)
	}
	updateSpec(core.Spec.MCP.Ingress.DeepCopy())
	ingress = getIngress()
	if *ingress.Spec.IngressClassName != "nginx" || ingress.Spec.Rules[0].Host != "mcp.example.test" ||
		!reflect.DeepEqual(ingress.Spec.TLS, []networkingv1.IngressTLS{{}}) {
		t.Fatalf("reset Ingress spec = %+v", ingress.Spec)
	}
	updateSpec(&rhafv1alpha1.RHAFPortalCoreIngressSpec{Enabled: new(false)})
	if err := kube.Get(t.Context(), key, &networkingv1.Ingress{}); !apierrors.IsNotFound(err) {
		t.Fatalf("Ingress remaining after disabling, get error = %v", err)
	}
	assertCondition(t, getCore(t, kube, core.Name), rhafv1alpha1.ConditionIngressConfigured, metav1.ConditionFalse, "Disabled")
}

func TestEnabledCoreIngressRequiresHosts(t *testing.T) {
	for _, tc := range []struct {
		name string
		spec *rhafv1alpha1.RHAFPortalCoreIngressSpec
	}{
		{"missing-ingress", nil},
		{"default-enabled", &rhafv1alpha1.RHAFPortalCoreIngressSpec{}},
		{"explicit-enabled", &rhafv1alpha1.RHAFPortalCoreIngressSpec{Enabled: new(true), Hosts: []string{}}},
		{"one-empty-host", &rhafv1alpha1.RHAFPortalCoreIngressSpec{Hosts: []string{"valid.example.test", ""}}},
		{"bare-wildcard", &rhafv1alpha1.RHAFPortalCoreIngressSpec{Hosts: []string{"*"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core := testCore()
			core.Spec.Management.Ingress = tc.spec
			core.Spec.MCP.Ingress = &rhafv1alpha1.RHAFPortalCoreIngressSpec{Enabled: new(false)}
			reconciler, kube := newCoreReconciler(t, core)
			if _, err := reconciler.Reconcile(t.Context(), requestFor(core)); err == nil {
				t.Fatal("accepted enabled management Ingress without valid hosts")
			}
			key := client.ObjectKey{Namespace: reconciler.WorkloadNamespace, Name: coreManagementServiceName}
			if err := kube.Get(t.Context(), key, &networkingv1.Ingress{}); !apierrors.IsNotFound(err) {
				t.Fatalf("unexpected management Ingress, get error = %v", err)
			}
			assertCondition(t, getCore(t, kube, core.Name), rhafv1alpha1.ConditionManagementIngressConfigured, metav1.ConditionFalse, reasonReconcileError)
		})
	}
}

func TestCoreIngressPreservesExistingUnownedResource(t *testing.T) {
	core := testCore()
	foreign := &networkingv1.Ingress{Name: coreMCPServiceName, Namespace: "test"}
	reconciler, kube := newCoreReconciler(t, core, foreign)
	if _, err := reconciler.Reconcile(t.Context(), requestFor(core)); err == nil {
		t.Fatal("expected ownership conflict")
	}
	current := getCore(t, kube, core.Name)
	assertCondition(t, current, rhafv1alpha1.ConditionIngressConfigured, metav1.ConditionFalse, reasonReconcileError)
	current.Spec.MCP.Ingress = &rhafv1alpha1.RHAFPortalCoreIngressSpec{Enabled: new(false)}
	if err := kube.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	reconcileCore(t, reconciler, core)
	actual := &networkingv1.Ingress{}
	if err := kube.Get(t.Context(), client.ObjectKeyFromObject(foreign), actual); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(actual.Spec, foreign.Spec) || !reflect.DeepEqual(actual.Labels, foreign.Labels) || len(actual.OwnerReferences) > 0 {
		t.Fatalf("modified an existing, unowned Ingress: %+v", actual)
	}
}

func TestCoreIngressRoutesEachServiceIndependently(t *testing.T) {
	core := testCore()
	reconciler, kube := newCoreReconciler(t, core)
	mcpKey := client.ObjectKey{Namespace: "test", Name: "rhaf-core-mcp"}
	managementKey := client.ObjectKey{Namespace: "test", Name: "rhaf-core-management"}
	reconcileCore(t, reconciler, core)
	management := &networkingv1.Ingress{}
	if err := kube.Get(t.Context(), managementKey, management); err != nil {
		t.Fatal(err)
	}
	rule := management.Spec.Rules[0]
	if rule.Host != "management.example.test" || rule.HTTP.Paths[0].Backend.Service.Name != managementKey.Name ||
		rule.HTTP.Paths[0].Backend.Service.Port.Name != "management" || !reflect.DeepEqual(management.Spec.TLS, []networkingv1.IngressTLS{{}}) {
		t.Fatalf("unexpected default management Ingress: %+v", management.Spec)
	}

	core = getCore(t, kube, core.Name)
	core.Spec.Management.Ingress = &rhafv1alpha1.RHAFPortalCoreIngressSpec{Enabled: new(false)}
	if err := kube.Update(t.Context(), core); err != nil {
		t.Fatal(err)
	}
	reconcileCore(t, reconciler, core)
	if err := kube.Get(t.Context(), managementKey, &networkingv1.Ingress{}); !apierrors.IsNotFound(err) {
		t.Fatalf("management Ingress remained after disabling, get error = %v", err)
	}
	if err := kube.Get(t.Context(), mcpKey, &networkingv1.Ingress{}); err != nil {
		t.Fatalf("disabling management removed the MCP Ingress: %v", err)
	}

	core = getCore(t, kube, core.Name)
	core.Spec.Management.Ingress = &rhafv1alpha1.RHAFPortalCoreIngressSpec{}
	core.Spec.Management.Ingress.Hosts = []string{"management.example.test"}
	core.Spec.Management.Ingress.TLS = &rhafv1alpha1.RHAFPortalCoreIngressTLSSpec{SecretName: new("management-tls")}
	if err := kube.Update(t.Context(), core); err != nil {
		t.Fatal(err)
	}
	reconcileCore(t, reconciler, core)
	for _, tc := range []struct {
		key        client.ObjectKey
		port       string
		wantHost   string
		wantSecret string
	}{
		{mcpKey, "mcp", "mcp.example.test", ""},
		{managementKey, "management", "management.example.test", "management-tls"},
	} {
		ingress := &networkingv1.Ingress{}
		if err := kube.Get(t.Context(), tc.key, ingress); err != nil {
			t.Fatal(err)
		}
		rule := ingress.Spec.Rules[0]
		backend := rule.HTTP.Paths[0].Backend.Service
		if backend.Name != tc.key.Name || backend.Port.Name != tc.port || rule.Host != tc.wantHost ||
			ingress.Spec.TLS[0].SecretName != tc.wantSecret {
			t.Fatalf("unexpected Ingress %s: %+v", tc.key.Name, ingress.Spec)
		}
	}
	assertCondition(t, getCore(t, kube, core.Name), rhafv1alpha1.ConditionManagementIngressConfigured, metav1.ConditionTrue, "Configured")

	core = getCore(t, kube, core.Name)
	core.Spec.MCP.Ingress = &rhafv1alpha1.RHAFPortalCoreIngressSpec{Enabled: new(false)}
	if err := kube.Update(t.Context(), core); err != nil {
		t.Fatal(err)
	}
	reconcileCore(t, reconciler, core)
	if err := kube.Get(t.Context(), mcpKey, &networkingv1.Ingress{}); !apierrors.IsNotFound(err) {
		t.Fatalf("MCP Ingress remained enabled, get error = %v", err)
	}
	if err := kube.Get(t.Context(), managementKey, management); err != nil {
		t.Fatalf("disabling MCP removed the management Ingress: %v", err)
	}
	if len(management.Spec.Rules) != 1 || management.Spec.Rules[0].Host != "management.example.test" {
		t.Fatalf("disabling MCP changed the management hosts: %+v", management.Spec.Rules)
	}
}

func TestCoreIngressRejectsSharedExplicitHost(t *testing.T) {
	core := testCore()
	core.Spec.MCP.Ingress = &rhafv1alpha1.RHAFPortalCoreIngressSpec{Hosts: []string{"shared.example.test"}}
	core.Spec.Management.Ingress = core.Spec.MCP.Ingress.DeepCopy()
	reconciler, kube := newCoreReconciler(t, core)
	if _, err := reconciler.Reconcile(t.Context(), requestFor(core)); err == nil {
		t.Fatal("expected an error for the same explicit host")
	}
	current := getCore(t, kube, core.Name)
	assertCondition(t, current, rhafv1alpha1.ConditionManagementIngressConfigured, metav1.ConditionFalse, reasonReconcileError)
	assertCondition(t, current, rhafv1alpha1.ConditionIngressConfigured, metav1.ConditionTrue, "Configured")
}

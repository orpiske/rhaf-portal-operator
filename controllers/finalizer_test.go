// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"slices"
	"testing"
	"time"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestReconcileFinalizer(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := rhafv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatalf("add RHAF API to scheme: %v", err)
	}

	t.Run("adds finalizer", func(t *testing.T) {
		core := testCore()
		reconciler, kubeClient := newCoreReconciler(t, core)

		if _, err := reconciler.Reconcile(t.Context(), requestFor(core)); err != nil {
			t.Fatalf("reconcile: %v", err)
		}

		actual := &rhafv1alpha1.RHAFPortalCore{}
		if err := kubeClient.Get(t.Context(), client.ObjectKey{Name: core.Name}, actual); err != nil {
			t.Fatalf("get core: %v", err)
		}
		if !slices.Contains(actual.Finalizers, finalizerName) {
			t.Fatalf("finalizers = %v, want %q", actual.Finalizers, finalizerName)
		}
	})

	t.Run("removes finalizer on deletion", func(t *testing.T) {
		now := metav1.NewTime(time.Now())
		server := &rhafv1alpha1.RHAFMCPServer{ObjectMeta: metav1.ObjectMeta{
			Name:              "server",
			Namespace:         "tools",
			Finalizers:        []string{finalizerName},
			DeletionTimestamp: &now,
		}}
		kubeClient := fake.NewClientBuilder().WithScheme(scheme).WithObjects(server).Build()
		reconciler := &RHAFMCPServerReconciler{Client: kubeClient}

		if _, err := reconciler.Reconcile(t.Context(), requestFor(server)); err != nil {
			t.Fatalf("reconcile: %v", err)
		}

		actual := &rhafv1alpha1.RHAFMCPServer{}
		err := kubeClient.Get(t.Context(), client.ObjectKeyFromObject(server), actual)
		if apierrors.IsNotFound(err) {
			return
		}
		if err != nil {
			t.Fatalf("get server after deletion: %v", err)
		}
		if slices.Contains(actual.Finalizers, finalizerName) {
			t.Fatalf("finalizers = %v, do not want %q", actual.Finalizers, finalizerName)
		}
	})
}

func TestReconcilersMaintainCustomResourceLabels(t *testing.T) {
	for _, resource := range []client.Object{
		testCore(),
		&rhafv1alpha1.RHAFMCPServer{Name: "server", Namespace: "tools"},
	} {
		t.Run(resource.GetName(), func(t *testing.T) {
			resource.SetFinalizers([]string{"example.com/other"})
			ctx := t.Context()
			metadataUpdates := 0
			kube := fake.NewClientBuilder().WithScheme(coreTestScheme(t)).
				WithObjects(resource).WithStatusSubresource(resource).
				WithInterceptorFuncs(interceptor.Funcs{
					Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
						metadataUpdates++
						return c.Update(ctx, obj, opts...)
					},
				}).Build()
			var r reconcile.Reconciler
			switch resource.(type) {
			case *rhafv1alpha1.RHAFPortalCore:
				r = &RHAFPortalCoreReconciler{Client: kube, APIReader: kube, WorkloadNamespace: "test"}
			case *rhafv1alpha1.RHAFMCPServer:
				r = &RHAFMCPServerReconciler{Client: kube, APIReader: kube, WorkloadNamespace: "test"}
			}

			reconcileAndRead := func() {
				t.Helper()
				if _, err := r.Reconcile(ctx, requestFor(resource)); err != nil {
					t.Fatal(err)
				}
				if err := kube.Get(ctx, client.ObjectKeyFromObject(resource), resource); err != nil {
					t.Fatal(err)
				}
				assertOperatorLabels(t, resource.GetName(), resource.GetLabels())
			}
			reconcileAndRead()
			resource.SetLabels(map[string]string{"team": "portal", "app.kubernetes.io/managed-by": "stale"})
			if err := kube.Update(ctx, resource); err != nil {
				t.Fatal(err)
			}
			reconcileAndRead()
			if resource.GetLabels()["team"] != "portal" || !slices.Contains(resource.GetFinalizers(), "example.com/other") ||
				!slices.Contains(resource.GetFinalizers(), finalizerName) {
				t.Fatalf("unexpected metadata after repair: labels %v, finalizers %v", resource.GetLabels(), resource.GetFinalizers())
			}
			before := metadataUpdates
			reconcileAndRead()
			if metadataUpdates != before {
				t.Fatal("unchanged reconciliation rewrote resource metadata")
			}
		})
	}
}

func requestFor(object client.Object) ctrl.Request {
	return ctrl.Request{NamespacedName: types.NamespacedName{
		Name:      object.GetName(),
		Namespace: object.GetNamespace(),
	}}
}

// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"strconv"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	"github.com/rhaf-ai/rhaf-portal-operator/internal/rhaf"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// RHAFMCPServerReconciler reconciles a RHAFMCPServer resource.
type RHAFMCPServerReconciler struct {
	client.Client

	APIReader         client.Reader
	WorkloadNamespace string
	HTTPClient        *http.Client
}

// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafmcpservers,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafmcpservers/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafmcpservers/finalizers,verbs=update

// Reconcile maintains the finalizer and applies the declared Core registration.
func (r *RHAFMCPServerReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	server := &rhafv1alpha1.RHAFMCPServer{}
	if err := r.Get(ctx, request.NamespacedName, server); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	if err := reconcileResourceMetadata(ctx, r.Client, server); err != nil || !server.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, err
	}

	reason, message, registrationErr := r.reconcileRegistration(ctx, server)
	original := server.DeepCopy()
	conditionStatus := metav1.ConditionFalse
	if reason == reasonRegistered {
		conditionStatus = metav1.ConditionTrue
	}
	changed := meta.SetStatusCondition(&server.Status.Conditions, metav1.Condition{
		Type: rhafv1alpha1.ConditionRegistered, Status: conditionStatus, Reason: reason, Message: message,
		ObservedGeneration: server.Generation,
	})
	if changed || server.Status.ObservedGeneration != server.Generation {
		server.Status.ObservedGeneration = server.Generation
		patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
		if err := r.Status().Patch(ctx, server, patch); err != nil {
			return ctrl.Result{}, errors.Join(registrationErr, fmt.Errorf("update registration status: %w", err))
		}
		logConditionChanges(ctx, original.Status.Conditions, server.Status.Conditions, registrationErr)
	}
	if reason == reasonCoreUnavailable && registrationErr == nil {
		return ctrl.Result{RequeueAfter: unavailableRequeue}, nil
	}

	if reason == reasonInvalidDeclaration {
		return ctrl.Result{}, nil
	}

	return ctrl.Result{}, registrationErr
}

// SetupWithManager registers the controller with the manager.
func (r *RHAFMCPServerReconciler) SetupWithManager(manager ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(manager).
		For(&rhafv1alpha1.RHAFMCPServer{}).
		Watches(&rhafv1alpha1.RHAFPortalCore{}, handler.EnqueueRequestsFromMapFunc(r.requestsForMCPServers)).
		Complete(r)
}

func (r *RHAFMCPServerReconciler) reconcileRegistration(ctx context.Context, server *rhafv1alpha1.RHAFMCPServer) (string, string, error) {
	core, serviceURL, err := r.readyCore(ctx)
	if err != nil {
		return reasonCoreUnavailable, "Could not resolve the Core management Service", err
	}
	if core == nil {
		return reasonCoreUnavailable, "Waiting for the Core management Service to become ready", nil
	}
	desired, err := desiredForward(server, core)
	if err != nil {
		return reasonInvalidDeclaration, err.Error(), err
	}

	return reconcileForward(ctx, rhaf.New(serviceURL, r.HTTPClient), desired)
}

// readyCore uses the management Service owner to select the active installation
// and to keep the registration's Core UID tied to the Service receiving it.
func (r *RHAFMCPServerReconciler) readyCore(ctx context.Context) (*rhafv1alpha1.RHAFPortalCore, string, error) {
	service := &corev1.Service{}
	key := client.ObjectKey{Namespace: r.WorkloadNamespace, Name: coreManagementServiceName}
	if err := r.APIReader.Get(ctx, key, service); err != nil {
		return nil, "", client.IgnoreNotFound(err)
	}
	owner := metav1.GetControllerOf(service)
	if owner == nil || owner.Kind != "RHAFPortalCore" || owner.APIVersion != rhafv1alpha1.GroupVersion.String() ||
		owner.UID == "" || !service.DeletionTimestamp.IsZero() || service.Spec.Type != corev1.ServiceTypeClusterIP {
		return nil, "", nil
	}

	core := &rhafv1alpha1.RHAFPortalCore{}
	if err := r.APIReader.Get(ctx, client.ObjectKey{Name: owner.Name}, core); err != nil {
		return nil, "", client.IgnoreNotFound(err)
	}
	available := meta.FindStatusCondition(core.Status.Conditions, rhafv1alpha1.ConditionCoreAvailable)
	if core.UID != owner.UID || !core.DeletionTimestamp.IsZero() || available == nil ||
		available.Status != metav1.ConditionTrue || available.ObservedGeneration != core.Generation {
		return nil, "", nil
	}
	for _, port := range service.Spec.Ports {
		if port.Name == managementPortName && port.Port == managementPort(core) {
			host := service.Name + "." + service.Namespace + ".svc"

			return core, "http://" + net.JoinHostPort(host, strconv.Itoa(int(port.Port))), nil
		}
	}

	return nil, "", nil
}

func (r *RHAFMCPServerReconciler) requestsForMCPServers(ctx context.Context, _ client.Object) []reconcile.Request {
	servers := &rhafv1alpha1.RHAFMCPServerList{}
	if err := r.List(ctx, servers); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list MCP servers for Core event")

		return nil
	}

	requests := make([]reconcile.Request, 0, len(servers.Items))
	for i := range servers.Items {
		requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&servers.Items[i])})
	}

	return requests
}

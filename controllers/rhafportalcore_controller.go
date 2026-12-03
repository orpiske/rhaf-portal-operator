// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// Condition reasons for RHAFPortalCore.
const (
	reasonValid                 = "Valid"
	reasonDuplicateInstallation = "DuplicateInstallation"
	reasonConfigMapNotFound     = "ConfigMapNotFound"
	reasonConfigMapKeyNotFound  = "ConfigMapKeyNotFound"
	reasonAvailable             = "Available"
	reasonUnavailable           = "Unavailable"
	reasonNotDeployed           = "NotDeployed"
	reasonProgressDeadline      = "ProgressDeadlineExceeded"
	reasonReconcileError        = "ReconcileError"

	reasonPreviousInstallationCleanup = "PreviousInstallationCleanup"
)

const (
	// unavailableRequeue polls pod state while Core is not available, because pod
	// failures such as CrashLoopBackOff do not change the Deployment status.
	unavailableRequeue = 30 * time.Second
	// cleanupRequeue waits for garbage collection of a removed installation's resources.
	cleanupRequeue = 5 * time.Second
)

// RHAFPortalCoreReconciler reconciles a RHAFPortalCore resource.
type RHAFPortalCoreReconciler struct {
	client.Client

	WorkloadNamespace string

	// APIReader reads objects that the manager does not cache: ConfigMaps (watched
	// as metadata only) and Pods.
	APIReader client.Reader
}

// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafportalcores,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafportalcores/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=rhaf.ai.redhat.com,resources=rhafportalcores/finalizers,verbs=update
// +kubebuilder:rbac:groups=apps,resources=deployments,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=services,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,verbs=get;list;watch;create
// +kubebuilder:rbac:groups="",resources=persistentvolumeclaims,resourceNames=rhaf-core-data,verbs=patch
// +kubebuilder:rbac:groups="",resources=configmaps,verbs=get;list;watch
// +kubebuilder:rbac:groups="",resources=pods,verbs=get;list
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingresses,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=networking.k8s.io,resources=ingressclasses,verbs=list

// Reconcile installs the Core Deployment, its data PVC, and the internal Services.
func (r *RHAFPortalCoreReconciler) Reconcile(ctx context.Context, request ctrl.Request) (ctrl.Result, error) {
	core := &rhafv1alpha1.RHAFPortalCore{}
	if err := r.Get(ctx, request.NamespacedName, core); err != nil {
		return ctrl.Result{}, client.IgnoreNotFound(err)
	}

	logger := ctrl.LoggerFrom(ctx).WithValues("generation", core.Generation, "workloadNamespace", r.WorkloadNamespace)
	ctx = ctrl.LoggerInto(ctx, logger)
	logger.V(1).Info("Reconciling RHAFPortalCore", "observedGeneration", core.Status.ObservedGeneration)

	// Deployment and Services are garbage-collected through owner references.
	// The PVC has no owner reference and is retained.
	if err := reconcileResourceMetadata(ctx, r.Client, core); err != nil || !core.DeletionTimestamp.IsZero() {
		return ctrl.Result{}, err
	}

	original := core.DeepCopy()
	active, err := r.activeInstallation(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if active != core.Name {
		setCondition(core, rhafv1alpha1.ConditionConfigValid, metav1.ConditionFalse, reasonDuplicateInstallation,
			fmt.Sprintf("RHAFPortalCore %q is the active installation", active))
		setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionFalse, reasonNotDeployed,
			"This installation is not active")
		meta.RemoveStatusCondition(&core.Status.Conditions, rhafv1alpha1.ConditionIngressConfigured)
		meta.RemoveStatusCondition(&core.Status.Conditions, rhafv1alpha1.ConditionManagementIngressConfigured)
		core.Status.ObservedGeneration = core.Generation

		return ctrl.Result{}, r.patchCoreStatus(ctx, original, core)
	}

	result, reconcileErr := r.reconcileWorkload(ctx, core)
	// Always allow disablement. Enable ingress after the current workload and
	// its Services have been reconciled and any previous installation is gone.
	coreAvailable := meta.FindStatusCondition(core.Status.Conditions, rhafv1alpha1.ConditionCoreAvailable)
	waitingForPrevious := coreAvailable != nil && coreAvailable.Reason == reasonPreviousInstallationCleanup
	ingressErr := r.reconcileIngresses(ctx, core, reconcileErr == nil && !waitingForPrevious)
	var alreadyOwned *controllerutil.AlreadyOwnedError
	switch {
	case errors.As(reconcileErr, &alreadyOwned):
		// A removed installation still controls the resource until garbage collection deletes it.
		setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionFalse, reasonPreviousInstallationCleanup,
			fmt.Sprintf("Waiting for the removal of resources owned by RHAFPortalCore %q", alreadyOwned.Owner.Name))
		result, reconcileErr = ctrl.Result{RequeueAfter: cleanupRequeue}, nil
	case reconcileErr != nil:
		setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionFalse, reasonReconcileError, reconcileErr.Error())
	}

	reconcileErr = errors.Join(reconcileErr, ingressErr)
	core.Status.ObservedGeneration = core.Generation
	if err := r.patchCoreStatus(ctx, original, core); err != nil {
		return ctrl.Result{}, errors.Join(reconcileErr, fmt.Errorf("update status: %w", err))
	}

	return result, reconcileErr
}

func (r *RHAFPortalCoreReconciler) patchCoreStatus(ctx context.Context, original, core *rhafv1alpha1.RHAFPortalCore) error {
	if err := r.Status().Patch(ctx, core, client.MergeFrom(original)); err != nil {
		return err
	}
	logConditionChanges(ctx, original.Status.Conditions, core.Status.Conditions, nil)

	return nil
}

func (r *RHAFPortalCoreReconciler) reconcileWorkload(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore) (ctrl.Result, error) {
	if err := r.ensureDataPVC(ctx, core); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.applyService(ctx, core, coreManagementServiceName, managementPortName, managementPort(core)); err != nil {
		return ctrl.Result{}, err
	}
	if err := r.applyService(ctx, core, coreMCPServiceName, mcpPortName, mcpPort(core)); err != nil {
		return ctrl.Result{}, err
	}

	configHash, reason, message, err := r.resolveWanakuConfig(ctx, core)
	if err != nil {
		return ctrl.Result{}, err
	}
	if reason != "" {
		setCondition(core, rhafv1alpha1.ConditionConfigValid, metav1.ConditionFalse, reason, message)

		return r.reportAvailability(ctx, core)
	}
	setCondition(core, rhafv1alpha1.ConditionConfigValid, metav1.ConditionTrue, reasonValid, "Configuration is valid")

	deployment := &appsv1.Deployment{Name: coreDeploymentName, Namespace: r.WorkloadNamespace}
	waiting, err := r.previousCoreRunning(ctx, deployment)
	if err != nil {
		return ctrl.Result{}, err
	}
	if waiting {
		setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionFalse, reasonPreviousInstallationCleanup,
			"Waiting for the previous Core pod to exit and release the data volume")

		return ctrl.Result{RequeueAfter: cleanupRequeue}, nil
	}
	operation, err := controllerutil.CreateOrUpdate(ctx, r.Client, deployment, func() error {
		mutateDeployment(deployment, core, configHash)

		return controllerutil.SetControllerReference(core, deployment, r.Scheme())
	})
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("apply deployment: %w", err)
	}
	logWorkloadChange(ctx, "Deployment", deployment.Name, operation)

	return r.reportAvailability(ctx, core)
}

// activeInstallation keeps the current workload owner active. If nothing is
// owned yet, the oldest Core resource wins, with its name as the tie-breaker.
func (r *RHAFPortalCoreReconciler) activeInstallation(ctx context.Context) (string, error) {
	cores := &rhafv1alpha1.RHAFPortalCoreList{}
	if err := r.List(ctx, cores); err != nil {
		return "", fmt.Errorf("list installations: %w", err)
	}
	if len(cores.Items) == 0 {
		return "", nil
	}
	if len(cores.Items) == 1 {
		return cores.Items[0].Name, nil
	}

	managed := []client.Object{
		&appsv1.Deployment{Name: coreDeploymentName, Namespace: r.WorkloadNamespace},
		&corev1.Service{Name: coreManagementServiceName, Namespace: r.WorkloadNamespace},
		&corev1.Service{Name: coreMCPServiceName, Namespace: r.WorkloadNamespace},
	}
	for _, object := range managed {
		err := r.Get(ctx, client.ObjectKeyFromObject(object), object)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return "", fmt.Errorf("get %s: %w", object.GetName(), err)
		}
		owner := metav1.GetControllerOf(object)
		if owner != nil && slices.ContainsFunc(cores.Items, func(core rhafv1alpha1.RHAFPortalCore) bool {
			return core.UID == owner.UID
		}) {
			return owner.Name, nil
		}
	}

	oldest := slices.MinFunc(cores.Items, func(left, right rhafv1alpha1.RHAFPortalCore) int {
		if order := left.CreationTimestamp.Compare(right.CreationTimestamp.Time); order != 0 {
			return order
		}

		return strings.Compare(left.Name, right.Name)
	})

	return oldest.Name, nil
}

// previousCoreRunning reports whether the Core Deployment must not be created yet
// because a Core pod from a removed installation still runs. That pod holds the
// exclusive data-directory lock until it exits, and a new pod would fail to start.
// The check applies only when the Deployment does not exist: Recreate already
// orders pods within one Deployment.
func (r *RHAFPortalCoreReconciler) previousCoreRunning(ctx context.Context, deployment *appsv1.Deployment) (bool, error) {
	err := r.Get(ctx, client.ObjectKeyFromObject(deployment), &appsv1.Deployment{})
	if !apierrors.IsNotFound(err) {
		return false, err
	}

	pods := &corev1.PodList{}
	if err := r.APIReader.List(ctx, pods, client.InNamespace(deployment.Namespace), client.MatchingLabels(coreSelectorLabels())); err != nil {
		return false, fmt.Errorf("list Core pods: %w", err)
	}

	return slices.ContainsFunc(pods.Items, func(pod corev1.Pod) bool {
		return pod.Status.Phase != corev1.PodSucceeded && pod.Status.Phase != corev1.PodFailed
	}), nil
}

// ensureDataPVC creates the data claim once. Size and storage class are not
// updated afterwards because most of the claim specification is immutable.
func (r *RHAFPortalCoreReconciler) ensureDataPVC(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore) error {
	claim := &corev1.PersistentVolumeClaim{}
	err := r.Get(ctx, types.NamespacedName{Name: coreDataPVCName, Namespace: r.WorkloadNamespace}, claim)
	if err == nil {
		desired := labels.Merge(claim.Labels, OperatorLabels())
		if maps.Equal(claim.Labels, desired) {
			return nil
		}
		patch := client.MergeFromWithOptions(claim.DeepCopy(), client.MergeFromWithOptimisticLock{})
		claim.Labels = desired
		if err := r.Patch(ctx, claim, patch); err != nil {
			return fmt.Errorf("label data PVC: %w", err)
		}
		logWorkloadChange(ctx, "PersistentVolumeClaim", coreDataPVCName, controllerutil.OperationResultUpdated)

		return nil
	}
	if !apierrors.IsNotFound(err) {
		return err
	}
	if err := r.Create(ctx, newDataPVC(core, r.WorkloadNamespace)); err != nil {
		if apierrors.IsAlreadyExists(err) {
			return nil
		}

		return fmt.Errorf("create data PVC: %w", err)
	}
	logWorkloadChange(ctx, "PersistentVolumeClaim", coreDataPVCName, controllerutil.OperationResultCreated)

	return nil
}

func (r *RHAFPortalCoreReconciler) applyService(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore, name, portName string, port int32) error {
	service := &corev1.Service{Name: name, Namespace: r.WorkloadNamespace}
	operation, err := controllerutil.CreateOrUpdate(ctx, r.Client, service, func() error {
		mutateService(service, core, portName, port)

		return controllerutil.SetControllerReference(core, service, r.Scheme())
	})
	if err != nil {
		return fmt.Errorf("apply service %s: %w", name, err)
	}
	logWorkloadChange(ctx, "Service", service.Name, operation)

	return nil
}

// resolveWanakuConfig returns the content hash of the referenced ConfigMap key, or
// a condition reason and message when the reference cannot be resolved.
func (r *RHAFPortalCoreReconciler) resolveWanakuConfig(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore) (string, string, string, error) {
	if core.Spec.WanakuConfig == nil {
		return "", "", "", nil
	}

	reference := core.Spec.WanakuConfig.ConfigMapRef
	configMap := &corev1.ConfigMap{}
	err := r.APIReader.Get(ctx, types.NamespacedName{Name: reference.Name, Namespace: r.WorkloadNamespace}, configMap)
	if apierrors.IsNotFound(err) {
		return "", reasonConfigMapNotFound, fmt.Sprintf("ConfigMap %q does not exist", reference.Name), nil
	}
	if err != nil {
		return "", "", "", fmt.Errorf("get ConfigMap %s: %w", reference.Name, err)
	}

	content, ok := configMap.Data[reference.Key]
	if !ok {
		return "", reasonConfigMapKeyNotFound, fmt.Sprintf("ConfigMap %q has no key %q", reference.Name, reference.Key), nil
	}

	return wanakuConfigHash(content), "", "", nil
}

// reportAvailability sets CoreAvailable from the Deployment and Core pod state.
func (r *RHAFPortalCoreReconciler) reportAvailability(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore) (ctrl.Result, error) {
	deployment := &appsv1.Deployment{}
	err := r.Get(ctx, types.NamespacedName{Name: coreDeploymentName, Namespace: r.WorkloadNamespace}, deployment)
	if apierrors.IsNotFound(err) {
		setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionFalse, reasonNotDeployed, "The Core Deployment does not exist")

		return ctrl.Result{}, nil
	}
	if err != nil {
		return ctrl.Result{}, fmt.Errorf("get deployment: %w", err)
	}

	if deploymentAvailable(deployment) {
		setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionTrue, reasonAvailable, "Core is ready")

		return ctrl.Result{}, nil
	}

	reason, message, err := r.podFailure(ctx)
	if err != nil {
		return ctrl.Result{}, err
	}
	if reason == "" {
		reason, message = reasonUnavailable, "Waiting for the Core pod to become ready"
		for _, condition := range deployment.Status.Conditions {
			if condition.Type == appsv1.DeploymentProgressing && condition.Reason == reasonProgressDeadline {
				reason, message = reasonProgressDeadline, condition.Message
			}
		}
	}
	setCondition(core, rhafv1alpha1.ConditionCoreAvailable, metav1.ConditionFalse, reason, message)

	return ctrl.Result{RequeueAfter: unavailableRequeue}, nil
}

func deploymentAvailable(deployment *appsv1.Deployment) bool {
	if deployment.Status.ObservedGeneration < deployment.Generation || deployment.Status.ReadyReplicas < 1 {
		return false
	}
	for _, condition := range deployment.Status.Conditions {
		if condition.Type == appsv1.DeploymentAvailable {
			return condition.Status == corev1.ConditionTrue
		}
	}

	return false
}

// podFailure returns the waiting or termination reason of a failing Core container.
func (r *RHAFPortalCoreReconciler) podFailure(ctx context.Context) (string, string, error) {
	pods := &corev1.PodList{}
	if err := r.APIReader.List(ctx, pods, client.InNamespace(r.WorkloadNamespace), client.MatchingLabels(coreSelectorLabels())); err != nil {
		return "", "", fmt.Errorf("list Core pods: %w", err)
	}

	for _, pod := range pods.Items {
		for _, status := range pod.Status.ContainerStatuses {
			if status.Name != coreContainerName {
				continue
			}
			if waiting := status.State.Waiting; waiting != nil && waiting.Reason != "" && waiting.Reason != "ContainerCreating" {
				return waiting.Reason, waiting.Message, nil
			}
			if terminated := status.LastTerminationState.Terminated; terminated != nil && !status.Ready {
				return terminated.Reason, fmt.Sprintf("Core exited with code %d: %s", terminated.ExitCode, terminated.Message), nil
			}
		}
	}

	return "", "", nil
}

func setCondition(core *rhafv1alpha1.RHAFPortalCore, conditionType string, status metav1.ConditionStatus, reason, message string) {
	meta.SetStatusCondition(&core.Status.Conditions, metav1.Condition{
		Type:               conditionType,
		Status:             status,
		Reason:             reason,
		Message:            message,
		ObservedGeneration: core.Generation,
	})
}

// coresForConfigMap enqueues installations that reference the changed ConfigMap.
func (r *RHAFPortalCoreReconciler) coresForConfigMap(ctx context.Context, configMap client.Object) []reconcile.Request {
	if configMap.GetNamespace() != r.WorkloadNamespace {
		return nil
	}

	return r.requestsForCores(ctx, func(core *rhafv1alpha1.RHAFPortalCore) bool {
		return core.Spec.WanakuConfig != nil && core.Spec.WanakuConfig.ConfigMapRef.Name == configMap.GetName()
	})
}

// remainingCores enqueues the other installations when one is deleted.
func (r *RHAFPortalCoreReconciler) remainingCores(ctx context.Context, deleted client.Object) []reconcile.Request {
	return r.requestsForCores(ctx, func(core *rhafv1alpha1.RHAFPortalCore) bool {
		return core.Name != deleted.GetName()
	})
}

func (r *RHAFPortalCoreReconciler) requestsForCores(ctx context.Context, matches func(*rhafv1alpha1.RHAFPortalCore) bool) []reconcile.Request {
	cores := &rhafv1alpha1.RHAFPortalCoreList{}
	if err := r.List(ctx, cores); err != nil {
		ctrl.LoggerFrom(ctx).Error(err, "list installations for event")

		return nil
	}
	var requests []reconcile.Request
	for _, core := range cores.Items {
		if matches(&core) {
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(&core)})
		}
	}

	return requests
}

// SetupWithManager registers the controller with the manager.
func (r *RHAFPortalCoreReconciler) SetupWithManager(manager ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(manager).
		For(&rhafv1alpha1.RHAFPortalCore{}).
		Owns(&appsv1.Deployment{}).
		Owns(&corev1.Service{}).
		Owns(&networkingv1.Ingress{}).
		Watches(&corev1.ConfigMap{}, handler.EnqueueRequestsFromMapFunc(r.coresForConfigMap), builder.OnlyMetadata).
		Watches(&rhafv1alpha1.RHAFPortalCore{}, handler.EnqueueRequestsFromMapFunc(r.remainingCores), builder.WithPredicates(predicate.Funcs{
			CreateFunc:  func(event.CreateEvent) bool { return false },
			UpdateFunc:  func(event.UpdateEvent) bool { return false },
			GenericFunc: func(event.GenericEvent) bool { return false },
		})).
		Complete(r)
}

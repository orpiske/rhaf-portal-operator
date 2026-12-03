// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package controllers

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	rhafv1alpha1 "github.com/rhaf-ai/rhaf-portal-operator/api/v1alpha1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

type coreIngress struct {
	serviceName string
	portName    string
	condition   string
	spec        *rhafv1alpha1.RHAFPortalCoreIngressSpec
}

func (target coreIngress) enabled() bool {
	return target.spec == nil || target.spec.Enabled == nil || *target.spec.Enabled
}

func (r *RHAFPortalCoreReconciler) reconcileIngresses(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore, canEnable bool) error {
	mcp := coreIngress{
		serviceName: coreMCPServiceName, portName: mcpPortName,
		condition: rhafv1alpha1.ConditionIngressConfigured, spec: core.Spec.MCP.Ingress,
	}
	management := coreIngress{
		serviceName: coreManagementServiceName, portName: managementPortName,
		condition: rhafv1alpha1.ConditionManagementIngressConfigured, spec: core.Spec.Management.Ingress,
	}
	mcpSpec, mcpErr := r.desiredCoreIngress(ctx, mcp, canEnable)
	managementSpec, managementErr := r.desiredCoreIngress(ctx, management, canEnable)
	if managementSpec != nil && mcp.enabled() {
		switch {
		case mcpErr != nil:
			managementErr = errors.New("could not check management Ingress hosts against MCP Ingress")
		case ingressHostsOverlap(mcpSpec, managementSpec):
			managementErr = errors.New("management and MCP Ingresses share a host in the same ingress class")
		}
	}
	// Reconcile disablement first so its host is released before it can move to
	// the other Service. Keep errors independent and attempt both Ingresses.
	if !management.enabled() {
		managementErr = r.reconcileServiceIngress(ctx, core, management, managementSpec, managementErr)
		mcpErr = r.reconcileServiceIngress(ctx, core, mcp, mcpSpec, mcpErr)
	} else {
		mcpErr = r.reconcileServiceIngress(ctx, core, mcp, mcpSpec, mcpErr)
		managementErr = r.reconcileServiceIngress(ctx, core, management, managementSpec, managementErr)
	}

	return errors.Join(mcpErr, managementErr)
}

func (r *RHAFPortalCoreReconciler) reconcileServiceIngress(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore, target coreIngress, desired *networkingv1.IngressSpec, err error) error {
	ingress := &networkingv1.Ingress{Name: target.serviceName, Namespace: r.WorkloadNamespace}
	switch {
	case err != nil:
	case !target.enabled():
		err = r.deleteCoreIngress(ctx, core, ingress)
	case desired != nil:
		err = r.applyCoreIngress(ctx, core, ingress, *desired)
	default:
		return nil
	}

	switch {
	case err != nil:
		setCondition(core, target.condition, metav1.ConditionFalse, reasonReconcileError, err.Error())
	case target.enabled():
		setCondition(core, target.condition, metav1.ConditionTrue, "Configured", target.serviceName+" HTTPS Ingress is configured")
	default:
		setCondition(core, target.condition, metav1.ConditionFalse, "Disabled", target.serviceName+" HTTPS Ingress is disabled")
	}

	return err
}

func (r *RHAFPortalCoreReconciler) desiredCoreIngress(ctx context.Context, target coreIngress, canEnable bool) (*networkingv1.IngressSpec, error) {
	if !canEnable || !target.enabled() {
		return nil, nil
	}
	if target.spec == nil || len(target.spec.Hosts) == 0 {
		return nil, fmt.Errorf("%s Ingress requires at least one host", target.serviceName)
	}
	for _, host := range target.spec.Hosts {
		validateHost := validation.IsDNS1123Subdomain
		if strings.HasPrefix(host, "*.") {
			validateHost = validation.IsWildcardDNS1123Subdomain
		}
		if problems := validateHost(host); len(problems) != 0 {
			return nil, fmt.Errorf("%s Ingress host %q is invalid: %s", target.serviceName, host, strings.Join(problems, ", "))
		}
	}
	className, err := r.resolveIngressClass(ctx, target.spec.ClassName)
	if err != nil {
		return nil, err
	}
	hosts := slices.Sorted(slices.Values(target.spec.Hosts))
	desired := newCoreIngressSpec(target, className, hosts)

	return &desired, nil
}

func ingressHostsOverlap(mcp, management *networkingv1.IngressSpec) bool {
	if mcp == nil || !reflect.DeepEqual(mcp.IngressClassName, management.IngressClassName) {
		return false
	}
	for _, wanted := range management.Rules {
		if slices.ContainsFunc(mcp.Rules, func(rule networkingv1.IngressRule) bool { return rule.Host == wanted.Host }) {
			return true
		}
	}

	return false
}

func (r *RHAFPortalCoreReconciler) applyCoreIngress(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore, ingress *networkingv1.Ingress, desired networkingv1.IngressSpec) error {
	operation, err := controllerutil.CreateOrUpdate(ctx, r.Client, ingress, func() error {
		if ingress.ResourceVersion != "" && !metav1.IsControlledBy(ingress, core) {
			return errors.New("existing Ingress is not owned by this Core installation")
		}
		ingress.Labels = labels.Merge(ingress.Labels, coreLabels(core))
		ingress.Spec = desired

		return controllerutil.SetControllerReference(core, ingress, r.Scheme())
	})
	if err != nil {
		return fmt.Errorf("apply %s Ingress: %w", ingress.Name, err)
	}
	logWorkloadChange(ctx, "Ingress", ingress.Name, operation)

	return nil
}

func (r *RHAFPortalCoreReconciler) deleteCoreIngress(ctx context.Context, core *rhafv1alpha1.RHAFPortalCore, ingress *networkingv1.Ingress) error {
	if err := r.Get(ctx, client.ObjectKeyFromObject(ingress), ingress); err != nil {
		return client.IgnoreNotFound(err)
	}
	if !metav1.IsControlledBy(ingress, core) {
		return nil
	}

	if err := r.Delete(ctx, ingress, client.Preconditions{UID: &ingress.UID, ResourceVersion: &ingress.ResourceVersion}); err != nil {
		return client.IgnoreNotFound(err)
	}
	logWorkloadChange(ctx, "Ingress", ingress.Name, "delete requested")

	return nil
}

func newCoreIngressSpec(target coreIngress, className *string, hosts []string) networkingv1.IngressSpec {
	path := networkingv1.HTTPIngressPath{
		Path:     "/",
		PathType: new(networkingv1.PathTypePrefix),
		Backend: networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{
			Name: target.serviceName, Port: networkingv1.ServiceBackendPort{Name: target.portName},
		}},
	}
	rules := make([]networkingv1.IngressRule, 0, len(hosts))
	for _, host := range hosts {
		rules = append(rules, networkingv1.IngressRule{
			Host: host,
			HTTP: &networkingv1.HTTPIngressRuleValue{Paths: []networkingv1.HTTPIngressPath{path}},
		})
	}

	// A single empty TLS entry asks the controller to use its default certificate.
	tls := networkingv1.IngressTLS{}
	if target.spec.TLS != nil && target.spec.TLS.SecretName != nil {
		tls.SecretName = *target.spec.TLS.SecretName
		tls.Hosts = hosts
	}

	return networkingv1.IngressSpec{IngressClassName: className, Rules: rules, TLS: []networkingv1.IngressTLS{tls}}
}

func (r *RHAFPortalCoreReconciler) resolveIngressClass(ctx context.Context, explicit *string) (*string, error) {
	if explicit != nil {
		return explicit, nil
	}

	classes := &networkingv1.IngressClassList{}
	if err := r.APIReader.List(ctx, classes); err != nil {
		return nil, fmt.Errorf("list IngressClasses: %w", err)
	}
	// Follow defaulting in Kubernetes: the newest default wins, with name as
	// the tie-breaker. Resolving it explicitly also makes clearing an override work.
	var preferred *networkingv1.IngressClass
	for i := range classes.Items {
		class := &classes.Items[i]
		if class.Annotations[networkingv1.AnnotationIsDefaultIngressClass] != "true" {
			continue
		}
		if preferred == nil || class.CreationTimestamp.After(preferred.CreationTimestamp.Time) ||
			(class.CreationTimestamp.Equal(&preferred.CreationTimestamp) && class.Name < preferred.Name) {
			preferred = class
		}
	}
	if preferred == nil {
		return nil, nil
	}

	return &preferred.Name, nil
}

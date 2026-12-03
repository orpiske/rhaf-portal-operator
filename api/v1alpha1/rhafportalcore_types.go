// Copyright 2026 The RHAF Portal Operator Authors
// SPDX-License-Identifier: Apache-2.0

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// Default Core listener ports and storage size.
const (
	DefaultManagementPort int32 = 8080
	DefaultMCPPort        int32 = 8081
	DefaultStorageSize          = "100Mi"
)

// RHAFPortalCoreSpec defines the desired state of a RHAF Portal Core installation.
// +kubebuilder:validation:XValidation:rule="self.management.port != self.mcp.port",message="management and mcp ports must differ"
type RHAFPortalCoreSpec struct {
	// Image is the Core runtime container image to install.
	// +required
	// +kubebuilder:validation:MinLength=1
	Image string `json:"image"`

	// Resources configures CPU and memory requests and limits for the Core runtime.
	// +optional
	Resources corev1.ResourceRequirements `json:"resources,omitempty"`

	// Env sets environment variables for the Core container, in declaration order.
	// +optional
	// +listType=atomic
	Env []corev1.EnvVar `json:"env,omitempty"`

	// PodLabels adds labels to Core pods. Operator-managed labels take precedence.
	// +optional
	PodLabels map[string]string `json:"podLabels,omitempty"`

	// PodAnnotations adds annotations to Core pods. Operator-managed annotations take precedence.
	// +optional
	PodAnnotations map[string]string `json:"podAnnotations,omitempty"`

	// Storage configures the persistent data volume used by the Core runtime.
	// +optional
	// +kubebuilder:default={}
	Storage RHAFPortalCoreStorageSpec `json:"storage,omitempty"`

	// Management configures the internal management listener.
	// +required
	Management RHAFPortalCoreManagementSpec `json:"management"`

	// MCP configures the internal MCP listener.
	// +required
	MCP RHAFPortalCoreMCPSpec `json:"mcp"`

	// WanakuConfig references a ConfigMap key with the Wanaku bootstrap YAML.
	// The operator mounts it read-only and passes it to Core with --wanaku-config.
	// +optional
	WanakuConfig *RHAFPortalCoreWanakuConfigSpec `json:"wanakuConfig,omitempty"`

	// PodSecurityContext is applied to the Core pod. Leave it empty on OpenShift,
	// which assigns the UID and fsGroup. On other clusters, set fsGroup (for
	// example 1001) so Core can write to the data volume. Core always runs as a
	// non-root user: the operator sets runAsNonRoot and a RuntimeDefault seccomp
	// profile when they are absent.
	// +optional
	// +kubebuilder:validation:XValidation:rule="!has(self.runAsNonRoot) || self.runAsNonRoot",message="runAsNonRoot cannot be false"
	// +kubebuilder:validation:XValidation:rule="!has(self.runAsUser) || self.runAsUser != 0",message="runAsUser cannot be 0"
	PodSecurityContext *corev1.PodSecurityContext `json:"podSecurityContext,omitempty"`
}

// RHAFPortalCoreManagementSpec configures the Core management listener.
type RHAFPortalCoreManagementSpec struct {
	// Port is the management listener and Service port.
	// +optional
	// +kubebuilder:default=8080
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`

	// Ingress configures external HTTPS access to the Core management Service.
	// +required
	Ingress *RHAFPortalCoreIngressSpec `json:"ingress"`
}

// RHAFPortalCoreMCPSpec configures the Core MCP listener.
type RHAFPortalCoreMCPSpec struct {
	// Port is the MCP listener and Service port.
	// +optional
	// +kubebuilder:default=8081
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	Port int32 `json:"port,omitempty"`

	// Ingress configures external HTTPS access to the Core MCP Service.
	// +required
	Ingress *RHAFPortalCoreIngressSpec `json:"ingress"`
}

// RHAFPortalCoreIngressSpec configures external access to one Core Service.
// +kubebuilder:validation:XValidation:rule="(has(self.enabled) && !self.enabled) || (has(self.hosts) && size(self.hosts) > 0)",message="at least one host is required when ingress is enabled"
// +kubebuilder:validation:XValidation:rule="!has(self.tls) || !has(self.tls.secretName) || (has(self.hosts) && size(self.hosts) > 0)",message="hosts are required when tls.secretName is set"
type RHAFPortalCoreIngressSpec struct {
	// Enabled controls whether the operator creates an Ingress. It defaults to true.
	// +optional
	// +kubebuilder:default=true
	Enabled *bool `json:"enabled,omitempty"`

	// ClassName selects the IngressClass. Omit it to use the cluster default.
	// +optional
	// +kubebuilder:validation:MinLength=1
	ClassName *string `json:"className,omitempty"`

	// Hosts lists the DNS names accepted by this Ingress. An enabled Ingress requires at least one.
	// +optional
	// +kubebuilder:validation:items:MaxLength=253
	// +kubebuilder:validation:items:Pattern=`^(\*\.)?[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +listType=set
	Hosts []string `json:"hosts,omitempty"`

	// TLS optionally overrides the ingress controller's default certificate.
	// +optional
	TLS *RHAFPortalCoreIngressTLSSpec `json:"tls,omitempty"`
}

// RHAFPortalCoreIngressTLSSpec selects a certificate for the Ingress.
type RHAFPortalCoreIngressTLSSpec struct {
	// SecretName selects a TLS Secret in the Core workload namespace. Omit it
	// to use the ingress controller's default certificate.
	// +optional
	// +kubebuilder:validation:MinLength=1
	SecretName *string `json:"secretName,omitempty"`
}

// RHAFPortalCoreWanakuConfigSpec selects the Wanaku bootstrap configuration source.
type RHAFPortalCoreWanakuConfigSpec struct {
	// ConfigMapRef selects a key of a ConfigMap in the installation namespace.
	// +required
	ConfigMapRef ConfigMapKeyReference `json:"configMapRef"`
}

// ConfigMapKeyReference selects a key of a ConfigMap in the same namespace.
type ConfigMapKeyReference struct {
	// Name is the ConfigMap name.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`

	// Key is the ConfigMap data key that holds the YAML document.
	// +required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[-._a-zA-Z0-9]+$`
	Key string `json:"key"`
}

// RHAFPortalCoreStorageSpec configures persistent storage for Core.
type RHAFPortalCoreStorageSpec struct {
	// Size is the requested persistent-volume size, such as 10Gi. The PVC is
	// created once; later changes to this field are not applied.
	// +optional
	// +kubebuilder:default="100Mi"
	Size resource.Quantity `json:"size,omitempty"`

	// StorageClassName selects the persistent-volume storage class.
	// +optional
	StorageClassName string `json:"storageClassName,omitempty"`
}

// RHAFPortalCoreStatus defines the observed state of RHAFPortalCore.
type RHAFPortalCoreStatus struct {
	// ObservedGeneration is the most recent generation observed by the controller.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Conditions report configuration validity, registration, freshness, upstream
	// availability, presentation readiness, and (when configured) OLS state.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Condition type names shared by RHAF resources.
const (
	ConditionConfigValid                 = "ConfigValid"
	ConditionRegistered                  = "Registered"
	ConditionFresh                       = "Fresh"
	ConditionUpstreamAvailable           = "UpstreamAvailable"
	ConditionPresentationReady           = "PresentationReady"
	ConditionOLSReady                    = "OLSReady"
	ConditionCoreAvailable               = "CoreAvailable"
	ConditionIngressConfigured           = "IngressConfigured"
	ConditionManagementIngressConfigured = "ManagementIngressConfigured"
)

// +kubebuilder:object:root=true
// +kubebuilder:metadata:labels="app.kubernetes.io/part-of=rhaf-portal"
// +kubebuilder:resource:scope=Cluster,shortName=rhafcore
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=`.status.conditions[?(@.type=="PresentationReady")].status`
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=`.metadata.creationTimestamp`

// RHAFPortalCore is the cluster-scoped installation resource for RHAF Portal Core.
type RHAFPortalCore struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RHAFPortalCoreSpec   `json:"spec"`
	Status RHAFPortalCoreStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RHAFPortalCoreList contains a list of RHAFPortalCore resources.
type RHAFPortalCoreList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`

	Items []RHAFPortalCore `json:"items"`
}

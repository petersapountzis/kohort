package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// AgentSpec describes the workload requested by the user.
// +kubebuilder:validation:XValidation:rule="!has(self.persistentMounts) || (has(self.workspace) && has(self.workspace.enabled) && !self.workspace.enabled) || self.persistentMounts.all(m, m.mountPath != '/workspace')",message="disable the scratch workspace before mounting a claim at /workspace"
// +kubebuilder:validation:XValidation:rule="!has(self.runtime.files) || (has(self.workspace) && has(self.workspace.enabled) && !self.workspace.enabled) || self.runtime.files.all(f, f.mountPath != '/workspace')",message="disable the scratch workspace before mounting files at /workspace"
// +kubebuilder:validation:XValidation:rule="!has(self.security) || !has(self.securityProfileRef)",message="choose either security or securityProfileRef"
// +kubebuilder:validation:XValidation:rule="self.execution.mode != 'OnDemand' || !has(self.discovery) || (has(self.discovery.static) && !has(self.discovery.static.supportedInterfaces))",message="OnDemand discovery requires static skills without service interfaces"
// +kubebuilder:validation:XValidation:rule="!has(self.gatewayClient) || !self.gatewayClient.enabled || (has(self.serviceAccountName) && self.serviceAccountName != 'default')",message="gateway clients require a dedicated serviceAccountName"
// +kubebuilder:validation:XValidation:rule="!has(self.parameters) || self.execution.mode == 'OnDemand'",message="parameters require OnDemand execution"
type AgentSpec struct {
	// Parameters declares public, non-secret inputs to an OnDemand execution.
	// +optional
	// +listType=map
	// +listMapKey=name
	// +kubebuilder:validation:MaxItems=64
	Parameters []Parameter `json:"parameters,omitempty"`

	// +required
	Runtime AgentRuntime `json:"runtime"`

	// Execution selects the lifecycle of this Agent. Existing Agents remain Services.
	// +optional
	// +kubebuilder:default={mode:Service}
	Execution ExecutionSpec `json:"execution,omitzero"`

	// Sandbox runs this Agent image in a Kubernetes Agent Sandbox.
	// Omit to use the standard workload controller.
	// +optional
	Sandbox *SandboxSpec `json:"sandbox,omitempty"`

	// Discovery publishes one namespaced AgentCard with this Agent's name.
	// +optional
	Discovery *DiscoverySpec `json:"discovery,omitempty"`

	// Security configures agent security inline.
	// +optional
	Security *SecuritySpec `json:"security,omitempty"`

	// SecurityProfileRef selects shared security settings in this namespace.
	// Mutually exclusive with security. An unavailable profile blocks the workload.
	// +optional
	SecurityProfileRef *SecurityProfileReference `json:"securityProfileRef,omitempty"`

	// ServiceAccountName selects an existing ServiceAccount in the Agent's namespace.
	// Omit it to use the namespace default.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +optional
	ServiceAccountName string `json:"serviceAccountName,omitempty"`

	// GatewayClient mounts credentials for the Kohort gateway when enabled.
	// +optional
	GatewayClient *GatewayClientSpec `json:"gatewayClient,omitempty"`

	// AutomountServiceAccountToken enables Kubernetes API credentials in workload Pods.
	// +kubebuilder:default=false
	// +optional
	AutomountServiceAccountToken *bool `json:"automountServiceAccountToken,omitempty"`

	// Workspace mounts writable storage at /workspace in the agent container.
	// +kubebuilder:default={}
	// +optional
	Workspace *AgentWorkspace `json:"workspace,omitempty"`

	// PersistentMounts attach existing claims independently of the scratch workspace.
	// +listType=map
	// +listMapKey=mountPath
	// +optional
	PersistentMounts []PersistentMount `json:"persistentMounts,omitempty"`

	// Replicas sets Service capacity. Zero pauses a Service. Ignored for OnDemand.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`
}

// SandboxSpec selects an existing runtime for the Agent's own sandboxed Pod.
type SandboxSpec struct {
	// RuntimeClassName is the cluster-provided RuntimeClass used for isolation.
	// Kohort never falls back to the default runtime if this class is missing.
	// +required
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	RuntimeClassName string `json:"runtimeClassName"`
}

// GatewayAudience identifies tokens intended for the Kohort gateway.
const GatewayAudience = "kohort-gateway"

// GatewayClientSpec opts the runtime into a dedicated credential projection.
type GatewayClientSpec struct {
	// Enabled mounts a Pod-bound token and ca.crt from the gateway-ca ConfigMap
	// under /var/run/kohort. This does not grant permission to invoke Agents.
	// +optional
	// +kubebuilder:default=false
	Enabled bool `json:"enabled,omitempty"`
}

// Parameter describes one scalar accepted by the runtime template.
type Parameter struct {
	// +required
	// +kubebuilder:validation:MaxLength=64
	// +kubebuilder:validation:Pattern=`^[A-Za-z_][A-Za-z0-9_]*$`
	Name string `json:"name"`
	// +required
	// +kubebuilder:validation:Enum=string;integer;boolean
	Type string `json:"type"`
	// +optional
	Description string `json:"description,omitempty"`
	// +optional
	Required bool `json:"required,omitempty"`
	// Default is published on the AgentCard. It must match Type.
	// +optional
	Default *apiextensionsv1.JSON `json:"default,omitempty"`
}

// ExecutionMode determines whether Kohort maintains a service or waits for runs.
// +kubebuilder:validation:Enum=Service;OnDemand
type ExecutionMode string

const (
	ExecutionService  ExecutionMode = "Service"
	ExecutionOnDemand ExecutionMode = "OnDemand"
)

// ExecutionSpec selects how Kohort provisions compute.
type ExecutionSpec struct {
	// +optional
	// +kubebuilder:default=Service
	Mode ExecutionMode `json:"mode,omitempty"`
}

// DiscoverySpec selects exactly one source for the Agent's catalog entry.
// +kubebuilder:validation:XValidation:rule="has(self.protocol) != has(self.static)",message="choose either protocol or static discovery"
type DiscoverySpec struct {
	// Protocol discovers a card from the managed Service.
	// +kubebuilder:validation:Enum=A2A
	// +optional
	Protocol string `json:"protocol,omitempty"`

	// Static declares the complete catalog entry without querying a runtime.
	// +optional
	Static *CardDefinition `json:"static,omitempty"`
}

// SecuritySpec configures the agent container and its Pod's outbound traffic.
type SecuritySpec struct {
	// RunAsUser overrides the image's user with a non-root Linux UID.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=4294967294
	// +optional
	RunAsUser *int64 `json:"runAsUser,omitempty"`

	// ReadOnlyRootFilesystem keeps the container root filesystem read-only by default.
	// Writable volumes such as /workspace remain writable.
	// +kubebuilder:default=true
	// +optional
	ReadOnlyRootFilesystem *bool `json:"readOnlyRootFilesystem,omitempty"`

	// Egress requests outbound restrictions for the entire Pod.
	// Omit it to leave egress to existing cluster policies.
	// +optional
	Egress *EgressSpec `json:"egress,omitempty"`
}

// EgressMode selects how Kohort manages outbound connections.
// +kubebuilder:validation:Enum=AllowAll;DenyAll;AllowList
type EgressMode string

const (
	// EgressAllowAll leaves existing cluster policies in effect without adding restrictions.
	EgressAllowAll EgressMode = "AllowAll"
	// EgressDenyAll requests no outbound connections, including DNS.
	EgressDenyAll EgressMode = "DenyAll"
	// EgressAllowList requests only the listed destinations and required DNS lookups.
	EgressAllowList EgressMode = "AllowList"
)

// EgressSpec describes outbound traffic for an Agent Pod.
// +kubebuilder:validation:XValidation:rule="(self.mode == 'AllowList') == has(self.allow)",message="allow is required only for AllowList and must otherwise be omitted"
type EgressSpec struct {
	// +required
	Mode EgressMode `json:"mode"`

	// Allow lists permitted TCP destinations.
	// +kubebuilder:validation:MaxItems=256
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +optional
	Allow []EgressRule `json:"allow,omitempty"`
}

// EgressRule pairs one destination with one TCP port.
// +kubebuilder:validation:XValidation:rule="has(self.domain) != has(self.cidr)",message="specify exactly one of domain or cidr"
// +kubebuilder:validation:XValidation:rule="!has(self.tls) || has(self.domain)",message="tls is only supported for domain rules"
type EgressRule struct {
	// Domain is an exact lowercase DNS name. Wildcards are unsupported.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?([.][a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*[.][a-z]([-a-z0-9]{0,61}[a-z0-9])?$`
	// +optional
	Domain string `json:"domain,omitempty"`

	// TLS requires a TLS handshake with SNI matching Domain. Defaults to true
	// for domain rules on every port. Set false to allow TCP without an SNI check.
	// +optional
	TLS *bool `json:"tls,omitempty"`

	// CIDR is an IPv4 or IPv6 network.
	// +kubebuilder:validation:MaxLength=49
	// +kubebuilder:validation:XValidation:rule="isCIDR(self)",message="expected a valid network prefix"
	// +optional
	CIDR string `json:"cidr,omitempty"`

	// Port is the destination TCP port.
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +required
	Port int32 `json:"port"`
}

// AgentWorkspace provides a separate disk-backed emptyDir for each Pod.
type AgentWorkspace struct {
	// Enabled mounts scratch storage at /workspace.
	// +kubebuilder:default=true
	// +optional
	Enabled *bool `json:"enabled,omitempty"`

	// SizeLimit bounds scratch storage per Pod.
	// +kubebuilder:default="1Gi"
	// +kubebuilder:validation:XValidation:rule="quantity(string(self)).isGreaterThan(quantity('0'))",message="sizeLimit must be positive"
	// +optional
	SizeLimit *resource.Quantity `json:"sizeLimit,omitempty"`
}

// PersistentMount references storage managed independently of the Agent.
type PersistentMount struct {
	// ClaimName names a PersistentVolumeClaim in the Agent's namespace.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +required
	ClaimName string `json:"claimName"`

	// MountPath is a unique absolute directory path in the agent container.
	// Use a clean path without empty segments, "." or "..".
	// +kubebuilder:validation:Pattern=`^(/([.]?[^./:\x00]|[.][.][^/:\x00])[^/:\x00]*)+$`
	// +required
	MountPath string `json:"mountPath"`

	// ReadOnly requests a read-only mount.
	// +optional
	ReadOnly bool `json:"readOnly,omitempty"`
}

// FileItem maps a key to a file inside a read-only projected directory.
type FileItem struct {
	// Key must exist in the referenced Secret or ConfigMap.
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[.]?[a-zA-Z0-9_-][a-zA-Z0-9._-]*$`
	// +required
	Key string `json:"key"`

	// Path is relative to the mount directory. Each component must be a clean filename.
	// +kubebuilder:validation:MaxLength=4096
	// +kubebuilder:validation:Pattern=`^([.]?[^./\x00][^/\x00]*/)*[.]?[^./\x00][^/\x00]*$`
	// +required
	Path string `json:"path"`
}

// FileSource names an existing object in the Agent's namespace.
type FileSource struct {
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?([.][a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	// +required
	Name string `json:"name"`

	// Items selects required keys and their output paths. Omit to project all keys.
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +optional
	Items []FileItem `json:"items,omitzero"`
}

// FileProjection selects one source in an ordered projection.
// +kubebuilder:validation:XValidation:rule="has(self.configMapRef) != has(self.secretRef)",message="choose exactly one of configMapRef or secretRef"
type FileProjection struct {
	// ConfigMapRef supplies configuration files.
	// +optional
	ConfigMapRef *FileSource `json:"configMapRef,omitempty"`

	// SecretRef supplies credential files.
	// +optional
	SecretRef *FileSource `json:"secretRef,omitempty"`
}

// FileMount projects the selected files into one read-only directory.
// +kubebuilder:validation:XValidation:rule="has(self.sources) ? !(has(self.configMapRef) || has(self.secretRef)) : has(self.configMapRef) != has(self.secretRef)",message="choose exactly one of configMapRef, secretRef or sources"
type FileMount struct {
	// MountPath is a unique absolute directory path in the agent container.
	// Use a clean path without empty segments, "." or "..".
	// +kubebuilder:validation:Pattern=`^(/([.]?[^./:\x00]|[.][.][^/:\x00])[^/:\x00]*)+$`
	// +required
	MountPath string `json:"mountPath"`

	// ConfigMapRef is shorthand for a single ConfigMap projection.
	// +optional
	ConfigMapRef *FileSource `json:"configMapRef,omitempty"`

	// SecretRef is shorthand for a single Secret projection.
	// +optional
	SecretRef *FileSource `json:"secretRef,omitempty"`

	// Sources are projected in order. Explicit item paths must be unique.
	// For unfiltered sources, later sources override earlier filenames.
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	// +optional
	Sources []FileProjection `json:"sources,omitempty"`
}

// AgentRuntime defines how an agent is executed.
type AgentRuntime struct {
	// Image identifies the container that will serve the agent.
	// +kubebuilder:validation:MinLength=1
	// +required
	Image string `json:"image"`

	// Port is the port the agent listens on. It defaults to 8080.
	// +kubebuilder:default=8080
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=65535
	// +optional
	Port *int32 `json:"port,omitempty"`

	// Args overrides the image arguments. OnDemand supports ${name} placeholders.
	// +optional
	// +listType=atomic
	Args []string `json:"args,omitempty"`

	// Env contains individually managed variables with unique names.
	// +listType=map
	// +listMapKey=name
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// EnvFrom is an ordered list managed as a unit.
	// +listType=atomic
	// +optional
	EnvFrom []corev1.EnvFromSource `json:"envFrom,omitempty"`

	// Files mounts ConfigMaps and Secrets in read-only directories.
	// +listType=map
	// +listMapKey=mountPath
	// +optional
	Files []FileMount `json:"files,omitempty"`

	// Resources specifies requests and limits per agent container.
	// +optional
	Resources *AgentResources `json:"resources,omitempty"`
}

// AgentResources configures resource quantities for one agent replica.
type AgentResources struct {
	// Requests specifies the resources used for scheduling.
	// +optional
	Requests corev1.ResourceList `json:"requests,omitempty"`

	// Limits specifies the maximum resources the container may use.
	// +optional
	Limits corev1.ResourceList `json:"limits,omitempty"`
}

// Agent condition types form part of the public status API.
const (
	ConditionAvailable       = "Available"
	ConditionReady           = "Ready"
	ConditionDeploymentReady = "DeploymentReady"
	ConditionSandboxReady    = "SandboxReady"
	ConditionServiceReady    = "ServiceReady"
)

// AgentStatus defines the observed state of Agent.
type AgentStatus struct {
	// ObservedGeneration is the Agent generation the controller last processed.
	// A match with metadata.generation does not imply readiness.
	// +kubebuilder:validation:Minimum=1
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// ReadyReplicas counts ready Pods. Omitted until the first observation.
	// +kubebuilder:validation:Minimum=0
	// +optional
	ReadyReplicas *int32 `json:"readyReplicas,omitempty"`

	// Conditions describe the workload, including why it is or is not Ready.
	// +listType=map
	// +listMapKey=type
	// +optional
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="self.metadata.name.matches('^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$')",message="Agent name must be a DNS label starting with a letter and at most 63 characters long"
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=".spec.execution.mode"
// +kubebuilder:printcolumn:name="Desired",type=integer,JSONPath=".spec.replicas",priority=1
// +kubebuilder:printcolumn:name="Ready",type=string,JSONPath=".status.conditions[?(@.type=='Ready')].status"
// +kubebuilder:printcolumn:name="Available",type=string,JSONPath=".status.conditions[?(@.type=='Available')].status"
// +kubebuilder:printcolumn:name="ReadyPods",type=integer,JSONPath=".status.readyReplicas"
// +kubebuilder:printcolumn:name="Generation",type=integer,JSONPath=".metadata.generation",priority=1
// +kubebuilder:printcolumn:name="Observed",type=integer,JSONPath=".status.observedGeneration",priority=1
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// Agent is the Schema for the agents API
type Agent struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of Agent
	// +required
	Spec AgentSpec `json:"spec"`

	// status defines the observed state of Agent
	// +optional
	Status AgentStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// AgentList contains a list of Agent
type AgentList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []Agent `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &Agent{}, &AgentList{})
		return nil
	})
}

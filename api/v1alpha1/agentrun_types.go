package v1alpha1

import (
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

// AgentRevision identifies one version of an Agent definition.
type AgentRevision struct {
	// +required
	// +kubebuilder:validation:Type=string
	// +kubebuilder:validation:MinLength=1
	UID types.UID `json:"uid"`
	// +required
	// +kubebuilder:validation:Minimum=1
	Generation int64 `json:"generation"`
}

// AgentRunSpec requests one execution. Submit a new run to change the task.
// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="a submitted AgentRun is immutable"
type AgentRunSpec struct {
	// +required
	AgentRef AgentReference `json:"agentRef"`

	// ExpectedAgent binds the request to the Agent checked by the caller.
	// Omit to resolve the latest definition when preparing the workload.
	// +optional
	ExpectedAgent *AgentRevision `json:"expectedAgent,omitempty"`

	// Parameters contains non-secret invocation values keyed by Agent parameter name.
	// +optional
	// +kubebuilder:validation:MaxProperties=64
	Parameters map[string]apiextensionsv1.JSON `json:"parameters,omitempty"`

	// TimeoutSeconds limits the workload's active time.
	// +optional
	// +kubebuilder:validation:Minimum=1
	// +kubebuilder:validation:Maximum=86400
	// +kubebuilder:default=600
	TimeoutSeconds int64 `json:"timeoutSeconds,omitempty"`

	// TTLSecondsAfterFinished retains child resources after recording the outcome.
	// +optional
	// +kubebuilder:validation:Minimum=0
	// +kubebuilder:validation:Maximum=604800
	// +kubebuilder:default=300
	TTLSecondsAfterFinished *int32 `json:"ttlSecondsAfterFinished,omitempty"`
}

// AgentRunPhase is the lifecycle of one invocation.
// +kubebuilder:validation:Enum=Pending;Running;Succeeded;Failed
type AgentRunPhase string

const (
	RunPending   AgentRunPhase = "Pending"
	RunRunning   AgentRunPhase = "Running"
	RunSucceeded AgentRunPhase = "Succeeded"
	RunFailed    AgentRunPhase = "Failed"
)

// AgentRunStatus records the pinned workload identity and the outcome.
type AgentRunStatus struct {
	Phase           AgentRunPhase `json:"phase,omitempty"`
	Reason          string        `json:"reason,omitempty"`
	Message         string        `json:"message,omitempty"`
	AgentUID        types.UID     `json:"agentUID,omitempty"`
	AgentGeneration int64         `json:"agentGeneration,omitempty"`
	// SnapshotDigest pins the Agent identity and egress settings before workload creation.
	SnapshotDigest string    `json:"snapshotDigest,omitempty"`
	JobName        string    `json:"jobName,omitempty"`
	JobUID         types.UID `json:"jobUID,omitempty"`
	// SandboxName pins the selected backend before creating a suspended Sandbox.
	SandboxName string       `json:"sandboxName,omitempty"`
	SandboxUID  types.UID    `json:"sandboxUID,omitempty"`
	StartedAt   *metav1.Time `json:"startedAt,omitempty"`
	FinishedAt  *metav1.Time `json:"finishedAt,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=".spec.agentRef.name"
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=".status.phase"
// +kubebuilder:printcolumn:name="Reason",type=string,JSONPath=".status.reason"
// +kubebuilder:printcolumn:name="Job",type=string,JSONPath=".status.jobName"
// +kubebuilder:printcolumn:name="Sandbox",type=string,JSONPath=".status.sandboxName"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// AgentRun is the Schema for the agentruns API
type AgentRun struct {
	metav1.TypeMeta `json:",inline"`

	// metadata is a standard object metadata
	// +optional
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// spec defines the desired state of AgentRun
	// +required
	Spec AgentRunSpec `json:"spec"`

	// status defines the observed state of AgentRun
	// +optional
	Status AgentRunStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// AgentRunList contains a list of AgentRun
type AgentRunList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []AgentRun `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &AgentRun{}, &AgentRunList{})
		return nil
	})
}

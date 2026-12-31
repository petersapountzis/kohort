package v1alpha1

import (
	"github.com/a2aproject/a2a-go/v2/a2a"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// AgentCardSpec advertises the skills of an Agent, even when it has no running Pods.
type AgentCardSpec struct {
	// Parameters is copied from the Agent. Runtime bindings remain private.
	// +optional
	// +listType=map
	// +listMapKey=name
	Parameters []Parameter `json:"parameters,omitempty"`

	// AgentRef selects the Agent in this card's namespace.
	// +required
	AgentRef AgentReference `json:"agentRef"`

	CardDefinition `json:",inline"`
}

// CardDefinition holds all advertised skills and optional invocation interfaces.
// +kubebuilder:validation:XValidation:rule="!has(self.supportedInterfaces) || (has(self.version) && has(self.defaultInputModes) && has(self.defaultOutputModes))",message="A2A interfaces require version, defaultInputModes and defaultOutputModes"
type CardDefinition struct {
	// Description summarizes when to use this Agent.
	// +required
	// +kubebuilder:validation:MinLength=1
	Description string `json:"description"`

	// Version identifies the agent release, independently of the A2A protocol version.
	// +optional
	// +kubebuilder:validation:MinLength=1
	Version string `json:"version,omitempty"`

	// SupportedInterfaces declares A2A endpoints in preference order.
	// Omit for a catalog entry without a callable A2A interface.
	// +optional
	// +listType=atomic
	// +kubebuilder:validation:MinItems=1
	SupportedInterfaces []AgentInterfaceSpec `json:"supportedInterfaces,omitempty"`

	// Capabilities describes optional A2A features supported by the runtime.
	// +optional
	Capabilities *AgentCapabilities `json:"capabilities,omitempty"`

	// DefaultInputModes lists media types accepted by the agent.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:MinLength=1
	DefaultInputModes []string `json:"defaultInputModes,omitempty"`

	// DefaultOutputModes lists media types returned by the agent.
	// +optional
	// +listType=set
	// +kubebuilder:validation:MinItems=1
	// +kubebuilder:validation:items:MinLength=1
	DefaultOutputModes []string `json:"defaultOutputModes,omitempty"`

	// Skills lists the capabilities callers can discover by ID.
	// +required
	// +listType=map
	// +listMapKey=id
	// +kubebuilder:validation:MinItems=1
	Skills []AgentSkill `json:"skills"`
}

// AgentInterfaceSpec describes an A2A interface on the referenced Agent's Service.
type AgentInterfaceSpec struct {
	// ProtocolBinding selects the transport used for A2A requests.
	// +required
	// +kubebuilder:validation:Enum=JSONRPC;GRPC;"HTTP+JSON"
	ProtocolBinding a2a.TransportProtocol `json:"protocolBinding"`

	// ProtocolVersion is the A2A version spoken at this path.
	// +required
	// +kubebuilder:validation:Enum="1.0"
	ProtocolVersion a2a.ProtocolVersion `json:"protocolVersion"`

	// Path is the invocation path on the Service, excluding the host, query and fragment.
	// +optional
	// +kubebuilder:default="/"
	// +kubebuilder:validation:Pattern=`^/([a-zA-Z0-9_~-][a-zA-Z0-9._~-]*/)*([a-zA-Z0-9_~-][a-zA-Z0-9._~-]*)?$`
	Path string `json:"path,omitempty"`
}

// AgentCapabilities describes the A2A features advertised by a static card.
type AgentCapabilities struct {
	// Streaming indicates support for streaming task updates.
	// +optional
	Streaming bool `json:"streaming,omitempty"`

	// PushNotifications indicates support for asynchronous task notifications.
	// +optional
	PushNotifications bool `json:"pushNotifications,omitempty"`
}

// AgentReference names an Agent in the same namespace.
type AgentReference struct {
	// +required
	// +kubebuilder:validation:Pattern=`^[a-z]([-a-z0-9]{0,61}[a-z0-9])?$`
	Name string `json:"name"`
}

// AgentSkill describes one capability advertised by an Agent.
type AgentSkill struct {
	// ID identifies the skill within this card.
	// +required
	// +kubebuilder:validation:MinLength=1
	ID string `json:"id"`

	// Name is the human-readable name of the skill.
	// +required
	// +kubebuilder:validation:MinLength=1
	Name string `json:"name"`

	// Description explains what the skill does.
	// +optional
	Description string `json:"description,omitempty"`

	// Tags are keywords for finding the skill.
	// +optional
	// +listType=set
	Tags []string `json:"tags,omitempty"`
}

// AgentCardStatus describes the in-cluster endpoints resolved for this card.
type AgentCardStatus struct {
	// ExecutionMode identifies the invocation model of the referenced Agent.
	// +optional
	ExecutionMode ExecutionMode `json:"executionMode,omitempty"`

	// SupportedInterfaces contains the resolved Service URLs in preference order.
	// +optional
	// +listType=atomic
	SupportedInterfaces []a2a.AgentInterface `json:"supportedInterfaces,omitempty"`

	// Conditions report availability independently of catalog membership.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:validation:XValidation:rule="self.metadata.name == self.spec.agentRef.name",message="an AgentCard must have the same name as its Agent"
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=".status.executionMode"
// +kubebuilder:printcolumn:name="Available",type=string,JSONPath=".status.conditions[?(@.type=='Available')].status"
// +kubebuilder:printcolumn:name="Agent",type=string,JSONPath=".spec.agentRef.name"
// +kubebuilder:printcolumn:name="Description",type=string,JSONPath=".spec.description"
// +kubebuilder:printcolumn:name="Age",type=date,JSONPath=".metadata.creationTimestamp"

// AgentCard is a controller-managed projection of one discoverable Agent.
type AgentCard struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitzero"`

	// +required
	Spec AgentCardSpec `json:"spec"`

	// +optional
	Status AgentCardStatus `json:"status,omitzero"`
}

// +kubebuilder:object:root=true

// AgentCardList contains a list of AgentCard
type AgentCardList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitzero"`
	Items           []AgentCard `json:"items"`
}

func init() {
	SchemeBuilder.Register(func(s *runtime.Scheme) error {
		s.AddKnownTypes(SchemeGroupVersion, &AgentCard{}, &AgentCardList{})
		return nil
	})
}

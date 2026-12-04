package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// TriggerSource binds the Trigger to a concrete source (queue URL,
// topic, ...) or, for the http mode, optionally carries only a path
// prefix (the Trigger *is* the source).
type TriggerSource struct {
	// ref is the concrete source reference (e.g. the SQS queue URL).
	Ref string `json:"ref,omitempty"`
	// path is the http-mode route prefix.
	Path string `json:"path,omitempty"`
}

// TriggerDelivery overrides the mode's delivery defaults in semantic
// terms (never transport terms).
type TriggerDelivery struct {
	MaxAttempts int32 `json:"maxAttempts,omitempty"`
}

// TriggerSpec defines the desired state of Trigger: the per-function
// binding between a running Function and a concrete source.
type TriggerSpec struct {
	// functionRef points at the Function (the rollout) - the wiring
	// target is an explicit spec edge, not an operator-guessed one.
	FunctionRef     string          `json:"functionRef"`
	InvocationMode  string          `json:"invocationMode"`
	Source          *TriggerSource  `json:"source,omitempty"`
	CredentialRef   *LocalRefSimple `json:"credentialRef,omitempty"`
	Delivery        *TriggerDelivery `json:"delivery,omitempty"`
}

// TriggerStatus defines the observed state of Trigger.
type TriggerStatus struct {
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Function",type=string,JSONPath=`.spec.functionRef`
// +kubebuilder:printcolumn:name="Mode",type=string,JSONPath=`.spec.invocationMode`
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.source.ref`

// Trigger is the namespaced, per-function binding: the join point
// between a running Function and a concrete source, carrying its
// delivery policy.
type Trigger struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   TriggerSpec   `json:"spec,omitempty"`
	Status TriggerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// TriggerList contains a list of Trigger.
type TriggerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Trigger `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Trigger{}, &TriggerList{})
}

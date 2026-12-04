package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// InvocationModeSpec describes the invocation contract: how a function
// is invoked, whatever the payload.
type InvocationModeSpec struct {
	// family groups modes that share machinery (http | queue | ...).
	Family string `json:"family"`
	// adapter is the fallback adapter image when the runtime lacks
	// native mode support.
	Adapter string `json:"adapter,omitempty"`
	// kedaScaler names the KEDA scaler for this mode.
	KedaScaler string `json:"kedaScaler,omitempty"`
	// credentialKinds lists the Credential kinds this mode accepts.
	CredentialKinds []string `json:"credentialKinds,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Family",type=string,JSONPath=`.spec.family`
// +kubebuilder:printcolumn:name="Adapter",type=string,JSONPath=`.spec.adapter`

// InvocationMode is the cluster-scoped invocation contract: how a
// function is invoked - over HTTP, per queue message, ... - whatever
// the payload.
type InvocationMode struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec InvocationModeSpec `json:"spec,omitempty"`
}

// +kubebuilder:object:root=true
// InvocationModeList contains a list of InvocationMode.
type InvocationModeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []InvocationMode `json:"items"`
}

func init() {
	SchemeBuilder.Register(&InvocationMode{}, &InvocationModeList{})
}

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// CredentialSpec is an admin-managed external-system identity plus its
// permission envelope. Referenced by name, never inlined; never flows
// through kalf.yaml, the BuildSource, or the build.
type CredentialSpec struct {
	// kind is the credential kind (aws-irsa, sasl-plain, mtls, ...).
	Kind string `json:"kind"`
	// roleArn is the aws-irsa role (copied onto the function's
	// serviceaccount; nothing is stored).
	RoleArn string `json:"roleArn,omitempty"`
	// secretRef names a Secret for secret-based kinds.
	SecretRef string `json:"secretRef,omitempty"`
	// permittedSources governs Trigger-side source binding.
	PermittedSources []string `json:"permittedSources,omitempty"`
	// permittedFunctions restricts which functions may use this
	// credential (empty = any function in the namespace).
	PermittedFunctions []string `json:"permittedFunctions,omitempty"`
}

// CredentialStatus defines the observed state of Credential.
type CredentialStatus struct {
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Kind",type=string,JSONPath=`.spec.kind`

// Credential is the admin-managed identity and policy seam for
// external systems: the Trigger's source permissions, and the
// function's data-access identities.
type Credential struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   CredentialSpec   `json:"spec,omitempty"`
	Status CredentialStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// CredentialList contains a list of Credential.
type CredentialList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Credential `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Credential{}, &CredentialList{})
}

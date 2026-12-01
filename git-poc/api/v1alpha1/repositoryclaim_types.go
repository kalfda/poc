/*
Copyright 2026.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RepositoryClaimSpec defines the desired state of RepositoryClaim.
type RepositoryClaimSpec struct {
	// Name of the repository to be created on the git server.
	// Defaults to the RepositoryClaim's metadata.name.
	// +optional
	RepositoryName string `json:"repositoryName,omitempty"`

	// GitServerRef optionally selects which GitServer the repository is
	// provisioned on. If empty, the operator uses the (single) GitServer
	// known to it.
	// +optional
	GitServerRef string `json:"gitServerRef,omitempty"`

	// Description of the repository.
	// +optional
	Description string `json:"description,omitempty"`

	// Organization on the git server under which the repository is
	// created. Defaults to the claim's namespace.
	// +optional
	Organization string `json:"organization,omitempty"`

	// Public makes the repository readable by anyone on the git server.
	// Defaults to false (private repository).
	// +optional
	Public bool `json:"public,omitempty"`

	// SSHPublicKey, if set, is registered as a read-only deploy key on
	// the provisioned repository, allowing pulls over SSH without any
	// further credentials. Exactly one of SSHPublicKey and
	// CredentialsSecret can be used.
	// +optional
	SSHPublicKey string `json:"sshPublicKey,omitempty"`

	// CredentialsSecret requests that the operator generates
	// repository-scoped HTTP credentials and stores them in a Secret
	// (of the given name, in the claim's namespace) that can be used to
	// clone the repository over HTTPS.
	// +optional
	CredentialsSecret string `json:"credentialsSecret,omitempty"`
}

// RepositoryClaimStatus defines the observed state of RepositoryClaim.
type RepositoryClaimStatus struct {
	// Phase of the claim: "", "Pending", "Ready" or "Failed".
	// +optional
	Phase string `json:"phase,omitempty"`

	// Reference to the (operator-internal) Repository resource backing
	// this claim.
	// +optional
	RepositoryRef *corev1.ObjectReference `json:"repositoryRef,omitempty"`

	// URL for cloning the repository over SSH (deploy key access).
	// +optional
	CloneURLSSH string `json:"cloneUrlSSH,omitempty"`

	// URL for cloning the repository over HTTPS (basic auth).
	// +optional
	CloneURLHTTP string `json:"cloneUrlHTTP,omitempty"`

	// Reference to the Secret in this namespace containing HTTP clone
	// credentials (keys: username, password), if the claim requested
	// credentialsSecret.
	// +optional
	CredentialsSecretRef *corev1.LocalObjectReference `json:"credentialsSecretRef,omitempty"`

	// Conditions represent the latest available observations of the
	// claim's state.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Repository",type=string,JSONPath=`.status.repositoryRef.name`

// RepositoryClaim is the Schema for the repositoryclaims API. Users create
// RepositoryClaims in their own namespace to request a git repository; the
// operator provisions it on a GitServer and reports the clone URLs and
// credentials in the status.
type RepositoryClaim struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RepositoryClaimSpec   `json:"spec,omitempty"`
	Status RepositoryClaimStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RepositoryClaimList contains a list of RepositoryClaim.
type RepositoryClaimList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []RepositoryClaim `json:"items"`
}

func init() {
	SchemeBuilder.Register(&RepositoryClaim{}, &RepositoryClaimList{})
}

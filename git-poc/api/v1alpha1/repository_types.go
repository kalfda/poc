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

// RepositorySpec defines the desired state of Repository: the operator's
// internal representation of a repository on a GitServer. End users should
// not create or touch these; they are owned by the operator (one per
// RepositoryClaim) and live in the operator's namespace.
type RepositorySpec struct {
	// ServerRef references the GitServer this repository lives on.
	// +kubebuilder:validation:Required
	ServerRef string `json:"serverRef"`

	// Owner is the organization/user account on the git server owning
	// the repository.
	// +kubebuilder:validation:Required
	Owner string `json:"owner"`

	// Name is the repository name on the git server.
	// +kubebuilder:validation:Required
	Name string `json:"name"`

	// Description of the repository.
	// +optional
	Description string `json:"description,omitempty"`

	// Public makes the repository readable by anyone on the git server.
	// +optional
	Public bool `json:"public,omitempty"`

	// SSHPublicKey to register as a read-only deploy key, if any.
	// +optional
	SSHPublicKey string `json:"sshPublicKey,omitempty"`

	// GenerateCredentials requests generation of repository-scoped HTTP
	// credentials for the claiming user.
	// +optional
	GenerateCredentials bool `json:"generateCredentials,omitempty"`

	// ClaimRef references the RepositoryClaim this repository was
	// created for.
	ClaimRef *corev1.ObjectReference `json:"claimRef,omitempty"`
}

// RepositoryStatus defines the observed state of Repository.
type RepositoryStatus struct {
	// Phase of the repository: "", "Pending", "Ready" or "Failed".
	// +optional
	Phase string `json:"phase,omitempty"`

	// ID of the repository on the git server.
	// +optional
	RepositoryID int64 `json:"repositoryId,omitempty"`

	// CloneURLSSH is the SSH clone URL.
	// +optional
	CloneURLSSH string `json:"cloneUrlSSH,omitempty"`

	// CloneURLHTTP is the HTTPS clone URL.
	// +optional
	CloneURLHTTP string `json:"cloneUrlHTTP,omitempty"`

	// CredentialsSecretRef references the Secret (in the operator
	// namespace) holding the generated repository-scoped credentials, if
	// any. The RepositoryClaim controller copies it into the claim's
	// namespace.
	// +optional
	CredentialsSecretRef *corev1.LocalObjectReference `json:"credentialsSecretRef,omitempty"`

	// Conditions represent the latest available observations of the
	// repository's state.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Phase",type=string,JSONPath=`.status.phase`
// +kubebuilder:printcolumn:name="Server",type=string,JSONPath=`.spec.serverRef`
// +kubebuilder:printcolumn:name="Repo",type=string,JSONPath=`.spec.owner`

// Repository is the Schema for the repositories API. It is operator-internal
// state representing a repository on a GitServer.
type Repository struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RepositorySpec   `json:"spec,omitempty"`
	Status RepositoryStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// RepositoryList contains a list of Repository.
type RepositoryList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Repository `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Repository{}, &RepositoryList{})
}

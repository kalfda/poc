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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// GitServerSpec defines the desired state of GitServer: a single git server
// instance (e.g. Gitea/Forgejo) the operator is able to provision
// repositories on.
type GitServerSpec struct {
	// Base URL of the git server API, e.g. "http://gitea.gitea:3000".
	// +kubebuilder:validation:Required
	URL string `json:"url"`

	// Reference to a Secret in the operator namespace containing the
	// server credentials. The secret must contain either:
	//   - "username" and "password" (basic auth for an admin user), or
	//   - "username" and "token" (a pre-generated admin access token)
	// +kubebuilder:validation:Required
	AdminSecretRef string `json:"adminSecretRef"`

	// Name of the organization on the git server under which claimed
	// repositories are created. Defaults to the RepositoryClaim's
	// namespace if empty.
	// +optional
	DefaultOrganization string `json:"defaultOrganization,omitempty"`
}

// GitServerStatus defines the observed state of GitServer.
type GitServerStatus struct {
	// Version reported by the git server, if reachable.
	// +optional
	Version string `json:"version,omitempty"`

	// Conditions represent the latest available observations of the
	// GitServer's state.
	// +optional
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:subresource:status

// GitServer is the Schema for the gitservers API. It describes a git server
// (and its admin credentials) on which the operator can provision
// repositories.
type GitServer struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   GitServerSpec   `json:"spec,omitempty"`
	Status GitServerStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// GitServerList contains a list of GitServer.
type GitServerList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []GitServer `json:"items"`
}

func init() {
	SchemeBuilder.Register(&GitServer{}, &GitServerList{})
}

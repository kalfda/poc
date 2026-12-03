package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// RepositoryRef points a BuildSource at its repository: either a
// RepositoryClaim (provisioned by the git plane) or an existing URL.
type RepositoryRef struct {
	// repositoryClaimRef references a RepositoryClaim in this namespace.
	RepositoryClaimRef *LocalRef `json:"repositoryClaimRef,omitempty"`
	// url is an existing git repository (with authSecretRef for private ones).
	URL string `json:"url,omitempty"`
	// branch is the identity branch; unset = the repository's default.
	Branch string `json:"branch,omitempty"`
	// authSecretRef names a Secret (username/password keys) for URL clones.
	AuthSecretRef *LocalRef `json:"authSecretRef,omitempty"`
}

// LocalRef is a same-namespace object reference.
type LocalRef struct {
	Name string `json:"name"`
}

// BuildSourceSpec defines the desired state of BuildSource: the
// identity that owns a build stream. Everything materialization-related
// is observed from kalf.yaml in the repository - never specified here.
type BuildSourceSpec struct {
	Repository RepositoryRef `json:"repository"`
}

// ObservedKalf is the kalf.yaml observed at the source revision.
type ObservedKalf struct {
	APIVersion string   `json:"apiVersion,omitempty"`
	Runtime    string   `json:"runtime,omitempty"`
	Extensions []string `json:"extensions,omitempty"`
	Interface  string   `json:"interface,omitempty"`
	EventTypes []string `json:"eventtypes,omitempty"`
}

// SourceRevision is the identity-branch state the status reflects.
type SourceRevision struct {
	Branch string `json:"branch,omitempty"`
	SHA    string `json:"sha,omitempty"`
}

// BuildSourceStatus defines the observed state of BuildSource.
type BuildSourceStatus struct {
	SourceRevision SourceRevision   `json:"sourceRevision,omitempty"`
	Kalf           ObservedKalf     `json:"kalf,omitempty"`
	CloneURL       string           `json:"cloneUrl,omitempty"`
	// +kubebuilder:validation:MaxItems=8
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Runtime",type=string,JSONPath=`.status.kalf.runtime`
// +kubebuilder:printcolumn:name="Revision",type=string,JSONPath=`.status.sourceRevision.sha`
// +kubebuilder:printcolumn:name="Conditions",type=string,JSONPath=`.status.conditions[*].type`

// BuildSource is the identity that owns a build stream: a repository
// plus an identity branch. The home of the observed kalf.yaml state.
type BuildSource struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   BuildSourceSpec   `json:"spec,omitempty"`
	Status BuildSourceStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// BuildSourceList contains a list of BuildSource.
type BuildSourceList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []BuildSource `json:"items"`
}

func init() {
	SchemeBuilder.Register(&BuildSource{}, &BuildSourceList{})
}

package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// ExtensionSpec defines the desired state of an Extension (a data
// image; label-imported).
type ExtensionSpec struct {
	Stream                string                `json:"stream,omitempty"`
	Default               bool                  `json:"default,omitempty"`
	Image                 string                `json:"image"`
	Runtimes              []string              `json:"runtimes,omitempty"` // reference syntax: "go", "go:1.0"
	EventTypes            []string              `json:"eventtypes,omitempty"`
	FragmentSchemaVersion string                `json:"fragmentSchemaVersion,omitempty"`
	RequiredConfig        []RequiredConfigEntry `json:"requiredConfig,omitempty"`
	RebuildPolicy         string                `json:"rebuildPolicy,omitempty"`
}

// ExtensionStatus defines the observed state of an Extension.
type ExtensionStatus struct {
	ResolvedImage string `json:"resolvedImage,omitempty"`
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Stream",type=string,JSONPath=`.spec.stream`
// +kubebuilder:printcolumn:name="Default",type=boolean,JSONPath=`.spec.default`
// +kubebuilder:printcolumn:name="Image",type=string,JSONPath=`.spec.image`

// Extension is the imported projection of an extension data image.
type Extension struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ExtensionSpec   `json:"spec,omitempty"`
	Status ExtensionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// ExtensionList contains a list of Extension.
type ExtensionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Extension `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Extension{}, &ExtensionList{})
}

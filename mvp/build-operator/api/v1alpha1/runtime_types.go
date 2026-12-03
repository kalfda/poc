package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// NamedRef is one named image input (name is the Containerfile ARG name).
type NamedRef struct {
	Name string `json:"name"`
	// Tag refs float (the resolver pins them to digests); digest refs
	// pass through untouched.
	Ref string `json:"ref"`
}

// RequiredConfigEntry is one declared config key (declaration only,
// never a value).
type RequiredConfigEntry struct {
	Name        string `json:"name"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
}

// ModeClaim is an invocation-mode support claim.
type ModeClaim struct {
	Name   string `json:"name"`
	Native string `json:"native,omitempty"` // passed suite version when native
}

// RuntimeSpec defines the desired state of a Runtime (label-imported;
// admin-owned exceptions: rebuildPolicy and digest-pinned input refs).
type RuntimeSpec struct {
	Stream                string                `json:"stream,omitempty"`
	Default               bool                  `json:"default,omitempty"`
	Language              string                `json:"language,omitempty"`
	Inputs                []NamedRef            `json:"inputs,omitempty"`
	Containerfile         string                `json:"containerfile,omitempty"`
	EventTypes            []string              `json:"eventTypes,omitempty"`
	Interfaces            []string              `json:"interfaces,omitempty"`
	Modes                 []ModeClaim           `json:"modes,omitempty"`
	KalfYamlSchemaVersions []string             `json:"kalfYamlSchemaVersions,omitempty"`
	FragmentSchemaVersion string                `json:"fragmentSchemaVersion,omitempty"`
	RequiredConfig        []RequiredConfigEntry `json:"requiredConfig,omitempty"`
	RebuildPolicy         string                `json:"rebuildPolicy,omitempty"` // admin-owned
}

// InputSet is one historical resolution of a runtime's inputs.
type InputSet struct {
	ResolvedAt metav1.Time          `json:"resolvedAt,omitempty"`
	Images     map[string]string    `json:"images,omitempty"`
}

// RuntimeStatus defines the observed state of a Runtime.
type RuntimeStatus struct {
	ResolvedImages []NamedRef   `json:"resolvedImages,omitempty"`
	InputHistory   []InputSet   `json:"inputHistory,omitempty"`
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:scope=Cluster
// +kubebuilder:printcolumn:name="Language",type=string,JSONPath=`.spec.language`
// +kubebuilder:printcolumn:name="Stream",type=string,JSONPath=`.spec.stream`
// +kubebuilder:printcolumn:name="Default",type=boolean,JSONPath=`.spec.default`
// +kubebuilder:printcolumn:name="Toolkit",type=string,JSONPath=`.status.resolvedImages[0].ref`

// Runtime is the imported projection of a runtime toolkit image.
type Runtime struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   RuntimeSpec   `json:"spec,omitempty"`
	Status RuntimeStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// RuntimeList contains a list of Runtime.
type RuntimeList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Runtime `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Runtime{}, &RuntimeList{})
}

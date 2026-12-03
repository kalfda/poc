package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// BuildSpec is a disjunction of two flavors: a managed build (sourceRef
// + source.ref, built by the operator via a PipelineRun) or an imported
// build (image, built elsewhere).
type BuildSpec struct {
	// sourceRef names the BuildSource this build belongs to.
	SourceRef string `json:"sourceRef,omitempty"`
	// source is the ref (branch/tag) resolved at build time - managed flavor.
	Source *BuildSourceRef `json:"source,omitempty"`
	// image is the imported-build flavor: a digest-pinned image reference.
	Image string `json:"image,omitempty"`
}

type BuildSourceRef struct {
	Ref string `json:"ref,omitempty"`
}

// BuildState is the lifecycle state of a Build.
type BuildState string

const (
	BuildPending   BuildState = "Pending"
	BuildRunning   BuildState = "Running"
	BuildSucceeded BuildState = "Succeeded"
	BuildFailed    BuildState = "Failed"
)

// BuildStatus defines the observed state of Build: the provenance
// record (which exact input images and source revision produced the
// image). Operator-written, never user input.
type BuildStatus struct {
	State           BuildState    `json:"state,omitempty"`
	Image           string        `json:"image,omitempty"`
	SourceRevision  SourceRevision `json:"sourceRevision,omitempty"`
	Kalf            ObservedKalf  `json:"kalf,omitempty"`
	// inputs records the resolved image inputs (name -> ref-or-digest).
	Inputs map[string]string `json:"inputs,omitempty"`
	// inputSet is the stable identity of the input set (the
	// build.kalfda.org/input-set label value).
	InputSet    string `json:"inputSet,omitempty"`
	PipelineRun string `json:"pipelineRun,omitempty"`
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// Attempt-set labels: the reconcile rule ("rebuild iff no attempt
// exists for the exact pair (source revision, resolved input digests)")
// is an immutable-Build lookup by these labels, not a scan.
const (
	// LabelSource is the BuildSource name a Build belongs to.
	LabelSource = "build.kalfda.org/source"
	// LabelRevision is the source revision (git SHA) a Build attempted.
	LabelRevision = "build.kalfda.org/revision"
	// LabelInputSet is the stable hash of the resolved input set.
	LabelInputSet = "build.kalfda.org/input-set"
)

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.sourceRef`
// +kubebuilder:printcolumn:name="State",type=string,JSONPath=`.status.state`
// +kubebuilder:printcolumn:name="Image",type=string,JSONPath=`.status.image`

// Build is an immutable record of one build attempt: the pair (source
// revision, resolved input digests) plus the PipelineRun that turned it
// into an image.
type Build struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   BuildSpec   `json:"spec,omitempty"`
	Status BuildStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// BuildList contains a list of Build.
type BuildList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Build `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Build{}, &BuildList{})
}

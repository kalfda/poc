package v1alpha1

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// EnvVar is one config entry: a plain value, a secretKeyRef, or (via
// envFrom) a whole ConfigMap/Secret. Never inline secret values.
type EnvVar struct {
	Name  string     `json:"name"`
	Value string     `json:"value,omitempty"`
	ValueFrom *EnvVarSource `json:"valueFrom,omitempty"`
}

type EnvVarSource struct {
	SecretKeyRef *KeySelector `json:"secretKeyRef,omitempty"`
}

type KeySelector struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// EnvFromSource pulls a whole ConfigMap or Secret into the environment.
type EnvFromSource struct {
	ConfigMapRef *NameSelector `json:"configMapRef,omitempty"`
	SecretRef    *NameSelector `json:"secretRef,omitempty"`
}

type NameSelector struct {
	Name string `json:"name"`
}

// FunctionCredentialsRef references an admin-managed Credential
// (external-system identity: aws-irsa, sasl-plain, ...).
type FunctionCredentialsRef struct {
	Name string          `json:"name"`
	Ref  *LocalRefSimple `json:"credentialRef,omitempty"`
}

type LocalRefSimple struct {
	Name string `json:"name"`
}

// BuildSelector selects which Build of the source's identity branch
// the Function rolls to (gated auto-roll; the seeded degenerate
// selector has no required labels).
type BuildSelector struct {
	// requiresLabels are Build labels a build must carry to roll
	// (gate labels: kalfda.org/gate-<name>=passed).
	RequiresLabels []string `json:"requiresLabels,omitempty"`
}

// FunctionSpec defines the desired state of Function: the running
// workload. "What runs" (Function) is deliberately separate from "what
// was built" (Build) - per-deployment overrides live here, never on
// the BuildSource.
type FunctionSpec struct {
	// sourceRef names the BuildSource whose builds this Function rolls
	// through.
	SourceRef string `json:"sourceRef"`
	// buildRef pins one Build (explicit promotion, by digest). Takes
	// precedence over buildSelector.
	BuildRef string `json:"buildRef,omitempty"`
	// buildSelector is gated auto-roll of the source's identity branch.
	// +optional
	BuildSelector *BuildSelector `json:"buildSelector,omitempty"`
	// minScale is the lower replica bound (0 = scale to zero).
	// +kubebuilder:default=0
	// +kubebuilder:validation:Minimum=0
	MinScale int32 `json:"minScale,omitempty"`
	// config is the function's runtime configuration (plain values and
	// admin-managed credential references; never kalf.yaml, never the
	// BuildSource).
	Config *FunctionConfig `json:"config,omitempty"`
	// credentials are the function's external-system identities.
	Credentials []FunctionCredentialsRef `json:"credentials,omitempty"`
}

// FunctionConfig carries env/envFrom config for the function pod.
type FunctionConfig struct {
	Env    []EnvVar        `json:"env,omitempty"`
	EnvFrom []EnvFromSource `json:"envFrom,omitempty"`
}

// Roll is one "what is running" transition in the (capped) roll log.
type Roll struct {
	At    string `json:"at"`
	Build string `json:"build"`
	Image string `json:"image"`
	Via   string `json:"via"` // seed | buildSelector | buildRef
}

// FunctionStatus defines the observed state of Function.
type FunctionStatus struct {
	// build is the Build the Function is currently rolled to.
	Build string `json:"build,omitempty"`
	// image is the digest-pinned image the Deployment runs.
	Image string `json:"image,omitempty"`
	// rolls is the capped roll log ring (the last ~20 transitions).
	// +kubebuilder:validation:MaxItems=20
	Rolls []Roll `json:"rolls,omitempty"`
	Conditions []metav1.Condition `json:"conditions,omitempty"`
}

// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:printcolumn:name="Source",type=string,JSONPath=`.spec.sourceRef`
// +kubebuilder:printcolumn:name="Build",type=string,JSONPath=`.status.build`
// +kubebuilder:printcolumn:name="MinScale",type=integer,JSONPath=`.spec.minScale`

// Function is the running workload: what runs, where events come from
// (via Triggers), and the replica policy.
type Function struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   FunctionSpec   `json:"spec,omitempty"`
	Status FunctionStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true
// FunctionList contains a list of Function.
type FunctionList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []Function `json:"items"`
}

func init() {
	SchemeBuilder.Register(&Function{}, &FunctionList{})
}

// Package decision implements the BuildSource reconcile rule as pure
// logic, testable without a cluster:
//
//	rebuild iff no Build attempt exists for the exact pair
//	(source revision, resolved input set)
//
// plus the input-set computation and the runtime/extension
// compatibility validation that produce ConfigurationInvalid reasons.
package decision

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	buildv1alpha1 "github.com/kalfda/build-operator/api/v1alpha1"
	"github.com/kalfda/build-operator/internal/kalfyaml"
)

// InputSet is the resolved set of image inputs a function build uses:
// the runtime's named inputs plus one entry per composed extension.
// Map keys: "runtime/<input-name>" and "extension/<ext-name>".
type InputSet map[string]string

// Hash is the stable identity of the input set (the
// build.kalfda.org/input-set label value).
func (in InputSet) Hash() string {
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\n", k, in[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// InputsFor computes the input set for a function: the runtime's named
// inputs plus the image of each composed extension, in kalf.yaml order.
// Refs here are refs-as-declared; the resolver (TODO: digest pinning)
// will record digests.
func InputsFor(runtime *buildv1alpha1.Runtime, extensions []*buildv1alpha1.Extension, extNames []string) (InputSet, error) {
	in := InputSet{}
	if runtime == nil {
		return nil, fmt.Errorf("runtime is nil")
	}
	for _, input := range runtime.Spec.Inputs {
		in["runtime/"+input.Name] = input.Ref
	}
	byName := map[string]*buildv1alpha1.Extension{}
	for _, ext := range extensions {
		byName[familyName(ext.Labels["kalfda.org/extension-name"], ext.Name)] = ext
	}
	for _, name := range extNames {
		ext, ok := byName[name]
		if !ok {
			return nil, fmt.Errorf("extension %q not found", name)
		}
		in["extension/"+name] = ext.Spec.Image
	}
	return in, nil
}

// familyName returns the family label value, falling back to the CR
// name with the stream suffix stripped.
func familyName(label, crName string) string {
	if label != "" {
		return label
	}
	return crName
}

// Validate checks the observed kalf.yaml against the runtime and the
// composed extensions: existence, compatibility (the extension's
// runtimes list, reference syntax), and the kalf.yaml apiVersion skew.
// The returned error is the ConfigurationInvalid message.
func Validate(kalf *kalfyaml.KalfYaml, runtime *buildv1alpha1.Runtime, extensions map[string]*buildv1alpha1.Extension) error {
	if runtime == nil {
		return fmt.Errorf("runtime %q not found", kalf.Runtime)
	}
	if kalf.APIVersion != "" {
		supported := false
		for _, v := range runtime.Spec.KalfYamlSchemaVersions {
			if v == kalf.APIVersion {
				supported = true
			}
		}
		if !supported {
			return fmt.Errorf("runtime %q supports kalf.yaml versions %v, not %q",
				kalf.Runtime, runtime.Spec.KalfYamlSchemaVersions, kalf.APIVersion)
		}
	}
	for _, extName := range kalf.Extensions {
		ext, ok := extensions[extName]
		if !ok {
			return fmt.Errorf("extension %q not found", extName)
		}
		if !supportsRuntime(ext.Spec.Runtimes, kalf.Runtime, runtime) {
			return fmt.Errorf("extension %q does not support runtime %q", extName, kalf.Runtime)
		}
	}
	return nil
}

// supportsRuntime implements the reference syntax: a bare family name
// ("go") matches every stream of the family, "go:1.0" matches that
// stream's CR only.
func supportsRuntime(refs []string, kalfRuntime string, runtime *buildv1alpha1.Runtime) bool {
	for _, ref := range refs {
		if ref == kalfRuntime {
			return true
		}
		if name, stream, ok := strings.Cut(ref, ":"); ok {
			if name == kalfRuntime && stream == runtime.Spec.Stream {
				return true
			}
		}
	}
	return false
}

// Verdict is the reconcile decision for a BuildSource.
type Verdict struct {
	// CreateBuild is true when no attempt exists for the current pair.
	CreateBuild bool
	// BuildName is the name for the Build to create (when CreateBuild).
	BuildName string
	// InputSet / InputSetHash identify the current input set.
	InputSet     InputSet
	InputSetHash string
	// Failing is true when an attempt for the current pair exists and
	// its newest state is Failed (never retried while the pair is
	// unchanged - the condition is the standing state).
	Failing bool
	// Outdated is true when the newest successful build is not for the
	// current pair (stale revision or stale inputs).
	Outdated bool
}

// Decide applies the reconcile rule: the comparison is against the SET
// of prior attempts (an immutable-Build lookup by labels), not just the
// newest one.
func Decide(sourceName, revision string, inputSet InputSet, attempts []buildv1alpha1.Build) Verdict {
	hash := inputSet.Hash()
	v := Verdict{InputSet: inputSet, InputSetHash: hash}

	attemptForPair := false
	var newestAttempt, newestSuccess *buildv1alpha1.Build
	for i := range attempts {
		b := &attempts[i]
		if b.Labels[buildv1alpha1.LabelRevision] == revision &&
			b.Labels[buildv1alpha1.LabelInputSet] == hash {
			attemptForPair = true
			if newestAttempt == nil || b.CreationTimestamp.After(newestAttempt.CreationTimestamp.Time) {
				newestAttempt = b
			}
		}
		if b.Status.State == buildv1alpha1.BuildSucceeded {
			if newestSuccess == nil || b.CreationTimestamp.After(newestSuccess.CreationTimestamp.Time) {
				newestSuccess = b
			}
		}
	}

	if !attemptForPair {
		v.CreateBuild = true
		v.BuildName = buildName(sourceName, revision, hash)
	} else if newestAttempt != nil && newestAttempt.Status.State == buildv1alpha1.BuildFailed {
		v.Failing = true
	}
	if newestSuccess != nil &&
		(newestSuccess.Labels[buildv1alpha1.LabelRevision] != revision ||
			newestSuccess.Labels[buildv1alpha1.LabelInputSet] != hash) {
		v.Outdated = true
	}
	return v
}

// buildName derives a deterministic-enough, collision-unlikely name:
// <source>-<revision-8>-<inputset-8>.
func buildName(source, revision, inputSetHash string) string {
	shortRev := revision
	if len(shortRev) > 8 {
		shortRev = shortRev[:8]
	}
	return fmt.Sprintf("%s-%s-%s", source, shortRev, inputSetHash[:8])
}

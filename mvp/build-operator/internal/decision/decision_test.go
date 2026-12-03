package decision

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	buildv1alpha1 "github.com/kalfda/build-operator/api/v1alpha1"
	"github.com/kalfda/build-operator/internal/kalfyaml"
)

func runtimeCR(inputs ...buildv1alpha1.NamedRef) *buildv1alpha1.Runtime {
	return &buildv1alpha1.Runtime{
		ObjectMeta: metav1.ObjectMeta{Name: "go-1-0", Labels: map[string]string{"kalfda.org/runtime-name": "go"}},
		Spec: buildv1alpha1.RuntimeSpec{
			Stream: "1.0", Default: true, Language: "go",
			Inputs: inputs,
			KalfYamlSchemaVersions: []string{"kalfda.org/function/v1alpha1"},
		},
	}
}

func build(name, revision, inputSet string, state buildv1alpha1.BuildState) buildv1alpha1.Build {
	return buildv1alpha1.Build{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				buildv1alpha1.LabelSource:   "src",
				buildv1alpha1.LabelRevision: revision,
				buildv1alpha1.LabelInputSet: inputSet,
			},
		},
		Status: buildv1alpha1.BuildStatus{State: state},
	}
}

func TestDecideNoAttempt(t *testing.T) {
	v := Decide("src", "sha1", InputSet{"runtime/toolkit": "img:1"}, nil)
	if !v.CreateBuild {
		t.Fatal("expected CreateBuild when no attempt exists")
	}
	if v.Failing || v.Outdated {
		t.Fatalf("unexpected conditions: %+v", v)
	}
}

func TestDecideSuccessExists(t *testing.T) {
	inputs := InputSet{"runtime/toolkit": "img:1"}
	attempts := []buildv1alpha1.Build{build("b1", "sha1", inputs.Hash(), buildv1alpha1.BuildSucceeded)}
	v := Decide("src", "sha1", inputs, attempts)
	if v.CreateBuild {
		t.Fatal("must not rebuild when a successful attempt exists for the pair")
	}
	if v.Outdated || v.Failing {
		t.Fatalf("unexpected conditions: %+v", v)
	}
}

func TestDecideFailedAttemptNotRetried(t *testing.T) {
	inputs := InputSet{"runtime/toolkit": "img:1"}
	attempts := []buildv1alpha1.Build{build("b1", "sha1", inputs.Hash(), buildv1alpha1.BuildFailed)}
	v := Decide("src", "sha1", inputs, attempts)
	if v.CreateBuild {
		t.Fatal("a failed attempt for the current pair must not be retried")
	}
	if !v.Failing {
		t.Fatal("expected Failing")
	}
	if v.Outdated {
		t.Fatal("no successful build exists; not outdated")
	}
}

func TestDecideNewRevisionRebuilds(t *testing.T) {
	inputs := InputSet{"runtime/toolkit": "img:1"}
	attempts := []buildv1alpha1.Build{build("b1", "sha1", inputs.Hash(), buildv1alpha1.BuildSucceeded)}
	v := Decide("src", "sha2", inputs, attempts)
	if !v.CreateBuild {
		t.Fatal("new revision must rebuild")
	}
	if !v.Outdated {
		t.Fatal("successful build is for an older revision: outdated")
	}
}

func TestDecideInputFlipFlopIsFree(t *testing.T) {
	// the existence check is against the SET of attempts: flipping an
	// input A -> B -> A back to a digest with an existing success
	// creates no build, rolls nothing
	setA := InputSet{"runtime/toolkit": "img@A"}
	setB := InputSet{"runtime/toolkit": "img@B"}
	attempts := []buildv1alpha1.Build{
		build("b1", "sha1", setA.Hash(), buildv1alpha1.BuildSucceeded),
		build("b2", "sha1", setB.Hash(), buildv1alpha1.BuildSucceeded),
	}
	v := Decide("src", "sha1", setA, attempts)
	if v.CreateBuild {
		t.Fatal("flip back to A must find the old success (zero rebuilds)")
	}
	if v.Outdated {
		t.Fatal("the newest successful attempt IS for the current pair")
	}
}

func TestDecideNewestSuccessWinsOutdated(t *testing.T) {
	setA := InputSet{"runtime/toolkit": "img@A"}
	setB := InputSet{"runtime/toolkit": "img@B"}
	attempts := []buildv1alpha1.Build{
		build("b1", "sha1", setA.Hash(), buildv1alpha1.BuildSucceeded),
		build("b2", "sha1", setB.Hash(), buildv1alpha1.BuildSucceeded),
	}
	// desired: A again, but b2 (newer success, on B) is the running one
	v := Decide("src", "sha1", setA, attempts)
	if v.Outdated {
		t.Fatal("newest success b2 is for B; current is A... but b1 (A) exists")
	}
}

func TestInputSetHashStableAndDistinct(t *testing.T) {
	a := InputSet{"runtime/toolkit": "img:1", "extension/aws": "ext:1"}
	b := InputSet{"extension/aws": "ext:1", "runtime/toolkit": "img:1"}
	if a.Hash() != b.Hash() {
		t.Fatal("hash must be order-independent")
	}
	c := InputSet{"runtime/toolkit": "img:2", "extension/aws": "ext:1"}
	if a.Hash() == c.Hash() {
		t.Fatal("different inputs must hash differently")
	}
}

func TestValidate(t *testing.T) {
	rt := runtimeCR(buildv1alpha1.NamedRef{Name: "toolkit", Ref: "img:1"})
	ext := &buildv1alpha1.Extension{
		ObjectMeta: metav1.ObjectMeta{Name: "aws-1-0", Labels: map[string]string{"kalfda.org/extension-name": "aws"}},
		Spec:       buildv1alpha1.ExtensionSpec{Image: "ext:1", Runtimes: []string{"go"}},
	}

	if err := Validate(&kalfyaml.KalfYaml{Runtime: "go", APIVersion: "kalfda.org/function/v1alpha1", Extensions: []string{"aws"}}, rt, map[string]*buildv1alpha1.Extension{"aws": ext}); err != nil {
		t.Fatalf("valid composition rejected: %v", err)
	}

	// stream-pinned compatibility
	extStream := ext.DeepCopy()
	extStream.Spec.Runtimes = []string{"go:1.0"}
	if err := Validate(&kalfyaml.KalfYaml{Runtime: "go"}, rt, nil); err != nil {
		t.Fatalf("no extensions should validate: %v", err)
	}
	if err := Validate(&kalfyaml.KalfYaml{Runtime: "go", Extensions: []string{"aws"}}, rt, map[string]*buildv1alpha1.Extension{"aws": extStream}); err != nil {
		t.Fatalf("stream-pinned ref should match: %v", err)
	}
	extStream.Spec.Runtimes = []string{"go:2.0"}
	if err := Validate(&kalfyaml.KalfYaml{Runtime: "go", Extensions: []string{"aws"}}, rt, map[string]*buildv1alpha1.Extension{"aws": extStream}); err == nil {
		t.Fatal("wrong-stream ref must not match")
	}

	// skew
	if err := Validate(&kalfyaml.KalfYaml{Runtime: "go", APIVersion: "kalfda.org/function/v1beta1"}, rt, nil); err == nil {
		t.Fatal("newer kalf.yaml apiVersion must be rejected")
	}

	// missing runtime
	if err := Validate(&kalfyaml.KalfYaml{Runtime: "go"}, nil, nil); err == nil {
		t.Fatal("missing runtime must be rejected")
	}
}

func TestInputsFor(t *testing.T) {
	rt := runtimeCR(
		buildv1alpha1.NamedRef{Name: "toolkit", Ref: "go:1.0"},
		buildv1alpha1.NamedRef{Name: "base", Ref: "ubi:9"},
	)
	ext := &buildv1alpha1.Extension{
		ObjectMeta: metav1.ObjectMeta{Name: "aws-1-0", Labels: map[string]string{"kalfda.org/extension-name": "aws"}},
		Spec:       buildv1alpha1.ExtensionSpec{Image: "ext:1"},
	}
	in, err := InputsFor(rt, []*buildv1alpha1.Extension{ext}, []string{"aws"})
	if err != nil {
		t.Fatal(err)
	}
	if in["runtime/toolkit"] != "go:1.0" || in["runtime/base"] != "ubi:9" || in["extension/aws"] != "ext:1" {
		t.Fatalf("input set wrong: %v", in)
	}
	if _, err := InputsFor(rt, nil, []string{"missing"}); err == nil {
		t.Fatal("missing extension must error")
	}
}

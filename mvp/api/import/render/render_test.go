package render

import (
	"strings"
	"testing"

	"kalfda.dev/api/import/labels"
)

func runtimeFacts() *labels.Facts {
	return &labels.Facts{
		Kind: labels.KindRuntime, Name: "go", Stream: "2.1", Default: true,
		Language: "go", ImageRef: "localhost/kalfda-runtime-go:2.1",
		Inputs: []labels.Input{
			{Name: "base", Ref: "registry.access.redhat.com/hi/core-runtime:latest"},
			{Name: "toolkit", Ref: "localhost/kalfda-runtime-go:2.1"},
		},
		ContainerfilePath: "/opt/kalfda/Containerfile",
		EventTypes:        []string{"com.acme.OrderCreated"},
		Interfaces:        []string{"typed", "cloudevents", "http"},
		Modes:             []labels.Mode{{Name: "http", Native: "suite/v1.2"}},
		KalfYamlSchemas:   []string{"kalfda.org/function/v1alpha1"},
		FragmentSchema:    "kalfda.org/dependencies/v1alpha1",
		RequiredConfig: []labels.RequiredConfig{
			{Name: "KALFDA_LOG_LEVEL", Description: "log level"},
		},
	}
}

func TestRuntimeCR(t *testing.T) {
	out := Runtime(runtimeFacts())
	for _, want := range []string{
		"kind: Runtime",
		"name: go-2-1",
		"kalfda.org/runtime-name: go",
		`stream: "2.1"`,
		"default: true",
		"language: go",
		"- name: base", // inputs sorted by name
		"- name: toolkit",
		"- com.acme.OrderCreated",
		"- typed",
		"native: \"suite/v1.2\"",
		"containerfile: /opt/kalfda/Containerfile",
		"- name: KALFDA_LOG_LEVEL",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered Runtime missing %q:\n%s", want, out)
		}
	}
}

func TestExtensionCR(t *testing.T) {
	f := &labels.Facts{
		Kind: labels.KindExtension, Name: "aws", Stream: "1.0",
		ImageRef: "localhost/kalfda-ext-aws:1.0",
		Runtimes:       []string{"quarkus-maven"},
		EventTypes:     []string{"com.amazonaws.s3.ObjectCreated"},
		FragmentSchema: "kalfda.org/dependencies/v1alpha1",
	}
	out := Extension(f)
	for _, want := range []string{
		"kind: Extension",
		"name: aws-1-0",
		"kalfda.org/extension-name: aws",
		`image: "localhost/kalfda-ext-aws:1.0"`,
		"  - quarkus-maven",
		"  - com.amazonaws.s3.ObjectCreated",
		`fragmentSchemaVersion: "kalfda.org/dependencies/v1alpha1"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("rendered Extension missing %q:\n%s", want, out)
		}
	}
}

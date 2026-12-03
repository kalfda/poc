// Package render turns validated label Facts into Runtime / Extension
// CR YAML. Hand-rendered on purpose: deterministic output, no
// dependencies, and the CR shape stays readable in the tool's output.
package render

import (
	"fmt"
	"strings"

	"kalfda.dev/api/import/labels"
)

// Runtime renders the Runtime CR for the given facts.
func Runtime(f *labels.Facts) string {
	var b strings.Builder
	crName := labels.CRName(f.Name, f.Stream)

	fmt.Fprintf(&b, "apiVersion: build.kalfda.org/v1alpha1\n")
	fmt.Fprintf(&b, "kind: Runtime\n")
	fmt.Fprintf(&b, "metadata:\n")
	fmt.Fprintf(&b, "  name: %s\n", crName)
	fmt.Fprintf(&b, "  labels:\n")
	fmt.Fprintf(&b, "    kalfda.org/runtime-name: %s\n", f.Name)
	fmt.Fprintf(&b, "spec:\n")
	fmt.Fprintf(&b, "  stream: %q\n", f.Stream)
	fmt.Fprintf(&b, "  default: %t\n", f.Default)
	if f.Language != "" {
		fmt.Fprintf(&b, "  language: %s\n", f.Language)
	}
	fmt.Fprintf(&b, "  inputs:\n")
	for _, in := range f.Inputs {
		fmt.Fprintf(&b, "    - name: %s\n", in.Name)
		fmt.Fprintf(&b, "      ref: %q\n", in.Ref)
	}
	fmt.Fprintf(&b, "  build:\n")
	fmt.Fprintf(&b, "    containerfile: %s\n", f.ContainerfilePath)
	list(&b, "  eventTypes", f.EventTypes)
	list(&b, "  interfaces", f.Interfaces)
	if len(f.Modes) > 0 {
		fmt.Fprintf(&b, "  modes:\n")
		for _, m := range f.Modes {
			fmt.Fprintf(&b, "    - name: %s\n", m.Name)
			if m.Native != "" {
				fmt.Fprintf(&b, "      native: %q\n", m.Native)
			}
		}
	}
	list(&b, "  kalfYamlSchemaVersions", f.KalfYamlSchemas)
	if f.FragmentSchema != "" {
		fmt.Fprintf(&b, "  fragmentSchemaVersion: %q\n", f.FragmentSchema)
	}
	requiredConfig(&b, f.RequiredConfig)
	fmt.Fprintf(&b, "status: {}\n")
	return b.String()
}

// Extension renders the Extension CR for the given facts.
func Extension(f *labels.Facts) string {
	var b strings.Builder
	crName := labels.CRName(f.Name, f.Stream)

	fmt.Fprintf(&b, "apiVersion: build.kalfda.org/v1alpha1\n")
	fmt.Fprintf(&b, "kind: Extension\n")
	fmt.Fprintf(&b, "metadata:\n")
	fmt.Fprintf(&b, "  name: %s\n", crName)
	fmt.Fprintf(&b, "  labels:\n")
	fmt.Fprintf(&b, "    kalfda.org/extension-name: %s\n", f.Name)
	fmt.Fprintf(&b, "spec:\n")
	fmt.Fprintf(&b, "  stream: %q\n", f.Stream)
	fmt.Fprintf(&b, "  default: %t\n", f.Default)
	fmt.Fprintf(&b, "  image: %q\n", f.ImageRef)
	list(&b, "  runtimes", f.Runtimes)
	list(&b, "  eventtypes", f.EventTypes)
	if f.FragmentSchema != "" {
		fmt.Fprintf(&b, "  fragmentSchemaVersion: %q\n", f.FragmentSchema)
	}
	requiredConfig(&b, f.RequiredConfig)
	fmt.Fprintf(&b, "status: {}\n")
	return b.String()
}

func list(b *strings.Builder, field string, items []string) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "%s:\n", field)
	for _, it := range items {
		fmt.Fprintf(b, "  - %s\n", it)
	}
}

func requiredConfig(b *strings.Builder, items []labels.RequiredConfig) {
	if len(items) == 0 {
		return
	}
	fmt.Fprintf(b, "  requiredConfig:\n")
	for _, rc := range items {
		fmt.Fprintf(b, "    - name: %s\n", rc.Name)
		if rc.Required {
			fmt.Fprintf(b, "      required: true\n")
		}
		if rc.Description != "" {
			fmt.Fprintf(b, "      description: %q\n", rc.Description)
		}
	}
}
